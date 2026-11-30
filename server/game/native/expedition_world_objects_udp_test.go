//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"context"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestExpeditionWorldObjectGraphTwoSeatsOverUDP(t *testing.T) {
	lib, sockets := expeditionLibrary(t), testSockets(t)
	const denseRoots = 960
	key := strings.Repeat("north-", 10) + "gate"
	grid := netcode.RecordGrid{CellSize: 1_000, Radius: 1, SpatialActors: true}
	layout := &exploration.Layout{
		Key: "mechanism-probe", Name: "Mechanism probe", Capacity: 2, RecordGrid: &grid, DetectionRange: 100,
		Bounds:       exploration.Rect{Min: exploration.Point{X: -4000, Z: -2000}, Max: exploration.Point{X: 6000, Z: 2000}},
		Guards:       []exploration.Point{{X: 5500}},
		WorldObjects: []exploration.WorldObject{{Key: key, Name: "North gate", Position: exploration.Point{}, Radius: 1_000}},
	}
	for i := range denseRoots {
		layout.WorldObjects = append(layout.WorldObjects, exploration.WorldObject{
			Key: fmt.Sprintf("zz-switch-%04d", i), Name: "Reservoir switch", Position: exploration.Point{X: 4_500}, Radius: 100,
		})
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
	room, err := server.AddRoom("mechanism-probe", netcode.RoomOptions{
		Initial: initial, Config: netcode.DefaultRoomConfig(), NewWorld: lib.NewExpedition, Actions: ExpeditionActions(layout.ProjectileSkills()),
		StateGraphs: []*netcode.StateGraph{exploration.WorldObjectsGraphSchema()},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	if err := room.OfferWorldState(1, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	grants, err := room.ReserveSeats(ctx, []netcode.Admission{
		{Principal: "near-mechanism", ActorData: []byte(`{"spawn":{"x":200,"z":0}}`)},
		{Principal: "far-mechanism", ActorData: []byte(`{"spawn":{"x":2350,"z":0}}`)},
	}, 4*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var seats [2]mechanismUDPSeat
	address := fmt.Sprintf("127.0.0.1:%d", transport.Port())
	for i := range seats {
		endpoint, conn, err := sockets.Dial(address, true)
		if err != nil {
			t.Fatal(err)
		}
		seats[i] = mechanismUDPSeat{endpoint: endpoint, conn: conn, records: make(map[string]string)}
		defer endpoint.Close()
	}
	near, far := &seats[0], &seats[1]
	await := func(description string, condition func() bool) {
		t.Helper()
		for ctx.Err() == nil {
			for i := range seats {
				seats[i].pump(t, room, grants[i].Ticket[:])
			}
			if condition() {
				return
			}
			if room.Err() != nil {
				t.Fatal(room.Err())
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Fatalf("waiting for %s: near=%v far=%v", description, near.records, far.records)
	}
	const activeRecord, keyRecord = "m0.m0.active", "m0.m0.key"
	await("the near baseline and distant welcome", func() bool {
		return near.records[activeRecord] == "false" && far.welcome != nil
	})
	if len(near.records) != 7 || near.records[keyRecord] != strconv.Quote(key) || len(far.records) != 0 {
		t.Fatalf("initial mechanism graph escaped its audience: near=%v far=%v", near.records, far.records)
	}
	near.upserts = nil
	if err := room.OfferWorldState(2, []byte(fmt.Sprintf(`{"objects":{"%s":[%q]}}`, layout.Key, key))); err != nil {
		t.Fatal(err)
	}
	await("the active-only update", func() bool { return near.records[activeRecord] == "true" })
	if len(near.upserts) != 1 || near.upserts[0] != activeRecord || len(far.records) != 0 {
		t.Fatalf("activation did not publish exactly one visible field: near=%v far=%v", near.upserts, far.records)
	}
	var sequence uint64
	moveUntil := func(description string, direction int32, ready func() bool) {
		t.Helper()
		var next time.Time
		await(description, func() bool {
			if !time.Now().Before(next) {
				next = time.Now().Add(25 * time.Millisecond)
				sequence++
				sendUDP(t, far.endpoint, far.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
					Epoch: room.Epoch(), Sequence: sequence, X: direction,
				}}})
			}
			return ready()
		})
	}
	moveUntil("the far seat comes into view", -1, func() bool { return far.records[activeRecord] == "true" })
	if len(far.records) != len(near.records) || far.records[keyRecord] != near.records[keyRecord] {
		t.Fatalf("new observer did not get a complete current graph: %v", far.records)
	}
	moveUntil("the far seat leaves view", 1, func() bool { return len(far.records) == 0 })
	if near.records[activeRecord] != "true" {
		t.Fatal("an unrelated AOI departure removed the near seat's graph")
	}
	moveUntil("the far seat reenters view", -1, func() bool { return far.records[activeRecord] == "true" })
	moveUntil("a crowded neighboring cell begins publishing whole roots", 1, func() bool {
		return far.records["m1.m1"] != "" && far.actor() != nil
	})
	sendUDP(t, far.endpoint, far.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
		Epoch: room.Epoch(), Sequence: sequence + 1,
	}}})
	targetRecords := denseRoots * 7
	if len(far.records) >= targetRecords {
		t.Fatal("fixture did not begin the action during graph publication")
	}
	sendUDP(t, far.endpoint, far.conn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: room.Epoch(), Sequence: 1, Kind: ArenaAttackBuff, IssuedTick: far.snapshot.Tick,
		Payload: binary.LittleEndian.AppendUint32(nil, far.actor().MotionRevision),
	}}})
	await("the action result while bulk records are still arriving", func() bool { return far.result != nil })
	if far.result.Code != wire.ResultCode_RESULT_CODE_APPLIED || len(far.records) >= targetRecords {
		t.Fatalf("the action did not finish before dense view delivery: result=%v records=%d/%d", far.result, len(far.records), targetRecords)
	}
	t.Logf("combat receipt arrived while %d of %d dense graph records had reached the observer", len(far.records), targetRecords)
	await("the full dense graph view", func() bool { return len(far.records) == targetRecords })
	if len(near.records) != 7 || near.records[activeRecord] != "true" {
		t.Fatalf("crowded cell changed an unrelated seat's view: %v", near.records)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type mechanismUDPSeat struct {
	endpoint *gns.Endpoint
	conn     netcode.Connection
	welcome  *wire.Welcome
	snapshot *wire.Snapshot
	result   *wire.ActionResult
	records  map[string]string
	upserts  []string
}

func (s *mechanismUDPSeat) pump(t *testing.T, room *netcode.Room, ticket []byte) {
	t.Helper()
	if err := s.endpoint.Pump(); err != nil {
		t.Fatal(err)
	}
	for {
		event, found, err := s.endpoint.Read()
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return
		}
		switch event.Kind {
		case netcode.Connected:
			sendUDP(t, s.endpoint, s.conn, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
				Version: netcode.ProtocolVersion, Room: room.Name(), Ticket: ticket,
			}}})
		case netcode.Message:
			var packet wire.Packet
			if err := proto.Unmarshal(event.Data, &packet); err != nil {
				t.Fatal(err)
			}
			if failure := packet.GetFailure(); failure != nil {
				t.Fatalf("mechanism client failed: %v", failure)
			}
			if welcome := packet.GetWelcome(); welcome != nil {
				s.welcome = welcome
				s.snapshot = welcome.Baseline
				s.apply(welcome.Records)
				if welcome.StateLaneRequiresAck {
					sendUDP(t, s.endpoint, s.conn, &wire.Packet{Body: &wire.Packet_WelcomeAck{WelcomeAck: &wire.WelcomeAck{
						Epoch: welcome.Baseline.Epoch, BaselineTick: welcome.Baseline.Tick,
					}}})
				}
			}
			if snapshot := packet.GetSnapshot(); snapshot != nil && snapshot.Tick > s.snapshot.GetTick() {
				s.snapshot = snapshot
			}
			if result := packet.GetResult(); result != nil {
				s.result = result
			}
			if patch := packet.GetRecords(); patch != nil {
				s.apply(patch.Upserts)
				for _, key := range patch.Removed {
					if key.Collection == exploration.WorldObjectsGraphCollection {
						delete(s.records, key.Id)
					}
				}
			}
		case netcode.Disconnected:
			t.Fatalf("mechanism client disconnected: %v", event.Reason)
		}
	}
}

func (s *mechanismUDPSeat) actor() *wire.Actor {
	for _, actor := range s.snapshot.GetActors() {
		if actor.Id == s.welcome.GetActorId() {
			return actor
		}
	}
	return nil
}

func (s *mechanismUDPSeat) apply(upserts []*wire.StateRecord) {
	for _, record := range upserts {
		if record.Key.Collection == exploration.WorldObjectsGraphCollection {
			s.records[record.Key.Id] = string(record.Data)
			s.upserts = append(s.upserts, record.Key.Id)
		}
	}
}
