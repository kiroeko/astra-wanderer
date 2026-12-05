package game

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type FoodUseRule struct {
	Item     string `json:"item"`
	Effect   string `json:"effect"`
	InCombat bool   `json:"allow_in_combat"`
}

type FoodRules struct {
	Items   []FoodUseRule          `json:"items"`
	Effects []combat.RevivalEffect `json:"revival_effects"`
}

func (start PlayerStart) foodRules() FoodRules {
	if start.food != nil {
		return FoodRules{Items: slices.Clone(start.food.Items), Effects: slices.Clone(start.food.Effects)}
	}
	return FoodRules{
		Items: []FoodUseRule{{Item: "sun-egg", Effect: "sun-egg-revive", InCombat: true}},
		Effects: []combat.RevivalEffect{{Key: "sun-egg-revive", Health: 100,
			Restriction: combat.TimedBuffRule{Key: "food-revival", DurationSeconds: 180}}},
	}
}

func (start PlayerStart) WithFood(input *FoodRules) (PlayerStart, error) {
	start.food = input
	rules := start.foodRules()
	effects := make(map[string]bool, len(rules.Effects))
	restrictions := make(map[string]int32, len(rules.Effects))
	for _, effect := range rules.Effects {
		if !effect.Valid() || effects[effect.Key] {
			return PlayerStart{}, fmt.Errorf("invalid or duplicate revival effect %q", effect.Key)
		}
		effects[effect.Key] = true
		if seconds, exists := restrictions[effect.Restriction.Key]; exists && seconds != effect.Restriction.DurationSeconds {
			return PlayerStart{}, fmt.Errorf("conflicting durations for buff %q", effect.Restriction.Key)
		}
		restrictions[effect.Restriction.Key] = effect.Restriction.DurationSeconds
	}
	items := make(map[string]bool, len(rules.Items))
	for _, rule := range rules.Items {
		if !keys.Valid(rule.Item, 64) || items[rule.Item] || !effects[rule.Effect] {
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

func (rules FoodRules) lookup(item string) (FoodUseRule, combat.RevivalEffect, bool) {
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
	return FoodUseRule{}, combat.RevivalEffect{}, false
}
