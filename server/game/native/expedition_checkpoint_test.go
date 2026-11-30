//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"reflect"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionCheckpointContinuesNativeAndRegionalState(t *testing.T) {
	layout := residencyLayout(0)
	grace := uint32(6)
	layout.CollisionIdleGrace = &grace
	farGuard := exploration.Point{X: 6_100, Z: 500}
	layout.Guards = append(layout.Guards, farGuard)
	farCell := layout.InterestGrid().ChunkAt(0, farGuard.X, farGuard.Z)
	layout.Portals = []exploration.Portal{{Key: "cave", Name: "Cave", Position: exploration.Point{X: 800, Z: 650},
		Arrival: exploration.Point{X: 700, Z: 300}, Radius: 150, Destination: "cave"}}
	for i := range 210 {
		layout.WorldObjects = append(layout.WorldObjects, exploration.WorldObject{
			Key: fmt.Sprintf("gate-%03d", i), Name: "Gate", Position: exploration.Point{X: 800, Z: 640}, Radius: 100,
		})
	}
	lib := expeditionLibrary(t)
	original, resumed := residencyWorld(t, lib, layout), residencyWorld(t, lib, layout)
	const owner, visitor netcode.ActorID = 7, 13
	input := netcode.TickInput{Seats: []netcode.SeatChange{{Actor: owner, Join: true}, {Actor: visitor, Join: true}},
		Players:      []netcode.PlayerInput{{Actor: owner, Observing: true}, {Actor: visitor, Observing: true}},
		ChunkChanges: []netcode.ChunkChange{{Cell: farCell, Awake: true}},
		WorldState:   &netcode.WorldStateInput{Revision: 1, Data: []byte(`{}`)}}
	residencyStep(t, original, input)
	if original.lib.damageExpeditionNPC(original.handle, expeditionOwnerCode(0), expeditionGuardCode(2), 8) != 0 {
		t.Fatal("setup did not damage the far guard while it was awake")
	}
	input.Seats, input.WorldState = nil, nil
	input.ChunkChanges = []netcode.ChunkChange{{Cell: farCell, Awake: false}}
	revision := binary.LittleEndian.AppendUint32(nil, original.revisions[0])
	input.Commands = []netcode.Command{{Actor: owner, Kind: ArenaAttackBuff, Payload: revision},
		{Actor: owner, Kind: ExpeditionBow, Payload: projectile.AppendPoint(bytes.Clone(revision), projectile.Point{Z: 1})}}
	cast := residencyStep(t, original, input)
	if !reflect.DeepEqual(cast.CommandApplied, []bool{true, true}) {
		t.Fatalf("setup did not launch projectile and cast Buff: %+v", cast.CommandApplied)
	}
	input.Commands = nil
	input.ChunkChanges = nil
	input.WorldState = &netcode.WorldStateInput{Revision: 2, Data: []byte(`{"objects":{"residency":["gate-209"]}}`)}
	residencyStep(t, original, input)
	input.WorldState = nil
	if len(original.projectiles.flights) != 1 || len(original.worldObjects.pending.Pending()) == 0 ||
		!original.worldObjects.active["gate-209"] || original.worldObjects.resident["gate-209"] != nil ||
		len(original.residency.publishedPortals) == 0 || len(original.residency.loaded) == 0 || original.last.npcCount == 0 {
		t.Fatal("setup needs a live projectile, guard, portal, collision and an unpublished active gate")
	}
	flight := original.projectiles.flights[0]
	if flight.Position == flight.published || flight.basisTick >= original.tick {
		t.Fatal("setup needs a projectile that moved beyond its last published anchor")
	}
	farTile := exploration.CollisionTile{Cell: farCell}
	if original.residency.demand.Tier(farTile) != exploration.CollisionOnly {
		t.Fatal("setup needs a dormant guard cell with an unexpired collision lease")
	}
	if status := original.lib.saveCombat(original.handle, make([]byte, 1)); status != nativeCheckpointOverBudget {
		t.Fatalf("too-small native image buffer returned %d, want %d", status, nativeCheckpointOverBudget)
	}
	image, err := original.SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.RestoreReplayState(image); err != nil {
		t.Fatal(err)
	}
	baseline, err := resumed.InitialFrame()
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline.Events) != 0 || !reflect.DeepEqual(baseline.Actors, original.frameActors()) ||
		!reflect.DeepEqual(baseline.RegionChanges, original.regionSeed()) {
		t.Fatal("resumed baseline did not preserve actors, committed roots and the projectile anchor")
	}
	if got, err := resumed.SaveReplayState(); err != nil || !bytes.Equal(got, image) {
		t.Fatalf("the restored image differs from the committed image: %v", err)
	}
	corrupt := bytes.Clone(image)
	corrupt[len(corrupt)/2] ^= 1
	if err := resumed.RestoreReplayState(corrupt); err == nil {
		t.Fatal("corrupt expedition checkpoint restored")
	}
	if got, err := resumed.SaveReplayState(); err != nil || !bytes.Equal(got, image) {
		t.Fatalf("a failed restore changed authority: %v", err)
	}

	input.Players[0].Move.X = 1
	input.Commands = []netcode.Command{{Actor: owner, Kind: ExpeditionBow,
		Payload: projectile.AppendPoint(bytes.Clone(revision), projectile.Point{Z: 1})}}
	for index := range 20 {
		want, got := residencyStep(t, original, input), residencyStep(t, resumed, input)
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("resumed frame differs after %d continuation ticks at tick %d", index+1, resumed.tick)
		}
		if index == 0 && got.CommandApplied[0] {
			t.Fatal("resuming cleared the active projectile cooldown")
		}
		input.Commands = nil
	}
	if x := residencyActor(t, netcode.Frame{Actors: resumed.frameActors()}, owner).X; x >= 1050 {
		t.Fatalf("resumed player crossed a resident wall: %d", x)
	}
	if gate := resumed.worldObjects.resident["gate-209"]; gate == nil || !gate.active {
		t.Fatal("pending mechanism update was lost during restore")
	}
	if resumed.residency.demand.Tier(farTile) != 0 {
		t.Fatal("restored collision lease did not expire")
	}
	input.ChunkChanges = []netcode.ChunkChange{{Cell: farCell, Awake: true}}
	want, got := residencyStep(t, original, input), residencyStep(t, resumed, input)
	if !reflect.DeepEqual(want, got) {
		t.Fatal("waking the restored dormant guard changed the next frame")
	}
	for _, guard := range resumed.npcs[:resumed.last.npcCount] {
		if guard.code == expeditionGuardCode(2) && guard.fighter.health == guard.fighter.maxHealth-8 {
			t.Logf("expedition private checkpoint restored %d bytes, %d visible records, a projectile, pending gate and damaged dormant guard",
				len(image), len(baseline.RegionChanges))
			return
		}
	}
	t.Fatal("the restored dormant guard lost its pre-checkpoint damage")
}
