//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"os"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestArenaRestartKeepsBothSeatsAfterDefeat(t *testing.T) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL or run server/scripts/test-network.ps1")
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	world, err := lib.NewArena(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer world.Close()

	input := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: 1, Join: true}, {Actor: 2, Join: true}},
		Players: []netcode.PlayerInput{{Actor: 1}, {Actor: 2}},
	}
	step := func(commands ...netcode.Command) netcode.Frame {
		t.Helper()
		input.Tick++
		input.Commands = commands
		frame, err := world.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		input.Seats = nil
		return frame
	}
	find := func(frame netcode.Frame, id netcode.ActorID) netcode.ActorState {
		t.Helper()
		for _, actor := range frame.Actors {
			if actor.ID == id {
				return actor
			}
		}
		t.Fatalf("missing actor %d in %+v", id, frame.Actors)
		return netcode.ActorState{}
	}
	command := func(actor netcode.ActorID, kind, revision uint32) netcode.Command {
		payload := binary.LittleEndian.AppendUint32(nil, revision)
		return netcode.Command{Actor: actor, Kind: kind, Payload: payload}
	}

	frame := step(command(1, ArenaRestart, 0))
	if !slices.Equal(frame.CommandApplied, []bool{false}) {
		t.Fatalf("restart accepted before the fight ended: %v", frame.CommandApplied)
	}
	for round := uint32(0); round < 2; round++ {
		for range 4_000 {
			if combat.ReadView(find(frame, 1)).GetHealth() == 0 && combat.ReadView(find(frame, 2)).GetHealth() == 0 {
				break
			}
			frame = step()
		}
		if combat.ReadView(find(frame, 1)).GetHealth() != 0 || combat.ReadView(find(frame, 2)).GetHealth() != 0 || combat.ReadView(find(frame, ArenaNPC)).GetHealth() == 0 {
			t.Fatal("expected the NPC to defeat both idle players")
		}
		if round != 0 {
			frame = step(command(1, ArenaRestart, round-1))
			if !slices.Equal(frame.CommandApplied, []bool{false}) || combat.ReadView(find(frame, 1)).GetHealth() != 0 {
				t.Fatal("a delayed request restarted a later round")
			}
		}

		frame = step(command(1, ArenaRestart, round), command(2, ArenaRestart, round),
			command(2, ArenaAttackBuff, round))
		if !slices.Equal(frame.CommandApplied, []bool{true, false, false}) {
			t.Fatalf("restart tick resolved commands incorrectly: %v", frame.CommandApplied)
		}
		first, second, npc := find(frame, 1), find(frame, 2), find(frame, ArenaNPC)
		if combat.ReadView(first).GetHealth() != 200 || combat.ReadView(second).GetHealth() != 200 || combat.ReadView(npc).GetHealth() != 50 ||
			first.X != 0 || first.Z != 0 || second.X != -700 || second.Z != 900 || npc.X != 3_000 ||
			first.MotionRevision != round+1 || second.MotionRevision != round+1 || npc.MotionRevision != round+1 ||
			combat.ReadView(first).GetAttackReadyTick() != 0 || combat.ReadView(second).GetAttackReadyTick() != 0 || combat.ReadView(npc).GetAttackReadyTick() != 0 {
			t.Fatalf("revived seats did not return to a fresh fight: %+v", frame.Actors)
		}
		frame = step(command(1, ArenaAttackBuff, round))
		if !slices.Equal(frame.CommandApplied, []bool{false}) {
			t.Fatal("an action from the previous round affected the new one")
		}
	}
}

func TestArenaSpawnUsesSavedPositionAndAttributes(t *testing.T) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL or run server/scripts/test-network.ps1")
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	world, err := lib.NewArena(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer world.Close()
	const player netcode.ActorID = 7
	frame, err := world.Step(netcode.TickInput{
		Tick: 1,
		Seats: []netcode.SeatChange{{Actor: player, Join: true, Initial: []byte(
			`{"spawn":{"x":-1450,"z":250},"attributes":{"max_health":321,"move_units_per_tick":47}}`)}},
		Players: []netcode.PlayerInput{{Actor: player, Move: netcode.Direction{X: 1}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(frame.Actors, func(actor netcode.ActorState) bool { return actor.ID == player })
	if index < 0 {
		t.Fatal("profile did not spawn a player")
	}
	actual := frame.Actors[index]
	if actual.X != -1403 || actual.Z != 250 || actual.MoveUnitsPerTick != 47 || combat.ReadView(actual).GetHealth() != 321 || combat.ReadView(actual).GetMaxHealth() != 321 {
		t.Fatalf("wrong saved actor state: %+v", actual)
	}
}
