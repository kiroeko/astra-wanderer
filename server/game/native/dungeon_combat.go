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

func (state *dungeonCombatState) valid(targets []uint32, tick netcode.Tick) bool {
	if len(targets) == 0 {
		return state == nil
	}
	if state == nil || state.Defeated == nil || state.ClearedAt > tick ||
		(state.ClearedAt != 0) != (len(targets) == len(state.Defeated)) {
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
	if state == nil || state.ClearedAt != 0 {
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
		state.Defeated[target] = struct{}{}
		if len(state.Defeated) == len(targets) {
			state.ClearedAt = tick
			frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.DungeonClearedEvent, Source: event.Source})
			return
		}
	}
}
