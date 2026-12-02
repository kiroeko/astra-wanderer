//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type dungeonCombatState struct {
	Defeated   map[uint32]struct{}
	PreparedAt netcode.Tick
	ClearedAt  netcode.Tick
	Finisher   netcode.ActorID
	Phase      combat.DungeonPhase
	Entered    int
}

func validDungeonTargets(layout *exploration.Layout) bool {
	if layout == nil {
		return false
	}
	var previous uint32
	for _, target := range layout.DungeonTargets {
		if target <= previous || int(target) > len(layout.Guards) {
			return false
		}
		previous = target
	}
	return true
}

func (state *dungeonCombatState) valid(targets []uint32, seats int, tick netcode.Tick) bool {
	if len(targets) == 0 {
		return state == nil
	}
	if state == nil || state.Defeated == nil || state.ClearedAt > tick || state.PreparedAt > tick ||
		state.Entered < 0 || state.Entered > seats || !state.preparing() && (state.PreparedAt == 0 || state.Entered == 0) {
		return false
	}
	allDefeated := len(targets) == len(state.Defeated)
	switch state.Phase {
	case combat.DungeonPreparing:
		if state.ClearedAt != 0 || state.Finisher != 0 || len(state.Defeated) != 0 {
			return false
		}
	case combat.DungeonCleared:
		if state.ClearedAt <= state.PreparedAt || !allDefeated {
			return false
		}
	case combat.DungeonFighting:
		if state.ClearedAt != 0 || allDefeated {
			return false
		}
	case combat.DungeonFailed, combat.DungeonAwaitingEntrants:
		if state.ClearedAt != 0 {
			return false
		}
	default:
		return false
	}
	for target := range state.Defeated {
		if _, exists := slices.BinarySearch(targets, target); !exists {
			return false
		}
	}
	return true
}

func (state *dungeonCombatState) preparing() bool {
	return state != nil && state.Phase == combat.DungeonPreparing
}

func (w *formationExpedition) prepareDungeon(input netcode.TickInput) {
	state := w.dungeon
	if !state.preparing() {
		return
	}
	ready := 0
	for _, player := range input.Players {
		if !player.Observing || w.forms[player.Actor] == nil {
			continue
		}
		if state.PreparedAt == 0 {
			state.PreparedAt = input.Tick
		}
		if player.ObservedSnapshot >= state.PreparedAt {
			ready++
		}
	}
	if ready == 0 {
		return
	}
	// Give all selected seats time to finish their first connection.
	entryGrace := netcode.Tick(netcode.DefaultReservationTTL / time.Second * time.Duration(w.rate))
	if ready < w.dungeonSeats && input.Tick-state.PreparedAt < entryGrace {
		return
	}
	state.Phase = combat.DungeonFighting
	w.guardsHeld = false
	for cell := range w.residency.simulated {
		w.residency.pendingGuards[cell] |= criticalGuard | ordinaryGuard
	}
}

func (w *formationExpedition) progressDungeon(tick netcode.Tick, admissionsPending bool, frame *netcode.Frame) {
	state := w.dungeon
	if state == nil || state.frozen() || state.Phase == combat.DungeonCleared {
		return
	}
	targets := w.layout.DungeonTargets
	for _, event := range frame.Events {
		if event.Kind != ArenaDefeatedEvent || event.Target < ArenaNPC {
			continue
		}
		target := uint32(event.Target-ArenaNPC) + 1
		if _, required := slices.BinarySearch(targets, target); !required {
			continue
		}
		if _, done := state.Defeated[target]; !done {
			state.Defeated[target] = struct{}{}
			state.Finisher = event.Source
		}
	}
	if !w.hasLivingDungeonFighter() {
		if admissionsPending && state.Entered < w.dungeonSeats {
			state.Phase = combat.DungeonAwaitingEntrants
		} else {
			state.Phase = combat.DungeonFailed
		}
		return
	}
	state.Phase = combat.DungeonFighting
	if len(state.Defeated) == len(targets) {
		state.ClearedAt, state.Phase = tick, combat.DungeonCleared
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.DungeonClearedEvent, Source: state.Finisher})
	}
}

func (w *formationExpedition) hasLivingDungeonFighter() bool {
	for index, actor := range w.players {
		if actor != 0 && w.fighters[index].health > 0 {
			return true
		}
	}
	// A surviving reserve can take control on the next tick.
	for _, form := range w.forms {
		for _, slot := range form.Slots {
			fighter := form.Fighters[slot]
			if fighter.Actor == 0 && (fighter.Profile.Health == nil || *fighter.Profile.Health > 0) {
				return true
			}
		}
	}
	return false
}

func (state *dungeonCombatState) frozen() bool {
	return state.preparing() || state != nil && state.Phase == combat.DungeonFailed
}
