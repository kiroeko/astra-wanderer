//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type dungeonCombatState struct {
	Defeated  map[uint32]struct{}
	ClearedAt netcode.Tick
	Finisher  netcode.ActorID
	Phase     combat.DungeonPhase
	Attempt   uint32
	LastRetry string `json:",omitempty"`
}

func validDungeonTargets(layout *exploration.Layout) bool {
	if layout == nil || len(layout.DungeonTargets) == 0 && layout.DungeonRetries != 0 {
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

func (state *dungeonCombatState) valid(targets []uint32, retries uint16, tick netcode.Tick) bool {
	if len(targets) == 0 {
		return state == nil
	}
	if state == nil || state.Defeated == nil || state.ClearedAt > tick ||
		state.Attempt == 0 || state.Attempt > uint32(retries)+1 ||
		state.Attempt == 1 && state.LastRetry != "" ||
		state.Attempt > 1 && !validDungeonDecisionID(state.LastRetry) {
		return false
	}
	allDefeated := len(targets) == len(state.Defeated)
	switch state.Phase {
	case combat.DungeonCleared:
		if state.ClearedAt == 0 || !allDefeated {
			return false
		}
	case combat.DungeonFighting:
		if state.ClearedAt != 0 || allDefeated {
			return false
		}
	case combat.DungeonFailed, combat.DungeonReviving:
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

func (w *formationExpedition) progressDungeon(tick netcode.Tick, frame *netcode.Frame) {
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
	if present, alive, revival := w.dungeonRecovery(); present && !alive {
		state.Phase = combat.DungeonFailed
		if revival {
			state.Phase = combat.DungeonReviving
		}
		return
	}
	state.Phase = combat.DungeonFighting
	if len(state.Defeated) == len(targets) {
		state.ClearedAt, state.Phase = tick, combat.DungeonCleared
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.DungeonClearedEvent, Source: state.Finisher})
	}
}

func (state *dungeonCombatState) frozen() bool {
	return state != nil && state.Phase == combat.DungeonFailed
}
