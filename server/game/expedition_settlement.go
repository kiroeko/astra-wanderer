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
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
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
	Critical  []encounterResult              `json:"critical,omitempty"`
	Refreshes []guardRefresh                 `json:"refreshes,omitempty"`
	Beacons   []combat.BeaconVisit           `json:"beacons,omitempty"`
	Dungeon   *questDungeonOutcome           `json:"quest_dungeon,omitempty"`
}

func (result personalExpeditionResult) ordered() bool {
	return result.Dungeon != nil || len(result.Critical) > 0 || len(result.Refreshes) > 0 || len(result.Ordinary.Bosses) > 0 ||
		slices.ContainsFunc(result.Ordinary.Drops, func(drop exploration.PersonalDrop) bool { return drop.Direct })
}

func stagePersonalResult(ctx context.Context, submit func(context.Context, outbox.Message) error, source directory.PersonalResultSource,
	layout *exploration.Layout, kind uint32, batch netcode.RoomEvents, critical []encounterResult, refreshes []guardRefresh,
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
	if !validGuardRefreshes(refreshes, rewards.MapKey, rewards.OccurredAt) {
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
		!validGuardRefreshes(result.Refreshes, ordinary.MapKey, ordinary.OccurredAt) {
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
		if err := s.recordBeaconVisit(ctx, tx, saved, ordinary.MapKey, visit, ordinary.OccurredAt); err != nil {
			return nil, false, err
		}
	}
	var projection encounterProjection
	var err error
	if len(result.Critical) > 0 {
		projection, err = readEncounterProjection(saved)
		if err != nil {
			return nil, false, err
		}
	}
	batch := netcode.RoomEvents{Room: ordinary.Room, Epoch: ordinary.Epoch, Tick: ordinary.Tick, OccurredAt: ordinary.OccurredAt}
	var accepted []encounterResult
	var declined []netcode.ActorID
	for _, encounter := range result.Critical {
		projected := slices.Contains(projection.completed[ordinary.MapKey], encounter.Key)
		prior, err := encounterDeliveryDecision(ctx, tx, saved.ID, ordinary.MapKey, batch, encounter, projected)
		if err != nil {
			return nil, false, err
		}
		if prior == encounterAlreadyDeclined {
			declined = append(declined, encounter.Guard)
			continue
		}
		if prior == encounterAlreadyCompleted {
			continue
		}
		recipients, err := eligibleEncounterCharacters(ctx, tx, encounter.Rewards)
		if err != nil {
			return nil, false, err
		}
		encounter.Rewards.Drops = slices.DeleteFunc(slices.Clone(encounter.Rewards.Drops), func(drop exploration.PersonalDrop) bool {
			return !recipients[drop.Character]
		})
		encounter.Rewards.Defeats = slices.Clone(encounter.Rewards.Defeats)
		var hasContributors bool
		for i := range encounter.Rewards.Defeats {
			defeat := &encounter.Rewards.Defeats[i]
			defeat.Contributors = slices.DeleteFunc(slices.Clone(defeat.Contributors), func(character string) bool { return !recipients[character] })
			hasContributors = hasContributors || len(defeat.Contributors) != 0
		}
		if hasContributors {
			accepted = append(accepted, encounter)
			continue
		}
		if err := recordEncounterDecline(ctx, tx, result.Source.World, batch, encounter.Guard); err != nil {
			return nil, false, err
		}
		declined = append(declined, encounter.Guard)
	}
	if len(accepted) > 0 {
		if err := commitCriticalEncounters(ctx, tx, saved, ordinary.MapKey, batch, accepted, projection); err != nil {
			return nil, false, err
		}
		for _, encounter := range accepted {
			if err := s.recordDefeatProgress(ctx, tx, encounter.Rewards); err != nil {
				return nil, false, err
			}
			for _, defeat := range encounter.Rewards.Defeats {
				if defeat.Spawn != "" {
					result.Refreshes = append(result.Refreshes, guardRefresh{
						Map: ordinary.MapKey, Spawn: defeat.Spawn, DefeatedAt: ordinary.OccurredAt})
				}
			}
		}
	}
	if err := insertPersonalEncounterDrops(ctx, tx, pendingGuardDrops(ordinary)); err != nil {
		return nil, false, err
	}
	if err := deliverDirectGuardLoot(ctx, tx, ordinary); err != nil {
		return nil, false, err
	}
	if err := stageBossRewards(ctx, tx, ordinary); err != nil {
		return nil, false, err
	}
	if err := s.recordDefeatProgress(ctx, tx, ordinary); err != nil {
		return nil, false, err
	}
	if err := writeGuardRefreshes(ctx, tx, saved.ID, result.Refreshes); err != nil {
		return nil, false, err
	}
	var appliedDungeon bool
	if result.Dungeon != nil {
		appliedDungeon, err = s.applyQuestDungeonOutcome(ctx, tx, saved, ordinary, *result.Dungeon)
	}
	return declined, appliedDungeon || len(accepted) > 0 || len(ordinary.Defeats) > 0 || len(ordinary.Drops) > 0 || len(result.Refreshes) > 0, err
}

func deliverDirectGuardLoot(ctx context.Context, tx *sql.Tx, rewards exploration.GuardRewards) error {
	grants := directGuardGrants(rewards.Drops)
	if len(grants) == 0 {
		return nil
	}
	eligible, err := eligibleEncounterCharacters(ctx, tx, rewards)
	if err != nil {
		return err
	}
	recipients := make([]string, 0, len(grants))
	for _, grant := range grants {
		if eligible[grant.character] {
			recipients = append(recipients, grant.character)
		}
	}
	writers, err := assets.LockCharactersTx(ctx, tx, recipients)
	if err != nil {
		return err
	}
	for _, group := range grants {
		if eligible[group.character] {
			if _, err := writers.For(group.character).DeliverReward(ctx, assets.GoldCurrency, "guard-reward",
				group.receipt, nil, group.items); err != nil {
				return err
			}
		}
	}
	return nil
}

type directGuardGrant struct {
	character, receipt string
	items              []assets.ItemStack
}

func directGuardGrants(drops []exploration.PersonalDrop) []directGuardGrant {
	type recipient struct {
		character string
		guard     netcode.ActorID
	}
	indexes := make(map[recipient]int)
	var grants []directGuardGrant
	for _, drop := range drops {
		if !drop.Direct {
			continue
		}
		key := recipient{drop.Character, drop.Guard}
		index, found := indexes[key]
		if !found {
			index = len(grants)
			indexes[key] = index
			grants = append(grants, directGuardGrant{character: drop.Character, receipt: drop.ID})
		}
		grant := &grants[index]
		grant.items = append(grant.items, assets.ItemStack{Key: drop.Reward.Item, Quantity: drop.Reward.Quantity})
	}
	return grants
}

type encounterDelivery uint8

const (
	encounterUndecided encounterDelivery = iota
	encounterAlreadyDeclined
	encounterAlreadyCompleted
)

func encounterDeliveryDecision(ctx context.Context, tx *sql.Tx, world, mapKey string, batch netcode.RoomEvents,
	encounter encounterResult, projected bool) (encounterDelivery, error) {
	var declined, completed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM exploration_encounter_declines
		WHERE world_id = $1 AND source_room_id = $2 AND source_epoch = $3::numeric AND source_tick = $4::numeric AND guard_actor = $5),
		EXISTS (SELECT 1 FROM exploration_encounter_completions WHERE world_id = $1 AND map_key = $6 AND encounter_key = $7)`,
		world, batch.Room, strconv.FormatUint(batch.Epoch, 10), strconv.FormatUint(uint64(batch.Tick), 10), encounter.Guard,
		mapKey, encounter.Key).Scan(&declined, &completed)
	if err != nil {
		return encounterUndecided, err
	}
	if completed != projected {
		return encounterUndecided, encounterProjectionConflict(world, mapKey, encounter.Key)
	}
	if declined {
		return encounterAlreadyDeclined, nil
	}
	if completed {
		return encounterAlreadyCompleted, nil
	}
	return encounterUndecided, nil
}

func recordEncounterDecline(ctx context.Context, tx *sql.Tx, world string, batch netcode.RoomEvents, guard netcode.ActorID) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO exploration_encounter_declines
		(world_id, source_room_id, source_epoch, source_tick, guard_actor) VALUES ($1, $2, $3::numeric, $4::numeric, $5)`,
		world, batch.Room, strconv.FormatUint(batch.Epoch, 10), strconv.FormatUint(uint64(batch.Tick), 10), guard)
	return err
}

func eligibleEncounterCharacters(ctx context.Context, tx *sql.Tx, rewards exploration.GuardRewards) (map[string]bool, error) {
	characters := make([]string, 0, len(rewards.Drops))
	for _, drop := range rewards.Drops {
		characters = append(characters, drop.Character)
	}
	for _, defeat := range rewards.Defeats {
		characters = append(characters, defeat.Contributors...)
	}
	if len(characters) == 0 {
		return nil, nil
	}
	// The fenced result carries the members credited at the defeat tick.
	// A visit can end while delivery is pending, and the same character may
	// already have another seat by the time this reward commits.
	rows, err := tx.QueryContext(ctx, `SELECT c.id FROM characters c
		JOIN accounts a ON a.id = c.account_id
		WHERE c.id = ANY($1::varchar[]) AND a.deletion_requested_at IS NULL
		AND (a.banned_until IS NULL OR a.banned_until <= clock_timestamp())`, characters)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]bool, len(characters))
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		result[id] = true
	}
	return result, rows.Err()
}
