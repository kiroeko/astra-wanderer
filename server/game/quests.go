package game

import (
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
)

func (start PlayerStart) WithQuests(content []quests.Definition, layouts map[string]*exploration.Layout) (PlayerStart, error) {
	if len(content) == 0 {
		content = start.quests
	}
	catalog, err := quests.Compile(content, layouts, scene.Landing{Mode: start.mode, Position: start.position}, start.inventoryRules())
	if err != nil {
		return PlayerStart{}, err
	}
	start.quests = catalog
	return start, nil
}
