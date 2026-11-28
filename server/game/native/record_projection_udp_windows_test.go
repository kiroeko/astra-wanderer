//go:build windows && amd64

package native

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const (
	projectionRoom     = "record-projection"
	projectionAction   = 34
	projectionNotice   = 12
	projectionInterval = 6
	projectionSchema   = `{"version":1,"collection":"doors","fields":[{"name":"angle","type":"float64","interpolate":true,"unreliable":true},{"name":"mode","type":"int64"}]}`
)

type projectionDoor struct {
	Angle float64
	Mode  int64
}

type projectionWorld struct {
	phase byte
	door  projectionDoor
	bound *netcode.BoundState
}

func (*projectionWorld) Close() error     { return nil }
func (*projectionWorld) TickRate() uint32 { return 60 }
func (*projectionWorld) RecordGrid() netcode.RecordGrid {
	return netcode.RecordGrid{CellSize: 1024, Radius: 1}
}

func (w *projectionWorld) records() []netcode.RoomRecord {
	return []netcode.RoomRecord{{Collection: "fixture", ID: "projection-phase", Data: []byte{w.phase}}}
}

func (w *projectionWorld) InitialFrame() (netcode.Frame, error) {
	regional, err := w.bound.AppendRegionChanges(nil, 0, 0, 0)
	return netcode.Frame{Records: w.records(), RegionChanges: regional}, err
}

func (w *projectionWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for i, command := range input.Commands {
		if command.Actor != 1 || command.Kind != projectionAction || len(command.Payload) != 1 ||
			command.Payload[0] != w.phase+1 || w.phase == 5 || len(input.Players) != 2 {
			continue
		}
		w.phase++
		frame.CommandApplied[i] = true
		switch w.phase {
		case 1:
			w.door.Angle, w.door.Mode = 25, 1
		case 3:
			// Replace the door's lifetime while its ID and values stay constant.
			w.bound.SetIncarnation(2)
		case 5:
			w.door.Angle, w.door.Mode = 45, 5
		}
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: projectionNotice, Source: command.Actor,
			Value: int32(w.phase), AfterRecords: true})
	}
	for _, player := range input.Players {
		far := player.Actor == 1 && (w.phase == 2 || w.phase == 3) || player.Actor == 2 && w.phase < 2
		x := int32(0)
		if far {
			x = 4096
		}
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor, X: x})
	}
	frame.Records = w.records()
	var err error
	frame.RegionChanges, err = w.bound.AppendRegionChanges(nil, 0, 0, 0)
	return frame, err
}

type projectionSeatWire struct {
	actor      uint32
	anchor     uint64
	recordTick uint64
}

// The wrapper records the actual delivery class and controls one refused send
// on a real GNS connection. Fixtures observe only committed reliable anchors.
type projectionWire struct {
	*gns.Endpoint
	seats       map[netcode.Connection]projectionSeatWire
	welcomes    [3]int
	old         *wire.RecordProjection
	droppedAt   uint64
	recoveredAt uint64
	injected    bool
	err         error
}

func isProjectedDoorAngle(key *wire.RecordKey) bool {
	return key.GetCollection() == "doors" && key.GetId() == "door.angle"
}

func (w *projectionWire) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (accepted bool, err error) {
	defer func() {
		if err != nil && w.err == nil {
			w.err = err
		}
	}()
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return false, err
	}
	if batch := packet.GetRecordProjection(); batch != nil {
		return w.sendProjection(id, data, delivery, batch)
	}
	accepted, err = w.Endpoint.Send(id, data, delivery)
	if !accepted || err != nil {
		return accepted, err
	}
	switch body := packet.GetBody().(type) {
	case *wire.Packet_Welcome:
		welcome := body.Welcome
		if welcome.ActorId < 1 || welcome.ActorId > 2 || welcome.RecordBaselinePending {
			return false, fmt.Errorf("invalid welcome in projection fixture: %v", welcome)
		}
		seat := projectionSeatWire{actor: welcome.ActorId, recordTick: welcome.Baseline.Tick}
		for _, value := range welcome.Records {
			if isProjectedDoorAngle(value.Key) {
				seat.anchor = seat.recordTick
			}
		}
		w.seats[id] = seat
		w.welcomes[welcome.ActorId]++
	case *wire.Packet_Records:
		patch := body.Records
		seat := w.seats[id]
		if patch.MoreParts || patch.PartIndex != 0 || seat.actor == 0 {
			return false, fmt.Errorf("unexpected patch before an inline baseline or spanning multiple pages: %v", patch)
		}
		seat.recordTick = patch.Tick
		for _, key := range patch.Removed {
			if isProjectedDoorAngle(key) {
				seat.anchor = 0
			}
		}
		for _, value := range patch.Upserts {
			if isProjectedDoorAngle(value.Key) {
				seat.anchor = patch.Tick
			}
		}
		w.seats[id] = seat
	}
	return true, nil
}

