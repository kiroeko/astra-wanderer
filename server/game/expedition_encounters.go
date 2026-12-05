package game

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const completedEncounterField = "completed_encounters"

type encounterResult struct {
	Key     string                   `json:"key"`
	Guard   netcode.ActorID          `json:"guard"`
	Rewards exploration.GuardRewards `json:"rewards"`
}

// PersonalExpeditionResults accepts a durable delivery before publishing the
// fight. It never waits on PostgreSQL from the room loop.
func PersonalExpeditionResults(source directory.PersonalResultSource, submit func(context.Context, outbox.Message) error,
	kind uint32, firstGuard netcode.ActorID, layout *exploration.Layout, recordChanges bool,
	worldParticipants func() []string) func(context.Context, netcode.RoomEvents) error {
	persistRefreshes := recordChanges && layout.TracksGuardDefeats()
	ordinary := guardDropCommitter(submit, kind, layout, source.World)
	settlement := layout.NeedsRewardSettlement()
	if len(layout.CriticalEncounters) == 0 && len(layout.RevivalPoints) == 0 && layout.Dungeon == nil && !persistRefreshes && !source.Recoverable && !settlement && worldParticipants == nil {
		return ordinary
	}
	critical := make(map[netcode.ActorID]exploration.CriticalEncounter, len(layout.CriticalEncounters))
	for _, encounter := range layout.CriticalEncounters {
		critical[firstGuard+netcode.ActorID(encounter.Guard-1)] = encounter
	}
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		if batch.Room != source.Room {
			return postgres.ErrConflict
		}
		if !slices.ContainsFunc(batch.Events, func(event netcode.WorldEvent) bool {
			return event.Kind == kind || event.Kind == combat.BeaconEnteredEvent || event.Kind == combat.WorldBossResetEvent || layout.Dungeon != nil &&
				(event.Kind == combat.DungeonClearedEvent || event.Kind == combat.DungeonReturningEvent)
		}) {
			return nil
		}
		normalBatch := batch
		normalBatch.Events = make([]netcode.WorldEvent, 0, len(batch.Events))
		var completed []encounterResult
		var refreshes []guardRefresh
		var beacons []combat.BeaconVisit
		var dungeon *questDungeonOutcome
		refreshFor := func(ordinal uint32, reset bool) {
			if spawn := layout.GuardRefreshKey(ordinal); spawn != "" {
				when := batch.OccurredAt.UTC()
				refresh := guardRefresh{Map: layout.Key, Spawn: spawn, DefeatedAt: when, Reset: reset}
				if seconds, _ := layout.GuardRespawn(ordinal); reset {
					refresh.ReadyAt = when
				} else if seconds != 0 {
					refresh.ReadyAt = when.Add(time.Duration(seconds) * time.Second)
				}
				if i := slices.IndexFunc(refreshes, func(old guardRefresh) bool { return old.Spawn == spawn }); i >= 0 {
					refreshes[i] = refresh
				} else {
					refreshes = append(refreshes, refresh)
				}
			}
		}
		for i, event := range batch.Events {
			if event.Kind == combat.WorldBossResetEvent {
				if !persistRefreshes || len(event.ServerData) == 0 || len(event.ServerData)%4 != 0 || len(event.ServerData)/4 > len(layout.BossRewards) {
					return postgres.ErrInvalid
				}
				for offset := 0; offset < len(event.ServerData); offset += 4 {
					ordinal := binary.LittleEndian.Uint32(event.ServerData[offset:])
					if ordinal == 0 || !layout.IsWorldBoss(firstGuard+netcode.ActorID(ordinal-1)) {
						return postgres.ErrInvalid
					}
					refreshFor(ordinal, true)
				}
				continue
			}
			if layout.Dungeon != nil && event.Kind == combat.DungeonClearedEvent {
				recipients, err := dungeonClearRecipients(event, batch.Members)
				if err != nil {
					return err
				}
				dungeon = &questDungeonOutcome{}
				if len(recipients) == 1 {
					dungeon.Character = recipients[0]
				}
				continue
			}
			if layout.Dungeon != nil && event.Kind == combat.DungeonReturningEvent {
				if dungeon == nil {
					dungeon = &questDungeonOutcome{}
				}
				continue
			}
			if event.Kind == combat.BeaconEnteredEvent {
				var visit combat.BeaconVisit
				if err := json.Unmarshal(event.ServerData, &visit); err != nil {
					return err
				}
				beacons = append(beacons, visit)
				continue
			}
			encounter, isCritical := critical[event.Target]
			if event.Kind != kind || !isCritical {
				normalBatch.Events = append(normalBatch.Events, event)
				if persistRefreshes && event.Kind == kind && event.Target >= firstGuard {
					refreshFor(uint32(event.Target-firstGuard)+1, false)
				}
				continue
			}
			defeat := batch
			defeat.Events = batch.Events[i : i+1]
			result, err := resolveCriticalEncounter(source.World, encounter, kind, layout, defeat)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(completed, func(prior encounterResult) bool { return prior.Key == encounter.Key }) {
				return postgres.ErrConflict
			}
			completed = append(completed, result)
		}
		if !source.Recoverable && !settlement && len(completed) == 0 && len(refreshes) == 0 && len(beacons) == 0 && dungeon == nil && worldParticipants == nil {
			return ordinary(ctx, normalBatch)
		}
		return stagePersonalResult(ctx, submit, source, layout, kind, normalBatch, completed, refreshes, beacons, dungeon, worldParticipants)
	}
}

