//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type dungeonCombatState struct {
	Defeated   map[uint32]struct{}
	Mechanisms map[string]bool `json:",omitempty"`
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
	if rule.LoadSeconds == 0 || len(rule.Targets)+len(rule.Interactions)+len(rule.Mechanisms) == 0 ||
		len(rule.Targets) != 0 && len(rule.Interactions)+len(rule.Mechanisms) != 0 ||
		len(rule.Interactions) != 0 && len(rule.Mechanisms) != 0 {
		return false
	}
	if slices.ContainsFunc(rule.Interactions, func(item exploration.DungeonInteraction) bool { return item.SwitchToSlot > combat.FormationSize }) ||
		slices.ContainsFunc(rule.Mechanisms, func(item exploration.DungeonMechanism) bool { return item.SwitchToSlot > combat.FormationSize }) {
		return false
	}
	count := layout.DungeonGuardCount()
	var previous uint32
	for _, target := range rule.Targets {
		if target <= previous || int(target) > count {
			return false
		}
		previous = target
	}
	for id, profile := range rule.GuardProfiles {
		fighter := combat.PlayerProfile{Attributes: profile}
		if id == 0 || int(id) > count || fighter.Validate() != nil || layout.Spatial != nil && profile.MoveSpeed != nil {
			return false
		}
	}
	return true
}

func newDungeonCombat(rule *exploration.DungeonScenario, rate uint32) *dungeonCombatState {
	if rule == nil {
		return nil
	}
	state := &dungeonCombatState{Defeated: make(map[uint32]struct{}), Phase: combat.DungeonPreparing,
		Deadline: netcode.Tick(rule.LoadSeconds) * netcode.Tick(rate)}
	if len(rule.Mechanisms) != 0 {
		state.Mechanisms = make(map[string]bool, len(rule.Mechanisms))
		for _, mechanism := range rule.Mechanisms {
			state.Mechanisms[mechanism.Key] = mechanism.StartsActive
		}
	}
	return state
}

func (state *dungeonCombatState) valid(rule *exploration.DungeonScenario, tick netcode.Tick) bool {
	if rule == nil {
		return state == nil
	}
	if state == nil || state.Defeated == nil || state.PreparedAt > tick || state.StartedAt > tick || state.ClearedAt > tick ||
		state.Objective < 0 || state.Objective > len(rule.Interactions) || len(state.Mechanisms) != len(rule.Mechanisms) {
		return false
	}
	for _, mechanism := range rule.Mechanisms {
		if _, present := state.Mechanisms[mechanism.Key]; !present {
			return false
		}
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
		return complete && state.ClearedAt >= state.StartedAt && state.StartedAt > 0 && state.Deadline == 0
	case combat.DungeonFailed:
		return state.ClearedAt == 0 && state.StartedAt > 0 && state.Deadline > 0 && state.Reason != ""
	case combat.DungeonReturning:
		return state.Reason != ""
	default:
		return false
	}
}

func (state *dungeonCombatState) complete(rule *exploration.DungeonScenario) bool {
	return len(state.Defeated) == len(rule.Targets) && state.Objective == len(rule.Interactions) &&
		!slices.ContainsFunc(rule.Mechanisms, func(mechanism exploration.DungeonMechanism) bool {
			return !mechanism.Satisfied(state.Mechanisms[mechanism.Key])
		})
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

func (state *dungeonCombatState) mayReturn(reason string) bool {
	if state == nil {
		return false
	}
	switch reason {
	case "activity_closed":
		return true
	case "owner_left":
		return state.Phase == combat.DungeonFighting || state.preparing()
	case "reward_expired":
		return state.Phase == combat.DungeonCleared
	}
	return false
}

func (w *formationExpedition) prepareDungeon(input netcode.TickInput) {
	if !w.dungeon.prepare(w.layout.Dungeon, input, w.dungeonSeats, w.rate,
		func(actor netcode.ActorID) bool { return w.forms[actor] != nil }) {
		return
	}
	w.guardsHeld = false
	for cell := range w.residency.simulated {
		w.residency.pendingGuards[cell] |= criticalGuard | ordinaryGuard
	}
}

func (state *dungeonCombatState) prepare(rule *exploration.DungeonScenario, input netcode.TickInput, seats int, rate uint32,
	present func(netcode.ActorID) bool) bool {
	if !state.preparing() {
		return false
	}
	ready := 0
	for _, player := range input.Players {
		if !player.Observing || !present(player.Actor) {
			continue
		}
		if state.PreparedAt == 0 {
			state.PreparedAt = input.Tick
		}
		if player.ObservedSnapshot >= state.PreparedAt {
			ready++
		}
	}
	if ready != seats || input.EntryDeadlineReached {
		if input.EntryDeadlineReached || input.Tick >= state.Deadline {
			state.returnNow("load_timeout")
		}
		return false
	}
	state.Phase, state.StartedAt, state.Deadline = combat.DungeonFighting, input.Tick, 0
	if limit := rule.TimeLimitSeconds; limit != 0 {
		state.Deadline = input.Tick + netcode.Tick(limit)*netcode.Tick(rate)
	}
	return true
}

func (w *formationExpedition) progressDungeon(tick netcode.Tick, frame *netcode.Frame) error {
	state := w.dungeon
	if state == nil {
		return nil
	}
	rule := w.layout.Dungeon
	var alive []netcode.ActorID
	if state.Phase == combat.DungeonFighting {
		for _, event := range frame.Events {
			if event.Kind == ArenaDefeatedEvent && event.Target >= ArenaNPC {
				state.recordDefeat(rule, uint32(event.Target-ArenaNPC)+1, event.Source)
			}
		}
		for _, seat := range slices.Sorted(maps.Keys(w.forms)) {
			if w.livingFormation(w.forms[seat]) {
				alive = append(alive, seat)
			}
		}
	}
	stop, err := state.progress(rule, tick, w.rate, alive, frame)
	if err != nil || !stop {
		return err
	}
	return w.stopDungeonGuards(frame)
}

func (state *dungeonCombatState) recordDefeat(rule *exploration.DungeonScenario, id uint32, source netcode.ActorID) {
	if state == nil || state.Phase != combat.DungeonFighting {
		return
	}
	if _, required := slices.BinarySearch(rule.Targets, id); !required {
		return
	}
	if _, done := state.Defeated[id]; !done {
		state.Defeated[id] = struct{}{}
		state.Finisher = source
	}
}

func (state *dungeonCombatState) progress(rule *exploration.DungeonScenario, tick netcode.Tick, rate uint32,
	alive []netcode.ActorID, frame *netcode.Frame) (bool, error) {
	switch state.Phase {
	case combat.DungeonFailed:
		if tick >= state.Deadline {
			state.returnNow(state.Reason)
		}
		return false, nil
	case combat.DungeonFighting:
	default:
		return false, nil
	}
	if len(alive) != 0 && state.complete(rule) {
		state.ClearedAt, state.Phase = tick, combat.DungeonCleared
		state.Deadline = 0
		data, err := json.Marshal(alive)
		if err != nil {
			return false, err
		}
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.DungeonClearedEvent, Source: state.Finisher, ServerData: data})
		return true, nil
	}
	reason := ""
	if len(alive) == 0 && !rule.Quest {
		reason = "defeat"
	} else if state.Deadline != 0 && tick >= state.Deadline {
		reason = "challenge_timeout"
	}
	if reason != "" {
		state.Phase, state.Reason = combat.DungeonFailed, reason
		state.Deadline = tick + exploration.DungeonFailureSeconds*netcode.Tick(rate)
		return true, nil
	}
	return false, nil
}

