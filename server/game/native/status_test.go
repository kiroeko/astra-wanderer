//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestCombatPublicBuffUsesAuthoritativeExpiry(t *testing.T) {
	lib := expeditionLibrary(t)
	for _, mode := range []struct {
		name     string
		newWorld netcode.WorldFactory
		revision uint32
		initial  []byte
	}{{"arena", lib.NewArena, 0, nil}, {"expedition", lib.NewExpedition, 1, expeditionTestMap(t)}} {
		t.Run(mode.name, func(t *testing.T) {
			world, err := mode.newWorld(mode.initial)
			if err != nil {
				t.Fatal(err)
			}
			defer world.Close()
			const rate = 30
			if err := world.(interface{ SetTickRate(uint32) error }).SetTickRate(rate); err != nil {
				t.Fatal(err)
			}

			const player netcode.ActorID = 7
			// The simulation may have started after the room; publish deadlines in room ticks.
			input := netcode.TickInput{Tick: 1000, Seats: []netcode.SeatChange{{Actor: player, Join: true}},
				Players: []netcode.PlayerInput{{Actor: player}}}
			action := netcode.Command{Actor: player, Kind: ArenaAttackBuff, Payload: binary.LittleEndian.AppendUint32(nil, mode.revision)}
			step := func(cast bool, expires netcode.Tick) {
				t.Helper()
				input.Tick++
				input.Commands = nil
				if cast {
					input.Commands = []netcode.Command{action}
				}
				frame, err := world.Step(input, nil)
				if err != nil {
					t.Fatal(err)
				}
				input.Seats = nil
				if cast && !slices.Equal(frame.CommandApplied, []bool{true}) {
					t.Fatal("cast rejected")
				}
				found := false
				for _, actor := range frame.Actors {
					var want []netcode.ActorStatus
					if actor.ID == player {
						found = true
						if expires != 0 {
							want = []netcode.ActorStatus{{ID: ArenaAttackBuffStatus, ExpiresAtTick: expires}}
						}
					}
					if !slices.Equal(actor.Statuses, want) {
						t.Fatalf("tick %d actor %d statuses = %+v, want %+v", input.Tick, actor.ID, actor.Statuses, want)
					}
				}
				if !found {
					t.Fatal("player missing from frame")
				}
			}
			step(false, 0)
			deadline := input.Tick + 1 + 3*rate
			step(true, deadline)
			step(false, deadline)
			deadline = input.Tick + 1 + 3*rate
			step(true, deadline)
			for input.Tick+1 < deadline {
				step(false, deadline)
			}
			step(false, 0)
		})
	}
}
