package game

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	objectiveAchievement     = "achievement"
	objectiveBattlePass      = "battle_pass"
	objectiveGuardDefeat     = "guard_defeat"
	objectiveCollection      = "collection_claim"
	objectiveChest           = "chest_open"
	objectiveWorldObject     = "world_object_activate"
	objectiveQuest           = "quest_complete"
	objectiveDungeonClear    = "dungeon_clear"
	objectivePlayerLevel     = "player_level"
	objectiveOwnedCharacters = "owned_characters"
	maxObjectiveTarget       = 10_000
)

type ObjectiveDefinition struct {
	Key      string             `json:"key"`
	Name     string             `json:"name"`
	Kind     string             `json:"kind"`
	Event    string             `json:"event"`
	Stat     string             `json:"stat,omitempty"`
	Map      string             `json:"map,omitempty"`
	Source   string             `json:"source,omitempty"`
	Target   int                `json:"target"`
	StartsAt *time.Time         `json:"starts_at,omitempty"`
	EndsAt   *time.Time         `json:"ends_at,omitempty"`
	Reward   []assets.ItemStack `json:"reward,omitempty"`
}

type objectiveCatalog []ObjectiveDefinition

func (start PlayerStart) WithObjectives(definitions []ObjectiveDefinition, layouts map[string]*exploration.Layout) (PlayerStart, error) {
	if len(definitions) > 256 {
		return PlayerStart{}, fmt.Errorf("too many player objectives")
	}
	seen := make(map[string]bool, len(definitions))
	inventory := start.inventoryRules()
	for _, rule := range definitions {
		if !keys.Valid(rule.Key, 64) || seen[rule.Key] || rule.Name == "" || len(rule.Name) > 192 ||
			rule.Kind != objectiveBattlePass && rule.Kind != objectiveAchievement || rule.Target < 1 || rule.Target > maxObjectiveTarget ||
			rule.StartsAt != nil && rule.StartsAt.IsZero() || rule.EndsAt != nil && rule.EndsAt.IsZero() ||
			rule.StartsAt != nil && rule.EndsAt != nil && !rule.StartsAt.Before(*rule.EndsAt) {
			return PlayerStart{}, fmt.Errorf("invalid objective %q", rule.Key)
		}
		layout := layouts[rule.Map]
		if !rule.validCondition(layout, start.quests) {
			return PlayerStart{}, fmt.Errorf("invalid condition for objective %q", rule.Key)
		}
		if rule.Kind == objectiveAchievement && !validRewardItems(rule.Reward) ||
			rule.Kind == objectiveBattlePass && len(rule.Reward) != 0 {
			return PlayerStart{}, fmt.Errorf("invalid reward for objective %q", rule.Key)
		}
		if rule.Kind == objectiveAchievement {
			if err := inventory.ValidateReward(assets.RewardBundle{Items: rule.Reward}); err != nil {
				return PlayerStart{}, fmt.Errorf("objective %q reward: %w", rule.Key, err)
			}
		}
		seen[rule.Key] = true
	}
	start.objectives = cloneObjectives(definitions)
	// All battle outcomes acquire progress rows in the same authored key order.
	slices.SortFunc(start.objectives, func(a, b ObjectiveDefinition) int { return cmp.Compare(a.Key, b.Key) })
	return start, nil
}

func (catalog objectiveCatalog) find(key string) (ObjectiveDefinition, bool) {
	index, found := slices.BinarySearchFunc(catalog, key, func(rule ObjectiveDefinition, key string) int {
		return cmp.Compare(rule.Key, key)
	})
	if !found {
		return ObjectiveDefinition{}, false
	}
	return catalog[index], true
}

func (rule ObjectiveDefinition) validCondition(layout *exploration.Layout, quests questCatalog) bool {
	if rule.Stat != "" {
		return rule.Kind == objectiveAchievement && rule.Event == "" && rule.Map == "" && rule.Source == "" &&
			rule.StartsAt == nil && rule.EndsAt == nil &&
			(rule.Stat == objectiveOwnedCharacters || rule.Stat == objectivePlayerLevel && rule.Target <= maxPlayerLevel)
	}
	return (rule.Map == "" || layout != nil) && (rule.Source == "" || keys.Valid(rule.Source, 64)) && rule.validSource(layout, quests)
}

