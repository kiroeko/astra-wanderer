package exploration

import (
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
)

const (
	DefaultDungeonLoadSeconds = 180
	DungeonRewardSeconds      = 180
	DungeonFailureSeconds     = 10
)

// DungeonScenario is the compiled, replayable part of a dungeon definition.
type DungeonScenario struct {
	Targets            []uint32                            `json:"targets,omitempty"`
	Interactions       []DungeonInteraction                `json:"interactions,omitempty"`
	Mechanisms         []DungeonMechanism                  `json:"mechanisms,omitempty"`
	GuardProfiles      map[uint32]combat.FighterAttributes `json:"guard_profiles,omitempty"`
	StreamMap          bool                                `json:"stream_map,omitempty"`
	Quest              bool                                `json:"quest,omitempty"`
	LoadSeconds        uint32                              `json:"load_seconds"`
	TimeLimitSeconds   uint32                              `json:"time_limit_seconds,omitempty"`
	GuardHealthPercent uint32                              `json:"guard_health_percent,omitempty"`
	GuardDamagePercent uint32                              `json:"guard_damage_percent,omitempty"`
}

type DungeonInteraction struct {
	Key          string        `json:"key"`
	Position     spatial.Point `json:"position"`
	Radius       int32         `json:"radius"`
	SwitchToSlot uint8         `json:"switch_to_slot,omitempty"`
}

// DungeonMechanism is a switch local to one run. A nil target means active.
type DungeonMechanism struct {
	DungeonInteraction
	StartsActive bool  `json:"starts_active,omitempty"`
	TargetActive *bool `json:"target_active,omitempty"`
}

func (m DungeonMechanism) Satisfied(active bool) bool {
	return active == (m.TargetActive == nil || *m.TargetActive)
}

func (m Layout) DungeonSpawn() spatial.Point {
	if m.Spatial != nil {
		return m.Spatial.Camp
	}
	return spatial.Point{X: m.Camp.X, Z: m.Camp.Z}
}

func (m Layout) ValidDungeonPosition(point spatial.Point) bool {
	if m.Spatial != nil {
		return m.Spatial.ValidPosition(point)
	}
	return point.Y == 0 && m.Walkable(Point{X: point.X, Z: point.Z})
}

func (m Layout) DungeonGuardCount() int {
	if m.Spatial != nil {
		return m.Spatial.Simulation.GuardCount()
	}
	return len(m.Guards)
}

func (m Layout) DungeonGuardKeys() []string {
	names := make([]string, m.DungeonGuardCount())
	if m.Spatial == nil {
		copy(names, m.GuardSpawnKeys)
		return names
	}
	i := 0
	for _, region := range m.Spatial.Simulation.Regions {
		for _, guard := range region.Guards {
			names[i] = guard.Key
			i++
		}
	}
	return names
}
