package combat

import "github.com/kiroeko/astra-wanderer/server/platform/core/netcode"

const ActivitySignal = "player-activity"
const ReviveInPlaceSignal = "player-revive-in-place"

type ActivityBounds struct {
	Min  SpawnPosition `json:"min"`
	Max  SpawnPosition `json:"max"`
	MinY int32         `json:"min_y,omitempty"`
	MaxY int32         `json:"max_y,omitempty"`
}

func (b ActivityBounds) Valid() bool {
	const limit = 1_000_000
	return b.Min.X >= -limit && b.Max.X <= limit && b.Min.Z >= -limit && b.Max.Z <= limit &&
		b.Min.X < b.Max.X && b.Min.Z < b.Max.Z &&
		(!b.UsesHeight() || b.MinY >= -limit && b.MaxY <= limit && b.MinY < b.MaxY)
}

func (b ActivityBounds) UsesHeight() bool { return b.MinY != 0 || b.MaxY != 0 }

func (b ActivityBounds) ContainsPosition(x, y, z int32) bool {
	return b.Contains(x, z) && (!b.UsesHeight() || y >= b.MinY && y <= b.MaxY)
}

func (b ActivityBounds) Contains(x, z int32) bool {
	return x >= b.Min.X && x <= b.Max.X && z >= b.Min.Z && z <= b.Max.Z
}

type ActivityPolicy struct {
	Revision            uint64          `json:"revision"`
	Bounds              *ActivityBounds `json:"bounds,omitempty"`
	LockCharacterSwitch bool            `json:"lock_character_switch,omitempty"`
	GuardStage          *GuardStage     `json:"guard_stage,omitempty"`
}

// GuardStage names the stable spawn IDs enabled in the current private quest
// room. A present stage with no spawns is a room without active guards.
type GuardStage struct {
	Enabled []byte `json:"enabled"`
}

func (stage GuardStage) Valid() bool {
	return len(stage.Enabled) <= netcode.MaxRoomSignalBytes/2 && (len(stage.Enabled) == 0 || stage.Enabled[len(stage.Enabled)-1] != 0)
}

func (stage *GuardStage) ValidFor(count int) bool {
	if stage == nil {
		return true
	}
	if !stage.Valid() || len(stage.Enabled) > (count+7)/8 {
		return false
	}
	for id := count + 1; id <= len(stage.Enabled)*8; id++ {
		if stage.Allows(uint32(id)) {
			return false
		}
	}
	return true
}

func (stage GuardStage) Allows(spawn uint32) bool {
	index := spawn - 1
	return uint64(index/8) < uint64(len(stage.Enabled)) && stage.Enabled[index/8]&(1<<(index%8)) != 0
}

type ActivityUpdate struct {
	Seat    netcode.ActorID          `json:"seat"`
	Policy  ActivityPolicy           `json:"policy"`
	Landing *netcode.SpatialPosition `json:"landing,omitempty"`
}

const RelocatePlayerSignal = "relocate-player"

type PlayerRelocation struct {
	Actor    netcode.ActorID         `json:"actor"`
	Revision uint32                  `json:"revision"`
	Position netcode.SpatialPosition `json:"position"`
}

type ReviveInPlace struct {
	Actor    netcode.ActorID          `json:"actor"`
	Revision uint32                   `json:"revision"`
	Beacon   string                   `json:"beacon,omitempty"`
	Accident string                   `json:"accident,omitempty"`
	Landing  *netcode.SpatialPosition `json:"landing,omitempty"`
}

func AccidentRecoveryHealth(maximum int32) int32 { return max(1, (maximum+4)/5) }
