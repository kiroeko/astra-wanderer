//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestPlanarFoodEffectAppliesOnlyToItsFighter(t *testing.T) {
	layout := residencyLayout(0)
	layout.Blockers, layout.Guards = nil, nil
	world, err := expeditionLibrary(t).NewFormationExpedition(&layout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = world.Close() })
	w := world.(*formationExpedition)
	if err := w.ConfigureRoom(netcode.DefaultRoomConfig()); err != nil {
		t.Fatal(err)
	}
	hurt, down := int32(83), int32(0)
	entry := spatialCampaignJoin(t, "fighting",
		combat.FormationMember{ID: "fighting", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &hurt}},
		combat.FormationMember{ID: "down", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &down}})
	step := func(input netcode.TickInput) netcode.Frame {
		t.Helper()
		input.Tick = w.tick + 1
		input.Players = []netcode.PlayerInput{{Actor: 1, Observing: true}}
		frame, err := w.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	step(netcode.TickInput{Seats: []netcode.SeatChange{entry}})
	form := w.forms[1]
	w.last.npcCount = 1
	w.npcs[0] = expeditionNPC{code: 1, fighter: fighterView{health: 1, focusTargetPlusOne: 1}}
	effect := func(cmd combat.CharacterEffectCommand) netcode.RoomSignalResult {
		t.Helper()
		body, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		return step(netcode.TickInput{Signals: []netcode.RoomSignal{{Name: combat.CharacterEffectSignal, Payload: body}}}).SignalResults[0]
	}
	command := combat.CharacterEffectCommand{Seat: 1, Character: "down", Phase: combat.FormationPrepare, Token: "test-food",
		Target: combat.EffectDowned}
	if !effect(command).Rejected {
		t.Fatal("used an out-of-combat effect during a fight")
	}
	command.InCombat = true
	observed := effect(command)
	var target combat.CharacterEffectTarget
	if observed.Rejected || json.Unmarshal(observed.Payload, &target) != nil || !target.ValidFor("down", combat.EffectDowned) {
		t.Fatalf("downed fighter was not eligible in combat: %+v", observed)
	}
	command.Formation, command.Revision, command.Health = target.ID, target.Revision+1, 100
	command.Phase = combat.FormationApply
	if applied := effect(command); applied.Rejected {
		t.Fatalf("committed revival failed: %+v", applied)
	}
	if health := form.Fighters["down"].Profile.Health; health == nil || *health != 100 {
		t.Fatalf("revival did not apply to the downed body: %v", health)
	}
	form.Fighters["down"].Profile.Health = &down
	if replay := effect(command); replay.Rejected || *form.Fighters["down"].Profile.Health != 0 || w.fighters[0].health != 83 {
		t.Fatal("replaying a completed effect changed the target or another fighter")
	}
}
