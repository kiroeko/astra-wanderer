package game

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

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
		var completed []exploration.EncounterResult
		var refreshes []exploration.GuardRefresh
		var beacons []combat.BeaconVisit
		var dungeon *questDungeonOutcome
		refreshFor := func(ordinal uint32, reset bool) {
			if spawn := layout.GuardRefreshKey(ordinal); spawn != "" {
				when := batch.OccurredAt.UTC()
				refresh := exploration.GuardRefresh{Map: layout.Key, Spawn: spawn, DefeatedAt: when, Reset: reset}
				if seconds, _ := layout.GuardRespawn(ordinal); reset {
					refresh.ReadyAt = when
				} else if seconds != 0 {
					refresh.ReadyAt = when.Add(time.Duration(seconds) * time.Second)
				}
				if i := slices.IndexFunc(refreshes, func(old exploration.GuardRefresh) bool { return old.Spawn == spawn }); i >= 0 {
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
				recipients, err := dungeons.ClearRecipients(event, batch.Members)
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
			result, err := exploration.ResolveCriticalEncounter(source.World, encounter, kind, layout, defeat)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(completed, func(prior exploration.EncounterResult) bool { return prior.Key == encounter.Key }) {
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
