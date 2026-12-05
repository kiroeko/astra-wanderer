package game

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
)

func (start PlayerStart) WithObjectives(definitions []objectives.Definition, layouts map[string]*exploration.Layout) (PlayerStart, error) {
	catalog, err := objectives.Resolve(definitions, start.inventoryRules(), progression.MaxPlayerLevel, func(rule objectives.Definition) bool {
		return objectiveSourceExists(rule, layouts[rule.Map], start.quests)
	})
	if err != nil {
		return PlayerStart{}, err
	}
	start.objectives = catalog
	return start, nil
}

func (s *Service) readObjectiveState(ctx context.Context, db objectives.RowReader, account, stat string) (int, error) {
	if stat == objectives.PlayerLevel {
		return s.progression.ReadLevel(ctx, db, account)
	}
	var count int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE account_id=$1`, account).Scan(&count)
	return count, err
}

func objectiveSourceExists(rule objectives.Definition, layout *exploration.Layout, quests quests.Catalog) bool {
	if rule.Map != "" && layout == nil {
		return false
	}
	switch rule.Event {
	case objectives.GuardDefeat:
		if layout != nil && layout.DungeonGuardCount() == 0 {
			return false
		}
		return rule.Source == "" || layout != nil && layout.HasGuardRewardSource(rule.Source)
	case objectives.Collection, objectives.Chest:
		if rule.Source == "" {
			return true
		}
		if layout != nil {
			node, found := layout.CollectionNode(rule.Source)
			return found && (rule.Event != objectives.Chest || node.Kind == exploration.CollectionChest)
		}
	case objectives.WorldObject:
		return rule.Source == "" || layout != nil && layout.ValidWorldObjectFilter([]string{rule.Source})
	case objectives.QuestCompleted:
		if rule.Source == "" {
			return true
		}
		quest, found := quests.Find(rule.Source)
		return found && (rule.Map == "" || quest.Steps[len(quest.Steps)-1].Mode == rule.Map)
	case objectives.DungeonCleared:
		return rule.Source == ""
	}
	return false
}
