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

func TestDungeonGuardProgressSurvivesReplayCheckpoint(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(2)
	layout.Dungeon = &exploration.DungeonScenario{Targets: []uint32{1, 3}, LoadSeconds: 180, StreamMap: true}
	newWorld := func() *formationExpedition {
		t.Helper()
		world, err := lib.NewFormationExpedition(&layout)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = world.Close() })
		w := world.(*formationExpedition)
		config := netcode.DefaultRoomConfig()
		config.MaxPlayers = 1
		if err := w.ConfigureRoom(config); err != nil {
			t.Fatal(err)
		}
		return w
	}
	first := newWorld()
	beginDungeon(t, first, []netcode.PlayerInput{{Actor: 1, Observing: true}},
		dungeonSeat(t, 1, 200))
	part := netcode.Frame{Events: []netcode.WorldEvent{
		{Kind: ArenaDefeatedEvent, Target: ArenaNPC},
		{Kind: ArenaDefeatedEvent, Target: ArenaNPC + 1},
		{Kind: ArenaDefeatedEvent, Target: ArenaNPC},
	}}
	if err := first.progressDungeon(first.tick, &part); err != nil {
		t.Fatal(err)
	}
	if len(part.Events) != 3 || first.dungeon.ClearedAt != 0 || len(first.dungeon.Defeated) != 1 {
		t.Fatal("a duplicate or off-objective guard cleared the dungeon")
	}
	checkpoint, err := first.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	second := newWorld()
	if err := second.RestoreReplayState(checkpoint); err != nil {
		t.Fatal(err)
	}
	last := netcode.Frame{Events: []netcode.WorldEvent{{Kind: ArenaDefeatedEvent, Target: ArenaNPC + 2}}}
	cleared := second.tick + 1
	second.dungeon.Deadline = cleared
	if err := second.progressDungeon(cleared, &last); err != nil {
		t.Fatal(err)
	}
	if len(last.Events) != 2 || last.Events[1].Kind != combat.DungeonClearedEvent || second.dungeon.ClearedAt != cleared {
		t.Fatal("the remaining objective did not win on the restored dungeon's final tick")
	}
	if second.last.npcCount != 0 {
		t.Fatal("an off-objective guard survived the clear")
	}
	if err := second.progressDungeon(cleared+1, &last); err != nil || len(last.Events) != 2 {
		t.Fatalf("a completed dungeon emitted another completion: %v", err)
	}
}

func TestDungeonCancelsWhenASeatIsStillLoading(t *testing.T) {
	world := newDungeonFixture(t, 2)
	player := netcode.PlayerInput{Actor: 1, Observing: true}
	first := dungeonSeat(t, 1, 200)
	frame := dungeonTick(t, world, netcode.TickInput{Seats: []netcode.SeatChange{first}, Players: []netcode.PlayerInput{player}})
	player.ObservedSnapshot = world.tick
	world.dungeon.Deadline = world.tick + 5
	for world.tick < world.dungeon.Deadline-1 {
		frame = dungeonTick(t, world, netcode.TickInput{Players: []netcode.PlayerInput{player}})
	}
	if world.dungeon.Phase != combat.DungeonPreparing || dungeonFighter(t, frame, 1).MoveUnitsPerTick != 0 || world.last.npcCount != 0 {
		t.Fatal("the dungeon became active while an allocated seat was still in its entry grace")
	}
	frame = dungeonTick(t, world, netcode.TickInput{Players: []netcode.PlayerInput{player}})
	if world.dungeon.Phase != combat.DungeonReturning || world.dungeon.Reason != "load_timeout" ||
		dungeonFighter(t, frame, 1).MoveUnitsPerTick != 0 || world.last.npcCount != 0 {
		t.Fatal("the load deadline did not cancel the incomplete party")
	}
}

func TestDungeonClearOmitsGhostsButKeepsLivingDisconnectedSeats(t *testing.T) {
	world := newDungeonFixture(t, 2)
	players := []netcode.PlayerInput{{Actor: 1, Observing: true}, {Actor: 2, Observing: true}}
	frame := beginDungeon(t, world, players, dungeonSeat(t, 1, 200), dungeonSeat(t, 2, 200))
	seat := slices.Index(world.players, dungeonFighter(t, frame, 1).ID)
	if seat < 0 || world.lib.restoreExpeditionPlayer(world.handle, seat, 0, 0) != 0 {
		t.Fatal("could not defeat the first formation")
	}
	players[1].Observing = false
	dungeonTick(t, world, netcode.TickInput{Players: players})
	result := netcode.Frame{Events: []netcode.WorldEvent{{Kind: ArenaDefeatedEvent, Target: ArenaNPC}}}
	if err := world.progressDungeon(world.tick+1, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Events) != 2 || string(result.Events[1].ServerData) != "[2]" {
		t.Fatalf("unexpected clear eligibility: %+v", result.Events)
	}
}

