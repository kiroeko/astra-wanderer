package game

import (
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
)

func (quest QuestDefinition) usesGuardStages() bool {
	return slices.ContainsFunc(quest.Steps, func(step QuestStep) bool { return len(step.StageGuards) != 0 })
}

func (quest QuestDefinition) guardStage(step string, layout *exploration.Layout) *combat.GuardStage {
	index := quest.stepIndex(step)
	if layout == nil || quest.RoomVariant != layout.Key || index < 0 || !quest.usesGuardStages() {
		return nil
	}
	allowed := make(map[string]bool, len(quest.Steps[index].StageGuards))
	for _, key := range quest.Steps[index].StageGuards {
		allowed[key] = true
	}
	names := layout.DungeonGuardKeys()
	enabled := make([]byte, (len(names)+7)/8)
	used := 0
	for i, key := range names {
		if allowed[key] {
			enabled[i/8] |= 1 << (i % 8)
			used = i/8 + 1
		}
	}
	return &combat.GuardStage{Enabled: enabled[:used]}
}
