package exploration

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type MechanismReceipt struct {
	ID        string `json:"id"`
	WorldID   string `json:"world_id"`
	MapKey    string `json:"map_key"`
	ObjectKey string `json:"object_key"`
	Active    bool   `json:"active"`
	Revision  uint64 `json:"revision"`
}

func ReadMechanismReceipt(ctx context.Context, tx *sql.Tx, world, character, request string) (MechanismReceipt, error) {
	receipt := MechanismReceipt{WorldID: world, Active: true}
	err := tx.QueryRowContext(ctx, `SELECT id, map_key, object_key, revision FROM expedition_object_actions
		WHERE world_id = $1 AND character_id = $2 AND request_id = $3`, world, character, request).
		Scan(&receipt.ID, &receipt.MapKey, &receipt.ObjectKey, &receipt.Revision)
	if postgres.IsMissing(err) {
		return MechanismReceipt{}, nil
	}
	return receipt, err
}

func ActivateMechanismTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, mapKey, object, character, request string) (MechanismReceipt, error) {
	revision, changed, err := RecordMechanismTx(ctx, tx, world, mapKey, object)
	if err != nil {
		return MechanismReceipt{}, err
	}
	if !changed {
		return MechanismReceipt{}, postgres.ErrConflict
	}
	receipt := MechanismReceipt{ID: rand.Text(), WorldID: world.ID, MapKey: mapKey, ObjectKey: object, Active: true, Revision: revision}
	_, err = tx.ExecContext(ctx, `INSERT INTO expedition_object_actions
		(id, world_id, character_id, request_id, map_key, object_key, revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, receipt.ID, world.ID, character, request, mapKey, object, revision)
	return receipt, err
}

type MechanismSnapshot struct {
	Map         string    `json:"map"`
	Object      string    `json:"object"`
	ActivatedAt time.Time `json:"activated_at"`
}

// RecordMechanismTx uses the revision of the world transaction that owns
// the activation. Its caller commits that same revision with the receipt.
func RecordMechanismTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, mapKey, key string) (uint64, bool, error) {
	revision, err := world.NextRevision()
	if err != nil {
		return 0, false, worlds.StateError(err)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO expedition_object_states(world_id,map_key,object_key,revision)
		VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, world.ID, mapKey, key, revision)
	if err != nil {
		return 0, false, err
	}
	count, err := result.RowsAffected()
	return revision, count == 1, err
}

func ReadOpenMechanisms(ctx context.Context, db worlds.StateReader, world, mapKey string) (map[string]bool, error) {
	return readMechanismsAt(ctx, db, world, mapKey, 0)
}

func readMechanismsAt(ctx context.Context, db worlds.StateReader, world, mapKey string, revision uint64) (map[string]bool, error) {
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT jsonb_object_agg(o.object_key,true)
		FROM expedition_object_states o WHERE o.world_id=w.id AND o.map_key=$2 AND ($3::numeric=0 OR o.revision<=$3)), '{}'::jsonb)
		FROM world_states w WHERE w.id=$1 AND w.personal AND w.retired_at IS NULL`, world, mapKey, revision).Scan(&raw)
	if err != nil {
		return nil, worlds.StateError(err)
	}
	var active map[string]bool
	err = json.Unmarshal(raw, &active)
	return active, err
}

// ProjectWorldMechanisms binds a room projection to the world revision being
// published. Each room reads its own map's sparse state.
func ProjectWorldMechanisms(ctx context.Context, db worlds.StateReader, world worlds.Snapshot, layout *Layout) ([]byte, error) {
	active, err := readMechanismsAt(ctx, db, world.ID, layout.Key, world.Revision)
	if err != nil {
		return nil, err
	}
	return layout.ProjectMechanisms(world.Data, active)
}

func RestoreMechanismsTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, states []MechanismSnapshot) (bool, error) {
	if len(states) == 0 {
		return false, nil
	}
	revision, err := world.NextRevision()
	if err != nil {
		return false, worlds.StateError(err)
	}
	maps, objects := make([]string, len(states)), make([]string, len(states))
	activated := make([]time.Time, len(states))
	for i, state := range states {
		maps[i], objects[i], activated[i] = state.Map, state.Object, state.ActivatedAt
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO expedition_object_states(world_id,map_key,object_key,revision,activated_at)
		SELECT $1, state.map_key, state.object_key, $2, state.activated_at
		FROM unnest($3::varchar[],$4::varchar[],$5::timestamptz[]) AS state(map_key,object_key,activated_at)
		ON CONFLICT DO NOTHING`,
		world.ID, revision, maps, objects, activated)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}
