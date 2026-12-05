package exploration

import (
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

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const completedEncounterField = "completed_encounters"

type EncounterResult struct {
	Key     string          `json:"key"`
	Guard   netcode.ActorID `json:"guard"`
	Rewards GuardRewards    `json:"rewards"`
}

func ResolveCriticalEncounter(worldID string, encounter CriticalEncounter, kind uint32, layout *Layout,
	batch netcode.RoomEvents) (EncounterResult, error) {
	defeat := batch.Events[0]
	if len(defeat.Payload) == 0 || len(defeat.ServerData) == 0 {
		return EncounterResult{}, postgres.ErrInvalid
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
		return EncounterResult{}, err
	}
	rewards.WorldID = worldID
	for i, drop := range rewards.Drops {
		key := fmt.Sprintf("encounter/%s/%s/%s/%s/%s", worldID, layout.Key, encounter.Key, drop.Character, drop.Reward.Item)
		digest := sha256.Sum256([]byte(key))
		rewards.Drops[i].ID = hex.EncodeToString(digest[:])
		rewards.Drops[i].Direct = true
	}
	return EncounterResult{Key: encounter.Key, Guard: defeat.Target, Rewards: rewards}, nil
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
	batch netcode.RoomEvents, completed []EncounterResult, projection encounterProjection) error {
	keys := projection.completed
	var completedNow []EncounterResult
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
			for _, reward := range directGuardGrants(encounter.Rewards.Drops) {
				if err := awardCriticalEncounter(ctx, tx, writers.For(reward.character), saved.ID, mapKey, encounter.Key, reward); err != nil {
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

func awardCriticalEncounter(ctx context.Context, tx *sql.Tx, writer assets.Writer, world, mapKey, encounter string, reward directGuardGrant) error {
	delivery, err := writer.DeliverReward(ctx, assets.GoldCurrency, "encounter", reward.receipt, nil, reward.items)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(delivery)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO exploration_encounter_awards (id,world_id,map_key,encounter_key,character_id,delivery)
		VALUES($1,$2,$3,$4,$5,$6::jsonb)`, reward.receipt, world, mapKey, encounter, reward.character, raw)
	return err
}

func SettleCriticalEncountersTx(ctx context.Context, tx *sql.Tx, saved worlds.Snapshot, mapKey string,
	batch netcode.RoomEvents, critical []EncounterResult) ([]EncounterResult, []netcode.ActorID, error) {
	var projection encounterProjection
	var err error
	if len(critical) > 0 {
		projection, err = readEncounterProjection(saved)
		if err != nil {
			return nil, nil, err
		}
	}
	var accepted []EncounterResult
	var declined []netcode.ActorID
	for _, encounter := range critical {
		projected := slices.Contains(projection.completed[mapKey], encounter.Key)
		prior, err := encounterDeliveryDecision(ctx, tx, saved.ID, mapKey, batch, encounter, projected)
		if err != nil {
			return nil, nil, err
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
			return nil, nil, err
		}
		encounter.Rewards.Drops = slices.DeleteFunc(slices.Clone(encounter.Rewards.Drops), func(drop PersonalDrop) bool {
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
		if err := recordEncounterDecline(ctx, tx, saved.ID, batch, encounter.Guard); err != nil {
			return nil, nil, err
		}
		declined = append(declined, encounter.Guard)
	}
	if len(accepted) > 0 {
		if err := commitCriticalEncounters(ctx, tx, saved, mapKey, batch, accepted, projection); err != nil {
			return nil, nil, err
		}
	}
	return accepted, declined, nil
}

func DeliverDirectGuardLootTx(ctx context.Context, tx *sql.Tx, rewards GuardRewards) error {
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

func directGuardGrants(drops []PersonalDrop) []directGuardGrant {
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
	encounter EncounterResult, projected bool) (encounterDelivery, error) {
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

func eligibleEncounterCharacters(ctx context.Context, tx *sql.Tx, rewards GuardRewards) (map[string]bool, error) {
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
