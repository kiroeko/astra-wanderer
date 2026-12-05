package quests

import (
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
)

func (quest Definition) usesGuardStages() bool {
	return slices.ContainsFunc(quest.Steps, func(step Step) bool { return len(step.StageGuards) != 0 })
}

func (quest Definition) GuardStage(step string, layout *exploration.Layout) *combat.GuardStage {
	index := quest.StepIndex(step)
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

func UsesLocalRevival(quest Definition, mode string) bool {
	return quest.Required || quest.RoomVariant == mode || quest.LockTravel || quest.Area != nil && quest.Area.Mode == mode
}

func RevivalBeacon(quest Definition, layout *exploration.Layout) (exploration.RevivalPoint, bool) {
	for _, point := range layout.RevivalPoints {
		if point.Automatic && (quest.Area == nil || quest.Area.Mode != layout.Key ||
			quest.Area.Bounds.ContainsPosition(point.Position.X, point.Height, point.Position.Z)) {
			return point, true
		}
	}
	return exploration.RevivalPoint{}, false
}
