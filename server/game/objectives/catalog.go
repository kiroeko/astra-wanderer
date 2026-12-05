package objectives

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	Achievement        = "achievement"
	BattlePass         = "battle_pass"
	GuardDefeat        = "guard_defeat"
	Collection         = "collection_claim"
	Chest              = "chest_open"
	WorldObject        = "world_object_activate"
	QuestCompleted     = "quest_complete"
	DungeonCleared     = "dungeon_clear"
	PlayerLevel        = "player_level"
	OwnedCharacters    = "owned_characters"
	maxObjectiveTarget = 10_000
)

type Definition struct {
	Key            string             `json:"key"`
	Name           string             `json:"name"`
	Kind           string             `json:"kind"`
	Event          string             `json:"event"`
	Stat           string             `json:"stat,omitempty"`
	Map            string             `json:"map,omitempty"`
	Source         string             `json:"source,omitempty"`
	Target         int                `json:"target"`
	MinPlayerLevel int                `json:"min_player_level,omitempty"`
	StartsAt       *time.Time         `json:"starts_at,omitempty"`
	EndsAt         *time.Time         `json:"ends_at,omitempty"`
	Reward         []assets.ItemStack `json:"reward,omitempty"`
}

type Catalog struct {
	definitions []Definition
}

func Resolve(definitions []Definition, inventory assets.InventoryRules, maxLevel int, sourceExists func(Definition) bool) (Catalog, error) {
	if len(definitions) > 256 {
		return Catalog{}, fmt.Errorf("too many player objectives")
	}
	seen := make(map[string]bool, len(definitions))
	for _, rule := range definitions {
		if !keys.Valid(rule.Key, 64) || seen[rule.Key] || rule.Name == "" || len(rule.Name) > 192 ||
			rule.Kind != BattlePass && rule.Kind != Achievement || rule.Target < 1 || rule.Target > maxObjectiveTarget ||
			rule.MinPlayerLevel < 0 || rule.MinPlayerLevel > maxLevel ||
			rule.StartsAt != nil && rule.StartsAt.IsZero() || rule.EndsAt != nil && rule.EndsAt.IsZero() ||
			rule.StartsAt != nil && rule.EndsAt != nil && !rule.StartsAt.Before(*rule.EndsAt) {
			return Catalog{}, fmt.Errorf("invalid objective %q", rule.Key)
		}
		if !rule.validCondition(maxLevel, sourceExists) {
			return Catalog{}, fmt.Errorf("invalid condition for objective %q", rule.Key)
		}
		if rule.Kind == Achievement && !backpack.ValidRewardItems(rule.Reward) ||
			rule.Kind == BattlePass && len(rule.Reward) != 0 {
			return Catalog{}, fmt.Errorf("invalid reward for objective %q", rule.Key)
		}
		if rule.Kind == Achievement {
			if err := inventory.ValidateReward(assets.RewardBundle{Items: rule.Reward}); err != nil {
				return Catalog{}, fmt.Errorf("objective %q reward: %w", rule.Key, err)
			}
		}
		seen[rule.Key] = true
	}
	compiled := cloneDefinitions(definitions)
	// All battle outcomes acquire progress rows in the same authored key order.
	slices.SortFunc(compiled, func(a, b Definition) int { return cmp.Compare(a.Key, b.Key) })
	return Catalog{definitions: compiled}, nil
}

func (catalog Catalog) Definitions() []Definition { return cloneDefinitions(catalog.definitions) }

func (catalog Catalog) Contains(key string) bool {
	_, found := catalog.find(key)
	return found
}

func (rule Definition) validCondition(maxLevel int, sourceExists func(Definition) bool) bool {
	if rule.Stat != "" {
		return rule.Kind == Achievement && rule.Event == "" && rule.Map == "" && rule.Source == "" &&
			rule.StartsAt == nil && rule.EndsAt == nil && rule.MinPlayerLevel == 0 &&
			(rule.Stat == OwnedCharacters || rule.Stat == PlayerLevel && rule.Target <= maxLevel)
	}
	return (rule.Source == "" || keys.Valid(rule.Source, 64)) && sourceExists(rule)
}

func (catalog Catalog) find(key string) (Definition, bool) {
	index, found := slices.BinarySearchFunc(catalog.definitions, key, func(rule Definition, key string) int {
		return cmp.Compare(rule.Key, key)
	})
	if !found {
		return Definition{}, false
	}
	return catalog.definitions[index], true
}

func cloneDefinitions(definitions []Definition) []Definition {
	result := slices.Clone(definitions)
	for i, rule := range result {
		result[i].Reward = slices.Clone(rule.Reward)
		if rule.StartsAt != nil {
			start := rule.StartsAt.UTC()
			result[i].StartsAt = &start
		}
		if rule.EndsAt != nil {
			end := rule.EndsAt.UTC()
			result[i].EndsAt = &end
		}
	}
	return result
}

