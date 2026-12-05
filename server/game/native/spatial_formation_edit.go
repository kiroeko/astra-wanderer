//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) editSpatialFormation(payload []byte) netcode.RoomSignalResult {
	rejected := netcode.RoomSignalResult{Rejected: true}
	edit, valid := combat.DecodeFormationEdit(payload)
	if !valid {
		return rejected
	}
	seat := w.state.Seats[edit.Seat]
	if seat == nil || seat.Formation == nil {
		return combat.ProjectionSeatGone()
	}
	form := seat.Formation
	if edit.Phase == combat.FormationRelease {
		if form.Hold.Matches(edit.Token) {
			form.Hold = nil
		}
		return netcode.RoomSignalResult{}
	}
	next := edit.Formation
	if edit.Phase == combat.FormationApply && next.Revision <= form.Revision {
		if form.Hold.Matches(edit.Token) {
			form.Hold = nil
		}
		return netcode.RoomSignalResult{}
	}
	if w.state.Dungeon != nil || w.validateFormationProjectiles(next) != nil {
		return netcode.RoomSignalResult{Rejected: true, Payload: []byte("invalid_formation")}
	}
	unchanged := form.ID == next.ID && slices.EqualFunc(form.Bodies, next.Members,
		func(body spatialFormationBody, member combat.FormationMember) bool { return body.ID == member.ID })
	if edit.Phase == combat.FormationPrepare {
		if next.Revision <= form.Revision || form.Hold.Held(w.state.Tick) || w.layout.ForbidCharacterSwitch ||
			seat.Activity != nil && seat.Activity.LockCharacterSwitch {
			return rejected
		}
		active := form.Bodies[form.Active].ID
		if !unchanged {
			if !form.Hold.Allows(w.state.Tick, seat.Revival.Accident != "", w.guardThreatens(edit.Seat), false) ||
				seat.fighter().Health == 0 || slices.ContainsFunc(form.Bodies, func(body spatialFormationBody) bool { return body.WithdrawUntil != 0 }) {
				return rejected
			}
			active = next.PreferredLivingMember(active, func(member combat.FormationMember) bool {
				for _, body := range form.Bodies {
					if body.ID == member.ID {
						return body.Health > 0
					}
				}
				if body, found := form.Benched[member.ID]; found {
					return body.Health > 0
				}
				return member.Alive()
			})
			if active == "" || active != form.Bodies[form.Active].ID && w.state.NextFighter >= spatialGuardBase {
				return rejected
			}
		}
		form.Hold = combat.HoldFormation(edit.Token, w.state.Tick, w.config.TicksPerSecond)
		return netcode.RoomSignalResult{Payload: []byte(active)}
	}
	if form.Hold.Held(w.state.Tick) && !form.Hold.Matches(edit.Token) {
		return netcode.RoomSignalResult{Rejected: true, Payload: []byte(combat.ProjectionBusy)}
	}
	if unchanged && form.Bodies[form.Active].ID == next.Active {
		form.Revision = next.Revision
		if form.Hold.Matches(edit.Token) {
			form.Hold = nil
		}
		return netcode.RoomSignalResult{Payload: []byte(next.Active)}
	}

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
		if member.ID == next.Active {
			active = i
		}
	}
	if bodies[active].Actor == 0 {
		if w.state.NextFighter >= spatialGuardBase {
			return netcode.RoomSignalResult{Rejected: true, Payload: []byte(combat.ProjectionBusy)}
		}
		bodies[active].Actor = w.nextFighterID()
	}
	bodies[active].WithdrawUntil = 0
	for i := range bodies {
		if body := &bodies[i]; i != active && body.Actor != 0 && body.WithdrawUntil == 0 {
			body.LastPosition, body.LastSpace = seat.Position, seat.Space
			body.WithdrawUntil = w.state.Tick + netcode.Tick((w.config.TicksPerSecond+1)/2)
		}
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
	if form.Hold.Matches(edit.Token) {
		form.Hold = nil
	}
	return netcode.RoomSignalResult{Payload: []byte(bodies[active].ID)}
}
