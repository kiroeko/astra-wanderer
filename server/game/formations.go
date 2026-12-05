package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const maxSavedFormations = 8

var errFormationLimit = &httpapi.HTTPError{Status: http.StatusConflict, Code: "formation_limit",
	Message: "the player already has the maximum number of saved formations"}

type Formation struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Characters []string `json:"character_ids"`
	Active     bool     `json:"active"`
}

const formationRows = `SELECT id,name,first_character_id,second_character_id,third_character_id,active
	FROM player_formations WHERE account_id=$1`

func scanFormation(row interface{ Scan(...any) error }) (Formation, error) {
	var formation Formation
	var slots [combat.FormationSize]sql.NullString
	if err := row.Scan(&formation.ID, &formation.Name, &slots[0], &slots[1], &slots[2], &formation.Active); err != nil {
		return Formation{}, err
	}
	formation.Characters = make([]string, 0, len(slots))
	for _, slot := range slots {
		if slot.Valid {
			formation.Characters = append(formation.Characters, slot.String)
		}
	}
	return formation, nil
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
		!utf8.ValidString(f.Name) || len(f.Characters) > combat.FormationSize || f.Active && len(f.Characters) == 0 {
		return postgres.ErrInvalid
	}
	for i, character := range f.Characters {
		if !keys.Valid(character, 64) || slices.Contains(f.Characters[:i], character) {
			return postgres.ErrInvalid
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
	var slots [combat.FormationSize]string
	copy(slots[:], f.Characters)
	if f.ID == "" {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM player_formations WHERE account_id=$1`, account).Scan(&count); err != nil {
			return Formation{}, err
		}
		if count >= maxSavedFormations {
			return Formation{}, errFormationLimit
		}
		f.ID = rand.Text()
		result, err := tx.ExecContext(ctx, `INSERT INTO player_formations
			(id,account_id,name,first_character_id,second_character_id,third_character_id,active)
			SELECT $2::varchar,$1::varchar,$3::varchar,NULLIF($4::varchar,''),NULLIF($5::varchar,''),NULLIF($6::varchar,''),$7::boolean
			WHERE (SELECT count(*) FROM characters WHERE account_id=$1 AND id IN ($4,$5,$6))=$8::bigint`,
			account, f.ID, f.Name, slots[0], slots[1], slots[2], f.Active, len(f.Characters))
		if err := postgres.ChangedRevision(result, err); err != nil {
			return Formation{}, err
		}
		return readFormation(ctx, tx, account, f.ID)
	}
	updated, err := tx.ExecContext(ctx, `UPDATE player_formations SET name=$3,first_character_id=NULLIF($4::varchar,''),
		second_character_id=NULLIF($5::varchar,''),third_character_id=NULLIF($6::varchar,'') WHERE account_id=$1 AND id=$2
		AND (SELECT count(*) FROM characters WHERE account_id=$1 AND id IN ($4,$5,$6))=$7::bigint`,
		account, f.ID, f.Name, slots[0], slots[1], slots[2], len(f.Characters))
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

func readFormationRevision(ctx context.Context, db worldStateReader, account string) (uint64, error) {
	var revision uint64
	err := db.QueryRowContext(ctx, `SELECT formation_revision FROM player_saves WHERE account_id=$1`, account).Scan(&revision)
	return revision, err
}

func nextFormationRevision(ctx context.Context, tx *sql.Tx) (uint64, error) {
	var revision uint64
	err := tx.QueryRowContext(ctx, `SELECT nextval('player_formation_revision')`).Scan(&revision)
	return revision, err
}

// The room publishes its confirmed lineup with a save revision. An older
// checkpoint cannot select a formation or overwrite the new lineup's vitals.
func saveRoomFormation(ctx context.Context, tx *sql.Tx, account string, progress combat.FormationProgress) (bool, error) {
	revision, err := readFormationRevision(ctx, tx, account)
	if err != nil || progress.Revision < revision {
		return false, err
	}
	formation, err := readFormation(ctx, tx, account, progress.ID)
	if err != nil {
		return false, err
	}
	if !slices.Contains(progress.Slots, progress.Active) {
		return false, postgres.ErrConflict
	}
	if progress.Revision > revision {
		if !slices.Equal(formation.Characters, progress.Slots) {
			formation.Characters = progress.Slots
			if _, err := writeFormation(ctx, tx, account, formation); err != nil {
				return false, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET formation_revision=$2 WHERE account_id=$1`, account, progress.Revision); err != nil {
			return false, err
		}
	} else if !formation.Active || !slices.Equal(formation.Characters, progress.Slots) {
		return false, postgres.ErrConflict
	}
	return true, selectFormation(ctx, tx, account, progress.ID, progress.Active)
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
