//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type expeditionFormationCheckpoint struct {
	Combat  []byte
	Forms   map[netcode.ActorID]*formationSeat
	Next    netcode.ActorID
	Dungeon *dungeonCombatState `json:",omitempty"`
}

func (w *formationExpedition) SaveReplayState() ([]byte, error) {
	combatState, err := w.expedition.SaveReplayState()
	if err != nil {
		return nil, err
	}
	return json.Marshal(expeditionFormationCheckpoint{Combat: combatState, Forms: w.forms, Next: w.next, Dungeon: w.dungeon})
}

func (w *formationExpedition) RestoreReplayState(data []byte) error {
	var state expeditionFormationCheckpoint
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	if state.Forms == nil || state.Next < firstFormationActor || state.Next > ArenaNPC {
		return errors.New("invalid formation checkpoint")
	}
	seen := make(map[netcode.ActorID]bool)
	for seat, form := range state.Forms {
		if seat == 0 || form == nil || form.ControlSince == 0 || len(form.Slots) == 0 ||
			len(form.Slots) > combat.FormationSize || !slices.Contains(form.Slots, form.Active) ||
			form.BeaconPrincipal != "" && !keys.Valid(form.BeaconPrincipal, 64) {
			return errors.New("invalid formation in checkpoint")
		}
		for _, slot := range form.Slots {
			if form.Fighters[slot] == nil {
				return errors.New("missing formation member in checkpoint")
			}
		}
		if form.Fighters[form.Active].Actor == 0 {
			return errors.New("formation checkpoint has no active actor")
		}
		for id, body := range form.Fighters {
			if body == nil || body.ID != id || body.Profile.Validate() != nil || body.Actor != 0 &&
				(body.Actor < firstFormationActor || body.Actor >= state.Next || seen[body.Actor]) {
				return errors.New("invalid formation actor in checkpoint")
			}
			seen[body.Actor] = true
		}
	}
	w.forms, w.next = state.Forms, state.Next
	w.indexRewardSeats()
	if err := w.expedition.RestoreReplayState(state.Combat); err != nil {
		return err
	}
	if !state.Dungeon.valid(w.layout.DungeonTargets, w.layout.DungeonRetries, w.tick) {
		return errors.New("invalid dungeon progress in the formation checkpoint")
	}
	if state.Dungeon != nil && state.Dungeon.Attempt != w.guardGeneration+1 {
		return errors.New("dungeon attempt does not match its native combat checkpoint")
	}
	w.dungeon = state.Dungeon
	w.guardsHeld = w.dungeon.preparing()
	if w.guardsHeld && w.last.npcCount != 0 {
		return errors.New("dungeon preparation checkpoint contains active guards")
	}
	for _, form := range w.forms {
		for _, fighter := range form.Fighters {
			if !w.validRevival(fighter) {
				return errors.New("invalid revival effect in the formation checkpoint")
			}
		}
		if beacon := form.Recovery; beacon != nil {
			if _, found := w.layout.Revival(beacon.Point); !found || beacon.NextPulse <= w.tick ||
				beacon.NextPulse-w.tick > netcode.Tick(w.rate) {
				return errors.New("invalid beacon recovery in the formation checkpoint")
			}
		}
	}
	for actor := range w.rewardSeats {
		if !slices.Contains(w.players, actor) {
			return errors.New("formation checkpoint actor missing from combat")
		}
	}
	return nil
}