func TestDungeonWipeStaysFailed(t *testing.T) {
	world := newDungeonFixture(t, 1)
	players := []netcode.PlayerInput{{Actor: 1, Observing: true}}
	frame := beginDungeon(t, world, players, dungeonSeat(t, 1, 2))
	for world.dungeon.Phase == combat.DungeonFighting && world.tick < 250 {
		frame = dungeonTick(t, world, netcode.TickInput{Players: players})
	}
	fighter := dungeonFighter(t, frame, 1)
	if world.dungeon.Phase != combat.DungeonFailed || combat.ReadView(fighter).GetHealth() != 0 {
		t.Fatalf("a team wipe must fail the challenge: %+v", world.dungeon)
	}
	frame = dungeonTick(t, world, netcode.TickInput{Players: players, Commands: []netcode.Command{{
		Actor: 1, ControlledActor: fighter.ID, Sequence: 1, Kind: ArenaRestart,
		Payload: binary.LittleEndian.AppendUint32(nil, fighter.MotionRevision),
	}}})
	if frame.CommandApplied[0] || world.dungeon.Phase != combat.DungeonFailed ||
		combat.ReadView(dungeonFighter(t, frame, 1)).GetHealth() != 0 {
		t.Fatal("the failed challenge restarted without leaving")
	}
}

func newDungeonFixture(t *testing.T, seats int) *formationExpedition {
	t.Helper()
	layout := residencyLayout(0)
	layout.Blockers = nil
	layout.Guards[0] = exploration.Point{X: layout.Camp.X + 450, Z: layout.Camp.Z}
	layout.DetectionRange = 2_000
	layout.Dungeon = &exploration.DungeonScenario{Targets: []uint32{1}, LoadSeconds: 180, StreamMap: true}
	created, err := expeditionLibrary(t).NewFormationExpedition(&layout)
	if err != nil {
		t.Fatal(err)
	}
	world := created.(*formationExpedition)
	t.Cleanup(func() { _ = world.Close() })
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers = seats
	if err := world.ConfigureRoom(config); err != nil {
		t.Fatal(err)
	}
	return world
}

func beginDungeon(t *testing.T, world *formationExpedition, players []netcode.PlayerInput, seats ...netcode.SeatChange) netcode.Frame {
	t.Helper()
	dungeonTick(t, world, netcode.TickInput{Players: players, Seats: seats})
	for i := range players {
		players[i].ObservedSnapshot = world.tick
	}
	return dungeonTick(t, world, netcode.TickInput{Players: players})
}

func dungeonSeat(t *testing.T, seat netcode.ActorID, health int32) netcode.SeatChange {
	t.Helper()
	profile := combat.PlayerProfile{Campaign: true, Attributes: combat.FighterAttributes{MaxHealth: &health}}
	initial, err := json.Marshal(combat.PlayerProfile{Formation: &combat.FormationAdmission{ID: "roster", Active: "pilot",
		Members: []combat.FormationMember{{ID: "pilot", Template: "vanguard", Profile: profile}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return netcode.SeatChange{Actor: seat, Join: true, Initial: initial}
}

func dungeonTick(t *testing.T, world *formationExpedition, input netcode.TickInput) netcode.Frame {
	t.Helper()
	input.Tick = world.tick + 1
	frame, err := world.Step(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func dungeonFighter(t *testing.T, frame netcode.Frame, seat netcode.ActorID) netcode.ActorState {
	t.Helper()
	for _, actor := range frame.Actors {
		if actor.ControlledBy == seat {
			return actor
		}
	}
	t.Fatalf("no fighter for seat %d", seat)
	return netcode.ActorState{}
}

func dungeonGuard(t *testing.T, frame netcode.Frame) netcode.ActorState {
	t.Helper()
	for _, actor := range frame.Actors {
		if actor.ID == ArenaNPC {
			return actor
		}
	}
	t.Fatal("no active dungeon guard")
	return netcode.ActorState{}
}
