//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestDungeonGuardProgressSurvivesReplayCheckpoint(t *testing.T) {
	lib := expeditionLibrary(t)
	layout := residencyLayout(2)
	layout.DungeonTargets = []uint32{1, 3}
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
	first.progressDungeon(first.tick, false, &part)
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
	second.progressDungeon(cleared, false, &last)
	if len(last.Events) != 2 || last.Events[1].Kind != combat.DungeonClearedEvent || second.dungeon.ClearedAt != cleared {
		t.Fatal("the remaining objective did not clear the restored dungeon")
	}
	second.progressDungeon(cleared+1, false, &last)
	if len(last.Events) != 2 {
		t.Fatal("a completed dungeon emitted another completion")
	}
}

func TestDungeonStartsWithReadySeatsWhenEntryGraceEnds(t *testing.T) {
	world := newDungeonFixture(t, 2)
	player := netcode.PlayerInput{Actor: 1, Observing: true}
	first := dungeonSeat(t, 1, 200)
	frame := dungeonTick(t, world, netcode.TickInput{Seats: []netcode.SeatChange{first}, Players: []netcode.PlayerInput{player}})
	player.ObservedSnapshot = world.tick
	start := world.tick + netcode.Tick(netcode.DefaultReservationTTL/time.Second*time.Duration(world.rate))
	for world.tick < start-1 {
		frame = dungeonTick(t, world, netcode.TickInput{Players: []netcode.PlayerInput{player}})
	}
	if world.dungeon.Phase != combat.DungeonPreparing || dungeonFighter(t, frame, 1).MoveUnitsPerTick != 0 || world.last.npcCount != 0 {
		t.Fatal("the dungeon became active while an allocated seat was still in its entry grace")
	}
	frame = dungeonTick(t, world, netcode.TickInput{Players: []netcode.PlayerInput{player}})
	if world.dungeon.Phase != combat.DungeonFighting || dungeonFighter(t, frame, 1).MoveUnitsPerTick == 0 || dungeonGuard(t, frame).ID != ArenaNPC {
		t.Fatal("the dungeon did not start for the ready player after the entry grace")
	}
	seat := slices.Index(world.players, dungeonFighter(t, frame, 1).ID)
	if seat < 0 || world.lib.restoreExpeditionPlayer(world.handle, seat, 0, 0) != 0 {
		t.Fatal("could not defeat the first player for the fixture")
	}
	dungeonTick(t, world, netcode.TickInput{Players: []netcode.PlayerInput{player}, AdmissionsPending: true})
	if world.dungeon.Phase != combat.DungeonAwaitingEntrants {
		t.Fatal("the dungeon settled a wipe while an allocated teammate could still enter")
	}
	last := netcode.Frame{Events: []netcode.WorldEvent{{Kind: ArenaDefeatedEvent, Target: ArenaNPC}}}
	world.progressDungeon(world.tick, true, &last)
	if len(last.Events) != 1 || world.dungeon.Phase != combat.DungeonAwaitingEntrants {
		t.Fatal("the last guard's defeat cleared a run with no living fighter")
	}
	dungeonTick(t, world, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: player.Actor}}, AdmissionsPending: true})
	if world.dungeon.Phase != combat.DungeonAwaitingEntrants {
		t.Fatal("the defeated player leaving cleared the run before the teammate could enter")
	}
	dungeonTick(t, world, netcode.TickInput{})
	if world.dungeon.Phase != combat.DungeonFailed {
		t.Fatal("the dungeon did not settle the wipe after the last entry opportunity ended")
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
	layout.DungeonTargets = []uint32{1}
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
