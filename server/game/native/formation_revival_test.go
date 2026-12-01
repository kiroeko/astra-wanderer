//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionBeaconRestoresOnlyOccupyingFormation(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.RevivalPoints = []exploration.RevivalPoint{{Key: "camp", Position: layout.Camp, Radius: 150}}
	cfg := netcode.DefaultRoomConfig()
	cfg.MaxPlayers = 2
	newWorld := func() *formationExpedition {
		t.Helper()
		world, err := lib.NewFormationExpedition(&layout)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = world.Close() })
		w := world.(*formationExpedition)
		if err := w.ConfigureRoom(cfg); err != nil {
			t.Fatal(err)
		}
		return w
	}
	profile := func(spawn exploration.Point) []byte {
		t.Helper()
		hurt, down, almostFull := int32(50), int32(0), int32(195)
		data, err := json.Marshal(combat.PlayerProfile{Spawn: &spawn, Formation: &combat.FormationAdmission{
			ID: "team", Active: "alpha", Members: []combat.FormationMember{
				{ID: "alpha", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &hurt}},
				{ID: "bravo", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &down}},
				{ID: "charlie", Template: "vanguard", Profile: combat.PlayerProfile{Campaign: true, Health: &almostFull}},
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	world := newWorld()
	step := func(input netcode.TickInput) netcode.Frame {
		t.Helper()
		input.Tick = world.tick + 1
		input.Players = []netcode.PlayerInput{{Actor: 1, Observing: true}, {Actor: 2, Observing: true}}
		frame, err := world.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	stats := func(frame netcode.Frame, seat netcode.ActorID) (netcode.ActorState, combat.FormationProgress) {
		t.Helper()
		index := slices.IndexFunc(frame.Actors, func(actor netcode.ActorState) bool { return actor.ControlledBy == seat })
		if index < 0 {
			t.Fatalf("seat %d has no controlled actor", seat)
		}
		actor := frame.Actors[index]
		var state combat.FormationProgress
		if err := json.Unmarshal(actor.SeatData, &state); err != nil {
			t.Fatal(err)
		}
		return actor, state
	}
	step(netcode.TickInput{InitialWorldData: exploration.EncodeRoomStart(exploration.WorldRank{Revision: 2, Level: 2}, nil),
		Seats: []netcode.SeatChange{{Actor: 1, Join: true, Initial: profile(layout.Camp)},
			{Actor: 2, Join: true, Initial: profile(exploration.Point{X: -1_000})}}})
	for range 30 {
		step(netcode.TickInput{})
	}
	checkpoint, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	world = newWorld()
	if err := world.RestoreReplayState(checkpoint); err != nil {
		t.Fatal(err)
	}
	var frame netcode.Frame
	for world.tick < netcode.Tick(cfg.TicksPerSecond) {
		frame = step(netcode.TickInput{})
	}
	_, before := stats(frame, 1)
	if before.Health["alpha"] != 50 || before.Health["bravo"] != 0 {
		t.Fatalf("the recovery pulse ran early: %+v", before.Health)
	}
	frame = step(netcode.TickInput{})
	active, inside := stats(frame, 1)
	_, outside := stats(frame, 2)
	if inside.Health["alpha"] != 74 || inside.Health["bravo"] != 24 || inside.Health["charlie"] != 200 ||
		combat.ReadView(active).GetHealth() != 74 || outside.Health["alpha"] != 50 || outside.Health["bravo"] != 0 {
		t.Fatalf("wrong recovery at rank two: in beacon %+v, outside %+v", inside.Health, outside.Health)
	}
	frame = step(netcode.TickInput{Commands: []netcode.Command{{Actor: 1, ControlledActor: active.ID,
		Sequence: 1, Kind: combat.SwitchFighterAction, Payload: []byte{1}}}})
	revived, state := stats(frame, 1)
	if !frame.CommandApplied[0] || state.Active != "bravo" || combat.ReadView(revived).GetHealth() != 24 {
		t.Fatalf("recovered roster member could not take control: %+v", state)
	}
}
