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
		case combat.CharacterRevivalEffectSignal:
			result, err := w.planarRevivalEffect(signal.Payload, input.Tick)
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
			var edit combat.FormationEdit
			if err := json.Unmarshal(signal.Payload, &edit); err != nil || edit.Formation.Validate() != nil || w.dungeon != nil {
				results[index].Rejected = true
				continue
			}
			changed, err := w.editFormation(translated, edit)
			if err != nil {
				return nil, nil, err
			}
			results[index].Rejected = !changed
			if changed {
				results[index].Payload = []byte(w.forms[edit.Seat].Active)
			}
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

func (w *formationExpedition) editFormation(input *netcode.TickInput, edit combat.FormationEdit) (bool, error) {
	form := w.forms[edit.Seat]
	if form == nil || form.Growth.Held(input.Tick) || edit.Formation.Revision <= form.Revision || w.layout.ForbidCharacterSwitch ||
		form.Activity != nil && form.Activity.LockCharacterSwitch {
		return false, nil
	}
	newSlots := make([]string, 0, len(edit.Formation.Members))
	for _, member := range edit.Formation.Members {
		newSlots = append(newSlots, member.ID)
	}
	if form.ID == edit.Formation.ID && slices.Equal(form.Slots, newSlots) {
		form.Revision = edit.Formation.Revision
		return true, nil
	}
	if form.LastCombat != 0 && input.Tick-form.LastCombat <= netcode.Tick(w.rate)*5 {
		return false, nil
	}
	for _, body := range form.Fighters {
		if body.Actor != 0 && (body.ExitAfter != 0 || w.hasPendingEffects(body.Actor)) {
			return false, nil
		}
	}
	current := form.Fighters[form.Active]
	if index := slices.Index(w.players, current.Actor); index < 0 || w.fighters[index].health <= 0 {
		return false, nil
	}
	var introduced []string
	for _, member := range edit.Formation.Members {
		if form.Fighters[member.ID] == nil {
			form.Fighters[member.ID] = &formationFighter{FormationMember: member}
			introduced = append(introduced, member.ID)
		} else if body := form.Fighters[member.ID]; !slices.Contains(form.Slots, member.ID) && body.Actor == 0 {
			member.Profile.Passage = body.Profile.Passage
			body.FormationMember = member
		}
	}
	oldSlots := form.Slots
	form.Slots = newSlots
	if !slices.Contains(newSlots, form.Active) {
		var changed bool
		for _, id := range newSlots {
			var err error
			changed, err = w.switchBody(input, form, id)
			if err != nil {
				return false, err
			}
			if changed {
				break
			}
		}
		if !changed {
			form.Slots = oldSlots
			for _, id := range introduced {
				delete(form.Fighters, id)
			}
			return false, nil
		}
		// Leaving the lineup happens only after combat and withdrawal end.
		// Free the removed body before the new lineup starts switching.
		if err := w.parkBody(input, current); err != nil {
			return false, err
		}
	}
	form.ID, form.Revision = edit.Formation.ID, edit.Formation.Revision
	return true, nil
}
