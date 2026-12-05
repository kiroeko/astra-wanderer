//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestExpeditionLongbowThroughColdCorridorOverUDP(t *testing.T) {
	lib := expeditionLibrary(t)
	sockets := testSockets(t)
	for _, probe := range []struct {
		name string
		kind uint32
		wall bool
		stop projectile.StopReason
	}{
		{"ordinary arrow expires before the far seat", ExpeditionBow, false, projectile.Expired},
		{"charged arrow reaches the far seat", ExpeditionChargedBow, false, projectile.Hit},
		{"thin wall blocks the charged arrow in a cold tile", ExpeditionChargedBow, true, projectile.Blocked},
	} {
		t.Run(probe.name, func(t *testing.T) {
			checkExpeditionArrowCorridor(t, lib, sockets, probe.kind, probe.wall, probe.stop)
		})
	}
}

type arrowObserver struct {
	endpoint        *gns.Endpoint
	connection      netcode.Connection
	welcome         *wire.Welcome
	snapshot        *wire.Snapshot
	receipt         *wire.ActionResult
	anchors         []*wire.StateRecord
	firstAnchorTick uint64
	removed         bool
	effects         []*wire.WorldEvent
	privateOutcomes []*wire.WorldEvent
	privateTick     uint64
}

func checkExpeditionArrowCorridor(t *testing.T, lib *Library, sockets *gns.Library, kind uint32, wall bool, stop projectile.StopReason) {
	t.Helper()
	const (
		shooterX   = 200
		observerX  = 20000
		coldGuardX = 10000
		targetX    = 22000
		blockingX  = 9801
	)
	camp := exploration.Point{X: shooterX}
	grid := netcode.RecordGrid{CellSize: 4000, Radius: 1, SpatialActors: true}
	layout := &exploration.Layout{
		Key: "arrow-probe", Name: "Arrow probe", Capacity: 2, Camp: camp, RecordGrid: &grid, DetectionRange: 300,
		Bounds: exploration.Rect{Min: exploration.Point{X: -4000, Z: -2000}, Max: exploration.Point{X: 24000, Z: 2000}},
		Guards: []exploration.Point{{X: coldGuardX}, {X: targetX}},
		Drop:   &exploration.Drop{Item: "arrow-reward", Quantity: 1}, DropAudience: exploration.DropForFinisher,
	}
	if wall {
		layout.Blockers = []exploration.Rect{{
			Min: exploration.Point{X: blockingX, Z: -40}, Max: exploration.Point{X: blockingX + 1, Z: 40},
		}}
	}
	initial, err := layout.RoomInitial()
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	transport, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	defer server.Close()
	payouts := make(chan exploration.GuardRewards, 1)
	roomConfig := netcode.DefaultRoomConfig()
	room, err := server.AddRoom("arrow-probe", netcode.RoomOptions{
		Initial: initial, Config: roomConfig, NewWorld: lib.NewExpedition, Actions: ExpeditionActions(layout.ProjectileSkills()),
		CommitEvents: func(_ context.Context, batch netcode.RoomEvents) error {
			payout, err := layout.ResolveGuardRewards(batch, ArenaDefeatedEvent)
			if err == nil && len(payout.Drops) != 0 {
				select {
				case payouts <- payout:
				default:
					return fmt.Errorf("duplicate projectile reward")
				}
			}
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	grants, err := room.ReserveSeats(ctx, []netcode.Admission{
		{Principal: "arrow-shooter", ActorData: []byte(fmt.Sprintf(`{"spawn":{"x":%d,"z":0},"projectile_actions":[%d]}`, shooterX, ExpeditionChargedBow))},
		{Principal: "arrow-observer", ActorData: []byte(fmt.Sprintf(`{"spawn":{"x":%d,"z":0}}`, observerX))},
	}, 4*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var visitors [2]arrowObserver
	address := fmt.Sprintf("127.0.0.1:%d", transport.Port())
	for i := range visitors {
		visitors[i].endpoint, visitors[i].connection, err = sockets.Dial(address, true)
		if err != nil {
			t.Fatal(err)
		}
		defer visitors[i].endpoint.Close()
	}
	pump := func() {
		t.Helper()
		for i := range visitors {
			visitor := &visitors[i]
			if err := visitor.endpoint.Pump(); err != nil {
				t.Fatal(err)
			}
			for {
				event, found, err := visitor.endpoint.Read()
				if err != nil {
					t.Fatal(err)
				}
				if !found {
					break
				}
				switch event.Kind {
				case netcode.Connected:
					sendUDP(t, visitor.endpoint, visitor.connection, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
						Version: netcode.ProtocolVersion, Room: room.Name(), Ticket: grants[i].Ticket[:],
					}}})
				case netcode.Message:
					var packet wire.Packet
					if err := proto.Unmarshal(event.Data, &packet); err != nil {
						t.Fatal(err)
					}
					visitor.accept(t, &packet)
				case netcode.Disconnected:
					t.Fatalf("observer %d disconnected: %v", i, event.Reason)
				}
			}
		}
		_, actors := room.State()
		if slices.ContainsFunc(actors, func(actor netcode.ActorState) bool { return actor.ID == ArenaNPC }) {
			t.Fatal("a projectile corridor woke its unobserved guard")
		}
	}
	wait := func(what string, ready func() bool) {
		t.Helper()
		for ctx.Err() == nil {
			pump()
			if ready() {
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Fatalf("waiting for %s: %v (room: %v, source anchors/effects/receipts %d/%d/%d, observer anchors/effects/removal/health/tick %d/%d/%v/%d/%d)",
			what, ctx.Err(), room.Err(), len(visitors[0].anchors), len(visitors[0].effects), len(visitors[0].privateOutcomes),
			len(visitors[1].anchors), len(visitors[1].effects), visitors[1].removed, visitors[1].health(t, uint32(ArenaNPC+1)),
			visitors[1].snapshot.GetTick())
	}
	source, observer := &visitors[0], &visitors[1]
	targetID := uint32(ArenaNPC + 1)
	wait("both seats and the far active guard", func() bool {
		return source.welcome != nil && observer.welcome != nil && observer.actor(targetID) != nil
	})
	if source.actor(targetID) != nil || source.actor(observer.welcome.ActorId) != nil || observer.actor(source.welcome.ActorId) != nil {
		t.Fatal("the seats were not isolated by their ordinary actor AOI")
	}
	shooter := source.actor(source.welcome.ActorId)
	watcher := observer.actor(observer.welcome.ActorId)
	if shooter.GetX() != shooterX || shooter.GetZ() != 0 || watcher.GetX() != observerX || watcher.GetZ() != 0 {
		t.Fatalf("corridor positions must not depend on native join order: shooter=%v watcher=%v", shooter, watcher)
	}
	before := observer.health(t, targetID)
	forged := expeditionArrowPayload(watcher.MotionRevision, projectile.Point{X: -1})
	sendUDP(t, observer.endpoint, observer.connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: room.Epoch(), Sequence: 1, Kind: ExpeditionChargedBow, IssuedTick: observer.snapshot.Tick, Payload: forged,
	}}})
	wait("rejection of the observer's ungranted charged shot", func() bool { return observer.receipt != nil })
	if observer.receipt.GetSequence() != 1 || observer.receipt.GetCode() != wire.ResultCode_RESULT_CODE_REJECTED {
		t.Fatalf("an ungranted player queued a charged shot: %v", observer.receipt)
	}
	packed := expeditionArrowPayload(shooter.MotionRevision, projectile.Point{X: 1})
	sequence := uint64(1)
	lifeTicks := uint64(roomConfig.TicksPerSecond / 2)
	if kind == ExpeditionChargedBow {
		sendUDP(t, source.endpoint, source.connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: room.Epoch(), Sequence: sequence, Kind: kind, IssuedTick: source.snapshot.Tick,
			Payload: append(slices.Clone(packed), combat.ChargePress),
		}}})
		wait("server-confirmed held charge", func() bool {
			return source.receipt.GetSequence() == 1 && source.receipt.GetCode() == wire.ResultCode_RESULT_CODE_APPLIED &&
				source.snapshot.Tick >= source.receipt.Tick+uint64(roomConfig.TicksPerSecond)+2
		})
		if len(source.anchors) != 0 {
			t.Fatal("a fully held charge launched before release")
		}
		sequence++
		packed = append(packed, combat.ChargeRelease)
		lifeTicks = 6 * uint64(roomConfig.TicksPerSecond)
	}
	sendUDP(t, source.endpoint, source.connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: room.Epoch(), Sequence: sequence, Kind: kind, IssuedTick: source.snapshot.Tick, Payload: packed,
	}}})
	wait("accepted launch and the source's own initial anchor", func() bool {
		return source.receipt.GetSequence() == sequence && len(source.anchors) != 0
	})
	if source.receipt.GetCode() != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("the shot was not accepted: %v", source.receipt)
	}
	launch := source.anchors[0].GetData()
	if len(launch) != projectile.RecordBytes || binary.LittleEndian.Uint64(launch) != source.receipt.Tick ||
		binary.LittleEndian.Uint64(launch[8:]) != source.receipt.Tick+lifeTicks ||
		binary.LittleEndian.Uint32(launch[32:]) != shooter.Id || binary.LittleEndian.Uint64(launch[36:]) != sequence ||
		binary.LittleEndian.Uint32(launch[44:]) != kind {
		t.Fatalf("launch time, lifetime or command identity differs from receipt %v: %x", source.receipt, launch)
	}
	if stop == projectile.Hit {
		wait("receiver gets a trajectory after it enters its AOI", func() bool { return len(observer.anchors) != 0 })
	}
	wait("the shooter's private terminal result", func() bool {
		return len(source.privateOutcomes) != 0
	})
	terminal := source.privateOutcomes[0].Payload
	if len(terminal) != 13 || binary.LittleEndian.Uint64(terminal) != 1 || projectile.StopReason(terminal[12]) != stop {
		t.Fatalf("invalid private arrow result: %x, want stop %v", terminal, stop)
	}
	if stop == projectile.Expired && source.privateTick != binary.LittleEndian.Uint64(launch[8:]) {
		t.Fatalf("ordinary arrow expired at tick %d, announced boundary was %d", source.privateTick, binary.LittleEndian.Uint64(launch[8:]))
	}
	if stop != projectile.Hit {
		wait("observer snapshots after the shot stopped and a false charge could have launched", func() bool {
			return observer.snapshot.Tick >= max(source.privateTick, observer.receipt.Tick+uint64(roomConfig.TicksPerSecond))+3
		})
		if binary.LittleEndian.Uint32(terminal[8:]) != 0 ||
			len(observer.anchors) != 0 || len(observer.effects) != 0 || observer.health(t, targetID) != before {
			t.Fatalf("a stopped arrow affected the far seat: terminal=%x anchors=%d effects=%d", terminal, len(observer.anchors), len(observer.effects))
		}
		select {
		case payout := <-payouts:
			t.Fatalf("a shot that missed generated rewards: %+v", payout)
		default:
		}
	} else {
		wait("observer receives the flight removal, impact and authoritative defeat", func() bool {
			return len(observer.effects) > 0 && observer.removed && observer.health(t, targetID) == 0
		})
		first := observer.anchors[0].Data
		effect := observer.effects[0].Payload
		if len(observer.anchors) != 1 || !bytes.Equal(first, launch) || len(effect) != 25 || len(observer.effects) != 1 {
			t.Fatalf("expected one immutable flight record and one impact: source=%x, nearby=%v, effects=%v", launch, observer.anchors, observer.effects)
		}
		launchTick := binary.LittleEndian.Uint64(first)
		if observer.firstAnchorTick <= launchTick {
			t.Fatal("the far observer was sent the trajectory before the arrow had traveled into its AOI")
		}
		originX := int32(binary.LittleEndian.Uint32(first[16:]))
		stepX := int32(binary.LittleEndian.Uint32(first[24:]))
		arrivalX := int64(originX) + int64(stepX)*int64(observer.firstAnchorTick-launchTick)
		if binary.LittleEndian.Uint32(terminal[8:]) != targetID ||
			binary.LittleEndian.Uint32(first[32:]) != shooter.Id || binary.LittleEndian.Uint64(first[36:]) != sequence ||
			arrivalX < 16000 || arrivalX >= targetX || projectile.StopReason(effect[24]) != projectile.Hit ||
			int32(binary.LittleEndian.Uint32(effect[16:])) != targetX-expeditionProjectileRadius {
			t.Fatalf("the far observer saw the flight outside its AOI or disagreed with the hit: result=%x arrival x=%d effect=%x", terminal, arrivalX, effect)
		}
		select {
		case payout := <-payouts:
			if len(payout.Drops) != 1 || payout.Drops[0].Character != "arrow-shooter" ||
				payout.Drops[0].Position.X != targetX || payout.Drops[0].Reward != *layout.Drop ||
				payout.ExpiresAt.Sub(payout.OccurredAt) != exploration.LootLifetime {
				t.Fatalf("remote kill did not use the normal private reward rules: %+v", payout)
			}
		default:
			t.Fatal("no reward was submitted before the authoritative arrow impact")
		}
	}
	if len(source.anchors) != 1 || len(source.privateOutcomes) != 1 || len(observer.privateOutcomes) != 0 || len(source.effects) != 0 {
		t.Fatal("a continuous viewer received redundant flight records, or an effect bypassed its intended audience")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func (visitor *arrowObserver) actor(id uint32) *wire.Actor {
	for _, actor := range visitor.snapshot.GetActors() {
		if actor.Id == id {
			return actor
		}
	}
	return nil
}

func (visitor *arrowObserver) health(t *testing.T, id uint32) int32 {
	t.Helper()
	actor := visitor.actor(id)
	if actor == nil {
		return -1
	}
	var view combat.View
	if err := proto.Unmarshal(actor.Data, &view); err != nil {
		t.Fatal(err)
	}
	return view.Health
}

func (visitor *arrowObserver) accept(t *testing.T, packet *wire.Packet) {
	t.Helper()
	if failure := packet.GetFailure(); failure != nil {
		t.Fatalf("arrow client failed: %v", failure)
	}
	if welcome := packet.GetWelcome(); welcome != nil {
		visitor.welcome, visitor.snapshot = welcome, welcome.Baseline
	}
	if snapshot := packet.GetSnapshot(); snapshot != nil && snapshot.Tick > visitor.snapshot.GetTick() {
		visitor.snapshot = snapshot
	}
	patch := packet.GetRecords()
	for _, record := range patch.GetUpserts() {
		if record.GetKey().GetCollection() == projectile.Collection {
			if len(visitor.anchors) == 0 {
				visitor.firstAnchorTick = patch.GetTick()
			}
			visitor.anchors = append(visitor.anchors, record)
		}
	}
	for _, record := range patch.GetRemoved() {
		if record.Collection == projectile.Collection {
			visitor.removed = true
		}
	}
	events := packet.GetEvents()
	for _, notice := range events.GetItems() {
		switch notice.Kind {
		case ExpeditionProjectileEvent:
			visitor.effects = append(visitor.effects, notice)
		case ExpeditionProjectileResult:
			visitor.privateOutcomes = append(visitor.privateOutcomes, notice)
			visitor.privateTick = events.Tick
		}
	}
	if result := packet.GetResult(); result != nil {
		visitor.receipt = result
	}
}
