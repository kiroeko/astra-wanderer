//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const firstFormationActor netcode.ActorID = 1 << 30

type formationFighter struct {
	combat.FormationMember
	Actor     netcode.ActorID
	ExitAfter netcode.Tick
	ParkedAt  netcode.Tick
	Buffs     []combat.LiveBuff `json:",omitempty"`
}

type formationSeat struct {
	ID                string
	Revision          uint64
	Active            string
	Slots             []string
	Fighters          map[string]*formationFighter
	Activity          *combat.ActivityPolicy
	LastBeacon        string                      `json:",omitempty"`
	Revival           revivalClock                `json:",omitzero"`
	Hold              *combat.FormationHold       `json:",omitempty"`
	EffectHold        *combat.CharacterEffectHold `json:",omitempty"`
	CampaignPrincipal string                      `json:",omitempty"`
}

type formationExpedition struct {
	*expedition
	forms        map[netcode.ActorID]*formationSeat
	next         netcode.ActorID
	dungeon      *dungeonCombatState
	dungeonSeats int
	wallTimeMS   int64
}

// NewFormationExpedition keeps the transport seat and each physical combatant
// separate. The native world still steps each present combatant normally.
func (lib *Library) NewFormationExpedition(layout *exploration.Layout) (netcode.World, error) {
	if !validDungeonScenario(layout) {
		return nil, errors.New("invalid dungeon scenario")
	}
	world, err := lib.NewExpeditionLayout(layout)
	if err != nil {
		return nil, err
	}
	formations := &formationExpedition{expedition: world.(*expedition), forms: make(map[netcode.ActorID]*formationSeat), next: firstFormationActor}
	if layout.Dungeon != nil {
		formations.dungeon = newDungeonCombat(layout.Dungeon, formations.rate)
		formations.dungeonSeats = layout.Capacity
		formations.guardsHeld = true
	}
	return formations, nil
}

func (w *formationExpedition) ConfigureRoom(cfg netcode.RoomConfig) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	bodies := ExpeditionFormationBodies(cfg.MaxPlayers)
	budget, err := ExpeditionEventBudget(bodies, cfg.MaxActors, w.layout)
	if err != nil {
		return err
	}
	w.dungeonSeats = cfg.MaxPlayers
	if w.dungeon.preparing() {
		w.dungeon.Deadline = netcode.Tick(w.layout.Dungeon.LoadSeconds) * netcode.Tick(cfg.TicksPerSecond)
	}
	return w.configureRuntime(bodies, cfg.MaxActors-bodies, max(cfg.MaxEventsPerTick, budget), cfg.TicksPerSecond)
}

func ExpeditionFormationBodies(seats int) int {
	return seats * combat.FormationSize
}

func (w *formationExpedition) joinBody(input *netcode.TickInput, body *formationFighter, spawn *combat.SpawnPosition, policy *combat.ActivityPolicy) error {
	if w.next >= ArenaNPC {
		return errors.New("formation actor IDs exhausted")
	}
	profile := body.Profile
	profile.Spawn, profile.Activity = spawn, policy
	if profile.Passage != nil && body.ParkedAt != 0 {
		state := *profile.Passage
		elapsed := uint32(min(input.Tick-body.ParkedAt, netcode.Tick(^uint32(0))))
		state.MeleeWait -= min(elapsed, state.MeleeWait)
		state.ProjectileWait = maps.Clone(state.ProjectileWait)
		for action, remaining := range state.ProjectileWait {
			if remaining <= elapsed {
				delete(state.ProjectileWait, action)
			} else {
				state.ProjectileWait[action] = remaining - elapsed
			}
		}
		profile.Passage = &state
	}
	encoded, err := json.Marshal(profile)
	if err != nil {
		return err
	}
	body.Actor = w.next
	w.next++
	input.Seats = append(input.Seats, netcode.SeatChange{Actor: body.Actor, Join: true, Initial: encoded})
	return nil
}