func resolveCriticalEncounter(worldID string, encounter exploration.CriticalEncounter, kind uint32, layout *exploration.Layout,
	batch netcode.RoomEvents) (encounterResult, error) {
	defeat := batch.Events[0]
	if len(defeat.Payload) == 0 || len(defeat.ServerData) == 0 {
		return encounterResult{}, postgres.ErrInvalid
	}
	rules := *layout
	if encounter.Reward != nil {
		rules.Drop = encounter.Reward
		rules.WorldLoot = nil
	}
	if encounter.DropAudience != "" {
		rules.DropAudience = encounter.DropAudience
	}
	rewards, err := rules.ResolveGuardRewards(batch, kind)
	if err != nil {
		return encounterResult{}, err
	}
	rewards.WorldID = worldID
	for i, drop := range rewards.Drops {
		key := fmt.Sprintf("encounter/%s/%s/%s/%s/%s", worldID, layout.Key, encounter.Key, drop.Character, drop.Reward.Item)
		digest := sha256.Sum256([]byte(key))
		rewards.Drops[i].ID = hex.EncodeToString(digest[:])
		rewards.Drops[i].Direct = true
	}
	return encounterResult{Key: encounter.Key, Guard: defeat.Target, Rewards: rewards}, nil
}

type encounterProjection struct {
	fields    map[string]json.RawMessage
	completed map[string][]string
}

func readEncounterProjection(saved worlds.Snapshot) (encounterProjection, error) {
	projection := encounterProjection{completed: make(map[string][]string)}
	if err := json.Unmarshal(saved.Data, &projection.fields); err != nil {
		return encounterProjection{}, err
	}
	if projection.fields == nil {
		return encounterProjection{}, errors.New("invalid expedition world state")
	}
	if raw, found := projection.fields[completedEncounterField]; found {
		if err := json.Unmarshal(raw, &projection.completed); err != nil {
			return encounterProjection{}, err
		}
		if projection.completed == nil {
			return encounterProjection{}, errors.New("invalid completed expedition encounters")
		}
	}
	return projection, nil
}

func encounterProjectionConflict(world, mapKey, encounter string) error {
	return fmt.Errorf("world %s encounter %s/%s: completion receipt and world projection disagree: %w",
		world, mapKey, encounter, postgres.ErrConflict)
}

func commitCriticalEncounters(ctx context.Context, tx *sql.Tx, saved worlds.Snapshot, mapKey string,
	batch netcode.RoomEvents, completed []encounterResult, projection encounterProjection) error {
	keys := projection.completed
	var completedNow []encounterResult
	var characters []string
	for _, result := range completed {
		row, err := tx.ExecContext(ctx, `INSERT INTO exploration_encounter_completions
			(world_id, map_key, encounter_key, source_room_id, source_epoch, source_tick, completed_at)
			VALUES ($1,$2,$3,$4,$5::numeric,$6::numeric,$7) ON CONFLICT DO NOTHING`, saved.ID, mapKey, result.Key,
			batch.Room, strconv.FormatUint(batch.Epoch, 10), strconv.FormatUint(uint64(batch.Tick), 10), batch.OccurredAt.Truncate(time.Microsecond))
		if err != nil {
			return err
		}
		count, err := row.RowsAffected()
		if err != nil {
			return err
		}
		projected := slices.Contains(keys[mapKey], result.Key)
		if projected != (count == 0) {
			return encounterProjectionConflict(saved.ID, mapKey, result.Key)
		}
		if count == 0 {
			continue
		}
		keys[mapKey] = append(keys[mapKey], result.Key)
		completedNow = append(completedNow, result)
		for _, reward := range result.Rewards.Drops {
			characters = append(characters, reward.Character)
		}
	}
	if len(completedNow) == 0 {
		return nil
	}
	if len(characters) != 0 {
		writers, err := assets.LockCharactersTx(ctx, tx, characters)
		if err != nil {
			return err
		}
		for _, encounter := range completedNow {
			for _, reward := range encounter.Rewards.Drops {
				if err := awardCriticalEncounter(ctx, tx, writers.For(reward.Character), saved.ID, mapKey, encounter.Key, reward); err != nil {
					return err
				}
			}
		}
	}
	slices.Sort(keys[mapKey])
	encoded, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	projection.fields[completedEncounterField] = encoded
	data, err := json.Marshal(projection.fields)
	if err != nil {
		return err
	}
	_, err = worlds.SaveTx(ctx, tx, saved, data)
	return worlds.StateError(err)
}

func awardCriticalEncounter(ctx context.Context, tx *sql.Tx, writer assets.Writer, world, mapKey, encounter string, reward exploration.PersonalDrop) error {
	item := assets.ItemStack{Key: reward.Reward.Item, Quantity: reward.Reward.Quantity}
	delivery, err := writer.DeliverReward(ctx, assets.GoldCurrency, "encounter", reward.ID, nil, []assets.ItemStack{item})
	if err != nil {
		return err
	}
	raw, err := json.Marshal(delivery)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO exploration_encounter_awards (id,world_id,map_key,encounter_key,character_id,item_key,quantity,delivery)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb)`, reward.ID, world, mapKey, encounter, reward.Character, item.Key, item.Quantity, raw)
	return err
}

func insertPersonalEncounterDrops(ctx context.Context, tx *sql.Tx, drops []pendingDrop) error {
	if len(drops) == 0 {
		return nil
	}
	recipients := make([]string, 0, len(drops))
	for _, drop := range drops {
		recipients = append(recipients, drop.character)
	}
	// Deletion holds the departing character's write lock before cleaning
	// worlds. Exclude its committed tombstone before acquiring recipient locks.
	rows, err := tx.QueryContext(ctx, `SELECT c.id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = ANY($1::varchar[]) AND a.deletion_requested_at IS NULL ORDER BY c.id FOR KEY SHARE OF c`, recipients)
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
