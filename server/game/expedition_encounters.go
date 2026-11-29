package game

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
)

const completedEncounterField = "completed_encounters"

type encounterResult struct {
	key   string
	drops []pendingDrop
}

// PersonalExpeditionResults commits persistent defeats before publication.
// Checkpoint-enabled rooms share one transaction for the result and its image.
func PersonalExpeditionResults(personal backend.PersonalRoom, submit func(context.Context, outbox.Message) error,
	kind uint32, firstGuard netcode.ActorID, layout *exploration.Layout) func(context.Context, netcode.RoomEvents) error {
	if layout.Drop == nil {
		return nil
	}
	ordinary := guardDropCommitter(submit, kind, *layout.Drop, layout.Key, personal.WorldID)
	if len(layout.CriticalEncounters) == 0 && !personal.RecoveryEnabled {
		return ordinary
	}
	critical := make(map[netcode.ActorID]string, len(layout.CriticalEncounters))
	for _, encounter := range layout.CriticalEncounters {
		critical[firstGuard+netcode.ActorID(encounter.Guard-1)] = encounter.Key
	}
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		if batch.Room != personal.RoomID {
			return backend.ErrConflict
		}
		if !slices.ContainsFunc(batch.Events, func(event netcode.WorldEvent) bool { return event.Kind == kind }) {
			return nil
		}
		normalBatch := batch
		normalBatch.Events = make([]netcode.WorldEvent, 0, len(batch.Events))
		var completed []encounterResult
		for i, event := range batch.Events {
			key := critical[event.Target]
			if event.Kind != kind || key == "" {
				normalBatch.Events = append(normalBatch.Events, event)
				continue
			}
			defeat := batch
			defeat.Events = batch.Events[i : i+1]
			result, err := resolveCriticalEncounter(personal.WorldID, layout.Key, key, kind, *layout.Drop, defeat)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(completed, func(prior encounterResult) bool { return prior.key == key }) {
				return backend.ErrConflict
			}
			completed = append(completed, result)
		}
		if personal.RecoveryEnabled {
			return persistRecoverableExpeditionResults(ctx, personal, layout, kind, batch, normalBatch, completed)
		}
		if len(completed) != 0 {
			if err := persistCriticalEncounters(ctx, personal, layout.Key, batch, completed); err != nil {
				return err
			}
		}
		return ordinary(ctx, normalBatch)
	}
}

func persistRecoverableExpeditionResults(ctx context.Context, personal backend.PersonalRoom, layout *exploration.Layout,
	kind uint32, batch, normalBatch netcode.RoomEvents, completed []encounterResult) error {
	rewards, err := exploration.ResolveGuardRewards(normalBatch, kind, *layout.Drop, layout.Key)
	if errors.Is(err, exploration.ErrDropConflict) {
		return backend.ErrConflict
	}
	if err != nil || len(rewards.Drops) == 0 && len(completed) == 0 {
		return err
	}
	rewards.WorldID = personal.WorldID
	ordinary := pendingGuardDrops(rewards)
	commit, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return personal.CommitRecoveryResult(commit, batch, func(tx *sql.Tx) error {
		if len(completed) != 0 {
			if err := commitPersonalCriticalEncounters(commit, tx, personal, layout.Key, batch, completed); err != nil {
				return err
			}
		}
		return insertPersonalEncounterDrops(commit, tx, ordinary)
	})
}

func resolveCriticalEncounter(worldID, mapKey, encounterKey string, kind uint32, rule exploration.Drop,
	batch netcode.RoomEvents) (encounterResult, error) {
	defeat := batch.Events[0]
	if len(defeat.Payload) == 0 || len(defeat.ServerData) == 0 {
		return encounterResult{}, backend.ErrInvalid
	}
	rewards, err := exploration.ResolveGuardRewards(batch, kind, rule, mapKey)
	if err != nil {
		return encounterResult{}, err
	}
	rewards.WorldID = worldID
	// This encounter cannot be completed twice. Its unclaimed awards persist
	// even if the next host does not reopen the world before an ordinary TTL.
	rewards.ExpiresAt = time.Time{}
	for i, drop := range rewards.Drops {
		key := fmt.Sprintf("encounter/%s/%s/%s/%s", worldID, mapKey, encounterKey, drop.Character)
		digest := sha256.Sum256([]byte(key))
		rewards.Drops[i].ID = hex.EncodeToString(digest[:])
	}
	return encounterResult{key: encounterKey, drops: pendingGuardDrops(rewards)}, nil
}

func persistCriticalEncounters(ctx context.Context, personal backend.PersonalRoom, mapKey string,
	batch netcode.RoomEvents, completed []encounterResult) error {
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := backend.InTx(writeCtx, personal.Store, func(tx *sql.Tx) (struct{}, error) {
		if err := personal.Fence(writeCtx, tx); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, commitPersonalCriticalEncounters(writeCtx, tx, personal, mapKey, batch, completed)
	})
	return err
}

