package exploration

const (
	DefaultDungeonLoadSeconds = 180
	DungeonRewardSeconds      = 180
	DungeonFailureSeconds     = 10
)

// DungeonScenario is the compiled, replayable part of a dungeon definition.
type DungeonScenario struct {
	Targets            []uint32             `json:"targets,omitempty"`
	Interactions       []DungeonInteraction `json:"interactions,omitempty"`
	StreamMap          bool                 `json:"stream_map,omitempty"`
	LoadSeconds        uint32               `json:"load_seconds"`
	TimeLimitSeconds   uint32               `json:"time_limit_seconds,omitempty"`
	GuardHealthPercent uint32               `json:"guard_health_percent,omitempty"`
	GuardDamagePercent uint32               `json:"guard_damage_percent,omitempty"`
}

type DungeonInteraction struct {
	Key      string `json:"key"`
	Position Point  `json:"position"`
	Radius   int32  `json:"radius"`
}
