//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type spatialFighter struct {
	Actor             netcode.ActorID
	Health, MaxHealth int32
	Speed             int32
	Ready             map[uint32]netcode.Tick       `json:",omitempty"`
	Holds             map[uint32]combat.ChargeState `json:",omitempty"`
	ResistChargeUntil netcode.Tick                  `json:",omitempty"`
	Buffs             []combat.LiveBuff             `json:",omitempty"`
}

type spatialFormationBody struct {
	combat.FormationMember
	spatialFighter
	LastPosition  spatial.Point
	LastSpace     uint32
	WithdrawUntil netcode.Tick
	Motion        uint32
}

type spatialFormation struct {
	ID         string
	Revision   uint64
	Active     int
	Bodies     []spatialFormationBody
	Benched    map[string]spatialFormationBody `json:",omitempty"`
	Hold       *combat.FormationHold           `json:",omitempty"`
	EffectHold *combat.CharacterEffectHold     `json:",omitempty"`
}

func SpatialExpeditionBodies(seats int, layout *exploration.Layout) int {
	if layout.UsesSpatialFormation() {
		return ExpeditionFormationBodies(seats)
	}
	return seats
}

func SpatialExpeditionEventBudget(seats, actors int, layout *exploration.Layout) int {
	fighters := SpatialExpeditionBodies(seats, layout)
	guards := max(0, min(actors-fighters, layout.Spatial.Simulation.GuardCount()))
	groups := max(1, (guards+spatialHitsPerNotice-1)/spatialHitsPerNotice)
	events := guards + layout.ProjectileCapacity(fighters)
	for _, skill := range layout.RangedSkills {
		if skill.Hold != nil {
			events += fighters // One possible cancellation per fighter and action.
		}
	}
	for _, attack := range layout.Spatial.Attacks {
		events += fighters * strikeConcurrency(attack) * groups
		if attack.Hold != nil {
			events += fighters
		}
	}
	if len(layout.RevivalPoints) != 0 {
		events += seats
	}
	if layout.Dungeon != nil {
		events++
	}
	if len(layout.BossRewards) != 0 {
		events++
	}
	return events
}

func (w *spatialExpedition) newSpatialFighter(profile combat.PlayerProfile, actor netcode.ActorID) spatialFighter {
	stats := profile.Attributes.Effective()
	health := *stats.MaxHealth
	if profile.Health != nil {
		health = min(health, *profile.Health)
	}
	fighter := spatialFighter{Actor: actor, Health: health, MaxHealth: *stats.MaxHealth, Speed: *stats.MoveSpeed,
		Buffs: combat.StartLiveBuffs(profile.TimedBuffs, w.state.Tick, w.config.TicksPerSecond)}
	if p := profile.Passage; p != nil {
		for action, wait := range p.ActionWait {
			if _, melee := w.attacks[action]; melee || w.canUseSpatialProjectile(action, profile) {
				fighter.setReady(action, w.state.Tick+passageTicks(wait, p.TickRate, w.config.TicksPerSecond))
			}
		}
	}
	return fighter
}

func (w *spatialExpedition) validateFormationProjectiles(formation combat.FormationAdmission) error {
	for _, member := range formation.Members {
		if err := w.layout.ValidateProjectileAdmission(member.Profile.ProjectileActions); err != nil {
			return err
		}
	}
	return nil
}

func (f *spatialFighter) setReady(action uint32, tick netcode.Tick) {
	if f.Ready == nil {
		f.Ready = make(map[uint32]netcode.Tick)
	}
	f.Ready[action] = tick
}

func (s *spatialSeat) profile() combat.PlayerProfile {
	if s.Formation != nil {
		return s.Formation.Bodies[s.Formation.Active].Profile
	}
	return s.DefaultProfile
}

func (s *spatialSeat) fighter() *spatialFighter {
	if s.Formation != nil {
		return &s.Formation.Bodies[s.Formation.Active].spatialFighter
	}
	return &s.DefaultFighter
}

func (s *spatialSeat) alive() bool {
	if s.Formation == nil {
		return s.DefaultFighter.Health > 0
	}
	return slices.ContainsFunc(s.Formation.Bodies, func(body spatialFormationBody) bool { return body.Health > 0 })
}

