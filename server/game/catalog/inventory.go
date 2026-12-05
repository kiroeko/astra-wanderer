//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func validateMapInventory(layout *exploration.Layout, rules assets.InventoryRules) error {
	eligible := func(key string, maximum int64) error {
		item := rules.Definition(key)
		if item.GrantDisabled || item.Category != assets.Material || maximum > assets.StackLimit {
			return fmt.Errorf("map %q: ground item %q must be a material that fits one stack", layout.Key, key)
		}
		return nil
	}
	checkGrant := func(items []assets.ItemStack) error {
		if len(items) == 0 {
			return nil
		}
		if err := rules.ValidateReward(assets.RewardBundle{Items: items}); err != nil {
			return fmt.Errorf("map %q reward: %w", layout.Key, err)
		}
		return nil
	}
	authoredGrant := func(drops []exploration.Drop) error {
		items := make([]assets.ItemStack, 0, len(drops))
		for _, drop := range drops {
			items = append(items, assets.ItemStack{Key: drop.Item, Quantity: drop.Quantity})
		}
		return checkGrant(items)
	}
	if layout.Drop != nil {
		drop := layout.GuardRewardAtLevel(*layout.Drop, exploration.MaxWorldLevel)
		if err := eligible(drop.Item, drop.Quantity); err != nil {
			return err
		}
	}
	for _, table := range append([]exploration.GuardLootRule{{Ranks: layout.WorldLoot}}, layout.GuardLoot...) {
		for _, entries := range table.Ranks {
			var direct []assets.ItemStack
			for _, entry := range entries {
				if entry.Direct && entry.Probability > 0 {
					direct = append(direct, assets.ItemStack{Key: entry.Item, Quantity: entry.MaxQuantity})
				} else if !entry.Direct {
					if err := eligible(entry.Item, entry.MaxQuantity); err != nil {
						return err
					}
				}
			}
			if err := checkGrant(direct); err != nil {
				return err
			}
		}
	}
	for _, encounter := range layout.CriticalEncounters {
		if encounter.Reward != nil {
			reward := layout.GuardRewardAtLevel(*encounter.Reward, exploration.MaxWorldLevel)
			if err := authoredGrant([]exploration.Drop{reward}); err != nil {
				return err
			}
			continue
		}
		for _, entries := range layout.WorldLoot {
			var grant []assets.ItemStack
			for _, entry := range entries {
				if entry.Probability > 0 {
					grant = append(grant, assets.ItemStack{Key: entry.Item, Quantity: entry.MaxQuantity})
				}
			}
			if err := checkGrant(grant); err != nil {
				return err
			}
		}
	}
	for _, boss := range layout.BossRewards {
		if err := authoredGrant(boss.Items); err != nil {
			return err
		}
	}
	for _, node := range layout.CollectionNodes {
		if node.Kind == exploration.CollectionGather {
			if err := eligible(node.Reward.Item, node.Reward.Quantity); err != nil {
				return err
			}
		} else if err := authoredGrant([]exploration.Drop{node.Reward}); err != nil {
			return err
		}
	}
	return nil
}
