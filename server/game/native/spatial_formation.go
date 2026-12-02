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
	Ready             netcode.Tick
}

type spatialFormationBody struct {
	combat.FormationMember
	spatialFighter
	LastPosition  spatial.Point
	LastSpace     uint32
	WithdrawUntil netcode.Tick
	ControlTicks  uint64
	Motion        uint32
}

type spatialFormation struct {
	ID           string
	Active       int
	ControlSince netcode.Tick
	Bodies       []spatialFormationBody
}

func SpatialExpeditionBodies(seats int, layout *exploration.Layout) int {
	if layout.UsesSpatialFormation() {
		return ExpeditionFormationBodies(seats)
	}
	return seats
}

func SpatialExpeditionEventBudget(seats, actors int, layout *exploration.Layout) int {
	if layout.Dungeon != nil {
		return seats + actors - SpatialExpeditionBodies(seats, layout) + 1
	}
	if layout.HasWorldLoot() || layout.OrdinaryGuardRespawnSeconds != 0 {
		return seats + actors - SpatialExpeditionBodies(seats, layout)
	}
	return seats
}

func newSpatialFighter(profile combat.PlayerProfile, actor netcode.ActorID) spatialFighter {
	stats := profile.Attributes.Effective()
	health := *stats.MaxHealth
	if profile.Health != nil {
		health = min(health, *profile.Health)
	}
	return spatialFighter{Actor: actor, Health: health, MaxHealth: *stats.MaxHealth, Speed: *stats.MoveSpeed}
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

func (w *spatialExpedition) createFormation(entry *combat.FormationAdmission, tick netcode.Tick) *spatialFormation {
	f := &spatialFormation{ID: entry.ID, ControlSince: tick, Bodies: make([]spatialFormationBody, len(entry.Members))}
	for i, member := range entry.Members {
		f.Bodies[i] = spatialFormationBody{FormationMember: member, spatialFighter: newSpatialFighter(member.Profile, 0)}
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

func (w *spatialExpedition) advanceFormation(seat *spatialSeat, observing bool) {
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
	if !w.state.Dungeon.frozen() && f.Bodies[f.Active].Health == 0 {
		next := slices.IndexFunc(f.Bodies, func(body spatialFormationBody) bool { return body.Health > 0 })
		if next >= 0 {
			w.switchFighter(seat, next)
		}
	}
	if observing && !w.state.Dungeon.frozen() && f.Bodies[f.Active].Health > 0 {
		f.Bodies[f.Active].ControlTicks++
	}
}

func (w *spatialExpedition) switchFighter(seat *spatialSeat, next int) bool {
	f := seat.Formation
	if f == nil || next < 0 || next >= len(f.Bodies) || next == f.Active || f.Bodies[next].Health == 0 {
		return false
	}
	old, arriving := &f.Bodies[f.Active], &f.Bodies[next]
	if arriving.Actor == 0 && w.state.NextFighter >= spatialGuardBase {
		return false
	}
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

func (w *spatialExpedition) appendSeatActors(actors []netcode.ActorState, id netcode.ActorID, seat *spatialSeat) []netcode.ActorState {
	f := seat.Formation
	if f == nil {
		body := seat.fighter()
		return append(actors, combat.WithView(spatialActor(id, seat.Position, seat.Space, body.Speed), &combat.View{
			Health: body.Health, MaxHealth: body.MaxHealth, AttackReadyTick: uint64(body.Ready),
		}))
	}
	progress := combat.FormationProgress{ID: f.ID, Active: f.Bodies[f.Active].ID,
		Slots: make([]string, 0, len(f.Bodies)), Health: make(map[string]int32, len(f.Bodies)),
		Dungeon: w.state.Dungeon.view(w.layout.Dungeon, !seat.alive())}
	for i := range f.Bodies {
		body := &f.Bodies[i]
		progress.Slots = append(progress.Slots, body.ID)
		progress.Health[body.ID] = body.Health
		if body.ControlTicks != 0 {
			if progress.Control == nil {
				progress.Control = &combat.FormationControl{Since: f.ControlSince, Rate: w.config.TicksPerSecond, Ticks: make(map[string]uint64)}
			}
			progress.Control.Ticks[body.ID] = body.ControlTicks
		}
		if body.WithdrawUntil != 0 {
			actors = append(actors, w.spatialBodyActor(body, body.LastPosition, body.LastSpace, true))
		}
	}
	active := w.spatialBodyActor(&f.Bodies[f.Active], seat.Position, seat.Space, false)
	active.ControlledBy = id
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
	return combat.WithView(actor, &combat.View{Health: body.Health, MaxHealth: body.MaxHealth,
		AttackReadyTick: uint64(body.Ready), CharacterId: body.ID, CharacterTemplate: body.Template, Withdrawing: withdrawing})
}

func (w *spatialExpedition) CaptureSeatTransfer(id netcode.ActorID) ([]byte, error) {
	seat := w.state.Seats[id]
	if seat == nil || seat.Formation == nil {
		return nil, netcode.ErrSignalRejected
	}
	f := seat.Formation
	profile := combat.FormationAdmission{ID: f.ID, Active: f.Bodies[f.Active].ID, Members: make([]combat.FormationMember, 0, len(f.Bodies))}
	for i := range f.Bodies {
		body := &f.Bodies[i]
		member, health := body.FormationMember, body.Health
		member.Profile.Health, member.Profile.Passage = &health, nil
		profile.Members = append(profile.Members, member)
	}
	return json.Marshal(combat.FormationPassage{Formation: &profile, PassageCombat: combat.PassageCombat{
		Health: seat.fighter().Health, TickRate: w.config.TicksPerSecond}})
}

func (w *spatialExpedition) reviveSpatialFormation(payload []byte) bool {
	var revive combat.ReviveInPlace
	if !w.layout.SpatialCampaign || w.state.Dungeon != nil || json.Unmarshal(payload, &revive) != nil || revive.Beacon != "" {
		return false
	}
	for _, seat := range w.state.Seats {
		formation := seat.Formation
		active := &formation.Bodies[formation.Active]
		if active.Actor != revive.Actor || active.Motion != revive.Revision || seat.alive() {
			continue
		}
		for i := range formation.Bodies {
			body := &formation.Bodies[i]
			body.Health = body.MaxHealth
		}
		active.Motion++
		return true
	}
	return false
}

func (s *spatialSeat) validFormation(next netcode.ActorID, tick netcode.Tick, used map[netcode.ActorID]bool) error {
	f := s.Formation
	if f == nil {
		if s.DefaultFighter.Health <= 0 || s.DefaultFighter.Health > s.DefaultFighter.MaxHealth || s.DefaultFighter.Speed < 0 {
			return errors.New("invalid spatial player checkpoint")
		}
		return nil
	}
	if f.Active < 0 || f.Active >= len(f.Bodies) || f.ControlSince > tick {
		return errors.New("invalid spatial formation checkpoint")
	}
	entry := combat.FormationAdmission{ID: f.ID, Active: f.Bodies[f.Active].ID}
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
	return entry.Validate()
}
