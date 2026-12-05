package game

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type FoodUseRule struct {
	Item     string              `json:"item"`
	Effect   string              `json:"effect"`
	InCombat bool                `json:"allow_in_combat"`
	Scenes   []string            `json:"scenes"`
	Target   combat.EffectTarget `json:"target"`
}

type FoodRules struct {
	Items   []FoodUseRule            `json:"items"`
	Effects []combat.CharacterEffect `json:"effects"`
}

func (start PlayerStart) foodRules() FoodRules {
	if start.food != nil {
		rules := FoodRules{Items: slices.Clone(start.food.Items), Effects: slices.Clone(start.food.Effects)}
		for i := range rules.Items {
			rules.Items[i].Scenes = slices.Clone(rules.Items[i].Scenes)
		}
		return rules
	}
	return FoodRules{
		Items: []FoodUseRule{{Item: "sun-egg", Effect: "sun-egg-revive", InCombat: true, Scenes: []string{"world"}, Target: combat.EffectDowned}},
		Effects: []combat.CharacterEffect{{Key: "sun-egg-revive", Health: 100, Revive: true,
			Restriction: combat.TimedBuffRule{Key: "food-revival", DurationSeconds: 180, BlockReapply: true}}},
	}
}

func (start PlayerStart) WithFood(input *FoodRules) (PlayerStart, error) {
	start.food = input
	rules := start.foodRules()
	effects := make(map[string]combat.CharacterEffect, len(rules.Effects))
	restrictions := make(map[string]combat.TimedBuffRule, len(rules.Effects))
	for _, effect := range rules.Effects {
		if !effect.Valid() || effects[effect.Key].Key != "" {
			return PlayerStart{}, fmt.Errorf("invalid or duplicate character effect %q", effect.Key)
		}
		effects[effect.Key] = effect
		if existing, exists := restrictions[effect.Restriction.Key]; exists && existing != effect.Restriction {
			return PlayerStart{}, fmt.Errorf("conflicting rules for buff %q", effect.Restriction.Key)
		}
		restrictions[effect.Restriction.Key] = effect.Restriction
	}
	items := make(map[string]bool, len(rules.Items))
	for _, rule := range rules.Items {
		effect := effects[rule.Effect]
		if !keys.Valid(rule.Item, 64) || items[rule.Item] || effect.Key == "" || len(rule.Scenes) == 0 ||
			slices.ContainsFunc(rule.Scenes, func(scene string) bool { return scene != "world" && scene != "dungeon" && scene != "home" }) ||
			effect.Revive && rule.Target != combat.EffectDowned || !effect.Revive && rule.Target != combat.EffectLiving && rule.Target != combat.EffectActive {
			return PlayerStart{}, fmt.Errorf("invalid food item %q or effect %q", rule.Item, rule.Effect)
		}
		if item, exists := start.inventory.Items[rule.Item]; exists && (item.Category != assets.Food || item.GrantDisabled) {
			return PlayerStart{}, fmt.Errorf("food item %q requires an available food entry in the backpack", rule.Item)
		}
		items[rule.Item] = true
	}
	start.food = &rules
	return start, nil
}

func (rules FoodRules) lookup(item string) (FoodUseRule, combat.CharacterEffect, bool) {
	for _, rule := range rules.Items {
		if rule.Item != item {
			continue
		}
		for _, effect := range rules.Effects {
			if effect.Key == rule.Effect {
				return rule, effect, true
			}
		}
	}
	return FoodUseRule{}, combat.CharacterEffect{}, false
}
