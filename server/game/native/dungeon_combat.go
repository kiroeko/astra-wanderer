//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type dungeonCombatState struct {
	Defeated   map[uint32]struct{}
	Objective  int
	PreparedAt netcode.Tick
	StartedAt  netcode.Tick
	ClearedAt  netcode.Tick
	Deadline   netcode.Tick
	Finisher   netcode.ActorID
	Phase      combat.DungeonPhase
	Reason     string
}

func validDungeonScenario(layout *exploration.Layout) bool {
	if layout == nil {
		return false
	}
	rule := layout.Dungeon
	if rule == nil {
		return true
	}
	if rule.LoadSeconds == 0 || (len(rule.Targets) == 0) == (len(rule.Interactions) == 0) {
		return false
	}
	var previous uint32
	for _, target := range rule.Targets {
		if target <= previous || int(target) > len(layout.Guards) {
			return false
		}
		previous = target
	}
	return true
}

func (state *dungeonCombatState) valid(rule *exploration.DungeonScenario, tick netcode.Tick) bool {
	if rule == nil {
		return state == nil
	}
	if state == nil || state.Defeated == nil || state.PreparedAt > tick || state.StartedAt > tick || state.ClearedAt > tick ||
		state.Objective < 0 || state.Objective > len(rule.Interactions) {
		return false
	}
	for target := range state.Defeated {
		if _, exists := slices.BinarySearch(rule.Targets, target); !exists {
			return false
		}
	}
	complete := state.complete(rule)
	switch state.Phase {
	case combat.DungeonPreparing:
		return state.StartedAt == 0 && state.ClearedAt == 0 && state.Finisher == 0 && !complete
	case combat.DungeonFighting:
		return state.PreparedAt > 0 && state.StartedAt >= state.PreparedAt && state.ClearedAt == 0 && !complete
	case combat.DungeonCleared:
		return complete && state.ClearedAt >= state.StartedAt && state.StartedAt > 0 && state.Deadline > state.ClearedAt
	case combat.DungeonFailed:
		return state.ClearedAt == 0 && state.StartedAt > 0 && state.Deadline > 0 && state.Reason != ""
	case combat.DungeonReturning:
		return state.Reason != ""
	default:
		return false
	}
}

func (state *dungeonCombatState) complete(rule *exploration.DungeonScenario) bool {
	return len(state.Defeated) == len(rule.Targets) && state.Objective == len(rule.Interactions)
}

func (state *dungeonCombatState) preparing() bool {
	return state != nil && state.Phase == combat.DungeonPreparing
}

func (state *dungeonCombatState) frozen() bool {
	return state != nil && (state.Phase == combat.DungeonPreparing || state.Phase == combat.DungeonFailed ||
		state.Phase == combat.DungeonReturning)
}

func (state *dungeonCombatState) returnNow(reason string) {
	state.Phase, state.Reason, state.Deadline = combat.DungeonReturning, reason, 0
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
	if ready != w.dungeonSeats || input.EntryDeadlineReached {
		if input.EntryDeadlineReached || input.Tick >= state.Deadline {
			state.returnNow("load_timeout")
		}
		return
	}
	state.Phase, state.StartedAt, state.Deadline = combat.DungeonFighting, input.Tick, 0
	if limit := w.layout.Dungeon.TimeLimitSeconds; limit != 0 {
		state.Deadline = input.Tick + netcode.Tick(limit)*netcode.Tick(w.rate)
	}
	w.guardsHeld = false
	for cell := range w.residency.simulated {
		w.residency.pendingGuards[cell] |= criticalGuard | ordinaryGuard
	}
}

