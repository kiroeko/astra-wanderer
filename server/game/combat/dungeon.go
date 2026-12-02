package combat

import "github.com/kiroeko/astra-wanderer/server/platform/core/netcode"

const DungeonClearedEvent uint32 = 65
const DungeonReturningEvent uint32 = 66

const (
	DungeonInteractSignal = "dungeon-interact"
	DungeonReturnSignal   = "dungeon-return"
)

type DungeonPhase string

const (
	DungeonPreparing DungeonPhase = "preparing"
	DungeonFighting  DungeonPhase = "fighting"
	DungeonFailed    DungeonPhase = "failed"
	DungeonCleared   DungeonPhase = "cleared"
	DungeonReturning DungeonPhase = "returning"
)

type DungeonProgress struct {
	Phase        DungeonPhase    `json:"phase"`
	DeadlineTick netcode.Tick    `json:"deadline_tick,omitempty"`
	Objective    string          `json:"objective,omitempty"`
	Mechanisms   map[string]bool `json:"mechanisms,omitempty"`
	Ghost        bool            `json:"ghost,omitempty"`
	Reason       string          `json:"reason,omitempty"`
}

type DungeonInteraction struct {
	Seat   netcode.ActorID `json:"seat"`
	Key    string          `json:"key"`
	Active *bool           `json:"active,omitempty"`
}
