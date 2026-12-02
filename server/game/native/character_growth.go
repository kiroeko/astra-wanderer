//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) updateSpatialGrowth(raw []byte) netcode.RoomSignalResult {
	rejected := netcode.RoomSignalResult{Rejected: true}
	command, valid := combat.DecodeGrowthCommand(raw)
	seat := w.state.Seats[command.Seat]
	if !valid || w.state.Dungeon != nil || seat == nil || seat.Formation == nil {
		return rejected
	}
	form := seat.Formation
	switch command.Phase {
	case "prepare":
		if form.Growth.Held(w.state.Tick) || seat.LastCombat != 0 && w.state.Tick-seat.LastCombat <= 5*netcode.Tick(w.config.TicksPerSecond) ||
			slices.ContainsFunc(form.Bodies, func(body spatialFormationBody) bool { return body.WithdrawUntil != 0 }) ||
			slices.ContainsFunc(w.state.Charges, func(charge spatialCharge) bool { return charge.Owner == command.Seat }) ||
			slices.ContainsFunc(w.state.Flights, func(flight spatialFlight) bool { return flight.Owner == command.Seat }) {
			return rejected
		}
		snapshot := combat.GrowthSnapshot{ID: form.ID, Active: form.Bodies[form.Active].ID, Health: make(map[string]int32)}
		for _, body := range form.Bodies {
			snapshot.Slots = append(snapshot.Slots, body.ID)
			snapshot.Health[body.ID] = body.Health
		}
		for id, body := range form.Benched {
			snapshot.Health[id] = body.Health
		}
		result := combat.GrowthResult(snapshot)
		if !result.Rejected {
			form.Growth = &combat.GrowthLease{Token: command.Token, Until: w.state.Tick + 5*netcode.Tick(w.config.TicksPerSecond)}
		}
		return result
	case "release":
		if form.Growth != nil && form.Growth.Token == command.Token {
			form.Growth = nil
		}
	case "apply":
		if w.validateFormationProjectiles(command.Formation) != nil {
			return rejected
		}
		if command.Formation.Revision <= form.Revision {
			if form.Growth != nil && form.Growth.Token == command.Token {
				form.Growth = nil
			}
			return netcode.RoomSignalResult{}
		}
		if form.Growth.Held(w.state.Tick) && form.Growth.Token != command.Token {
			return netcode.RoomSignalResult{Rejected: true, Payload: []byte("busy")}
		}
		if command.Formation.ID != form.ID || !slices.EqualFunc(form.Bodies, command.Formation.Members,
			func(body spatialFormationBody, member combat.FormationMember) bool { return body.ID == member.ID }) {
			return rejected
		}
		for i, member := range command.Formation.Members {
			body := &form.Bodies[i]
			stats := member.Profile.Attributes.Effective()
			body.FormationMember = member
			body.MaxHealth, body.Speed = *stats.MaxHealth, *stats.MoveSpeed
			body.Health = min(body.Health, body.MaxHealth)
			if member.ID == command.Heal && body.Health > 0 {
				body.Health = body.MaxHealth
			}
		}
		for _, member := range command.Benched {
			if body, exists := form.Benched[member.ID]; exists {
				stats := member.Profile.Attributes.Effective()
				body.FormationMember = member
				body.MaxHealth, body.Speed = *stats.MaxHealth, *stats.MoveSpeed
				body.Health = min(*member.Profile.Health, body.MaxHealth)
				form.Benched[member.ID] = body
			}
		}
		form.Revision = command.Formation.Revision
		if form.Growth != nil && form.Growth.Token == command.Token {
			form.Growth = nil
		}
	}
	return netcode.RoomSignalResult{}
}

