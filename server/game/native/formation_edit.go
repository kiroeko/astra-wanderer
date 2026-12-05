//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *formationExpedition) stageFormationSignals(input netcode.TickInput, translated *netcode.TickInput) ([]int, []netcode.RoomSignalResult, error) {
	indices := make([]int, 0, len(input.Signals))
	results := make([]netcode.RoomSignalResult, len(input.Signals))
	for index, signal := range input.Signals {
		switch signal.Name {
		case combat.CharacterEffectSignal:
			result, err := w.planarCharacterEffect(signal.Payload, input.Tick)
			if err != nil {
				return nil, nil, err
			}
			results[index] = result
		case combat.GrowthSignal:
			result, err := w.updatePlanarGrowth(signal.Payload, translated)
			if err != nil {
				return nil, nil, err
			}
			results[index] = result
		case combat.DungeonInteractSignal:
			applied, err := w.dungeonInteraction(signal.Payload, input.Players, translated)
			if err != nil {
				return nil, nil, err
			}
			results[index].Rejected = !applied
		case combat.DungeonReturnSignal:
			reason := string(signal.Payload)
			if !w.dungeon.mayReturn(reason) {
				results[index].Rejected = true
				continue
			}
			w.dungeon.returnNow(reason)
			if err := w.stopDungeonGuards(&netcode.Frame{}); err != nil {
				return nil, nil, err
			}
		case combat.EditFormationSignal:
			result, err := w.editFormation(translated, signal.Payload)
			if err != nil {
				return nil, nil, err
			}
			results[index] = result
		case combat.ReviveInPlaceSignal:
			if w.dungeon != nil {
				results[index].Rejected = true
				continue
			}
			var revive combat.ReviveInPlace
			if json.Unmarshal(signal.Payload, &revive) == nil {
				for _, form := range w.forms {
					if form.Fighters[form.Active].Actor == revive.Actor {
						valid, also := w.formationRevival(form, revive)
						if !valid {
							results[index].Rejected = true
							break
						}
						for _, member := range also {
							raw, err := json.Marshal(member)
							if err != nil {
								return nil, nil, err
							}
							indices = append(indices, -1)
							translated.Signals = append(translated.Signals, netcode.RoomSignal{Name: signal.Name, Payload: raw})
						}
						break
					}
				}
			}
			if !results[index].Rejected {
				indices = append(indices, index)
				translated.Signals = append(translated.Signals, signal)
			}
		case combat.ActivitySignal:
			var update combat.ActivityUpdate
			if json.Unmarshal(signal.Payload, &update) != nil || update.Seat == 0 ||
				update.Seat >= firstFormationActor || !w.validActivity(update.Policy) {
				results[index].Rejected = true
				continue
			}
			if form := w.forms[update.Seat]; form != nil {
				if form.Activity != nil && update.Policy.Revision < form.Activity.Revision {
					continue
				}
				form.Activity = &update.Policy
				update.Seat = form.Fighters[form.Active].Actor
				payload, err := json.Marshal(update)
				if err != nil {
					return nil, nil, err
				}
				signal.Payload = payload
			}
			indices = append(indices, index)
			translated.Signals = append(translated.Signals, signal)
		default:
			indices = append(indices, index)
			translated.Signals = append(translated.Signals, signal)
		}
	}
	return indices, results, nil
}

func (w *formationExpedition) formationRevival(form *formationSeat, revive combat.ReviveInPlace) (bool, []combat.ReviveInPlace) {
	if revive.Accident != "" {
		if revive.Accident != form.Revival.Accident {
			return false, nil
		}
		if _, _, valid := w.revivalPosition(revive); !valid {
			return false, nil
		}
		form.Revival.Accident, form.Revival.Due, form.LastBeacon = "", 0, ""
		return true, nil
	}
	if form.Revival.Accident != "" || w.dungeon.frozen() || w.layout.Dungeon != nil && !w.layout.Dungeon.Quest {
		return false, nil
	}
	var also []combat.ReviveInPlace
	for _, id := range form.Slots {
		body := form.Fighters[id]
		if body.Actor == 0 {
			if body.Profile.Health == nil || *body.Profile.Health > 0 {
				return false, nil
			}
			continue
		}
		index := slices.Index(w.players, body.Actor)
		if index < 0 {
			return false, nil
		}
		command := combat.ReviveInPlace{Actor: body.Actor, Revision: w.revisions[index], Beacon: revive.Beacon}
		if id == form.Active {
			command = revive
		}
		if _, _, valid := w.revivalPosition(command); !valid {
			return false, nil
		}
		if id != form.Active {
			also = append(also, command)
		}
	}
	for _, id := range form.Slots {
		body := form.Fighters[id]
		if body.Actor == 0 {
			body.Profile.Health, body.Profile.Passage = nil, nil
		}
	}
	form.LastBeacon = ""
	return true, also
}

