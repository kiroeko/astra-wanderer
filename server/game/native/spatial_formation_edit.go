//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) editSpatialFormation(payload []byte) netcode.RoomSignalResult {
	rejected := netcode.RoomSignalResult{Rejected: true}
	var edit combat.FormationEdit
	if w.state.Dungeon != nil || w.layout.ForbidCharacterSwitch ||
		json.Unmarshal(payload, &edit) != nil || edit.Formation.Validate() != nil ||
		w.validateFormationProjectiles(edit.Formation) != nil {
		return rejected
	}
	seat := w.state.Seats[edit.Seat]
	if seat == nil || seat.Formation == nil || seat.Activity != nil && seat.Activity.LockCharacterSwitch {
		return rejected
	}
	form := seat.Formation
	if form.Growth.Held(w.state.Tick) {
		return rejected
	}
	next := edit.Formation
	if next.Revision <= form.Revision {
		return rejected
	}
	if form.ID == next.ID && slices.EqualFunc(form.Bodies, next.Members,
		func(body spatialFormationBody, member combat.FormationMember) bool { return body.ID == member.ID }) {
		form.Revision = next.Revision
		return netcode.RoomSignalResult{Payload: []byte(form.Bodies[form.Active].ID)}
	}
	if seat.fighter().Health == 0 || seat.LastCombat != 0 && w.state.Tick-seat.LastCombat <= 5*netcode.Tick(w.config.TicksPerSecond) ||
		slices.ContainsFunc(form.Bodies, func(body spatialFormationBody) bool { return body.WithdrawUntil != 0 }) ||
		slices.ContainsFunc(w.state.Charges, func(charge spatialCharge) bool { return charge.Owner == edit.Seat }) ||
		slices.ContainsFunc(w.state.Flights, func(flight spatialFlight) bool { return flight.Owner == edit.Seat }) {
		return rejected
	}

	oldLead := form.Bodies[form.Active].ID
	bodies := make([]spatialFormationBody, len(next.Members))
	active := -1
	for i, member := range next.Members {
		index := slices.IndexFunc(form.Bodies, func(body spatialFormationBody) bool { return body.ID == member.ID })
		if index >= 0 {
			bodies[i] = form.Bodies[index]
		} else if parked, found := form.Benched[member.ID]; found {
			bodies[i] = parked
			bodies[i].FormationMember = member
			stats := member.Profile.Attributes.Effective()
			bodies[i].MaxHealth, bodies[i].Speed = *stats.MaxHealth, *stats.MoveSpeed
			bodies[i].Health = min(bodies[i].Health, bodies[i].MaxHealth)
		} else {
			bodies[i] = spatialFormationBody{FormationMember: member, spatialFighter: w.newSpatialFighter(member.Profile, 0)}
		}
		if member.ID == oldLead {
			active = i
		}
	}
	if active < 0 {
		active = slices.IndexFunc(bodies, func(body spatialFormationBody) bool { return body.Health > 0 })
		if active < 0 || w.state.NextFighter >= spatialGuardBase {
			return rejected
		}
		bodies[active].Actor = w.nextFighterID()
	}
	for _, body := range form.Bodies {
		if !slices.ContainsFunc(bodies, func(next spatialFormationBody) bool { return next.ID == body.ID }) {
			if form.Benched == nil {
				form.Benched = make(map[string]spatialFormationBody)
			}
			body.Actor = 0
			form.Benched[body.ID] = body
		}
	}
	for _, body := range bodies {
		delete(form.Benched, body.ID)
	}
	form.ID, form.Revision, form.Bodies, form.Active = next.ID, next.Revision, bodies, active
	return netcode.RoomSignalResult{Payload: []byte(bodies[active].ID)}
}
