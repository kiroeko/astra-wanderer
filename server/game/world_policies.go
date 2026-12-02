package game

import (
	"fmt"
	"maps"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
)

const (
	WorldPermanent = "permanent"
	WorldTemporary = "temporary"
)

// WorldPolicy sets the lifespan independently of the decision to keep changes
// to the map. A room is a runtime mount of that world.
type WorldPolicy struct {
	RecordChanges bool   `json:"record_changes"`
	Lifetime      string `json:"lifetime"`
}

func (p WorldPolicy) UsesSavedWorld() bool { return p.RecordChanges || p.Lifetime == WorldPermanent }

func (p WorldPolicy) EndsWhenVacant() bool { return p.Lifetime == WorldTemporary && !p.RecordChanges }

// WithWorldPolicies owns a frozen copy of the world definitions and validates
// their map and quest relationships before any host starts.
func (start PlayerStart) WithWorldPolicies(policies map[string]WorldPolicy, layouts map[string]*exploration.Layout,
	knownModes map[string]bool) (PlayerStart, error) {
	start.worldPolicies = maps.Clone(policies)
	start.homeParents = make(map[string]string)
	for key, layout := range layouts {
		if layout.Home {
			start.homeParents[key] = layout.Parent
		}
	}
	if start.worldPolicies == nil {
		start.worldPolicies = make(map[string]WorldPolicy)
	}
	if _, exists := start.worldPolicies[start.mode]; !exists {
		start.worldPolicies[start.mode] = WorldPolicy{RecordChanges: true, Lifetime: WorldPermanent}
	}
	questWorlds := make(map[string]bool)
	for _, quest := range start.quests {
		if quest.RoomVariant != "" {
			questWorlds[quest.RoomVariant] = true
			if _, exists := start.worldPolicies[quest.RoomVariant]; !exists {
				start.worldPolicies[quest.RoomVariant] = WorldPolicy{Lifetime: WorldTemporary}
			}
		}
	}
	for mode, policy := range start.worldPolicies {
		if !knownModes[mode] || policy.Lifetime != WorldPermanent && policy.Lifetime != WorldTemporary {
			return PlayerStart{}, fmt.Errorf("invalid world policy for %q", mode)
		}
		layout := layouts[mode]
		if layout != nil && layout.Parent != "" {
			return PlayerStart{}, fmt.Errorf("map %q inherits the world policy of %q", mode, layout.Parent)
		}
		if policy.UsesSavedWorld() && layout == nil {
			return PlayerStart{}, fmt.Errorf("world %q requires a map with personal world support", mode)
		}
		if policy.RecordChanges && policy.Lifetime == WorldTemporary && layout != nil && layout.Spatial != nil {
			return PlayerStart{}, fmt.Errorf("saved spatial map %q requires a permanent world", mode)
		}
		if mode == start.mode && policy.Lifetime != WorldPermanent || questWorlds[mode] && policy.Lifetime != WorldTemporary ||
			policy.RecordChanges && policy.Lifetime == WorldTemporary && !questWorlds[mode] {
			return PlayerStart{}, fmt.Errorf("world %q has an incompatible lifetime for its gameplay", mode)
		}
		if !policy.RecordChanges {
			for _, candidate := range layouts {
				if candidate.Parent == mode && policy.EndsWhenVacant() {
					return PlayerStart{}, fmt.Errorf("disposable world %q requires a single map", mode)
				}
				if policy.UsesSavedWorld() && (candidate.Key == mode || candidate.Parent == mode) && (len(candidate.WorldObjects) > 0 ||
					len(candidate.CollectionNodes) > 0 || len(candidate.CriticalEncounters) > 0 || candidate.Furnishing != nil) {
					return PlayerStart{}, fmt.Errorf("world %q contains persistent changes on map %q", mode, candidate.Key)
				}
			}
		}
	}
	if err := start.validateQuestWorldUnlocks(layouts); err != nil {
		return PlayerStart{}, err
	}
	return start, nil
}

func (start PlayerStart) WorldPolicy(mode string) (WorldPolicy, bool) {
	policy, found := start.worldPolicies[mode]
	return policy, found
}
