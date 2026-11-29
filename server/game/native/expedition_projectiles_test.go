//go:build amd64 && (windows || (linux && cgo))

package native

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionBowPayloadKeepsDirectionAndRate(t *testing.T) {
	aim := func(x, z int32) []byte {
		return appendProjectilePoint(nil, projectile.Point{X: x, Z: z})
	}
	for _, test := range []struct {
		rate uint32
		aim  []byte
		step projectile.Point
		good bool
	}{
		{60, aim(-3, 4), projectile.Point{X: -240, Z: 320}, true},
		{30, aim(-3, 4), projectile.Point{X: -480, Z: 640}, true},
		{60, aim(1, -1), projectile.Point{X: 282, Z: -282}, true},
		{60, aim(0, 0), projectile.Point{}, false},
		{60, aim(0, expeditionBowAimLimit+1), projectile.Point{}, false},
		{60, aim(-1, -1)[:7], projectile.Point{}, false},
		{0, aim(1, 1), projectile.Point{}, false},
	} {
		if got, ok := expeditionBowVelocity(test.rate, test.aim); got != test.step || ok != test.good {
			t.Fatalf("bow aim %x at %d Hz: velocity %+v valid=%v, want %+v valid=%v", test.aim, test.rate, got, ok, test.step, test.good)
		}
	}
}

func TestExpeditionArrowRecordAndAudience(t *testing.T) {
	arrow := expeditionArrow{Flight: projectile.Flight{
		ID: 7, Owner: 1, Position: projectile.Point{X: -3, Z: 4}, Velocity: projectile.Point{X: 100}, ExpiresAt: 125,
	}, sequence: 13, anchorTick: 120, anchorPosition: projectile.Point{X: -3, Z: 4}}
	change := arrow.regionRecord()
	if change.Record.Collection != expeditionProjectileCollection || change.Record.ID != "7" || change.X != -3 ||
		change.Z != 4 || len(change.Record.Data) != 44 || binary.LittleEndian.Uint64(change.Record.Data) != 120 ||
		binary.LittleEndian.Uint64(change.Record.Data[8:]) != 125 ||
		int32(binary.LittleEndian.Uint32(change.Record.Data[16:])) != -3 ||
		int32(binary.LittleEndian.Uint32(change.Record.Data[24:])) != 100 ||
		binary.LittleEndian.Uint32(change.Record.Data[32:]) != 1 || binary.LittleEndian.Uint64(change.Record.Data[36:]) != 13 {
		t.Fatalf("unexpected visible anchor: %+v", change)
	}

	e := &expedition{players: []netcode.ActorID{1, 2, 3}, fighters: []fighterView{{x: 2}, {x: 42}, {x: 105}}}
	grid := netcode.RecordGrid{CellSize: 10}
	path := projectile.Segment{From: projectile.Point{}, To: projectile.Point{X: 100}}
	result := projectile.Result{Path: path, Stop: projectile.Flying}
	event, ok := arrow.observerEvent(e, grid, result)
	if !ok || event.Kind != ExpeditionProjectileEvent || !event.Unreliable || event.AfterRecords ||
		len(event.Payload) != 25 || !slices.Equal(event.Recipients.Only, []netcode.ActorID{2}) {
		t.Fatalf("a same-tick passage must reach just its middle observer: %+v", event)
	}
	result.Stop, result.Target = projectile.Hit, ArenaNPC
	event, ok = arrow.observerEvent(e, grid, result)
	if !ok || event.Source != 0 || event.Target != 0 || event.Unreliable || !event.AfterRecords ||
		event.Payload[24] != byte(projectile.Hit) || !slices.Equal(event.Recipients.Only, []netcode.ActorID{1, 2, 3}) {
		t.Fatalf("an observed exit should be a reliable effect with no hidden actor dependency: %+v", event)
	}
	private := arrow.resultEvent(result)
	if private.Kind != ExpeditionProjectileResult || private.Source != 0 || private.Target != 0 ||
		len(private.Payload) != 13 || binary.LittleEndian.Uint32(private.Payload[8:]) != uint32(ArenaNPC) ||
		private.Origin == nil || private.Origin.Actor != 1 || private.Origin.Sequence != 13 ||
		!slices.Equal(private.Recipients.Only, []netcode.ActorID{1}) {
		t.Fatalf("authoritative hit result should go to the owner: %+v", private)
	}
}
