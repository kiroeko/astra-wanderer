//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"encoding/json"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestPlanarMeleeOriginSurvivesSwitchAndCheckpoint(t *testing.T) {
	layout := residencyLayout(0)
	layout.Guards[0] = exploration.Point{X: 1220, Z: 500}
	layout.DetectionRange = 1000
	layout.Blockers = nil
	world, err := expeditionLibrary(t).NewFormationExpedition(&layout)
	if err != nil {
		t.Fatal(err)
	}
	w := world.(*formationExpedition)
	defer w.Close()
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers = 1
	if err := w.ConfigureRoom(config); err != nil {
		t.Fatal(err)
	}
	history := make(expeditionHistory)
	step := func(input netcode.TickInput) netcode.Frame {
		t.Helper()
		input.Tick = w.tick + 1
		input.Players = []netcode.PlayerInput{{Actor: 1, Observing: true}}
		frame, err := w.Step(input, history)
		if err != nil {
			t.Fatal(err)
		}
		clear(history)
		for _, actor := range frame.Actors {
			history[actor.ID] = actor
		}
		return frame
	}
	damage := int32(5_000)
	fighter := combat.FormationMember{ID: "fighter", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true,
		Attributes: combat.FighterAttributes{Damage: &damage}}}
	ally := fighter
	ally.ID = "ally"
	first := step(netcode.TickInput{Seats: []netcode.SeatChange{spatialCampaignJoin(t, fighter.ID, fighter, ally)}})
	if !w.formationInCombat(1) {
		t.Fatal("the guard locked the player before its first attack, but combat was not active")
	}
	body := dungeonFighter(t, first, 1)
	const sequence = 29
	payload := binary.LittleEndian.AppendUint32(nil, body.MotionRevision)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
	frame := step(netcode.TickInput{Commands: []netcode.Command{{
		Actor: 1, ControlledActor: body.ID, Kind: ArenaMelee, Sequence: sequence, Payload: payload, ViewTick: 1,
	}}})
	if !frame.CommandApplied[0] {
		t.Fatal("did not accept melee command")
	}
	if !slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
		return event.Kind == ArenaWindupEvent && event.Source == body.ID && event.Origin != nil &&
			event.Origin.Actor == 1 && event.Origin.Sequence == sequence && event.Origin.Ordinal == 0
	}) {
		t.Fatal("windup lost the original input")
	}
	frame = step(netcode.TickInput{Commands: []netcode.Command{{
		Actor: 1, ControlledActor: body.ID, Kind: combat.SwitchFighterAction, Sequence: sequence + 1, Payload: []byte{1},
	}}})
	if !frame.CommandApplied[0] || dungeonFighter(t, frame, 1).ID == body.ID {
		t.Fatal("did not switch during windup")
	}
	checkpoint, err := w.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.RestoreReplayState(checkpoint); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		frame = step(netcode.TickInput{})
		if !slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
			return event.Kind == ArenaHitEvent && event.Source == body.ID && event.Target == ArenaNPC && event.Origin != nil &&
				event.Origin.Actor == 1 && event.Origin.Sequence == sequence && event.Origin.Ordinal == 1
		}) {
			continue
		}
		if w.formationInCombat(1) {
			t.Fatal("a defeated guard still obstructed growth or a formation edit")
		}
		for _, event := range frame.Events {
			if event.Kind != ArenaDefeatedEvent || event.Target != ArenaNPC {
				continue
			}
			var credit struct {
				Rosters map[netcode.ActorID][]string `json:"rosters"`
			}
			if err := json.Unmarshal(event.ServerData, &credit); err != nil || !slices.Equal(credit.Rosters[1], []string{fighter.ID, ally.ID}) {
				t.Fatalf("the positively engaged team received the wrong affinity roster: %+v (%v)", credit, err)
			}
			return
		}
		t.Fatal("the melee impact did not defeat the guard")
	}
	t.Fatal("the outgoing fighter's hit lost its origin after restore")
}