func (w *formationExpedition) stageSeats(input netcode.TickInput, translated *netcode.TickInput) error {
	for _, change := range input.Seats {
		if !change.Join {
			if form := w.forms[change.Actor]; form != nil {
				for _, id := range slices.Sorted(maps.Keys(form.Fighters)) {
					body := form.Fighters[id]
					if body.Actor != 0 {
						translated.Seats = append(translated.Seats, netcode.SeatChange{Actor: body.Actor})
					}
				}
				for _, participants := range w.hits {
					delete(participants, change.Actor)
				}
				for _, participants := range w.guardEngaged {
					delete(participants, change.Actor)
				}
				delete(w.forms, change.Actor)
			} else {
				translated.Seats = append(translated.Seats, change)
			}
			continue
		}
		var profile combat.PlayerProfile
		if len(change.Initial) != 0 {
			if err := json.Unmarshal(change.Initial, &profile); err != nil {
				return err
			}
		}
		if profile.Formation == nil {
			translated.Seats = append(translated.Seats, change)
			continue
		}
		if err := profile.Validate(); err != nil {
			return err
		}
		f := profile.Formation
		form := &formationSeat{ID: f.ID, Revision: f.Revision, Active: f.Active, Activity: profile.Activity, CampaignPrincipal: profile.CampaignPrincipal,
			Fighters: make(map[string]*formationFighter, len(f.Members))}
		for _, character := range f.Members {
			form.Slots = append(form.Slots, character.ID)
			form.Fighters[character.ID] = &formationFighter{FormationMember: character,
				Buffs: slices.Clone(character.Profile.TimedBuffs)}
		}
		body := form.Fighters[form.Active]
		body.Profile.Passage = profile.Passage
		if err := w.joinBody(translated, body, profile.Spawn, form.Activity); err != nil {
			return err
		}
		w.forms[change.Actor] = form
	}
	return nil
}

