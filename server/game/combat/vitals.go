package combat

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func WriteHealthTx(ctx context.Context, tx *sql.Tx, account, character string, health int32) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health)
		SELECT id,$3 FROM characters WHERE account_id=$1 AND id=$2
		ON CONFLICT (character_id) DO UPDATE SET health=EXCLUDED.health
		WHERE player_character_vitals.health<>EXCLUDED.health`, account, character, health)
	return err
}

func ReadHealth(ctx context.Context, db rowReader, account, id string) (*int32, error) {
	var health *int32
	err := db.QueryRowContext(ctx, `SELECT v.health FROM characters c
		LEFT JOIN player_character_vitals v ON v.character_id=c.id WHERE c.account_id=$1 AND c.id=$2`, account, id).Scan(&health)
	if postgres.IsMissing(err) {
		return nil, postgres.ErrNotFound
	}
	return health, err
}

func SavedFormationWiped(ctx context.Context, db rowReader, account string) (bool, error) {
	var defeated bool
	err := db.QueryRowContext(ctx, `SELECT count(v.character_id)=count(*) AND count(*)>0 AND COALESCE(bool_and(v.health=0),FALSE)
		FROM player_formations f CROSS JOIN LATERAL unnest(ARRAY[f.first_character_id,f.second_character_id,f.third_character_id]) AS c(id)
		LEFT JOIN player_character_vitals v ON v.character_id=c.id WHERE f.account_id=$1 AND f.active AND c.id IS NOT NULL`, account).Scan(&defeated)
	return defeated, err
}

func RestoreFormationHealth(profile *PlayerProfile, formation *FormationAdmission) {
	profile.Health, profile.Passage = nil, nil
	for i := range formation.Members {
		body := &formation.Members[i].Profile
		body.Health, body.Passage = body.Attributes.Effective().MaxHealth, nil
	}
}

func ImportVitalsTx(ctx context.Context, tx *sql.Tx, account string, health map[string]int32, mapping map[string]string) error {
	for _, query := range []string{
		`DELETE FROM player_character_vitals v USING characters c WHERE v.character_id=c.id AND c.account_id=$1`,
	} {
		if _, err := tx.ExecContext(ctx, query, account); err != nil {
			return err
		}
	}
	for _, character := range slices.Sorted(maps.Keys(health)) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health) VALUES ($1,$2)`, mapping[character], health[character]); err != nil {
			return err
		}
	}
	return nil
}
