package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type Formation struct {
	ID                 string                       `json:"id"`
	Name               string                       `json:"name"`
	Characters         []string                     `json:"character_ids"`
	EquipmentOverrides map[string]map[string]string `json:"equipment_overrides"`
	Active             bool                         `json:"active"`
}

const formationRows = `SELECT id,name,first_character_id,second_character_id,third_character_id,equipment_overrides,active
	FROM player_formations WHERE account_id=$1`

func scanFormation(row interface{ Scan(...any) error }) (Formation, error) {
	var formation Formation
	var first string
	var second, third sql.NullString
	var equipment json.RawMessage
	if err := row.Scan(&formation.ID, &formation.Name, &first, &second, &third, &equipment, &formation.Active); err != nil {
		return Formation{}, err
	}
	formation.Characters = []string{first}
	for _, slot := range []sql.NullString{second, third} {
		if slot.Valid {
			formation.Characters = append(formation.Characters, slot.String)
		}
	}
	return formation, json.Unmarshal(equipment, &formation.EquipmentOverrides)
}

func readFormations(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, account string) ([]Formation, error) {
	rows, err := db.QueryContext(ctx, formationRows+` ORDER BY active DESC,name,id`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	formations := make([]Formation, 0)
	for rows.Next() {
		formation, err := scanFormation(rows)
		if err != nil {
			return nil, err
		}
		formations = append(formations, formation)
	}
	return formations, rows.Err()
}

func readFormation(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account, formation string) (Formation, error) {
	if formation == "" {
		return scanFormation(db.QueryRowContext(ctx, formationRows+` AND active`, account))
	}
	return scanFormation(db.QueryRowContext(ctx, formationRows+` AND id=$2`, account, formation))
}

func validateFormation(f Formation) error {
	if f.Name == "" || f.Name != strings.TrimSpace(f.Name) || utf8.RuneCountInString(f.Name) > 64 ||
		!utf8.ValidString(f.Name) || len(f.Characters) < 1 || len(f.Characters) > 3 {
		return postgres.ErrInvalid
	}
	for i, character := range f.Characters {
		if !keys.Valid(character, 64) || slices.Contains(f.Characters[:i], character) {
			return postgres.ErrInvalid
		}
	}
	for character, slots := range f.EquipmentOverrides {
		if !slices.Contains(f.Characters, character) || len(slots) == 0 {
			return postgres.ErrInvalid
		}
		for slot, instance := range slots {
			if !keys.Valid(slot, 32) || instance != "" && !keys.Valid(instance, 64) {
				return postgres.ErrInvalid
			}
		}
	}
	return nil
}

// writeFormation checks character ownership in the write. The caller locks
// the save to serialize changes to the active formation and its members.
func writeFormation(ctx context.Context, tx *sql.Tx, account string, f Formation) (Formation, error) {
	if err := validateFormation(f); err != nil {
		return Formation{}, err
	}
	if f.EquipmentOverrides == nil {
		f.EquipmentOverrides = map[string]map[string]string{}
	}
	for id, slots := range f.EquipmentOverrides {
		character, err := characters.ReadOwned(ctx, tx, account, id)
		if err != nil {
			return Formation{}, err
		}
		saved, err := readGrowthEquipment(ctx, tx, character, false, slots)
		if err != nil {
			return Formation{}, err
		}
		for _, instance := range slots {
			if instance != "" && saved.Growth.Owned[instance].Item == "" {
				return Formation{}, postgres.ErrInvalid
			}
		}
	}
	overrides, err := json.Marshal(f.EquipmentOverrides)
	if err != nil {
		return Formation{}, err
	}
	var slots [3]string
	copy(slots[:], f.Characters)
	if f.ID == "" {
		f.ID = rand.Text()
		result, err := tx.ExecContext(ctx, `INSERT INTO player_formations
			(id,account_id,name,first_character_id,second_character_id,third_character_id,active,equipment_overrides)
			SELECT $2::varchar,$1::varchar,$3::varchar,$4::varchar,NULLIF($5::varchar,''),NULLIF($6::varchar,''),$7::boolean,$8::jsonb
			WHERE (SELECT count(*) FROM characters WHERE account_id=$1 AND id IN ($4,$5,$6))=$9::bigint`,
			account, f.ID, f.Name, slots[0], slots[1], slots[2], f.Active, string(overrides), len(f.Characters))
		return f, postgres.ChangedRevision(result, err)
	}
	updated, err := tx.ExecContext(ctx, `UPDATE player_formations SET name=$3,first_character_id=$4,
		second_character_id=NULLIF($5::varchar,''),third_character_id=NULLIF($6::varchar,''),equipment_overrides=$7::jsonb WHERE account_id=$1 AND id=$2
		AND (SELECT count(*) FROM characters WHERE account_id=$1 AND id IN ($4,$5,$6))=$8::bigint`,
		account, f.ID, f.Name, slots[0], slots[1], slots[2], string(overrides), len(f.Characters))
	if err := postgres.ChangedRevision(updated, err); err != nil {
		return Formation{}, err
	}
	return readFormation(ctx, tx, account, f.ID)
}

func lockFormationSave(ctx context.Context, tx *sql.Tx, account string) error {
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT account_id FROM player_saves WHERE account_id=$1 FOR UPDATE`, account).Scan(&id); postgres.IsMissing(err) {
		return postgres.ErrNotFound
	} else {
		return err
	}
}

func selectFormation(ctx context.Context, tx *sql.Tx, account, id, character string) error {
	var current bool
	if err := tx.QueryRowContext(ctx, `SELECT active FROM player_formations WHERE account_id=$1 AND id=$2`, account, id).Scan(&current); err != nil {
		return err
	}
	if !current {
		if _, err := tx.ExecContext(ctx, `UPDATE player_formations SET active=FALSE WHERE account_id=$1 AND active`, account); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE player_formations SET active=TRUE WHERE account_id=$1 AND id=$2`, account, id); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET resume_character_id=$2 WHERE account_id=$1 AND resume_character_id IS DISTINCT FROM $2`, account, character)
	return err
}