func (w *spatialExpedition) createFormation(entry *combat.FormationAdmission, _ netcode.Tick) *spatialFormation {
	f := &spatialFormation{ID: entry.ID, Revision: entry.Revision, Bodies: make([]spatialFormationBody, len(entry.Members))}
	for i, member := range entry.Members {
		f.Bodies[i] = spatialFormationBody{FormationMember: member, spatialFighter: w.newSpatialFighter(member.Profile, 0)}
		if entry.Active == member.ID {
			f.Active = i
		}
	}
	f.Bodies[f.Active].Actor = w.nextFighterID()
	return f
}

func (w *spatialExpedition) nextFighterID() netcode.ActorID {
	id := w.state.NextFighter
	w.state.NextFighter++
	return id
}

func (w *spatialExpedition) advanceFormation(seat *spatialSeat) {
	f := seat.Formation
	if f == nil {
		return
	}
	for i := range f.Bodies {
		body := &f.Bodies[i]
		if body.WithdrawUntil != 0 && w.state.Tick >= body.WithdrawUntil {
			body.Actor, body.WithdrawUntil = 0, 0
		}
	}
	if seat.Revival.Accident == "" && !w.state.Dungeon.frozen() && f.Bodies[f.Active].Health == 0 {
		next := combat.NextLivingSlot(f.Active, len(f.Bodies), func(slot int) bool { return w.availableSpatialBody(f, slot) })
		if next >= 0 {
			w.switchFighter(seat, next)
		}
	}
}

func (w *spatialExpedition) switchFighter(seat *spatialSeat, next int) bool {
	f := seat.Formation
	if f == nil || next < 0 || next >= len(f.Bodies) || next == f.Active || !w.availableSpatialBody(f, next) {
		return false
	}
	old, arriving := &f.Bodies[f.Active], &f.Bodies[next]
	old.LastPosition, old.LastSpace = seat.Position, seat.Space
	old.WithdrawUntil = w.state.Tick + netcode.Tick((w.config.TicksPerSecond+1)/2)
	if arriving.Actor == 0 {
		arriving.Actor = w.nextFighterID()
	}
	arriving.WithdrawUntil = 0
	arriving.Motion++
	f.Active = next
	return true
}

func (w *spatialExpedition) availableSpatialBody(f *spatialFormation, slot int) bool {
	body := &f.Bodies[slot]
	return body.Health > 0 && (body.Actor != 0 || w.state.NextFighter < spatialGuardBase)
}

func (w *spatialExpedition) appendSeatActors(actors []netcode.ActorState, id netcode.ActorID, seat *spatialSeat) []netcode.ActorState {
	f := seat.Formation
	if f == nil {
		body := seat.fighter()
		actor := spatialActor(id, seat.Position, seat.Space, body.Speed)
		actor.MotionRevision = seat.DefaultMotion
		return append(actors, w.projectSpatialFighter(actor, body, seat.DefaultProfile))
	}
	progress := combat.FormationProgress{ID: f.ID, Revision: f.Revision, Active: f.Bodies[f.Active].ID,
		Slots: make([]string, 0, len(f.Bodies)), Health: make(map[string]int32, len(f.Bodies)+len(f.Benched)),
		Dungeon: w.state.Dungeon.view(w.layout.Dungeon, !seat.alive())}
	progress.Threatened, progress.BossEncounter = w.spatialExplorationThreat(id, seat)
	addProgress := func(body *spatialFormationBody) {
		progress.Health[body.ID] = body.Health
	}
	for _, body := range f.Benched {
		addProgress(&body)
	}
	for i := range f.Bodies {
		body := &f.Bodies[i]
		progress.Slots = append(progress.Slots, body.ID)
		addProgress(body)
		if body.WithdrawUntil != 0 {
			actors = append(actors, w.spatialBodyActor(body, body.LastPosition, body.LastSpace, true))
		}
	}
	active := w.spatialBodyActor(&f.Bodies[f.Active], seat.Position, seat.Space, false)
	active.ControlledBy = id
	if seat.Revival.Due != 0 {
		view := combat.ReadView(active)
		view.ReviveAtTick, view.RecoveryAccident = uint64(seat.Revival.Due), seat.Revival.Accident
		active = combat.WithView(active, view)
		progress.ReviveReady = seat.Revival.ready(w.state.Tick)
		progress.Accident = seat.Revival.Accident
		if seat.Revival.Accident != "" {
			active.MoveUnitsPerTick = 0
		}
	}
	active.SeatData, _ = json.Marshal(progress)
	return append(actors, active)
}

