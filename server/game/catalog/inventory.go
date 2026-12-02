//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func validateGroundInventory(layout *exploration.Layout, rules assets.InventoryRules) error {
	eligible := func(key string, maximum int64) error {
		if rules.Definition(key).Category != assets.Material || maximum > assets.StackLimit {
			return fmt.Errorf("map %q: ground item %q must be a material that fits one stack", layout.Key, key)
		}
		return nil
	}
	if layout.Drop != nil {
		drop := layout.GuardRewardAtLevel(*layout.Drop, exploration.MaxWorldLevel)
		if err := eligible(drop.Item, drop.Quantity); err != nil {
			return err
		}
	}
	for _, table := range append([]exploration.GuardLootRule{{Ranks: layout.WorldLoot}}, layout.GuardLoot...) {
		for _, entries := range table.Ranks {
			for _, entry := range entries {
				if !entry.Direct {
					if err := eligible(entry.Item, entry.MaxQuantity); err != nil {
						return err
					}
				}
			}
		}
	}
	for _, node := range layout.CollectionNodes {
		if node.Kind == exploration.CollectionGather {
			if err := eligible(node.Reward.Item, node.Reward.Quantity); err != nil {
				return err
			}
		}
	}
	return nil
}