func commitPersonalCriticalEncounters(ctx context.Context, tx *sql.Tx, personal backend.PersonalRoom, mapKey string,
	batch netcode.RoomEvents, completed []encounterResult) error {
	saved, err := lockCriticalWorld(ctx, tx, personal.WorldID)
	if err != nil {
		return err
	}
	var characters []string
	for _, result := range completed {
		for _, drop := range result.drops {
			characters = append(characters, drop.character)
		}
	}
	active, err := personal.ActiveContributors(ctx, tx, characters)
	if err != nil {
		return err
	}
	completed = slices.Clone(completed)
	if err := retainActiveCriticalContributors(completed, active); err != nil {
		return err
	}
	return commitCriticalEncounters(ctx, tx, personal.WorldID, mapKey, batch, completed, saved)
}

func retainActiveCriticalContributors(completed []encounterResult, active map[string]bool) error {
	for i := range completed {
		completed[i].drops = slices.DeleteFunc(slices.Clone(completed[i].drops), func(drop pendingDrop) bool {
			return !active[drop.character]
		})
		if len(completed[i].drops) == 0 {
			// A revoked seat can still exist for a few ticks if its kick has
			// not reached this host. Do not publish an uncredited defeat.
			return backend.ErrForbidden
		}
	}
	return nil
}

func lockCriticalWorld(ctx context.Context, tx *sql.Tx, worldID string) ([]byte, error) {
	var saved []byte
	err := tx.QueryRowContext(ctx, `SELECT state_data FROM world_states
		WHERE id = $1 AND personal AND format_version = 1 FOR UPDATE`, worldID).Scan(&saved)
	return saved, err
}

func commitCriticalEncounters(ctx context.Context, tx *sql.Tx, worldID, mapKey string,
	batch netcode.RoomEvents, completed []encounterResult, saved []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(saved, &fields); err != nil {
		return err
	}
	if fields == nil {
		return errors.New("invalid expedition world state")
	}
	keys := make(map[string][]string)
	if saved, found := fields[completedEncounterField]; found {
		if err := json.Unmarshal(saved, &keys); err != nil {
			return err
		}
		if keys == nil {
			return errors.New("invalid completed expedition encounters")
		}
	}
	added := false
	for _, result := range completed {
		row, err := tx.ExecContext(ctx, `INSERT INTO exploration_encounter_completions
			(world_id, map_key, encounter_key, source_room_id, source_epoch, source_tick, completed_at)
			VALUES ($1,$2,$3,$4,$5::numeric,$6::numeric,$7) ON CONFLICT DO NOTHING`, worldID, mapKey, result.key,
			batch.Room, strconv.FormatUint(batch.Epoch, 10), strconv.FormatUint(uint64(batch.Tick), 10), batch.OccurredAt.Truncate(time.Microsecond))
		if err != nil {
			return err
		}
		count, err := row.RowsAffected()
		if err != nil {
			return err
		}
		projected := slices.Contains(keys[mapKey], result.key)
		if projected != (count == 0) {
			return backend.ErrConflict
		}
		if count == 0 {
			continue
		}
		keys[mapKey] = append(keys[mapKey], result.key)
		added = true
		if err := insertPersonalEncounterDrops(ctx, tx, result.drops); err != nil {
			return err
		}
	}
	if !added {
		return nil
	}
	slices.Sort(keys[mapKey])
	encoded, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	fields[completedEncounterField] = encoded
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	var storedSize int
	if err := tx.QueryRowContext(ctx, `UPDATE world_states SET state_data = $2, revision = revision + 1
		WHERE id = $1 RETURNING octet_length(state_data::text)`, worldID, data).Scan(&storedSize); err != nil {
		return err
	}
	if storedSize > netcode.MaxWorldStateBytes {
		return backend.ErrInvalid
	}
	return nil
}

func insertPersonalEncounterDrops(ctx context.Context, tx *sql.Tx, drops []pendingDrop) error {
	if len(drops) == 0 {
		return nil
	}
	recipients := make([]string, 0, len(drops))
	for _, drop := range drops {
		recipients = append(recipients, drop.character)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM characters WHERE id = ANY($1::varchar[]) ORDER BY id FOR KEY SHARE`, recipients)
	if err != nil {
		return err
	}
	defer rows.Close()
	active := make(map[string]bool, len(drops))
	for rows.Next() {
		var character string
		if err := rows.Scan(&character); err != nil {
			return err
		}
		active[character] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	eligible := make([]pendingDrop, 0, len(drops))
	for _, drop := range drops {
		if active[drop.character] {
			eligible = append(eligible, drop)
		}
	}
	slices.SortFunc(eligible, func(a, b pendingDrop) int { return cmp.Compare(a.ID, b.ID) })
	return insertDropBatchTx(ctx, tx, eligible)
}
