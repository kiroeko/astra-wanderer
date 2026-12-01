package combat

import "github.com/kiroeko/astra-wanderer/server/platform/core/netcode"

const ActivitySignal = "player-activity"
const ReviveInPlaceSignal = "player-revive-in-place"

type ActivityBounds struct {
	Min SpawnPosition `json:"min"`
	Max SpawnPosition `json:"max"`
}

func (b ActivityBounds) Valid() bool {
	const limit = 1_000_000
	return b.Min.X >= -limit && b.Max.X <= limit && b.Min.Z >= -limit && b.Max.Z <= limit &&
		b.Min.X < b.Max.X && b.Min.Z < b.Max.Z
}

func (b ActivityBounds) Contains(x, z int32) bool {
	return x >= b.Min.X && x <= b.Max.X && z >= b.Min.Z && z <= b.Max.Z
}

type ActivityPolicy struct {
	Revision            uint64          `json:"revision"`
	Bounds              *ActivityBounds `json:"bounds,omitempty"`
	LockCharacterSwitch bool            `json:"lock_character_switch,omitempty"`
}

type ActivityUpdate struct {
	Actor  netcode.ActorID `json:"actor"`
	Policy ActivityPolicy  `json:"policy"`
}

type ReviveInPlace struct {
	Actor    netcode.ActorID `json:"actor"`
	Revision uint32          `json:"revision"`
}