func (w *formationExpedition) progressDungeon(tick netcode.Tick, frame *netcode.Frame) error {
	state := w.dungeon
	if state == nil {
		return nil
	}
	switch state.Phase {
	case combat.DungeonCleared, combat.DungeonFailed:
		if tick >= state.Deadline {
			reason := state.Reason
			if state.Phase == combat.DungeonCleared {
				reason = "reward_expired"
			}
			state.returnNow(reason)
		}
		return nil
	case combat.DungeonFighting:
	default:
		return nil
	}
	rule := w.layout.Dungeon
	for _, event := range frame.Events {
		if event.Kind != ArenaDefeatedEvent || event.Target < ArenaNPC {
			continue
		}
		target := uint32(event.Target-ArenaNPC) + 1
		if _, required := slices.BinarySearch(rule.Targets, target); !required {
			continue
		}
		if _, done := state.Defeated[target]; !done {
			state.Defeated[target] = struct{}{}
			state.Finisher = event.Source
		}
	}
	alive := make([]netcode.ActorID, 0, len(w.forms))
	for _, seat := range slices.Sorted(maps.Keys(w.forms)) {
		if w.livingFormation(w.forms[seat]) {
			alive = append(alive, seat)
		}
	}
	if len(alive) == 0 {
		return w.failDungeon(tick, "defeat", frame)
	}
	if state.complete(rule) {
		state.ClearedAt, state.Phase = tick, combat.DungeonCleared
		state.Deadline = tick + exploration.DungeonRewardSeconds*netcode.Tick(w.rate)
		data, err := json.Marshal(alive)
		if err != nil {
			return err
		}
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.DungeonClearedEvent, Source: state.Finisher, ServerData: data})
		return w.stopDungeonGuards(frame)
	}
	if state.Deadline != 0 && tick >= state.Deadline {
		return w.failDungeon(tick, "challenge_timeout", frame)
	}
	return nil
}

func (w *formationExpedition) failDungeon(tick netcode.Tick, reason string, frame *netcode.Frame) error {
	w.dungeon.Phase, w.dungeon.Reason = combat.DungeonFailed, reason
	w.dungeon.Deadline = tick + exploration.DungeonFailureSeconds*netcode.Tick(w.rate)
	return w.stopDungeonGuards(frame)
}

func (w *formationExpedition) stopDungeonGuards(frame *netcode.Frame) error {
	w.guardsHeld = true
	// Parking an NPC removes its pending native melee state with its body.
	if err := w.setGuardStage(&combat.GuardStage{}, w.guardStageRevision+1); err != nil {
		return err
	}
	frame.Actors = slices.DeleteFunc(frame.Actors, func(actor netcode.ActorState) bool { return actor.ID >= ArenaNPC })
	return nil
}

func (w *formationExpedition) livingFormation(form *formationSeat) bool {
	for _, slot := range form.Slots {
		fighter := form.Fighters[slot]
		if fighter.Actor == 0 {
			if fighter.Profile.Health == nil || *fighter.Profile.Health > 0 {
				return true
			}
		} else if index := slices.Index(w.players, fighter.Actor); index >= 0 && w.fighters[index].health > 0 {
			return true
		}
	}
	return false
}

func (w *formationExpedition) dungeonInteraction(payload []byte, players []netcode.PlayerInput) bool {
	state, rule := w.dungeon, w.layout.Dungeon
	if state == nil || state.Phase != combat.DungeonFighting || state.Objective >= len(rule.Interactions) {
		return false
	}
	var use combat.DungeonInteraction
	point := rule.Interactions[state.Objective]
	if json.Unmarshal(payload, &use) != nil || use.Key != point.Key ||
		!slices.ContainsFunc(players, func(p netcode.PlayerInput) bool { return p.Actor == use.Seat && p.Observing }) {
		return false
	}
	form := w.forms[use.Seat]
	if form == nil {
		return false
	}
	index := slices.Index(w.players, form.Fighters[form.Active].Actor)
	if index < 0 {
		return false
	}
	fighter := w.fighters[index]
	actor := netcode.ActorState{X: fighter.x, Z: fighter.z}
	if fighter.health <= 0 || !exploration.WithinRadius(point.Position, actor, point.Radius) ||
		!w.catalog.InteractionSegmentClear(exploration.Point{X: actor.X, Z: actor.Z}, point.Position, w.worldObjects.active) {
		return false
	}
	state.Objective++
	state.Finisher = form.Fighters[form.Active].Actor
	return true
}
