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
	start.homes = make(map[string]bool)
	if start.worldPolicies == nil {
		start.worldPolicies = make(map[string]WorldPolicy)
	}
	if _, exists := start.worldPolicies[start.mode]; !exists {
		start.worldPolicies[start.mode] = WorldPolicy{RecordChanges: true, Lifetime: WorldPermanent}
	}
	for key, layout := range layouts {
		if layout.Home {
			start.homes[key] = true
			if _, configured := start.worldPolicies[key]; !configured {
				start.worldPolicies[key] = WorldPolicy{RecordChanges: true, Lifetime: WorldPermanent}
			}
		}
	}
	questWorlds := make(map[string]bool)
	savedQuestWorlds := make(map[string]bool)
	for _, quest := range start.quests {
		if quest.RoomVariant != "" {
			questWorlds[quest.RoomVariant] = true
			saved := quest.Kind == "main" || quest.Dungeon != nil
			savedQuestWorlds[quest.RoomVariant] = saved
			if _, exists := start.worldPolicies[quest.RoomVariant]; !exists {
				start.worldPolicies[quest.RoomVariant] = WorldPolicy{Lifetime: WorldTemporary, RecordChanges: saved}
			}
		}
	}
	for mode, policy := range start.worldPolicies {
		if !knownModes[mode] || policy.Lifetime != WorldPermanent && policy.Lifetime != WorldTemporary {
			return PlayerStart{}, fmt.Errorf("invalid world policy for %q", mode)
		}
		layout := layouts[mode]
		if start.homes[mode] && (!policy.RecordChanges || policy.Lifetime != WorldPermanent) {
			return PlayerStart{}, fmt.Errorf("home %q requires a permanent saved world", mode)
		}
		if layout != nil && layout.Parent != "" {
			return PlayerStart{}, fmt.Errorf("map %q inherits the world policy of %q", mode, layout.Parent)
		}
		if policy.UsesSavedWorld() && layout == nil {
			return PlayerStart{}, fmt.Errorf("world %q requires a map with personal world support", mode)
		}
		if mode == start.mode && policy.Lifetime != WorldPermanent || questWorlds[mode] && policy.Lifetime != WorldTemporary ||
			savedQuestWorlds[mode] && !policy.RecordChanges ||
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
	rootOf := func(mode string) string {
		if parent := layouts[mode].Parent; parent != "" {
			return parent
		}
		return mode
	}
	for _, quest := range start.quests {
		if landing := quest.CompletionReturn; landing != nil && start.worldPolicies[rootOf(landing.Mode)].Lifetime != WorldPermanent {
			return PlayerStart{}, fmt.Errorf("quest %q must return to a permanent world", quest.Key)
		}
		if quest.Kind != "main" || quest.Required {
			continue
		}
		root := rootOf(quest.Entry.Location.Mode)
		if start.worldPolicies[root].Lifetime != WorldPermanent {
			return PlayerStart{}, fmt.Errorf("main quest %q must enter in a permanent world", quest.Key)
		}
		for _, step := range quest.Steps {
			if step.Mode != quest.RoomVariant && rootOf(step.Mode) != root {
				return PlayerStart{}, fmt.Errorf("main quest %q step %q must use the same permanent world or its quest map", quest.Key, step.Key)
			}
		}
	}
	return start, nil
}

func (start PlayerStart) WorldPolicy(mode string) (WorldPolicy, bool) {
	policy, found := start.worldPolicies[mode]
	return policy, found
}
