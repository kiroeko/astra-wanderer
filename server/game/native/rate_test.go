//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestRoomTickRatePreservesNativeMovementAndWindup(t *testing.T) {
	lib := expeditionLibrary(t)
	for _, rate := range []uint32{30, 60, 120} {
		world, err := lib.NewArena(nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { world.Close() })
		if err := world.(*arena).SetTickRate(rate); err != nil {
			t.Fatal(err)
		}
		input := netcode.TickInput{
			Seats:    []netcode.SeatChange{{Join: true, Actor: 1, Initial: []byte(`{"attributes":{"attack_range":4000}}`)}},
			Players:  []netcode.PlayerInput{{Actor: 1, Move: netcode.Direction{X: 1}}},
			Commands: []netcode.Command{{Actor: 1, Sequence: 1, Kind: ArenaMelee}},
		}
		for i := uint32(1); i <= rate; i++ {
			input.Tick = netcode.Tick(i)
			frame, err := world.Step(input, nil)
			if err != nil {
				t.Fatal(err)
			}
			index := slices.IndexFunc(frame.Actors, func(state netcode.ActorState) bool { return state.ID == 1 })
			if index < 0 {
				t.Fatal("missing player")
			}
			player := frame.Actors[index]
			if i == 1 && (combat.ReadView(player).GetAttackImpactTick() != 1+uint64(rate/10) || combat.ReadView(player).GetAttackReadyTick()-combat.ReadView(player).GetAttackImpactTick() != uint64(rate/5)) {
				t.Fatalf("rate %d changed windup/cooldown: %+v", rate, player)
			}
			if i == rate && player.X != 4800 {
				t.Fatalf("rate %d moved %d units in one second", rate, player.X)
			}
			input.Seats, input.Commands = nil, nil
		}
	}
}
