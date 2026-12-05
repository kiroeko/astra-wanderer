package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const (
	PersonalExpeditionResultKind        = "exploration.personal-result"
	PersonalExpeditionOrderedResultKind = "exploration.personal-ordered-result"
)

func PendingPersonalExpeditionResults(journal *outbox.Journal, room string) (bool, []netcode.Tick) {
	var ordered []netcode.Tick
	for _, key := range journal.PendingKeys(PersonalExpeditionOrderedResultKind, room) {
		if split := strings.LastIndexByte(key, '/'); split >= 0 {
			if tick, err := strconv.ParseUint(key[split+1:], 10, 64); err == nil {
				ordered = append(ordered, netcode.Tick(tick))
			}
		}
	}
	return len(ordered) != 0 || journal.PendingScope(room), ordered
}

type personalExpeditionResult struct {
	Source    directory.PersonalResultSource `json:"source"`
	Ordinary  exploration.GuardRewards       `json:"ordinary"`
	Critical  []exploration.EncounterResult  `json:"critical,omitempty"`
	Refreshes []exploration.GuardRefresh     `json:"refreshes,omitempty"`
	Beacons   []combat.BeaconVisit           `json:"beacons,omitempty"`
	Dungeon   *questDungeonOutcome           `json:"quest_dungeon,omitempty"`
}

func (result personalExpeditionResult) ordered() bool {
	return result.Dungeon != nil || len(result.Critical) > 0 || len(result.Refreshes) > 0 || len(result.Ordinary.Bosses) > 0 ||
		slices.ContainsFunc(result.Ordinary.Drops, func(drop exploration.PersonalDrop) bool { return drop.Direct })
}

func stagePersonalResult(ctx context.Context, submit func(context.Context, outbox.Message) error, source directory.PersonalResultSource,
	layout *exploration.Layout, kind uint32, batch netcode.RoomEvents, critical []exploration.EncounterResult, refreshes []exploration.GuardRefresh,
	beacons []combat.BeaconVisit, dungeon *questDungeonOutcome, participants func() []string) error {
	var rewards exploration.GuardRewards
	var err error
	if participants != nil && slices.ContainsFunc(batch.Events, func(event netcode.WorldEvent) bool { return event.Kind == kind }) {
		rewards, err = layout.ResolveWorldGuardRewards(batch, kind, participants())
	} else {
		rewards, err = layout.ResolveGuardRewards(batch, kind)
	}
	if errors.Is(err, exploration.ErrDropConflict) {
		return postgres.ErrConflict
	}
	if err != nil {
		return err
	}
	rewards.WorldID = source.World
	result := personalExpeditionResult{Source: source, Ordinary: rewards, Critical: critical, Refreshes: refreshes, Beacons: beacons, Dungeon: dungeon}
	if !result.ordered() && len(rewards.Defeats) == 0 && len(beacons) == 0 {
		return nil
	}
	if !exploration.ValidGuardRefreshes(refreshes, rewards.MapKey, rewards.OccurredAt) {
		return postgres.ErrInvalid
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%s/%d/%d", batch.Room, batch.Epoch, batch.Tick)
	messageKind := PersonalExpeditionResultKind
	if result.ordered() {
		messageKind = PersonalExpeditionOrderedResultKind
	}
	return submit(ctx, outbox.Message{Kind: messageKind, Version: 1, Key: key, Scope: source.Room, Payload: payload})
}

// PersistPersonalExpeditionResult runs on the delivery worker. The room has
// already applied its combat tick and may continue accepting input.
func (s *Service) PersistPersonalExpeditionResult(ctx context.Context, message outbox.Message) error {
	var result personalExpeditionResult
	if (message.Kind != PersonalExpeditionResultKind && message.Kind != PersonalExpeditionOrderedResultKind) ||
		message.Version != 1 || json.Unmarshal(message.Payload, &result) != nil ||
		!result.Source.Valid() || result.Source.Room != message.Scope ||
		(message.Kind == PersonalExpeditionOrderedResultKind) != result.ordered() {
		return errors.New("invalid personal expedition delivery")
	}
	ordinary := result.Ordinary
	if ordinary.Room != result.Source.Room || ordinary.WorldID != result.Source.World || ordinary.MapKey != result.Source.Mode ||
		ordinary.Epoch == 0 || ordinary.Tick == 0 || ordinary.OccurredAt.IsZero() || ordinary.ExpiresAt.IsZero() ||
		len(ordinary.Drops) == 0 && len(ordinary.Defeats) == 0 && !result.ordered() && len(result.Beacons) == 0 ||
		!exploration.ValidGuardRefreshes(result.Refreshes, ordinary.MapKey, ordinary.OccurredAt) {
		return errors.New("invalid personal expedition result")
	}
	for _, visit := range result.Beacons {
		if !keys.Valid(visit.Principal, 64) || !keys.Valid(visit.Point, 64) {
			return errors.New("invalid beacon visit")
		}
	}
	if dungeon := result.Dungeon; dungeon != nil && (dungeon.Character != "" && !keys.Valid(dungeon.Character, 64) ||
		message.Key != fmt.Sprintf("%s/%d/%d", ordinary.Room, ordinary.Epoch, ordinary.Tick)) {
		return errors.New("invalid quest dungeon outcome")
	}
	for _, encounter := range result.Critical {
		if encounter.Guard == 0 || !keys.Valid(encounter.Key, 64) || encounter.Rewards.Room != ordinary.Room ||
			encounter.Rewards.WorldID != ordinary.WorldID || encounter.Rewards.MapKey != ordinary.MapKey ||
			encounter.Rewards.Epoch != ordinary.Epoch || encounter.Rewards.Tick != ordinary.Tick ||
			!encounter.Rewards.ExpiresAt.Equal(ordinary.ExpiresAt) || !encounter.Rewards.OccurredAt.Equal(ordinary.OccurredAt) {
			return errors.New("invalid critical expedition result")
		}
	}
	denied, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) ([]netcode.ActorID, error) {
		return s.persistExpeditionResult(ctx, tx, result)
	})
	if err != nil || len(denied) == 0 {
		return err
	}
	signal := s.settlementSignal.Load()
	if signal == nil {
		return errors.New("room service is starting")
	}
	return (*signal)(ctx, result.Source, ordinary.Epoch, exploration.EncounterResetSignal,
		exploration.EncounterResetPayload(ordinary.Tick, denied))
}

