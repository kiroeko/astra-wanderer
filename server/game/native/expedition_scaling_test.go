//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestEncounterStrengthSurvivesGuardResidencyAndCheckpoint(t *testing.T) {
	layout := residencyLayout(0)
	layout.Guards = []exploration.Point{{X: 950, Z: 500}, {X: 400, Z: 500}}
	layout.Blockers = nil
	layout.Drop = &exploration.Drop{Item: "rank-marker", Quantity: 2}
	rules := exploration.DefaultEncounterScaling()
	layout.EncounterScaling = &rules
	lib := expeditionLibrary(t)
	original := residencyWorld(t, lib, layout)
	owner, guest := netcode.ActorID(7), netcode.ActorID(9)
	ownerInput := netcode.PlayerInput{Actor: owner, Observing: true}
	guestInput := netcode.PlayerInput{Actor: guest, Observing: true}
	first := residencyStep(t, original, netcode.TickInput{Players: []netcode.PlayerInput{ownerInput},
		Seats: []netcode.SeatChange{{Actor: owner, Join: true}}})
	assertGuard := func(frame netcode.Frame, id netcode.ActorID, maximum, damage int32, drop uint32) {
		t.Helper()
		guard := combat.ReadView(residencyActor(t, frame, id))
		if guard.GetMaxHealth() != maximum || guard.GetAttackDamage() != damage || guard.GetGuardDropQuantity() != drop {
			t.Fatalf("guard %d got strength %v, want health %d, damage %d, drop %d", id, guard, maximum, damage, drop)
		}
	}
	assertGuard(first, ArenaNPC, 50, 8, 2)
	if original.npcs[0].encounterLevel != 1 || original.npcs[1].encounterLevel != 0 {
		t.Fatal("residency alone locked the idle guard's encounter")
	}
	setRank := func(revision uint64, level uint32) []netcode.RoomSignal {
		return []netcode.RoomSignal{{Name: exploration.WorldRankSignal, Payload: (exploration.WorldRank{Revision: revision, Level: level}).Encode()}}
	}
	nearSecond := []byte(`{"spawn":{"x":420,"z":500}}`)
	projected := residencyStep(t, original, netcode.TickInput{Players: []netcode.PlayerInput{ownerInput}, Signals: setRank(2, 2)})
	assertGuard(projected, ArenaNPC+1, 63, 9, 3)
	if original.npcs[1].encounterLevel != 0 {
		t.Fatal("the idle guard's projected stats locked in the first party size")
	}
	second := residencyStep(t, original, netcode.TickInput{Players: []netcode.PlayerInput{ownerInput, guestInput},
		Seats: []netcode.SeatChange{{Actor: guest, Join: true, Initial: nearSecond}}})
	assertGuard(second, ArenaNPC, 50, 8, 2)
	assertGuard(second, ArenaNPC+1, 78, 9, 3)
	if health := original.lib.damageExpeditionNPC(original.handle, expeditionOwnerCode(1), expeditionGuardCode(2), 53); health != 25 {
		t.Fatalf("projectile resolution returned the wrong remaining scaled health: %d", health)
	}
	residencyStep(t, original, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: owner}, {Actor: guest}}, Signals: setRank(3, 3)})
	for range 5 {
		residencyStep(t, original, netcode.TickInput{})
	}
	if original.last.npcCount != 0 {
		t.Fatal("the encounter kept a cold guard active")
	}
	image, err := original.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	resumed := residencyWorld(t, lib, layout)
	if err := resumed.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	frame := residencyStep(t, resumed, netcode.TickInput{Players: []netcode.PlayerInput{ownerInput},
		Seats: []netcode.SeatChange{{Actor: owner, Join: true, Initial: nearSecond}}, Signals: setRank(2, 2)})
	assertGuard(frame, ArenaNPC+1, 78, 9, 3)
	if guard := combat.ReadView(residencyActor(t, frame, ArenaNPC+1)); guard.GetHealth() != 25 || resumed.worldRank.Level != 3 {
		t.Fatalf("the resumed room changed a dormant fight or accepted a stale rank: %v, rank %+v", guard, resumed.worldRank)
	}
}
