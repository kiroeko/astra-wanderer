//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"os"
	"reflect"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestNativeArenaCheckpointContinuesPrivateCombat(t *testing.T) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("build the native bridge and set ASTRA_NATIVE_DLL")
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	world := func() netcode.ReplayCheckpointWorld {
		w, err := lib.NewArena(nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { w.Close() })
		return w.(netcode.ReplayCheckpointWorld)
	}
	step := func(w netcode.ReplayCheckpointWorld, input netcode.TickInput) netcode.Frame {
		t.Helper()
		frame, err := w.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	original, restored := world(), world()
	input := netcode.TickInput{Tick: 1,
		Seats: []netcode.SeatChange{
			{Actor: 7, Join: true, Initial: []byte(`{"spawn":{"x":2500,"z":0},"attributes":{"max_health":321,"move_units_per_tick":47}}`)},
			{Actor: 42, Join: true},
		},
		Players: []netcode.PlayerInput{{Actor: 7}, {Actor: 42}},
		Commands: []netcode.Command{
			{Actor: 7, Kind: ArenaMelee, Sequence: 3}, {Actor: 7, Kind: ArenaMelee, Sequence: 4}, {Actor: 7, Kind: ArenaAttackBuff, Sequence: 5},
		},
	}
	started := step(original, input)
	if len(started.Events) != 2 || len(started.Actors[1].Statuses) != 1 ||
		combat.ReadView(started.Actors[1]).GetMaxHealth() != 321 {
		t.Fatalf("expected NPC and player windups with an active buff: %+v", started)
	}
	if !reflect.DeepEqual(started.CommandApplied, []bool{true, false, true}) {
		t.Fatalf("duplicate arena melee was applied: %v", started.CommandApplied)
	}
	for _, event := range started.Events {
		if event.Source == 7 {
			if event.Kind != ArenaWindupEvent || event.Origin == nil || *event.Origin != *input.Commands[0].PredictionOrigin(0) {
				t.Fatalf("arena windup does not identify the accepted command: %+v", event)
			}
		} else if event.Origin != nil {
			t.Fatalf("an NPC windup acquired a player prediction: %+v", event)
		}
	}
	state, err := original.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := restored.RestoreReplayState(state); err != nil {
		t.Fatal(err)
	}
	again, err := restored.SaveReplayState()
	if err != nil || !bytes.Equal(state, again) {
		t.Fatalf("C++ and Go checkpoint did not round trip: %v", err)
	}
	damaged := bytes.Clone(state)
	badHeader := binary.Size(arenaCheckpointMetadata{})
	damaged[badHeader]++
	if err := restored.RestoreReplayState(damaged); err == nil {
		t.Fatal("accepted damaged checkpoint")
	}
	digest := sha256.Sum256(damaged[:len(damaged)-sha256.Size])
	copy(damaged[len(damaged)-sha256.Size:], digest[:])
	if err := restored.RestoreReplayState(damaged); err == nil {
		t.Fatal("accepted an invalid native payload with a matching digest")
	}
	again, err = restored.SaveReplayState()
	if err != nil || !bytes.Equal(state, again) {
		t.Fatalf("failed restore mutated the world: %v", err)
	}

	var hit, originalBuffExpired bool
	input.Seats, input.Commands = nil, nil
	for tick := netcode.Tick(2); tick <= 185; tick++ {
		input.Tick = tick
		if tick == 80 {
			input.Seats = []netcode.SeatChange{{Actor: 42, Join: false}}
			input.Players = input.Players[:1]
		} else if tick == 95 {
			input.Seats = []netcode.SeatChange{{Actor: 55, Join: true}}
			input.Players = append(input.Players, netcode.PlayerInput{Actor: 55})
		}
		want, got := step(original, input), step(restored, input)
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("tick %d diverged: want %+v, got %+v", tick, want, got)
		}
		for _, event := range got.Events {
			hit = hit || event.Kind == 2 && event.Source == 7 && event.Target == ArenaNPC && event.Value == 15
		}
		for _, actor := range got.Actors {
			originalBuffExpired = originalBuffExpired || actor.ID == 7 && len(actor.Statuses) == 0
		}
		input.Seats = nil
	}
	if !hit || !originalBuffExpired {
		t.Fatalf("checkpoint did not resolve the expected buffed hit and expiry: hit=%v expired=%v", hit, originalBuffExpired)
	}
}