func (state *dungeonCombatState) view(rule *exploration.DungeonScenario, ghost bool) *combat.DungeonProgress {
	if state == nil {
		return nil
	}
	progress := &combat.DungeonProgress{Phase: state.Phase, DeadlineTick: state.Deadline,
		Ghost: ghost, Reason: state.Reason, Mechanisms: state.Mechanisms}
	if state.Phase == combat.DungeonFighting && state.Objective < len(rule.Interactions) {
		progress.Objective = rule.Interactions[state.Objective].Key
	}
	return progress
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

func (w *formationExpedition) dungeonInteraction(payload []byte, players []netcode.PlayerInput, translated *netcode.TickInput) (bool, error) {
	var use combat.DungeonInteraction
	if !readDungeonInteraction(payload, players, &use) {
		return false, nil
	}
	form := w.forms[use.Seat]
	if form == nil {
		return false, nil
	}
	index := slices.Index(w.players, form.Fighters[form.Active].Actor)
	if index < 0 {
		return false, nil
	}
	fighter := w.fighters[index]
	actor := netcode.ActorState{X: fighter.x, Z: fighter.z}
	reach := func(point spatial.Point, radius int32) bool {
		planar := exploration.Point{X: point.X, Z: point.Z}
		return fighter.health > 0 && exploration.WithinRadius(planar, actor, radius) &&
			w.catalog.InteractionSegmentClear(exploration.Point{X: actor.X, Z: actor.Z}, planar, w.worldObjects.active)
	}
	var switchErr error
	switchSlot := func(slot int) bool {
		if slot >= len(form.Slots) {
			return false
		}
		if id := form.Slots[slot]; id == form.Active {
			return true
		}
		var applied bool
		applied, switchErr = w.switchBody(translated, form, form.Slots[slot])
		return applied
	}
	applied := w.dungeon.interact(w.layout.Dungeon, use, form.Fighters[form.Active].Actor, reach, switchSlot)
	return applied, switchErr
}

func readDungeonInteraction(payload []byte, players []netcode.PlayerInput, use *combat.DungeonInteraction) bool {
	return json.Unmarshal(payload, use) == nil &&
		slices.ContainsFunc(players, func(p netcode.PlayerInput) bool { return p.Actor == use.Seat && p.Observing })
}

func (state *dungeonCombatState) interact(rule *exploration.DungeonScenario, use combat.DungeonInteraction,
	fighter netcode.ActorID, reachable func(spatial.Point, int32) bool, switchSlot func(int) bool) bool {
	if state == nil || state.Phase != combat.DungeonFighting {
		return false
	}
	apply := func(point exploration.DungeonInteraction) bool {
		return reachable(point.Position, point.Radius) &&
			(point.SwitchToSlot == 0 || switchSlot(int(point.SwitchToSlot)-1))
	}
	if len(rule.Mechanisms) != 0 {
		index := slices.IndexFunc(rule.Mechanisms, func(item exploration.DungeonMechanism) bool { return item.Key == use.Key })
		if index < 0 {
			return false
		}
		mechanism := rule.Mechanisms[index]
		if !apply(mechanism.DungeonInteraction) {
			return false
		}
		state.Mechanisms[mechanism.Key] = use.Active == nil || *use.Active
	} else {
		if state.Objective >= len(rule.Interactions) || use.Active != nil {
			return false
		}
		point := rule.Interactions[state.Objective]
		if point.Key != use.Key || !apply(point) {
			return false
		}
		state.Objective++
	}
	state.Finisher = fighter
	return true
}