type Event struct {
	Kind, Map, Source, Key string
	At                     time.Time
	Account                string
	Characters             []string
}

func (rule Definition) active(at time.Time) bool {
	return (rule.StartsAt == nil || !at.Before(*rule.StartsAt)) && (rule.EndsAt == nil || at.Before(*rule.EndsAt))
}

func (rule Definition) usesLifetimeCount() bool {
	return rule.Kind == Achievement && rule.Event != "" && rule.StartsAt == nil && rule.EndsAt == nil && rule.MinPlayerLevel <= 1
}

// Persist the lifetime count even when there is no configured objective.
// Timed goals count new events within the authored occurrence window.
func (catalog Catalog) RecordTx(ctx context.Context, tx *sql.Tx, event Event) error {
	credited, err := recordPlayerStatistic(ctx, tx, event)
	if err != nil || len(credited) == 0 {
		return err
	}
	for _, rule := range catalog.definitions {
		if rule.Event != event.Kind || (rule.Map != "" && rule.Map != event.Map) || (rule.Source != "" && rule.Source != event.Source) ||
			!rule.active(event.At) {
			continue
		}
		if rule.usesLifetimeCount() {
			_, err = tx.ExecContext(ctx, `INSERT INTO player_objective_progress AS p (account_id,objective_key,progress,completed_at)
				SELECT account_id,$2,$3::integer,statement_timestamp()
				FROM player_stat_counts WHERE account_id=ANY($1::varchar[]) AND event_kind=$4 AND map_key=$5 AND source_key=$6
				AND total >= $3::integer
				ORDER BY account_id ON CONFLICT (account_id,objective_key) DO UPDATE
				SET progress=EXCLUDED.progress,completed_at=EXCLUDED.completed_at WHERE p.completed_at IS NULL`,
				credited, rule.Key, rule.Target, rule.Event, rule.Map, rule.Source)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO player_objective_progress AS p (account_id,objective_key,progress,completed_at)
				SELECT account_id,$2,1,CASE WHEN $3=1 THEN statement_timestamp() END
				FROM unnest($1::varchar[]) AS recipient(account_id) WHERE $4::integer <= 1 OR EXISTS (
					SELECT 1 FROM player_level_milestones m WHERE m.account_id=recipient.account_id
					AND m.level >= $4 AND m.reached_at <= $5
				) ORDER BY account_id
				ON CONFLICT (account_id,objective_key) DO UPDATE SET progress=p.progress+1,
				completed_at=CASE WHEN p.progress+1=$3 THEN statement_timestamp() END
				WHERE p.completed_at IS NULL AND p.progress<$3`, credited, rule.Key, rule.Target, rule.MinPlayerLevel, event.At.UTC())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (catalog Catalog) RecordStateTx(ctx context.Context, tx *sql.Tx, account, stat string, value int) error {
	for _, rule := range catalog.definitions {
		if rule.Stat != stat || value < rule.Target {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_objective_progress AS p (account_id,objective_key,progress,completed_at)
			VALUES ($1,$2,$3,statement_timestamp()) ON CONFLICT (account_id,objective_key) DO UPDATE
			SET progress=EXCLUDED.progress,completed_at=EXCLUDED.completed_at WHERE p.completed_at IS NULL`, account, rule.Key, rule.Target); err != nil {
			return err
		}
	}
	return nil
}

type Tally struct {
	Key         string        `json:"key"`
	Count       int           `json:"count"`
	CompletedAt *time.Time    `json:"completed_at,omitempty"`
	Claim       *ClaimReceipt `json:"claim,omitempty"`
}

const objectiveColumns = "objective_key,progress,completed_at,claim_receipt"

func scanObjective(row interface{ Scan(...any) error }) (Tally, error) {
	var tally Tally
	var claim []byte
	if err := row.Scan(&tally.Key, &tally.Count, &tally.CompletedAt, &claim); err != nil {
		return tally, err
	}
	if claim != nil {
		return tally, json.Unmarshal(claim, &tally.Claim)
	}
	return tally, nil
}

func ReadTallies(ctx context.Context, db queryReader, account string) ([]Tally, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+objectiveColumns+`
		FROM player_objective_progress WHERE account_id=$1 ORDER BY objective_key`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Tally
	for rows.Next() {
		tally, err := scanObjective(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, tally)
	}
	return result, rows.Err()
}

func (rule Definition) progress(tally Tally, facts objectiveFacts) int {
	if tally.CompletedAt != nil {
		return rule.Target
	}
	if rule.usesLifetimeCount() || rule.Stat != "" {
		return facts.count(rule)
	}
	return tally.Count
}
