package game

import (
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
)

func (start PlayerStart) CompileDungeon(rule dungeons.Rule, layout *exploration.Layout,
	maps map[string]*exploration.Layout, templates roles.TemplateCatalog) (*exploration.Layout, error) {
	return rule.Compile(layout, dungeons.CompileContent{
		Maps: maps, Templates: templates, Inventory: start.inventoryRules(),
		Permanent: func(mode string) bool {
			policy, exists := start.WorldPolicy(mode)
			return exists && policy.Lifetime == WorldPermanent
		},
		QuestExists: func(key string) bool {
			_, found := start.quests.Find(key)
			return found
		},
		HasObjective: start.objectives.Contains,
	})
}
