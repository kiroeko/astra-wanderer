//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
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
		dungeonRevivalSeat(t, 1, 200, combat.RevivalSkills{}))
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
	world := revivalDungeon(t, 2)
	player := netcode.PlayerInput{Actor: 1, Observing: true}
	first := dungeonRevivalSeat(t, 1, 200, combat.RevivalSkills{})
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
	dungeonTick(t, world, netcode.TickInput{Players: []netcode.PlayerInput{player}})
	if world.dungeon.Phase != combat.DungeonFailed {
		t.Fatal("the dungeon did not settle the wipe after the last entry opportunity ended")
	}
}
