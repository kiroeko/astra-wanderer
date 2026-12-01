package game

import (
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// DungeonRule describes a disposable combat activity. Entrances belong to
// permanent maps, while the challenge uses its own independent map layout.
type DungeonRule struct {
	Entrances []DungeonEntrance `json:"entrances,omitempty"`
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
	return &DungeonRule{Entrances: slices.Clone(d.Entrances)}
}

func (d DungeonRule) Entrance(key string) (DungeonEntrance, bool) {
	for _, entrance := range d.Entrances {
		if entrance.Key == key {
			return entrance, true
		}
	}
	return DungeonEntrance{}, false
}

func (d DungeonRule) Validate(layout *exploration.Layout, start PlayerStart, maps map[string]*exploration.Layout) error {
	if layout == nil || layout.Spatial != nil || layout.Parent != "" || layout.Home || len(layout.Guards) == 0 ||
		layout.Drop != nil || len(layout.CriticalEncounters) != 0 || len(layout.CollectionNodes) != 0 ||
		len(layout.WorldObjects) != 0 || len(layout.RevivalPoints) != 0 || layout.OrdinaryGuardRespawnSeconds != 0 {
		return fmt.Errorf("a dungeon requires an independent combat map without open-world rewards or objects")
	}
	used := make(map[string]bool, len(d.Entrances))
	for _, entrance := range d.Entrances {
		source := maps[entrance.Map]
		if !keys.Valid(entrance.Key, 48) || used[entrance.Key] || source == nil || source.Spatial != nil ||
			entrance.Radius < 1 || entrance.Radius > 5_000 || !source.Walkable(entrance.Position) {
			return fmt.Errorf("invalid dungeon entrance %q on map %q", entrance.Key, entrance.Map)
		}
		used[entrance.Key] = true
		root := source.Key
		if source.Parent != "" {
			root = source.Parent
		}
		if policy, exists := start.WorldPolicy(root); !exists || policy.Lifetime != WorldPermanent {
			return fmt.Errorf("dungeon entrance %q requires a permanent source map", entrance.Key)
		}
	}
	return nil
}