func (w *spatialExpedition) spatialBodyActor(body *spatialFormationBody, point spatial.Point, space uint32, withdrawing bool) netcode.ActorState {
	speed := body.Speed
	if withdrawing || body.Health == 0 || w.state.Dungeon.frozen() {
		speed = 0
	}
	actor := spatialActor(body.Actor, point, space, speed)
	actor.MotionRevision = body.Motion
	actor = w.projectSpatialFighter(actor, &body.spatialFighter, body.Profile)
	view := combat.ReadView(actor)
	view.CharacterId, view.CharacterTemplate, view.Withdrawing = body.ID, body.Template, withdrawing
	return combat.WithView(actor, view)
}

func (w *spatialExpedition) projectSpatialFighter(actor netcode.ActorState, body *spatialFighter, profile combat.PlayerProfile) netcode.ActorState {
	charges, movement := w.spatialChargeView(body)
	actor.MoveUnitsPerTick = int32(int64(actor.MoveUnitsPerTick) * int64(movement) / 100)
	if body.Health > 0 && body.ResistChargeUntil > w.state.Tick {
		actor.Statuses = []netcode.ActorStatus{{ID: combat.ChargeResistanceStatus, ExpiresAtTick: body.ResistChargeUntil}}
	}
	return combat.WithView(actor, &combat.View{Health: body.Health, MaxHealth: body.MaxHealth,
		AttackReadyTick:   uint64(body.Ready[w.mapDef.Attacks[0].Kind]),
		RangedDamageBonus: profile.RangedDamageBonus, ProjectileSkills: w.spatialSkillViews(body, profile),
		HitRadius: uint32(w.mapDef.Body.Radius), Element: profile.Element, Charges: charges})
}

func (w *spatialExpedition) CaptureSeatTransfer(id netcode.ActorID) ([]byte, error) {
	seat := w.state.Seats[id]
	if seat == nil || seat.Formation == nil {
		return nil, netcode.ErrSignalRejected
	}
	f := seat.Formation
	if f.Hold.Held(w.state.Tick) {
		return nil, netcode.ErrRoomBusy
	}
	profile := combat.FormationAdmission{ID: f.ID, Revision: f.Revision, Active: f.Bodies[f.Active].ID,
		Members: make([]combat.FormationMember, 0, len(f.Bodies))}
	for i := range f.Bodies {
		body := &f.Bodies[i]
		member, health := body.FormationMember, body.Health
		member.Profile.Health = &health
		member.Profile.Passage = &combat.PassageCombat{Health: health, TickRate: w.config.TicksPerSecond}
		for action, ready := range body.Ready {
			if ready <= w.state.Tick {
				continue
			}
			if member.Profile.Passage.ActionWait == nil {
				member.Profile.Passage.ActionWait = make(map[uint32]uint32)
			}
			member.Profile.Passage.ActionWait[action] = uint32(ready - w.state.Tick)
		}
		profile.Members = append(profile.Members, member)
	}
	return json.Marshal(combat.FormationPassage{Formation: &profile, PassageCombat: combat.PassageCombat{
		Health: seat.fighter().Health, TickRate: w.config.TicksPerSecond}})
}