func (rule ObjectiveDefinition) validSource(layout *exploration.Layout, quests questCatalog) bool {
	switch rule.Event {
	case objectiveGuardDefeat:
		if layout != nil && layout.DungeonGuardCount() == 0 {
			return false
		}
		return rule.Source == "" || layout != nil && layout.HasGuardRewardSource(rule.Source)
	case objectiveCollection, objectiveChest:
		if rule.Source == "" {
			return true
		}
		if layout != nil {
			node, found := layout.CollectionNode(rule.Source)
			return found && (rule.Event != objectiveChest || node.Kind == exploration.CollectionChest)
		}
	case objectiveWorldObject:
		return rule.Source == "" || layout != nil && validWorldObjectFilter(layout, []string{rule.Source})
	case objectiveQuest:
		if rule.Source == "" {
			return true
		}
		quest, found := quests.find(rule.Source)
		return found && (rule.Map == "" || quest.Steps[len(quest.Steps)-1].Mode == rule.Map)
	case objectiveDungeonClear:
		return rule.Source == ""
	}
	return false
}

func validWorldObjectFilter(layout *exploration.Layout, sources []string) bool {
	seen := make(map[string]bool, len(sources))
	for _, source := range sources {
		if _, found := layout.WorldObject(source); !found || seen[source] {
			return false
		}
		seen[source] = true
	}
	return true
}

func cloneObjectives(definitions []ObjectiveDefinition) objectiveCatalog {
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

type objectiveEvent struct {
	Kind, Map, Source, Key string
	At                     time.Time
	Account                string
	Characters             []string
}

func (rule ObjectiveDefinition) active(at time.Time) bool {
	return (rule.StartsAt == nil || !at.Before(*rule.StartsAt)) && (rule.EndsAt == nil || at.Before(*rule.EndsAt))
}

func (rule ObjectiveDefinition) usesLifetimeCount() bool {
	return rule.Kind == objectiveAchievement && rule.Event != "" && rule.StartsAt == nil && rule.EndsAt == nil
}

// Persist the lifetime count even when there is no configured objective.
// Timed goals count new events within the authored occurrence window.
func (catalog objectiveCatalog) record(ctx context.Context, tx *sql.Tx, event objectiveEvent) error {
	credited, err := recordPlayerStatistic(ctx, tx, event)
	if err != nil || len(credited) == 0 {
		return err
	}
	for _, rule := range catalog {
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
				FROM unnest($1::varchar[]) AS recipient(account_id) ORDER BY account_id
				ON CONFLICT (account_id,objective_key) DO UPDATE SET progress=p.progress+1,
				completed_at=CASE WHEN p.progress+1=$3 THEN statement_timestamp() END
				WHERE p.completed_at IS NULL AND p.progress<$3`, credited, rule.Key, rule.Target)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (catalog objectiveCatalog) recordState(ctx context.Context, tx *sql.Tx, account, stat string, value int) error {
	for _, rule := range catalog {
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

type objectiveTally struct {
	Key         string                   `json:"key"`
	Count       int                      `json:"count"`
	CompletedAt *time.Time               `json:"completed_at,omitempty"`
	Claim       *AchievementClaimReceipt `json:"claim,omitempty"`
}

const objectiveColumns = "objective_key,progress,completed_at,claim_receipt"

func scanObjective(row interface{ Scan(...any) error }) (objectiveTally, error) {
	var tally objectiveTally
	var claim []byte
	if err := row.Scan(&tally.Key, &tally.Count, &tally.CompletedAt, &claim); err != nil {
		return tally, err
	}
	if claim != nil {
		return tally, json.Unmarshal(claim, &tally.Claim)
	}
	return tally, nil
}

func readObjectiveTallies(ctx context.Context, db questReader, account string) ([]objectiveTally, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+objectiveColumns+`
		FROM player_objective_progress WHERE account_id=$1 ORDER BY objective_key`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []objectiveTally
	for rows.Next() {
		tally, err := scanObjective(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, tally)
	}
	return result, rows.Err()
}

func (rule ObjectiveDefinition) progress(tally objectiveTally, facts objectiveFacts) int {
	if tally.CompletedAt != nil {
		return rule.Target
	}
	if rule.usesLifetimeCount() || rule.Stat != "" {
		return facts.count(rule)
	}
	return tally.Count
}
