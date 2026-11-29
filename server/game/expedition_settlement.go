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

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const (
	PersonalExpeditionResultKind         = "exploration.personal-result"
	PersonalExpeditionCriticalResultKind = "exploration.personal-critical-result"
)

func PendingPersonalExpeditionResults(journal *outbox.Journal, room string) (bool, []netcode.Tick) {
	var ordered []netcode.Tick
	for _, key := range journal.PendingKeys(PersonalExpeditionCriticalResultKind, room) {
		if split := strings.LastIndexByte(key, '/'); split >= 0 {
			if tick, err := strconv.ParseUint(key[split+1:], 10, 64); err == nil {
				ordered = append(ordered, netcode.Tick(tick))
			}
		}
	}
	return len(ordered) != 0 || journal.PendingScope(room), ordered
}

type personalExpeditionResult struct {
	Source   directory.PersonalResultSource `json:"source"`
	Ordinary exploration.GuardRewards       `json:"ordinary"`
	Critical []encounterResult              `json:"critical,omitempty"`
}

func stagePersonalResult(ctx context.Context, submit func(context.Context, outbox.Message) error, source directory.PersonalResultSource,
	layout *exploration.Layout, kind uint32, batch, ordinaryBatch netcode.RoomEvents, critical []encounterResult) error {
	rewards, err := exploration.ResolveGuardRewards(ordinaryBatch, kind, *layout.Drop, layout.Key)
	if errors.Is(err, exploration.ErrDropConflict) {
		return backend.ErrConflict
	}
	if err != nil || len(rewards.Drops) == 0 && len(critical) == 0 {
		return err
	}
	rewards.WorldID = source.World
	payload, err := json.Marshal(personalExpeditionResult{Source: source, Ordinary: rewards, Critical: critical})
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%s/%d/%d", batch.Room, batch.Epoch, batch.Tick)
	messageKind := PersonalExpeditionResultKind
	if len(critical) > 0 {
		messageKind = PersonalExpeditionCriticalResultKind
	}
	return submit(ctx, outbox.Message{Kind: messageKind, Version: 1, Key: key, Scope: source.Room, Payload: payload})
}

