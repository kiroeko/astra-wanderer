package backend

import (
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// AuthorityEpoch identifies this room's logical authority timeline.
func (m MemberRoom) AuthorityEpoch() uint64 {
	if m.room == nil {
		return 0
	}
	return m.room.Epoch()
}

// ModeTickRate reads the configured authority tick rate of a room mode.
func (r *Rooms) ModeTickRate(mode string) uint32 { return r.modes[mode].Options.Config.TicksPerSecond }

// CompletedActors reads both actors from the same committed authority frame.
// Call it from WithMember while the managed seat is still bound to this room.
func (m MemberRoom) CompletedActors(other netcode.ActorID) (netcode.Tick, netcode.ActorState, netcode.ActorState, bool) {
	if m.room == nil || !m.HasActor || other == m.Actor.ID {
		return 0, netcode.ActorState{}, netcode.ActorState{}, false
	}
	tick, actors := m.room.State()
	local := slices.IndexFunc(actors, func(actor netcode.ActorState) bool { return actor.ID == m.Actor.ID })
	target := slices.IndexFunc(actors, func(actor netcode.ActorState) bool { return actor.ID == other })
	if local < 0 || target < 0 {
		return tick, netcode.ActorState{}, netcode.ActorState{}, false
	}
	return tick, actors[local], actors[target], true
}