func (s *Service) persistExpeditionResult(ctx context.Context, tx *sql.Tx, result personalExpeditionResult) ([]netcode.ActorID, error) {
	if _, err := worlds.ReadPersonal(ctx, tx, result.Source.World); err != nil {
		if postgres.IsMissing(err) {
			return nil, nil
		}
		return nil, err
	}
	ordinary := result.Ordinary
	var denied []netcode.ActorID
	_, err := result.Source.SettleTx(ctx, tx, ordinary.Epoch, ordinary.Tick, result.ordered(),
		func(saved worlds.Snapshot) (bool, error) {
			var applied bool
			var err error
			denied, applied, err = s.writeExpeditionOutcomes(ctx, tx, saved, result)
			return applied, err
		})
	return denied, err
}

func (s *Service) writeExpeditionOutcomes(ctx context.Context, tx *sql.Tx, saved worlds.Snapshot, result personalExpeditionResult) ([]netcode.ActorID, bool, error) {
	ordinary := result.Ordinary
	for _, visit := range result.Beacons {
		if err := s.landings().RecordBeaconVisitTx(ctx, tx, saved, ordinary.MapKey, visit, ordinary.OccurredAt); err != nil {
			return nil, false, err
		}
	}
	batch := netcode.RoomEvents{Room: ordinary.Room, Epoch: ordinary.Epoch, Tick: ordinary.Tick, OccurredAt: ordinary.OccurredAt}
	accepted, declined, err := exploration.SettleCriticalEncountersTx(ctx, tx, saved, ordinary.MapKey, batch, result.Critical)
	if err != nil {
		return nil, false, err
	}
	if len(accepted) > 0 {
		for _, encounter := range accepted {
			if err := s.recordDefeatProgress(ctx, tx, encounter.Rewards); err != nil {
				return nil, false, err
			}
			for _, defeat := range encounter.Rewards.Defeats {
				if defeat.Spawn != "" {
					result.Refreshes = append(result.Refreshes, exploration.GuardRefresh{
						Map: ordinary.MapKey, Spawn: defeat.Spawn, DefeatedAt: ordinary.OccurredAt})
				}
			}
		}
	}
	if err := exploration.InsertEligibleDropsTx(ctx, tx, pendingGuardDrops(ordinary)); err != nil {
		return nil, false, err
	}
	if err := exploration.DeliverDirectGuardLootTx(ctx, tx, ordinary); err != nil {
		return nil, false, err
	}
	if err := exploration.RecordBossRewardsTx(ctx, tx, ordinary); err != nil {
		return nil, false, err
	}
	if err := s.recordDefeatProgress(ctx, tx, ordinary); err != nil {
		return nil, false, err
	}
	if err := exploration.RecordGuardRefreshesTx(ctx, tx, saved.ID, result.Refreshes); err != nil {
		return nil, false, err
	}
	var appliedDungeon bool
	if result.Dungeon != nil {
		appliedDungeon, err = s.applyQuestDungeonOutcome(ctx, tx, saved, ordinary, *result.Dungeon)
	}
	return declined, appliedDungeon || len(accepted) > 0 || len(ordinary.Defeats) > 0 || len(ordinary.Drops) > 0 || len(result.Refreshes) > 0, err
}
