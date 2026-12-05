//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) spatialCharacterEffect(raw []byte) netcode.RoomSignalResult {
	command, valid := combat.DecodeCharacterEffectCommand(raw)
	seat := w.state.Seats[command.Seat]
	if !valid || w.state.Dungeon.frozen() && command.Phase == combat.FormationPrepare {
		return netcode.RoomSignalResult{Rejected: true}
	}
	if seat == nil || seat.Formation == nil {
		return combat.ProjectionSeatGone()
	}
	form := seat.Formation
	if command.Phase == combat.FormationRelease {
		if form.EffectHold.Matches(command.Token) {
			form.EffectHold = nil
		}
		return netcode.RoomSignalResult{}
	}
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
		effect := combat.CharacterEffect{Health: command.Health, Revive: command.Target == combat.EffectDowned}
		target.Health = effect.HealthAfter(target.Health, target.MaxHealth)
		target.Buffs = combat.ReplaceStoredBuffs(target.Buffs, command.Buffs, w.state.Tick, w.config.TicksPerSecond)
		form.Revision = command.Revision
		if form.EffectHold.Matches(command.Token) {
			form.EffectHold = nil
		}
		return netcode.RoomSignalResult{}
	}
	if !form.Hold.Allows(w.state.Tick, seat.Revival.Accident != "", w.guardThreatens(command.Seat), command.InCombat) ||
		form.EffectHold != nil && w.state.Tick < form.EffectHold.Until && !form.EffectHold.Matches(command.Token) {
		return netcode.RoomSignalResult{Rejected: true}
	}
	progress := combat.FormationProgress{ID: form.ID, Revision: form.Revision, Active: form.Bodies[form.Active].ID,
		Health: make(map[string]int32, len(form.Bodies))}
	for _, body := range form.Bodies {
		progress.Slots = append(progress.Slots, body.ID)
		progress.Health[body.ID] = body.Health
	}
	result := combat.CharacterEffectResult(command, combat.CharacterEffectTarget{FormationProgress: progress, MaxHealth: target.MaxHealth})
	if !result.Rejected {
		form.EffectHold = &combat.CharacterEffectHold{Token: command.Token, Character: command.Character,
			Until: w.state.Tick + combat.FoodEffectHoldSeconds*netcode.Tick(w.config.TicksPerSecond)}
	}
	return result
}

func (w *formationExpedition) planarCharacterEffect(raw []byte, tick netcode.Tick) (netcode.RoomSignalResult, error) {
	command, valid := combat.DecodeCharacterEffectCommand(raw)
	form := w.forms[command.Seat]
	if !valid || w.dungeon.frozen() && command.Phase == combat.FormationPrepare {
		return netcode.RoomSignalResult{Rejected: true}, nil
	}
	if form == nil {
		return combat.ProjectionSeatGone(), nil
	}
	if command.Phase == combat.FormationRelease {
		if form.EffectHold.Matches(command.Token) {
			form.EffectHold = nil
		}
		return netcode.RoomSignalResult{}, nil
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
		if err := w.healPlanarFighter(target, command.Health, command.Target == combat.EffectDowned); err != nil {
			return netcode.RoomSignalResult{}, err
		}
		form.Revision = command.Revision
		target.Buffs = combat.ReplaceStoredBuffs(target.Buffs, command.Buffs, tick, w.rate)
		if form.EffectHold.Matches(command.Token) {
			form.EffectHold = nil
		}
		return netcode.RoomSignalResult{}, nil
	}
	if !form.Hold.Allows(tick, form.Revival.Accident != "", w.formationInCombat(command.Seat), command.InCombat) ||
		form.EffectHold != nil && tick < form.EffectHold.Until && !form.EffectHold.Matches(command.Token) {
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
	result := combat.CharacterEffectResult(command, combat.CharacterEffectTarget{FormationProgress: progress,
		MaxHealth: *target.Profile.Attributes.Effective().MaxHealth})
	if !result.Rejected {
		form.EffectHold = &combat.CharacterEffectHold{Token: command.Token, Character: command.Character,
			Until: tick + combat.FoodEffectHoldSeconds*netcode.Tick(w.rate)}
	}
	return result, nil
}

func (w *formationExpedition) applyPlanarSkillEffects(input netcode.TickInput, frame *netcode.Frame) error {
	changed := false
	for i, command := range input.Commands {
		effect, found := w.layout.ResolvedSkillEffects[command.Kind]
		if !found || !frame.CommandApplied[i] {
			continue
		}
		if skill := w.projectiles.skills[command.Kind]; skill.Hold != nil && len(command.Payload) == projectileCastBytes+1 &&
			command.Payload[projectileCastBytes] != combat.ChargeRelease {
			continue
		}
		form := w.forms[w.rewardSeats[command.Actor]]
		if form == nil {
			continue
		}
		for _, body := range form.Fighters {
			if body.Actor != command.Actor {
				continue
			}
			if err := w.healPlanarFighter(body, effect.Health, effect.Revive); err != nil {
				return err
			}
			body.Buffs = combat.ApplySkillBuff(body.Buffs, effect.Restriction, input.Tick, w.rate)
			changed = true
			break
		}
	}
	if changed {
		frame.Actors = w.frameActors()
	}
	return nil
}

func (w *spatialExpedition) applySpatialSkillEffect(fighter *spatialFighter, action uint32) {
	if effect, found := w.layout.ResolvedSkillEffects[action]; found {
		fighter.Health = effect.HealthAfter(fighter.Health, fighter.MaxHealth)
		fighter.Buffs = combat.ApplySkillBuff(fighter.Buffs, effect.Restriction, w.state.Tick, w.config.TicksPerSecond)
	}
}

func (w *formationExpedition) healPlanarFighter(target *formationFighter, amount int32, revive bool) error {
	if amount == 0 {
		return nil
	}
	if index := slices.Index(w.players, target.Actor); target.Actor != 0 && index >= 0 {
		if (w.fighters[index].health == 0) == revive {
			health := w.lib.recoverExpeditionPlayer(w.handle, index, amount)
			if health < 0 {
				return errors.New("cannot heal the expedition fighter")
			}
			w.fighters[index].health = health
		}
	} else if target.Profile.Health != nil && (*target.Profile.Health == 0) == revive {
		health := min(*target.Profile.Health+amount, *target.Profile.Attributes.Effective().MaxHealth)
		target.Profile.Health = &health
		if target.Profile.Passage != nil {
			passage := *target.Profile.Passage
			passage.Health = health
			target.Profile.Passage = &passage
		}
	}
	return nil
}