func (w *spatialExpedition) reviveSpatialFormation(payload []byte) bool {
	var revive combat.ReviveInPlace
	if !w.layout.SpatialCampaign || w.layout.Dungeon != nil && !w.layout.Dungeon.Quest ||
		w.state.Dungeon.frozen() || json.Unmarshal(payload, &revive) != nil {
		return false
	}
	for _, seat := range w.state.Seats {
		formation := seat.Formation
		active := &formation.Bodies[formation.Active]
		if active.Actor != revive.Actor || active.Motion != revive.Revision {
			continue
		}
		if revive.Accident != "" {
			if revive.Accident != seat.Revival.Accident || revive.Landing == nil || revive.Beacon != "" {
				return false
			}
			landing := spatial.Point(*revive.Landing)
			if !seat.allowsActivity(landing) || !w.allowsPosition(landing, landing, seat) || w.layout.AccidentAt(landing) != "" {
				return false
			}
			seat.Position, seat.Space, seat.LandingTick = landing, w.spaceAt(landing), w.state.Tick
			active.Health = combat.AccidentRecoveryHealth(active.MaxHealth)
			active.Motion++
			seat.Revival.Accident, seat.Revival.Due, seat.LastBeacon = "", 0, ""
			return true
		}
		if seat.alive() || seat.Revival.Accident != "" || revive.Landing != nil {
			return false
		}
		if revive.Beacon != "" {
			beacon, found := w.layout.Revival(revive.Beacon)
			landing := beacon.SpatialPoint()
			if !found || !beacon.Unlocked(w.state.BeaconUnlocks) || !seat.allowsActivity(landing) || !w.allowsPosition(landing, landing, seat) {
				return false
			}
			seat.Position, seat.Space, seat.LandingTick = landing, w.spaceAt(landing), w.state.Tick
		}
		for i := range formation.Bodies {
			body := &formation.Bodies[i]
			body.Health = body.MaxHealth
		}
		active.Motion++
		seat.LastBeacon = ""
		return true
	}
	return false
}

func (s *spatialSeat) validFormation(next netcode.ActorID, tick netcode.Tick, used map[netcode.ActorID]bool) error {
	f := s.Formation
	if f == nil {
		stats := s.DefaultProfile.Attributes.Effective()
		if s.DefaultProfile.Validate() != nil || s.DefaultProfile.Formation != nil ||
			s.DefaultFighter.Health < 0 || s.DefaultFighter.Health > s.DefaultFighter.MaxHealth ||
			s.DefaultFighter.MaxHealth != *stats.MaxHealth || s.DefaultFighter.Speed != *stats.MoveSpeed {
			return errors.New("invalid spatial player checkpoint")
		}
		return nil
	}
	if f.Active < 0 || f.Active >= len(f.Bodies) {
		return errors.New("invalid spatial formation checkpoint")
	}
	entry := combat.FormationAdmission{ID: f.ID, Revision: f.Revision, Active: f.Bodies[f.Active].ID}
	for i, body := range f.Bodies {
		entry.Members = append(entry.Members, body.FormationMember)
		present := i == f.Active || body.WithdrawUntil != 0
		stats := body.Profile.Attributes.Effective()
		if body.Speed != *stats.MoveSpeed || body.MaxHealth != *stats.MaxHealth || body.Health < 0 || body.Health > body.MaxHealth ||
			present && (body.Actor < firstFormationActor || body.Actor >= next || used[body.Actor]) ||
			!present && body.Actor != 0 || i == f.Active && body.WithdrawUntil != 0 ||
			body.WithdrawUntil != 0 && body.WithdrawUntil <= tick {
			return errors.New("invalid spatial formation fighter checkpoint")
		}
		if present {
			used[body.Actor] = true
		}
	}
	for id, body := range f.Benched {
		stats := body.Profile.Attributes.Effective()
		if body.ID != id || body.Actor != 0 || body.WithdrawUntil != 0 || body.Speed != *stats.MoveSpeed ||
			body.MaxHealth != *stats.MaxHealth || body.Health < 0 || body.Health > body.MaxHealth ||
			slices.ContainsFunc(f.Bodies, func(active spatialFormationBody) bool { return active.ID == id }) {
			return errors.New("invalid benched spatial fighter")
		}
		benched := combat.FormationAdmission{ID: f.ID, Active: id, Members: []combat.FormationMember{body.FormationMember}}
		if err := benched.Validate(); err != nil {
			return err
		}
	}
	return entry.Validate()
}