func (w *formationExpedition) editFormation(input *netcode.TickInput, raw []byte) (netcode.RoomSignalResult, error) {
	rejected := netcode.RoomSignalResult{Rejected: true}
	edit, valid := combat.DecodeFormationEdit(raw)
	if !valid {
		return rejected, nil
	}
	form := w.forms[edit.Seat]
	if form == nil {
		return combat.ProjectionSeatGone(), nil
	}
	next := edit.Formation
	if edit.Phase == combat.FormationRelease || edit.Phase == combat.FormationApply && next.Revision <= form.Revision {
		if form.Hold.Matches(edit.Token) {
			form.Hold = nil
		}
		return netcode.RoomSignalResult{}, nil
	}
	if w.dungeon != nil {
		return netcode.RoomSignalResult{Rejected: true, Payload: []byte("invalid_formation")}, nil
	}
	newSlots := make([]string, 0, len(next.Members))
	for _, member := range next.Members {
		newSlots = append(newSlots, member.ID)
	}
	same := form.ID == next.ID && slices.Equal(form.Slots, newSlots)
	if edit.Phase == combat.FormationPrepare {
		if next.Revision <= form.Revision || form.Hold.Held(input.Tick) || w.layout.ForbidCharacterSwitch ||
			form.Activity != nil && form.Activity.LockCharacterSwitch {
			return rejected, nil
		}
		active := form.Active
		if !same {
			index := slices.Index(w.players, form.Fighters[active].Actor)
			if index < 0 || w.fighters[index].health <= 0 || w.formationWithdrawing(form) ||
				!form.Hold.Allows(input.Tick, form.Revival.Accident != "", w.formationInCombat(edit.Seat), false) {
				return rejected, nil
			}
			active = next.PreferredLivingMember(active, func(member combat.FormationMember) bool {
				if body := form.Fighters[member.ID]; body != nil {
					if body.Actor != 0 {
						index := slices.Index(w.players, body.Actor)
						return index >= 0 && w.fighters[index].health > 0
					}
					return body.Alive()
				}
				return member.Alive()
			})
			if active == "" || active != form.Active && w.next >= ArenaNPC {
				return rejected, nil
			}
		}
		form.Hold = combat.HoldFormation(edit.Token, input.Tick, w.rate)
		return netcode.RoomSignalResult{Payload: []byte(active)}, nil
	}
	busy := netcode.RoomSignalResult{Rejected: true, Payload: []byte(combat.ProjectionBusy)}
	if form.Hold.Held(input.Tick) && !form.Hold.Matches(edit.Token) {
		return busy, nil
	}
	if !same || form.Active != next.Active {
		if next.Active != form.Active && (w.formationWithdrawing(form) || w.next >= ArenaNPC) {
			return busy, nil
		}
		current := form.Fighters[form.Active]
		index := slices.Index(w.players, current.Actor)
		if index < 0 {
			return busy, nil
		}
		for _, member := range next.Members {
			body := form.Fighters[member.ID]
			if body == nil {
				form.Fighters[member.ID] = &formationFighter{FormationMember: member,
					Buffs: combat.StartLiveBuffs(member.Profile.TimedBuffs, input.Tick, w.rate)}
			} else if !slices.Contains(form.Slots, member.ID) && body.Actor == 0 {
				member.Profile.Health, member.Profile.Passage = body.Profile.Health, body.Profile.Passage
				body.FormationMember = member
			}
		}
		if next.Active != form.Active {
			spawn := &combat.SpawnPosition{X: w.fighters[index].x, Z: w.fighters[index].z}
			w.cancelPlanarCharges(index, true, &w.canceledCharges)
			if err := w.parkBody(input, current); err != nil {
				return rejected, err
			}
			if err := w.joinBody(input, form.Fighters[next.Active], spawn, form.Activity); err != nil {
				return rejected, err
			}
		}
	}
	form.ID, form.Revision, form.Active, form.Slots = next.ID, next.Revision, next.Active, newSlots
	if form.Hold.Matches(edit.Token) {
		form.Hold = nil
	}
	return netcode.RoomSignalResult{Payload: []byte(form.Active)}, nil
}

func (w *formationExpedition) formationWithdrawing(form *formationSeat) bool {
	for _, body := range form.Fighters {
		if body.Actor != 0 && (body.ExitAfter != 0 || w.hasPendingEffects(body.Actor)) {
			return true
		}
	}
	return false
}

func (w *formationExpedition) formationInCombat(seat netcode.ActorID) bool {
	for _, npc := range w.npcs[:w.last.npcCount] {
		if npc.fighter.health > 0 && w.guardFocusSeat(npc) == seat {
			return true
		}
	}
	return false
}
