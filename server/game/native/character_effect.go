//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) spatialRevivalEffect(raw []byte) netcode.RoomSignalResult {
	command, valid := combat.DecodeRevivalEffectCommand(raw)
	seat := w.state.Seats[command.Seat]
	if !valid || w.state.Dungeon != nil {
		return netcode.RoomSignalResult{Rejected: true}
	}
	if seat == nil || seat.Formation == nil {
		return combat.ProjectionSeatGone()
	}
	form := seat.Formation
	if command.Revision != 0 && command.Revision <= form.Revision {
		return netcode.RoomSignalResult{}
	}
	index := slices.IndexFunc(form.Bodies, func(body spatialFormationBody) bool { return body.ID == command.Character })
	if index < 0 || form.Bodies[index].Trial {
		return netcode.RoomSignalResult{Rejected: true}
	}
	target := &form.Bodies[index]
	if command.Revision != 0 {
		if form.ID != command.Formation {
			return netcode.RoomSignalResult{Rejected: true, Payload: []byte("formation_changed")}
		}
		if target.Health == 0 {
			target.Health = min(command.Health, target.MaxHealth)
		}
		form.Revision = command.Revision
		return netcode.RoomSignalResult{}
	}
	if !form.Hold.Allows(w.state.Tick, seat.Revival.Accident != "", w.guardThreatens(command.Seat), command.InCombat) {
		return netcode.RoomSignalResult{Rejected: true}
	}
	progress := combat.FormationProgress{ID: form.ID, Revision: form.Revision, Active: form.Bodies[form.Active].ID,
		Health: make(map[string]int32, len(form.Bodies))}
	for _, body := range form.Bodies {
		progress.Slots = append(progress.Slots, body.ID)
		progress.Health[body.ID] = body.Health
	}
	return combat.RevivalEffectResult(command, combat.RevivalEffectTarget{FormationProgress: progress, MaxHealth: target.MaxHealth})
}

func (w *formationExpedition) planarRevivalEffect(raw []byte, tick netcode.Tick) (netcode.RoomSignalResult, error) {
	command, valid := combat.DecodeRevivalEffectCommand(raw)
	form := w.forms[command.Seat]
	if !valid || w.layout.Home || w.dungeon != nil {
		return netcode.RoomSignalResult{Rejected: true}, nil
	}
	if form == nil {
		return combat.ProjectionSeatGone(), nil
	}
	if command.Revision != 0 && command.Revision <= form.Revision {
		return netcode.RoomSignalResult{}, nil
	}
	target := form.Fighters[command.Character]
	if target == nil || target.Trial || !slices.Contains(form.Slots, command.Character) {
		return netcode.RoomSignalResult{Rejected: true}, nil
	}
	if command.Revision != 0 {
		if form.ID != command.Formation {
			return netcode.RoomSignalResult{Rejected: true, Payload: []byte("formation_changed")}, nil
		}
		if err := w.revivePlanarFighter(target, command.Health); err != nil {
			return netcode.RoomSignalResult{}, err
		}
		form.Revision = command.Revision
		return netcode.RoomSignalResult{}, nil
	}
	if !form.Hold.Allows(tick, form.Revival.Accident != "", w.formationInCombat(form, tick), command.InCombat) {
		return netcode.RoomSignalResult{Rejected: true}, nil
	}
	progress := combat.FormationProgress{ID: form.ID, Revision: form.Revision, Active: form.Active, Slots: form.Slots,
		Health: make(map[string]int32, len(form.Slots))}
	for _, id := range form.Slots {
		body := form.Fighters[id]
		if index := slices.Index(w.players, body.Actor); body.Actor != 0 && index >= 0 {
			progress.Health[id] = w.fighters[index].health
		} else if body.Profile.Health != nil {
			progress.Health[id] = *body.Profile.Health
		} else {
			progress.Health[id] = *body.Profile.Attributes.Effective().MaxHealth
		}
	}
	return combat.RevivalEffectResult(command, combat.RevivalEffectTarget{FormationProgress: progress,
		MaxHealth: *target.Profile.Attributes.Effective().MaxHealth}), nil
}

func (w *formationExpedition) revivePlanarFighter(target *formationFighter, amount int32) error {
	if index := slices.Index(w.players, target.Actor); target.Actor != 0 && index >= 0 {
		if w.fighters[index].health == 0 {
			health := w.lib.recoverExpeditionPlayer(w.handle, index, amount)
			if health < 0 {
				return errors.New("cannot revive the expedition fighter")
			}
			w.fighters[index].health = health
		}
	} else if target.Profile.Health != nil && *target.Profile.Health == 0 {
		health := min(amount, *target.Profile.Attributes.Effective().MaxHealth)
		target.Profile.Health, target.Profile.Passage = &health, nil
	}
	return nil
}
