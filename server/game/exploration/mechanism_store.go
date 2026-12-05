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
	receipt := MechanismReceipt{WorldID: world}
	err := tx.QueryRowContext(ctx, `SELECT id, map_key, object_key, revision, active FROM expedition_object_actions
		WHERE world_id = $1 AND character_id = $2 AND request_id = $3`, world, character, request).
		Scan(&receipt.ID, &receipt.MapKey, &receipt.ObjectKey, &receipt.Revision, &receipt.Active)
	if postgres.IsMissing(err) {
		return MechanismReceipt{}, nil
	}
	return receipt, err
}

func ActivateMechanismTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, mapKey, object, character, request string) (MechanismReceipt, bool, error) {
	revision, changed, first, err := activateMechanismTx(ctx, tx, world, mapKey, object)
	if err != nil {
		return MechanismReceipt{}, false, err
	}
	if !changed {
		return MechanismReceipt{}, false, postgres.ErrConflict
	}
	receipt, err := writeMechanismReceiptTx(ctx, tx, world.ID, mapKey, object, character, request, revision, true)
	return receipt, first, err
}

func ResetPuzzleTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, mapKey, group, character, request string,
	objects []string,
) (MechanismReceipt, bool, error) {
	revision, err := world.NextRevision()
	if err != nil {
		return MechanismReceipt{}, false, worlds.StateError(err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE expedition_object_states SET active=FALSE,revision=$4
		WHERE world_id=$1 AND map_key=$2 AND object_key=ANY($3::varchar[]) AND active`, world.ID, mapKey, objects, revision)
	if err != nil {
		return MechanismReceipt{}, false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return MechanismReceipt{}, false, err
	}
	if changed == 0 {
		revision = world.Revision
	}
	receipt, err := writeMechanismReceiptTx(ctx, tx, world.ID, mapKey, group, character, request, revision, false)
	return receipt, changed != 0, err
}

func writeMechanismReceiptTx(ctx context.Context, tx *sql.Tx, world, mapKey, target, character, request string, revision uint64,
	active bool,
) (MechanismReceipt, error) {
	receipt := MechanismReceipt{ID: rand.Text(), WorldID: world, MapKey: mapKey, ObjectKey: target, Active: active, Revision: revision}
	_, err := tx.ExecContext(ctx, `INSERT INTO expedition_object_actions
		(id, world_id, character_id, request_id, map_key, object_key, revision, active)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, receipt.ID, world, character, request, mapKey, target, revision, active)
	return receipt, err
}

type MechanismSnapshot struct {
	Map         string    `json:"map"`
	Object      string    `json:"object"`
	ActivatedAt time.Time `json:"activated_at"`
	Reset       bool      `json:"reset,omitempty"`
}

// RecordMechanismTx uses the revision of the world transaction that owns
// the activation. Its caller commits that same revision with the receipt.
func RecordMechanismTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, mapKey, key string) (uint64, bool, error) {
	revision, changed, _, err := activateMechanismTx(ctx, tx, world, mapKey, key)
	return revision, changed, err
}

func activateMechanismTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, mapKey, key string) (uint64, bool, bool, error) {
	revision, err := world.NextRevision()
	if err != nil {
		return 0, false, false, worlds.StateError(err)
	}
	var changed, first bool
	err = tx.QueryRowContext(ctx, `WITH added AS (INSERT INTO expedition_object_states(world_id,map_key,object_key,revision)
		VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING RETURNING 1),
		reopened AS (UPDATE expedition_object_states SET active=TRUE,revision=$4
			WHERE world_id=$1 AND map_key=$2 AND object_key=$3 AND NOT active RETURNING 1)
		SELECT EXISTS(SELECT 1 FROM added) OR EXISTS(SELECT 1 FROM reopened), EXISTS(SELECT 1 FROM added)`,
		world.ID, mapKey, key, revision).Scan(&changed, &first)
	return revision, changed, first, err
}

func ReadOpenMechanisms(ctx context.Context, db worlds.StateReader, world, mapKey string) (map[string]bool, error) {
	return readMechanismsAt(ctx, db, world, mapKey, 0)
}

func readMechanismsAt(ctx context.Context, db worlds.StateReader, world, mapKey string, revision uint64) (map[string]bool, error) {
	var raw []byte
	var current uint64
	err := db.QueryRowContext(ctx, `SELECT w.revision,COALESCE((SELECT jsonb_object_agg(o.object_key,true)
		FROM expedition_object_states o WHERE o.world_id=w.id AND o.map_key=$2 AND o.active), '{}'::jsonb)
		FROM world_states w WHERE w.id=$1 AND w.personal AND w.retired_at IS NULL`, world, mapKey).Scan(&current, &raw)
	if err != nil {
		return nil, worlds.StateError(err)
	}
	if revision != 0 && current != revision {
		return nil, worlds.ErrProjectionSuperseded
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
	active := make([]bool, len(states))
	for i, state := range states {
		maps[i], objects[i], activated[i] = state.Map, state.Object, state.ActivatedAt
		active[i] = !state.Reset
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO expedition_object_states(world_id,map_key,object_key,revision,activated_at,active)
		SELECT $1, state.map_key, state.object_key, $2, state.activated_at, state.active
		FROM unnest($3::varchar[],$4::varchar[],$5::timestamptz[],$6::boolean[]) AS state(map_key,object_key,activated_at,active)
		ON CONFLICT DO NOTHING`,
		world.ID, revision, maps, objects, activated, active)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count != 0, err
}
