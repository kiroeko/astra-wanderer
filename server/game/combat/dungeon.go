package combat

// DungeonClearedEvent is emitted once when a dungeon's configured guard
// objectives finish on the authority tick.
const DungeonClearedEvent uint32 = 65

type DungeonPhase string

const (
	DungeonPreparing        DungeonPhase = "preparing"
	DungeonFighting         DungeonPhase = "fighting"
	DungeonReviving         DungeonPhase = "reviving"
	DungeonAwaitingEntrants DungeonPhase = "awaiting_entrants"
	DungeonFailed           DungeonPhase = "failed"
	DungeonCleared          DungeonPhase = "cleared"
)

type DungeonProgress struct {
	Phase DungeonPhase `json:"phase"`
}