func (w *formationExpedition) updatePlanarGrowth(raw []byte, input *netcode.TickInput) (netcode.RoomSignalResult, error) {
	rejected := netcode.RoomSignalResult{Rejected: true}
	command, valid := combat.DecodeGrowthCommand(raw)
	form := w.forms[command.Seat]
	if !valid || w.dungeon != nil || form == nil {
		return rejected, nil
	}
	switch command.Phase {
	case "prepare":
		if form.Growth.Held(input.Tick) || form.LastCombat != 0 && input.Tick-form.LastCombat <= 5*netcode.Tick(w.rate) {
			return rejected, nil
		}
		snapshot := combat.GrowthSnapshot{ID: form.ID, Active: form.Active, Slots: slices.Clone(form.Slots), Health: make(map[string]int32)}
		for id, body := range form.Fighters {
			if body.Actor != 0 && (body.ExitAfter != 0 || w.hasPendingEffects(body.Actor)) {
				return rejected, nil
			}
			health := *body.Profile.Attributes.Effective().MaxHealth
			if index := slices.Index(w.players, body.Actor); body.Actor != 0 && index >= 0 {
				health = w.fighters[index].health
			} else if body.Profile.Health != nil {
				health = *body.Profile.Health
			}
			snapshot.Health[id] = health
		}
		result := combat.GrowthResult(snapshot)
		if !result.Rejected {
			form.Growth = &combat.GrowthLease{Token: command.Token, Until: input.Tick + 5*netcode.Tick(w.rate)}
		}
		return result, nil
	case "release":
		if form.Growth != nil && form.Growth.Token == command.Token {
			form.Growth = nil
		}
	case "apply":
		if command.Formation.Revision <= form.Revision {
			if form.Growth != nil && form.Growth.Token == command.Token {
				form.Growth = nil
			}
			return netcode.RoomSignalResult{}, nil
		}
		if form.Growth.Held(input.Tick) && form.Growth.Token != command.Token {
			return netcode.RoomSignalResult{Rejected: true, Payload: []byte("busy")}, nil
		}
		if command.Formation.ID != form.ID || !slices.EqualFunc(form.Slots, command.Formation.Members,
			func(id string, member combat.FormationMember) bool { return id == member.ID }) {
			return rejected, nil
		}
		current := form.Fighters[form.Active]
		index := slices.Index(w.players, current.Actor)
		if index < 0 {
			return rejected, nil
		}
		if w.hasPendingEffects(current.Actor) || w.next >= ArenaNPC {
			return netcode.RoomSignalResult{Rejected: true, Payload: []byte("busy")}, nil
		}
		for _, member := range command.Formation.Members {
			body := form.Fighters[member.ID]
			if body != current && body.Actor != 0 {
				return netcode.RoomSignalResult{Rejected: true, Payload: []byte("busy")}, nil
			}
		}
		spawn := &combat.SpawnPosition{X: w.fighters[index].x, Z: w.fighters[index].z}
		if err := w.parkBody(input, current); err != nil {
			return rejected, err
		}
		for _, member := range command.Formation.Members {
			body := form.Fighters[member.ID]
			maximum := *member.Profile.Attributes.Effective().MaxHealth
			health := maximum
			if body.Profile.Health != nil {
				health = min(health, *body.Profile.Health)
			}
			if member.ID == command.Heal && health > 0 {
				health = maximum
			}
			passage := body.Profile.Passage
			if passage != nil {
				passage.Health = health
			}
			body.FormationMember = member
			body.Profile.Health, body.Profile.Passage = &health, passage
		}
		for _, member := range command.Benched {
			body := form.Fighters[member.ID]
			if body != nil && !slices.Contains(form.Slots, member.ID) {
				passage := body.Profile.Passage
				body.FormationMember = member
				body.Profile.Passage = passage
				if passage != nil {
					passage.Health = *member.Profile.Health
				}
			}
		}
		if err := w.joinBody(input, current, spawn, form.Activity); err != nil {
			return rejected, err
		}
		form.Revision = command.Formation.Revision
		if form.Growth != nil && form.Growth.Token == command.Token {
			form.Growth = nil
		}
	}
	return netcode.RoomSignalResult{}, nil
}