func (w *projectionWire) sendProjection(id netcode.Connection, data []byte, delivery netcode.Delivery, batch *wire.RecordProjection) (bool, error) {
	seat := w.seats[id]
	if seat.actor == 0 || len(batch.Items) != 1 || delivery != netcode.Unreliable || batch.Tick%projectionInterval != 0 {
		return false, fmt.Errorf("projection bypassed handshake, bounds or configured cadence: seat %d tick %d items %d delivery %v",
			seat.actor, batch.Tick, len(batch.Items), delivery)
	}
	item := batch.Items[0]
	if !isProjectedDoorAngle(item.Key) || item.AnchorTick == 0 || batch.Tick < item.AnchorTick ||
		batch.Tick >= seat.recordTick && item.AnchorTick != seat.anchor {
		return false, fmt.Errorf("projection exceeded AOI or used the wrong anchor: seat=%+v batch=%v", seat, batch)
	}
	if seat.actor != 1 {
		return w.Endpoint.Send(id, data, delivery)
	}
	value := string(item.Data)
	if value == "25" && w.droppedAt == 0 {
		w.droppedAt = batch.Tick
		return false, nil
	}
	accepted, err := w.Endpoint.Send(id, data, delivery)
	if !accepted || err != nil {
		return accepted, err
	}
	switch {
	case value == "10" && w.old == nil:
		w.old = proto.Clone(batch).(*wire.RecordProjection)
	case value == "25" && w.recoveredAt == 0:
		w.recoveredAt = batch.Tick
	case value == "45" && !w.injected:
		if w.old == nil || w.old.Items[0].AnchorTick == item.AnchorTick {
			return false, fmt.Errorf("projection lifecycle never renewed the first seat's anchor")
		}
		// Retain an actual earlier sample and its obsolete anchor. Give it a
		// newer source tick to exercise anchor validation independently of age.
		w.old.Tick = batch.Tick + 1
		stale, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_RecordProjection{RecordProjection: w.old}})
		if err != nil {
			return false, err
		}
		if sent, err := w.Endpoint.Send(id, stale, netcode.Unreliable); !sent || err != nil {
			return false, fmt.Errorf("could not inject obsolete projection: sent=%v err=%v", sent, err)
		}
		w.injected = true
	}
	return true, nil
}

func TestManagedRecordProjectionUDP(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if os.Getenv("ASTRA_NATIVE_DLL") == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test record projection over real UDP")
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	endpoint, err := testSockets(t).Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	transport := &projectionWire{Endpoint: endpoint, seats: make(map[netcode.Connection]projectionSeatWire)}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	schema, err := netcode.ParseStateSchema([]byte(projectionSchema))
	if err != nil {
		t.Fatal(err)
	}
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 2
	roomConfig.RecordProjectionIntervalTicks = projectionInterval
	room, err := server.AddRoom(projectionRoom, netcode.RoomOptions{
		Config:       roomConfig,
		StateSchemas: []*netcode.StateSchema{schema},
		NewWorld: func([]byte) (netcode.World, error) {
			world := &projectionWorld{door: projectionDoor{Angle: 10}}
			var err error
			world.bound, err = schema.Bind("door", 0, &world.door)
			return world, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	address := fmt.Sprintf("127.0.0.1:%d", endpoint.Port())
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, projectionRoom, address).CombinedOutput()
	cancel()
	serverErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil || transport.err != nil {
		t.Fatalf("record projection over UDP: client=%v server=%v room=%v wire=%v", clientErr, serverErr, room.Err(), transport.err)
	}
	if transport.droppedAt == 0 || transport.recoveredAt <= transport.droppedAt ||
		(transport.recoveredAt-transport.droppedAt)%projectionInterval != 0 || !transport.injected || transport.welcomes != [3]int{0, 2, 1} {
		t.Fatalf("expected a dropped final change, periodic recovery, stale injection and same-seat resume: dropped=%d recovered=%d injected=%v welcomes=%v",
			transport.droppedAt, transport.recoveredAt, transport.injected, transport.welcomes)
	}
}
