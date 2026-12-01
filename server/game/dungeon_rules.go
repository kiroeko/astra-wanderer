package game

import (
	"fmt"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

// DungeonRule describes a disposable combat activity. Entrances belong to
// permanent maps, while the challenge uses its own independent map layout.
type DungeonRule struct {
	Entrances []DungeonEntrance `json:"entrances,omitempty"`
	Guards    []string          `json:"guards,omitempty"`
	Reward    *DungeonReward    `json:"reward,omitempty"`
	Retry     *DungeonRetry     `json:"retry,omitempty"`
}

type DungeonRetry struct {
	Cost     assets.ItemStack `json:"cost"`
	Attempts uint16           `json:"attempts"`
}

type DungeonEntrance struct {
	Key      string            `json:"key"`
	Map      string            `json:"map"`
	Position exploration.Point `json:"position"`
	Radius   int32             `json:"radius"`
}

func (d *DungeonRule) clone() *DungeonRule {
	if d == nil {
		return nil
	}
	copy := &DungeonRule{Entrances: slices.Clone(d.Entrances), Guards: slices.Clone(d.Guards), Reward: d.Reward.clone()}
	if d.Retry != nil {
		retry := *d.Retry
		copy.Retry = &retry
	}
	return copy
}

func (d DungeonRule) Entrance(key string) (DungeonEntrance, bool) {
	for _, entrance := range d.Entrances {
		if entrance.Key == key {
			return entrance, true
		}
	}
	return DungeonEntrance{}, false
}

// Compile turns authored guard keys into the fixed simulation ordinals that
// are embedded in replay initial data.
func (d DungeonRule) Compile(layout *exploration.Layout, start PlayerStart, layouts map[string]*exploration.Layout) (*exploration.Layout, error) {
	if layout == nil || layout.Spatial != nil || layout.Parent != "" || layout.Home || len(layout.Guards) == 0 ||
		layout.Drop != nil || len(layout.CriticalEncounters) != 0 || len(layout.CollectionNodes) != 0 ||
		len(layout.WorldObjects) != 0 || len(layout.RevivalPoints) != 0 || layout.OrdinaryGuardRespawnSeconds != 0 {
		return nil, fmt.Errorf("a dungeon requires an independent combat map without open-world rewards or objects")
	}
	used := make(map[string]bool, len(d.Entrances))
	for _, entrance := range d.Entrances {
		source := layouts[entrance.Map]
		if !keys.Valid(entrance.Key, 48) || used[entrance.Key] || source == nil || source.Spatial != nil ||
			entrance.Radius < 1 || entrance.Radius > 5_000 || !source.Walkable(entrance.Position) {
			return nil, fmt.Errorf("invalid dungeon entrance %q on map %q", entrance.Key, entrance.Map)
		}
		used[entrance.Key] = true
		root := source.Key
		if source.Parent != "" {
			root = source.Parent
		}
		if policy, exists := start.WorldPolicy(root); !exists || policy.Lifetime != WorldPermanent {
			return nil, fmt.Errorf("dungeon entrance %q requires a permanent source map", entrance.Key)
		}
	}
	if d.Reward != nil {
		if err := d.Reward.validate(); err != nil {
			return nil, err
		}
		if d.Reward.Point != nil && !layout.Walkable(d.Reward.Point.Position) {
			return nil, fmt.Errorf("dungeon reward point must be walkable")
		}
	}
	compiled := *layout
	if d.Retry != nil {
		if !assets.ValidBundle(nil, d.Retry.Cost) || d.Retry.Attempts == 0 {
			return nil, fmt.Errorf("dungeon retry requires a valid item cost and a positive number of retries")
		}
		compiled.DungeonRetries = d.Retry.Attempts
	}
	compiled.DungeonTargets = make([]uint32, 0, len(layout.Guards))
	if len(d.Guards) == 0 {
		for i := range layout.Guards {
			compiled.DungeonTargets = append(compiled.DungeonTargets, uint32(i+1))
		}
	} else {
		for _, key := range d.Guards {
			index := slices.Index(layout.GuardSpawnKeys, key)
			if index < 0 || slices.Contains(compiled.DungeonTargets, uint32(index+1)) {
				return nil, fmt.Errorf("unknown or repeated dungeon guard %q", key)
			}
			compiled.DungeonTargets = append(compiled.DungeonTargets, uint32(index+1))
		}
		slices.Sort(compiled.DungeonTargets)
	}
	return &compiled, nil
}

const (
	DungeonRewardDirect  = "on_clear"
	DungeonRewardStation = "station"
)

type DungeonReward struct {
	Delivery string              `json:"delivery"`
	Grant    DungeonAssets       `json:"grant"`
	Cost     *DungeonAssets      `json:"cost,omitempty"`
	Point    *DungeonRewardPoint `json:"point,omitempty"`
}

type DungeonRewardPoint struct {
	Position exploration.Point `json:"position"`
	Radius   int32             `json:"radius"`
}

type DungeonAssets struct {
	Currencies assets.WalletAmounts `json:"currencies,omitempty"`
	Item       assets.ItemStack     `json:"item,omitzero"`
}

func (d *DungeonReward) clone() *DungeonReward {
	if d == nil {
		return nil
	}
	copy := *d
	copy.Grant.Currencies = maps.Clone(d.Grant.Currencies)
	if d.Cost != nil {
		copy.Cost = &DungeonAssets{Currencies: maps.Clone(d.Cost.Currencies), Item: d.Cost.Item}
	}
	if d.Point != nil {
		point := *d.Point
		copy.Point = &point
	}
	return &copy
}

func (d DungeonReward) validate() error {
	if !assets.ValidBundle(d.Grant.Currencies, d.Grant.Item) ||
		d.Cost != nil && !assets.ValidBundle(d.Cost.Currencies, d.Cost.Item) {
		return fmt.Errorf("invalid dungeon reward or cost bundle")
	}
	switch d.Delivery {
	case DungeonRewardDirect:
		if d.Point != nil || d.Cost != nil {
			return fmt.Errorf("on-clear rewards cannot have a point or a cost")
		}
	case DungeonRewardStation:
		if d.Point == nil || d.Point.Radius < 1 || d.Point.Radius > 5_000 {
			return fmt.Errorf("a station requires a point with a radius from 1 to 5000")
		}
	default:
		return fmt.Errorf("invalid dungeon reward delivery %q", d.Delivery)
	}
	return nil
}
