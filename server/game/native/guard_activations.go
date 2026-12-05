//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// guardActivations holds only blocked or scheduled spawns. It is idle between
// deadlines, and the checkpoint contains enough data to resume each timer.
type guardActivations struct {
	Pending map[uint32]netcode.Tick
	next    netcode.Tick
}

func newGuardActivations(layout *exploration.Layout) guardActivations {
	var state guardActivations
	if !layout.HasGuardActivations() {
		return state
	}
	state.Pending = make(map[uint32]netcode.Tick)
	for i := 1; i <= layout.DungeonGuardCount(); i++ {
		if layout.GuardSpawnRule(uint32(i)).NeedsActivation() {
			state.Pending[uint32(i)] = ^netcode.Tick(0)
		}
	}
	return state
}

func (state *guardActivations) allows(spawn uint32) bool {
	return state.Pending[spawn] == 0
}

func (state *guardActivations) schedule(gate exploration.GuardCooldown, now netcode.Tick, rate uint32) {
	if state.Pending[gate.Spawn] != ^netcode.Tick(0) {
		return
	}
	delay := (uint64(*gate.Activation)*uint64(rate) + 999) / 1_000
	due := now + netcode.Tick(delay)
	state.Pending[gate.Spawn] = due
	if state.next == 0 || due < state.next {
		state.next = due
	}
}

func (state *guardActivations) advance(tick netcode.Tick, awake func(uint32)) {
	if state.next == 0 || tick < state.next {
		return
	}
	state.next = 0
	for spawn, due := range state.Pending {
		if due <= tick {
			delete(state.Pending, spawn)
			if awake != nil {
				awake(spawn)
			}
		} else if due != ^netcode.Tick(0) && (state.next == 0 || due < state.next) {
			state.next = due
		}
	}
}

func (state *guardActivations) restore(layout *exploration.Layout, tick netcode.Tick, rate uint32) error {
	for spawn, due := range state.Pending {
		rule := layout.GuardSpawnRule(spawn)
		if !rule.NeedsActivation() || due <= tick ||
			due != ^netcode.Tick(0) && due-tick > netcode.Tick(rule.InitialDelaySeconds)*netcode.Tick(rate) {
			return fmt.Errorf("invalid activation for guard spawn %d", spawn)
		}
		if due != ^netcode.Tick(0) && (state.next == 0 || due < state.next) {
			state.next = due
		}
	}
	return nil
}