func (w *formationExpedition) parkBodies(input *netcode.TickInput) error {
	for _, seat := range slices.Sorted(maps.Keys(w.forms)) {
		form := w.forms[seat]
		for _, id := range slices.Sorted(maps.Keys(form.Fighters)) {
			body := form.Fighters[id]
			if body.Actor == 0 || body.ExitAfter == 0 || input.Tick < body.ExitAfter || w.hasPendingEffects(body.Actor) {
				continue
			}
			if err := w.parkBody(input, body); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *formationExpedition) parkBody(input *netcode.TickInput, body *formationFighter) error {
	state, err := w.expedition.CaptureSeatTransfer(body.Actor)
	if err != nil {
		return err
	}
	var passage combat.PassageCombat
	if err := json.Unmarshal(state, &passage); err != nil {
		return err
	}
	body.Profile.Health = &passage.Health
	body.Profile.Passage = nil
	if passage.Health > 0 {
		body.Profile.Passage = &passage
	}
	input.Seats = append(input.Seats, netcode.SeatChange{Actor: body.Actor})
	body.Actor, body.ExitAfter, body.ParkedAt = 0, 0, w.tick
	return nil
}

func (w *formationExpedition) hasPendingEffects(actor netcode.ActorID) bool {
	index := slices.Index(w.players, actor)
	if index < 0 {
		return false
	}
	if w.fighters[index].impactTick > w.tick {
		return true
	}
	return false
}

func (w *formationExpedition) switchBody(input *netcode.TickInput, form *formationSeat, id string) (bool, error) {
	if !slices.Contains(form.Slots, id) || !w.availableBody(form, id) {
		return false, nil
	}
	old, next := form.Fighters[form.Active], form.Fighters[id]
	previous := slices.Index(w.players, old.Actor)
	if previous < 0 {
		return false, nil
	}
	if next.Actor != 0 {
		index := slices.Index(w.players, next.Actor)
		if form.Activity != nil {
			w.activities[index] = *form.Activity
		}
	} else {
		point := &combat.SpawnPosition{X: w.fighters[previous].x, Z: w.fighters[previous].z}
		if err := w.joinBody(input, next, point, form.Activity); err != nil {
			return false, err
		}
	}
	old.ExitAfter = input.Tick + netcode.Tick((w.rate+1)/2)
	next.ExitAfter, form.Active = 0, id
	w.cancelPlanarCharges(previous, true, &w.canceledCharges)
	return true, nil
}

func (w *formationExpedition) availableBody(form *formationSeat, id string) bool {
	if id == form.Active {
		return false
	}
	next := form.Fighters[id]
	if next.Actor == 0 {
		return next.Alive()
	}
	index := slices.Index(w.players, next.Actor)
	if index < 0 || w.fighters[index].health <= 0 {
		return false
	}
	return form.Activity == nil || form.Activity.Bounds == nil || form.Activity.Bounds.Contains(w.fighters[index].x, w.fighters[index].z)
}

func (w *formationExpedition) switchDefeatedBodies(input *netcode.TickInput, players []netcode.PlayerInput) error {
	for _, player := range players {
		form := w.forms[player.Actor]
		if form == nil || len(form.Slots) < 2 || form.Revival.Accident != "" {
			continue
		}
		body := form.Fighters[form.Active]
		if index := slices.Index(w.players, body.Actor); index < 0 || w.fighters[index].health > 0 {
			continue
		}
		start := slices.Index(form.Slots, form.Active)
		next := combat.NextLivingSlot(start, len(form.Slots), func(slot int) bool { return w.availableBody(form, form.Slots[slot]) })
		if next >= 0 {
			if _, err := w.switchBody(input, form, form.Slots[next]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *formationExpedition) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	w.wallTimeMS = input.WallTimeMS
	if err := w.applyBeaconUnlocks(input.WorldState); err != nil {
		return netcode.Frame{}, err
	}
	wasReturning := w.dungeon != nil && w.dungeon.Phase == combat.DungeonReturning
	translated := input
	translated.Seats, translated.Commands, translated.Players, translated.Signals = nil, nil, nil, nil
	if err := w.stageSeats(input, &translated); err != nil {
		return netcode.Frame{}, err
	}
	if err := w.parkBodies(&translated); err != nil {
		return netcode.Frame{}, err
	}
	signalIndices, results, err := w.stageFormationSignals(input, &translated)
	if err != nil {
		return netcode.Frame{}, err
	}
	if err := w.switchDefeatedBodies(&translated, input.Players); err != nil {
		return netcode.Frame{}, err
	}
	w.prepareDungeon(input)
	applied := make([]bool, len(input.Commands))
	commandIndices := make([]int, 0, len(input.Commands))
	for i, command := range input.Commands {
		if w.dungeon.frozen() || w.dungeon != nil && (command.Kind == ArenaRestart ||
			w.dungeon.Phase == combat.DungeonCleared && command.Kind != combat.SwitchFighterAction) {
			continue
		}
		form := w.forms[command.Actor]
		if form != nil {
			if form.Hold.Held(input.Tick) || form.Revival.Accident != "" {
				continue
			}
			if w.dungeon != nil && !w.livingFormation(form) {
				continue
			}
			body := form.Fighters[form.Active]
			if command.ControlledActor != body.Actor {
				continue
			}
			if command.Kind == combat.SwitchFighterAction {
				maySwitch := w.dungeon != nil || !w.layout.ForbidCharacterSwitch && (form.Activity == nil || !form.Activity.LockCharacterSwitch)
				if maySwitch && len(command.Payload) == 1 && int(command.Payload[0]) < len(form.Slots) {
					applied[i], err = w.switchBody(&translated, form, form.Slots[command.Payload[0]])
					if err != nil {
						return netcode.Frame{}, err
					}
				}
				continue
			}
			command.Actor = body.Actor
		}
		commandIndices = append(commandIndices, i)
		translated.Commands = append(translated.Commands, command)
	}
	for _, player := range input.Players {
		if w.dungeon.frozen() {
			player.Move = netcode.Direction{}
		}
		if form := w.forms[player.Actor]; form != nil {
			if form.Hold.Held(input.Tick) || form.Revival.Accident != "" || w.dungeon != nil && !w.livingFormation(form) {
				player.Move = netcode.Direction{}
			}
			player.Actor = form.Fighters[form.Active].Actor
		}
		translated.Players = append(translated.Players, player)
	}
	slices.SortStableFunc(translated.Seats, func(a, b netcode.SeatChange) int {
		if a.Join == b.Join {
			return 0
		}
		if a.Join {
			return 1
		}
		return -1
	})
	w.indexRewardSeats()
	frame, err := w.expedition.Step(translated, history)
	if err != nil {
		return netcode.Frame{}, err
	}
	if len(w.layout.ResolvedSkillEffects) != 0 {
		if err := w.applyPlanarSkillEffects(translated, &frame); err != nil {
			return netcode.Frame{}, err
		}
	}
	for i, index := range commandIndices {
		applied[index] = frame.CommandApplied[i]
	}
	frame.CommandApplied = applied
	if len(frame.CommandDeferredUntil) != 0 {
		deferred := make([]netcode.Tick, len(input.Commands))
		for i, index := range commandIndices {
			deferred[index] = frame.CommandDeferredUntil[i]
		}
		frame.CommandDeferredUntil = deferred
	}
	for i, index := range signalIndices {
		if index >= 0 {
			results[index] = frame.SignalResults[i]
		}
	}
	frame.SignalResults = results
	if err := w.recoverAtBeacons(input.Players, &frame); err != nil {
		return netcode.Frame{}, err
	}
	if err := w.progressDungeon(input.Tick, &frame); err != nil {
		return netcode.Frame{}, err
	}
	w.advanceRevivalClocks(input)
	if w.dungeon != nil && w.dungeon.Phase == combat.DungeonReturning && !wasReturning {
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.DungeonReturningEvent})
	}
	w.projectFormation(&frame)
	return frame, nil
}

func (w *formationExpedition) indexRewardSeats() {
	w.rewardSeats = make(map[netcode.ActorID]netcode.ActorID)
	w.projectilePrincipals = make(map[netcode.ActorID]string, len(w.forms))
	w.defeatRoster = w.defeatFormationRoster
	w.modifiers = w.planarModifiers
	for seat, form := range w.forms {
		w.projectilePrincipals[seat] = form.CampaignPrincipal
		for _, fighter := range form.Fighters {
			if fighter.Actor != 0 {
				w.rewardSeats[fighter.Actor] = seat
			}
		}
	}
}

func (w *formationExpedition) planarModifiers(body netcode.ActorID, tick netcode.Tick) combat.CombatModifiers {
	if form := w.forms[w.rewardSeats[body]]; form != nil {
		for _, fighter := range form.Fighters {
			if fighter.Actor == body {
				return combat.EffectiveModifiers(fighter.Buffs, tick, w.wallTimeMS)
			}
		}
	}
	return combat.CombatModifiers{}
}

func (w *formationExpedition) defeatFormationRoster(seat netcode.ActorID) ([]string, bool) {
	form := w.forms[seat]
	if form == nil {
		return nil, false
	}
	var roster []string
	for _, id := range form.Slots {
		if body := form.Fighters[id]; body != nil && !body.Trial {
			roster = append(roster, id)
		}
	}
	return roster, true
}

func (w *formationExpedition) projectFormation(frame *netcode.Frame) {
	indices := make(map[netcode.ActorID]int, len(frame.Actors))
	for i, actor := range frame.Actors {
		indices[actor.ID] = i
	}
	for seat, form := range w.forms {
		progress := combat.FormationProgress{ID: form.ID, Revision: form.Revision, Active: form.Active, Slots: form.Slots,
			Health: make(map[string]int32, len(form.Fighters))}
		if w.dungeon != nil {
			progress.Dungeon = w.dungeon.view(w.layout.Dungeon, !w.livingFormation(form))
		}
		for id, fighter := range form.Fighters {
			if index, found := indices[fighter.Actor]; found {
				actor := &frame.Actors[index]
				view := combat.ReadView(*actor)
				view.CharacterId, view.CharacterTemplate, view.Withdrawing = id, fighter.Template, fighter.ExitAfter != 0
				if id == form.Active {
					view.ReviveAtTick, view.RecoveryAccident = uint64(form.Revival.Due), form.Revival.Accident
				}
				*actor = combat.WithView(*actor, view)
				if !w.layout.Home {
					progress.Health[id] = view.Health
				}
			} else if !w.layout.Home && fighter.Profile.Health != nil {
				progress.Health[id] = *fighter.Profile.Health
			}
		}
		if index, found := indices[form.Fighters[form.Active].Actor]; found {
			actor := &frame.Actors[index]
			progress.Threatened, progress.BossEncounter = w.explorationThreat(seat)
			progress.ReviveReady = form.Revival.ready(w.tick)
			progress.Accident = form.Revival.Accident
			if health, known := progress.Health[form.Active]; known && health == 0 && !progress.AllDefeated() {
				view := combat.ReadView(*actor)
				view.AwaitingFormationSwitch = true
				*actor = combat.WithView(*actor, view)
			}
			actor.ControlledBy = seat
			if w.dungeon.frozen() || form.Revival.Accident != "" {
				actor.MoveUnitsPerTick = 0
			}
			actor.SeatData, _ = json.Marshal(progress)
		}
	}
	for i := range frame.Events {
		event := &frame.Events[i]
		if event.Origin != nil {
			event.Origin.Actor = w.addressSeat(event.Origin.Actor)
		}
		if event.Recipients != nil {
			for j, actor := range event.Recipients.Only {
				event.Recipients.Only[j] = w.addressSeat(actor)
			}
			for j, actor := range event.Recipients.Except {
				event.Recipients.Except[j] = w.addressSeat(actor)
			}
		}
	}
}

func (w *formationExpedition) explorationThreat(seat netcode.ActorID) (threatened, boss bool) {
	if w.dungeon != nil || w.layout.Home {
		return false, false
	}
	for _, npc := range w.npcs[:w.last.npcCount] {
		if npc.fighter.health <= 0 {
			continue
		}
		focused := w.guardFocusSeat(npc) == seat
		threatened = threatened || focused
		guard := w.actorID(npc.code)
		if w.layout.IsWorldBoss(guard) {
			_, contributed := w.hits[guard][seat]
			boss = boss || focused || contributed
		}
	}
	return threatened || boss, boss
}

func (w *formationExpedition) addressSeat(actor netcode.ActorID) netcode.ActorID {
	if seat := w.rewardSeats[actor]; seat != 0 {
		return seat
	}
	return actor
}

func (w *formationExpedition) InitialFrame() (netcode.Frame, error) {
	frame, err := w.expedition.InitialFrame()
	if err == nil && len(w.forms) != 0 {
		w.projectFormation(&frame)
	}
	return frame, err
}

func (w *formationExpedition) CaptureSeatTransfer(actor netcode.ActorID) ([]byte, error) {
	form := w.forms[actor]
	if form == nil {
		return w.expedition.CaptureSeatTransfer(actor)
	}
	if form.Hold.Held(w.tick) {
		return nil, netcode.ErrRoomBusy
	}
	raw, err := w.expedition.CaptureSeatTransfer(form.Fighters[form.Active].Actor)
	if err != nil {
		return nil, err
	}
	memberStates := &combat.FormationAdmission{ID: form.ID, Revision: form.Revision, Active: form.Active, Members: make([]combat.FormationMember, 0, len(form.Slots))}
	for _, id := range form.Slots {
		body := form.Fighters[id]
		member := body.FormationMember
		if index := slices.Index(w.players, body.Actor); body.Actor != 0 && index >= 0 {
			health := w.fighters[index].health
			member.Profile.Health = &health
		}
		member.Profile.Passage = nil
		memberStates.Members = append(memberStates.Members, member)
	}
	transferred := combat.FormationPassage{Formation: memberStates}
	if err := json.Unmarshal(raw, &transferred.PassageCombat); err != nil {
		return nil, err
	}
	return json.Marshal(transferred)
}
