//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionActivityBoundsAndHealthSurviveCheckpoint(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(0)
	layout.Blockers = nil
	camp := layout.Camp
	layout.RevivalPoints = []exploration.RevivalPoint{{Key: "camp", Position: camp, Radius: 30, Automatic: true}}
	world := residencyWorld(t, lib, layout)
	const actorID netcode.ActorID = 7
	health := int32(63)
	policy := &combat.ActivityPolicy{Revision: 1, Bounds: &combat.ActivityBounds{
		Min: combat.SpawnPosition{X: camp.X - 200, Z: camp.Z - 200},
		Max: combat.SpawnPosition{X: camp.X + 200, Z: camp.Z + 200},
	}}
	initial, err := json.Marshal(combat.PlayerProfile{Spawn: &camp, Activity: policy, Health: &health, Campaign: true})
	if err != nil {
		t.Fatal(err)
	}
	residencyStep(t, world, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: actorID, Join: true, Initial: initial}}})
	movement := netcode.TickInput{Players: []netcode.PlayerInput{{Actor: actorID, Observing: true, Move: netcode.Direction{X: 1}}}}
	for range 14 {
		residencyStep(t, world, movement)
	}
	saved, err := world.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	recovered := residencyWorld(t, lib, layout)
	if err := recovered.RestoreReplayState(saved); err != nil {
		t.Fatal(err)
	}
	state := residencyActor(t, residencyStep(t, recovered, movement), actorID)
	if state.X <= camp.X || state.X > policy.Bounds.Max.X || combat.ReadView(state).GetHealth() != health {
		t.Fatalf("checkpoint lost the activity boundary or the saved health: %+v", state)
	}
	update, err := json.Marshal(combat.ActivityUpdate{Seat: actorID, Policy: combat.ActivityPolicy{Revision: 2}})
	if err != nil {
		t.Fatal(err)
	}
	movement.Signals = []netcode.RoomSignal{{Name: combat.ActivitySignal, Payload: update}}
	residencyStep(t, recovered, movement)
	movement.Signals = nil
	state = residencyActor(t, residencyStep(t, recovered, movement), actorID)
	if state.X <= policy.Bounds.Max.X {
		t.Fatalf("completing the activity did not release the boundary: %+v", state)
	}
	if lib.restoreExpeditionPlayer(recovered.handle, 0, 0, 0) != 0 {
		t.Fatal("could not restore a defeated campaign character")
	}
	dead := residencyActor(t, residencyStep(t, recovered, netcode.TickInput{}), actorID)
	if combat.ReadView(dead).GetHealth() != 0 {
		t.Fatal("a fresh checkpoint must be able to represent zero health")
	}
	revive, err := json.Marshal(combat.ReviveInPlace{Actor: actorID, Revision: dead.MotionRevision})
	if err != nil {
		t.Fatal(err)
	}
	state = residencyActor(t, residencyStep(t, recovered, netcode.TickInput{
		Signals: []netcode.RoomSignal{{Name: combat.ReviveInPlaceSignal, Payload: revive}},
	}), actorID)
	if state.X != dead.X || state.Z != dead.Z || state.MotionRevision == dead.MotionRevision || combat.ReadView(state).GetHealth() == 0 {
		t.Fatalf("in-place revival did not restore the actor at the defeated position: %+v", state)
	}

	if lib.restoreExpeditionPlayer(recovered.handle, 0, 0, 0) != 0 {
		t.Fatal("could not restore a second defeat")
	}
	dead = residencyActor(t, residencyStep(t, recovered, netcode.TickInput{}), actorID)
	revive, err = json.Marshal(combat.ReviveInPlace{Actor: actorID, Revision: dead.MotionRevision, Beacon: "camp"})
	if err != nil {
		t.Fatal(err)
	}
	frame := residencyStep(t, recovered, netcode.TickInput{
		Signals: []netcode.RoomSignal{{Name: combat.ReviveInPlaceSignal, Payload: revive}},
	})
	state = residencyActor(t, frame, actorID)
	view := combat.ReadView(state)
	if state.X != camp.X || state.Z != camp.Z || state.MotionRevision == dead.MotionRevision || view.GetHealth() != view.GetMaxHealth() {
		t.Fatalf("a named beacon did not move and heal the actor: %+v", state)
	}
}

func TestExpeditionRevivalPointProtectsAgainstGuards(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.DetectionRange = 3_000
	layout.Guards = []exploration.Point{{X: layout.Camp.X, Z: layout.Camp.Z + 500}}
	layout.MonsterExclusionZones = []exploration.MonsterExclusionZone{{Position: layout.Camp, Radius: 300}}
	protected := residencyWorld(t, lib, layout)
	layout.MonsterExclusionZones = nil
	ordinary := residencyWorld(t, lib, layout)
	const actor netcode.ActorID = 7
	input := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: actor, Join: true}}, Players: []netcode.PlayerInput{{Actor: actor, Observing: true}}}
	residencyStep(t, protected, input)
	residencyStep(t, ordinary, input)
	input.Seats = nil
	var safeFrame, normalFrame netcode.Frame
	for range 300 {
		safeFrame = residencyStep(t, protected, input)
		normalFrame = residencyStep(t, ordinary, input)
	}
	safe := combat.ReadView(residencyActor(t, safeFrame, actor))
	normal := combat.ReadView(residencyActor(t, normalFrame, actor))
	if safe.GetHealth() != safe.GetMaxHealth() || normal.GetHealth() >= normal.GetMaxHealth() {
		t.Fatalf("protected point changed the wrong damage result: protected %d, ordinary %d", safe.GetHealth(), normal.GetHealth())
	}
}
