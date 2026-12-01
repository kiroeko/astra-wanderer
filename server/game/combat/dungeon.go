package combat

// DungeonClearedEvent is emitted once when a dungeon's configured guard
// objectives finish on the authority tick.
const DungeonClearedEvent uint32 = 65
const DungeonRetriedEvent uint32 = 66
const DungeonRetrySignal = "dungeon-apply-retry"

type DungeonPhase string

const (
	DungeonPreparing DungeonPhase = "preparing"
	DungeonFighting  DungeonPhase = "fighting"
	DungeonReviving  DungeonPhase = "reviving"
	DungeonFailed    DungeonPhase = "failed"
	DungeonCleared   DungeonPhase = "cleared"
)

type DungeonProgress struct {
	Attempt uint32       `json:"attempt"`
	Phase   DungeonPhase `json:"phase"`
}

type DungeonRetryDecision struct {
	Attempt uint32 `json:"attempt"`
	ID      string `json:"id"`
}
