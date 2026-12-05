package spatial

import "fmt"

// SimulationDefinition defines the regions the authority can keep resident.
type SimulationDefinition struct {
	Residency    ResidencyPolicy    `json:"residency"`
	Areas        []SimulationArea   `json:"areas,omitempty"`
	Regions      []SimulationRegion `json:"regions,omitempty"`
	PrewarmLinks []RegionLink       `json:"prewarm_links,omitempty"`
}

// A simulation area is a replication space in the same room.
type SimulationArea struct {
	AreaDescription
	Residency *ResidencyPolicy `json:"residency,omitempty"`
}

type SimulationRegion struct {
	ID     string  `json:"id"`
	Bounds Box     `json:"bounds"`
	Area   string  `json:"area,omitempty"`
	Guards []Guard `json:"guards,omitempty"`
}

func (s SimulationDefinition) GuardCount() int {
	count := 0
	for _, region := range s.Regions {
		count += len(region.Guards)
	}
	return count
}

func (s SimulationDefinition) validate(world Box, body Cylinder) error {
	if !s.Residency.valid(body) || len(s.Regions) > 32_768 || s.GuardCount() > 32_768 {
		return fmt.Errorf("invalid residency policy or region count")
	}
	areaBounds := make([]AreaDescription, len(s.Areas))
	for i, area := range s.Areas {
		if area.Residency != nil && !area.Residency.valid(body) {
			return fmt.Errorf("invalid residency policy for area %q", area.ID)
		}
		areaBounds[i] = area.AreaDescription
	}
	areas, err := validateAreas(world, areaBounds)
	if err != nil {
		return err
	}
	regions := make(map[string]bool, len(s.Regions))
	for _, region := range s.Regions {
		if _, known := areas[region.Area]; !known || !validSceneName(region.ID) || regions[region.ID] ||
			!region.Bounds.Valid() || !world.ContainsBox(region.Bounds) {
			return fmt.Errorf("invalid simulation region %q", region.ID)
		}
		regions[region.ID] = true
		for _, guard := range region.Guards {
			if !region.Bounds.Contains(guard.Position) || !world.ContainsBox(body.Bounds(guard.Position)) ||
				s.areaAt(guard.Position) != region.Area || guard.Health < 1 || guard.Health > 1_000_000 {
				return fmt.Errorf("invalid guard in simulation region %q", region.ID)
			}
			if attack := guard.Strike; attack != nil && (attack.Damage < 0 || attack.Damage > 1_000_000 ||
				attack.Range < 1 || attack.Range > 32_000 || attack.CooldownMS < 50 || attack.CooldownMS > 60_000) {
				return fmt.Errorf("invalid guard attack in simulation region %q", region.ID)
			}
			if aggro := guard.Aggro; aggro != nil && ((aggro.Mode != AggroProximity && aggro.Mode != AggroRetaliate) ||
				aggro.Radius < 1 || aggro.LeashRadius < aggro.Radius || aggro.LeashRadius > 64_000 ||
				aggro.MoveSpeed < 0 || aggro.MoveSpeed > 24_000) {
				return fmt.Errorf("invalid guard aggression in simulation region %q", region.ID)
			}
		}
	}
	return validateLinks(s.PrewarmLinks, areas, regions)
}

func (s SimulationDefinition) areaAt(position Point) string {
	if space := s.SpaceAt(position); space != 0 {
		return s.Areas[space-1].ID
	}
	return ""
}

func (s SimulationDefinition) SpaceAt(position Point) uint32 {
	for i, area := range s.Areas {
		if area.Bounds.ContainsHalfOpen(position) {
			return uint32(i + 1)
		}
	}
	return 0
}