// PersistPersonalExpeditionResult runs on the delivery worker. The room has
// already applied its combat tick and may continue accepting input.
func (s *Service) PersistPersonalExpeditionResult(ctx context.Context, message outbox.Message) error {
	var result personalExpeditionResult
	if (message.Kind != PersonalExpeditionResultKind && message.Kind != PersonalExpeditionCriticalResultKind) ||
		message.Version != 1 || json.Unmarshal(message.Payload, &result) != nil ||
		!result.Source.Valid() || result.Source.Room != message.Scope {
		return errors.New("invalid personal expedition delivery")
	}
	ordinary := result.Ordinary
	if ordinary.Room != result.Source.Room || ordinary.WorldID != result.Source.World || ordinary.MapKey != result.Source.Mode ||
		ordinary.Epoch == 0 || ordinary.Tick == 0 || ordinary.OccurredAt.IsZero() || ordinary.ExpiresAt.IsZero() ||
		len(ordinary.Drops) == 0 && len(result.Critical) == 0 {
		return errors.New("invalid personal expedition result")
	}
	for _, encounter := range result.Critical {
		if encounter.Guard == 0 || !backend.ValidKey(encounter.Key, 64) || encounter.Rewards.Room != ordinary.Room ||
			encounter.Rewards.WorldID != ordinary.WorldID || encounter.Rewards.MapKey != ordinary.MapKey ||
			encounter.Rewards.Epoch != ordinary.Epoch || encounter.Rewards.Tick != ordinary.Tick || !encounter.Rewards.ExpiresAt.IsZero() {
			return errors.New("invalid critical expedition result")
		}
	}
	denied, err := backend.InTx(ctx, s.Store, func(tx *sql.Tx) ([]netcode.ActorID, error) {
		return result.persist(ctx, tx)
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

func (result personalExpeditionResult) persist(ctx context.Context, tx *sql.Tx) ([]netcode.ActorID, error) {
	// A blocked world row must release the authority locks promptly so that a
	// slow save cannot starve the host's independent lease renewal.
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '250ms'`); err != nil {
		return nil, err
	}
	ordinary := result.Ordinary
	authority, err := result.Source.Lock(ctx, tx, ordinary.Epoch, ordinary.Tick)
	if err != nil || authority == directory.PersonalResultFenced {
		return nil, err
	}
	saved, err := worlds.LockPersonalTx(ctx, tx, result.Source.World)
	if backend.IsMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var projection encounterProjection
	if len(result.Critical) > 0 {
		projection, err = readEncounterProjection(saved)
		if err != nil {
			return nil, err
		}
	}
	batch := netcode.RoomEvents{Room: ordinary.Room, Epoch: ordinary.Epoch, Tick: ordinary.Tick, OccurredAt: ordinary.OccurredAt}
	var accepted []encounterResult
	var declined []netcode.ActorID
	for _, encounter := range result.Critical {
		projected := slices.Contains(projection.completed[ordinary.MapKey], encounter.Key)
		prior, err := encounterDeliveryDecision(ctx, tx, saved.ID, ordinary.MapKey, batch, encounter, projected)
		if err != nil {
			return nil, err
		}
		if prior == encounterAlreadyDeclined {
			declined = append(declined, encounter.Guard)
			continue
		}
		if prior == encounterAlreadyCompleted {
			continue
		}
		recipients, err := eligibleEncounterCharacters(ctx, tx, result.Source.World, encounter.Rewards.Drops)
		if err != nil {
			return nil, err
		}
		encounter.Rewards.Drops = slices.DeleteFunc(slices.Clone(encounter.Rewards.Drops), func(drop exploration.PersonalDrop) bool {
			return !recipients[drop.Character]
		})
		if len(encounter.Rewards.Drops) > 0 {
			accepted = append(accepted, encounter)
			continue
		}
		if err := recordEncounterDecline(ctx, tx, result.Source.World, batch, encounter.Guard); err != nil {
			return nil, err
		}
		declined = append(declined, encounter.Guard)
	}
	if len(accepted) > 0 {
		if err := commitCriticalEncounters(ctx, tx, saved, ordinary.MapKey, batch, accepted, projection); err != nil {
			return nil, err
		}
	}
	if err := insertPersonalEncounterDrops(ctx, tx, pendingGuardDrops(ordinary)); err != nil {
		return nil, err
	}
	if authority == directory.PersonalResultLive && (len(accepted) > 0 || len(ordinary.Drops) > 0) {
		if err := result.Source.FenceCheckpoint(ctx, tx, ordinary.Tick); err != nil {
			return nil, err
		}
	}
	if len(result.Critical) > 0 {
		if err := result.Source.FinishOrderedResult(ctx, tx, ordinary.Tick); err != nil {
			return nil, err
		}
	}
	return declined, nil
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

func eligibleEncounterCharacters(ctx context.Context, tx *sql.Tx, world string, drops []exploration.PersonalDrop) (map[string]bool, error) {
	if len(drops) == 0 {
		return nil, nil
	}
	characters := make([]string, len(drops))
	for i, drop := range drops {
		characters[i] = drop.Character
	}
	// The live room determined contribution. A normal leave after the kill
	// keeps that result eligible. Removal of world access still wins before
	// the result commits, serialized by the caller's lock on the world.
	rows, err := tx.QueryContext(ctx, `SELECT c.id FROM characters c
		JOIN accounts a ON a.id = c.account_id JOIN world_states w ON w.id = $1
		WHERE c.id = ANY($2::varchar[]) AND a.deletion_requested_at IS NULL
		AND (a.banned_until IS NULL OR a.banned_until <= clock_timestamp())
		AND (a.id = w.owner_id OR EXISTS (SELECT 1 FROM personal_world_visitors v WHERE v.world_id = w.id AND v.account_id = a.id))`,
		world, characters)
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
