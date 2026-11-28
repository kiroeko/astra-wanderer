//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"fmt"
	"math"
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
	largeSnapshotRoom     = "large-snapshots"
	largeSnapshotAction   = 35
	largeSnapshotNPC      = 100
	largeSnapshotStatuses = 2400
	largeSnapshotInterval = 6
	largeSnapshotPartMax  = 16 * 1024
	largeSnapshotChunk    = largeSnapshotPartMax - 64
)

type largeSnapshotWorld struct {
	phase     byte
	statuses  []netcode.ActorStatus
	lastInput uint64
}

func (*largeSnapshotWorld) Close() error     { return nil }
func (*largeSnapshotWorld) TickRate() uint32 { return 60 }
func (*largeSnapshotWorld) RecordGrid() netcode.RecordGrid {
	return netcode.RecordGrid{CellSize: 1024, Radius: 1, SpatialActors: true}
}

func (w *largeSnapshotWorld) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{Actors: []netcode.ActorState{{ID: largeSnapshotNPC, Statuses: w.statuses}}}, nil
}

func (w *largeSnapshotWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{
		Actors:           []netcode.ActorState{{ID: largeSnapshotNPC, Statuses: w.statuses}},
		CommandApplied:   make([]bool, len(input.Commands)),
		CommandResponses: make([][]byte, len(input.Commands)),
	}
	for _, step := range input.Inputs {
		if step.Actor == 1 {
			w.lastInput = step.Sequence
		}
	}
	for i, command := range input.Commands {
		if command.Actor == 1 && command.Kind == largeSnapshotAction && len(command.Payload) == 1 &&
			command.Payload[0] == w.phase+1 && w.phase < 5 && len(input.Players) == 2 {
			w.phase++
			frame.CommandApplied[i] = true
			frame.CommandResponses[i] = []byte{byte(w.lastInput)}
		}
	}
	for _, player := range input.Players {
		x := int32(0)
		if player.Actor == 1 && w.phase == 4 || player.Actor == 2 && w.phase >= 1 {
			x = 4096
		}
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor, X: x, MoveUnitsPerTick: 1})
	}
	return frame, nil
}

type largeSnapshotSeat struct {
	actor, phase uint32
	receiptTick  uint64
}

type largeSnapshotWire struct {
	*gns.Endpoint
	seats         map[netcode.Connection]largeSnapshotSeat
	welcomes      [3]int
	droppedAt     uint64
	partialSent   bool
	reorderedTick uint64
	bufferTick    uint64
	buffer        [5][]byte
	buffered      int
	err           error
}

func (w *largeSnapshotWire) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (accepted bool, err error) {
	defer func() {
		if err != nil && w.err == nil {
			w.err = err
		}
	}()
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return false, err
	}
	switch body := packet.GetBody().(type) {
	case *wire.Packet_SnapshotPart:
		return w.sendPart(id, data, delivery, body.SnapshotPart)
	case *wire.Packet_Snapshot:
		if delivery != netcode.Unreliable || len(data) > largeSnapshotPartMax {
			return false, fmt.Errorf("invalid direct snapshot with %d bytes and delivery %v", len(data), delivery)
		}
	case *wire.Packet_Welcome:
		welcome := body.Welcome
		if welcome.ActorId < 1 || welcome.ActorId > 2 || delivery != netcode.Reliable || len(data) <= 16500 {
			return false, fmt.Errorf("expected one large reliable baseline, got seat %d, %d bytes, delivery %v", welcome.ActorId, len(data), delivery)
		}
		for _, actor := range welcome.GetBaseline().GetActors() {
			if actor.Id == largeSnapshotNPC && len(actor.Statuses) != largeSnapshotStatuses {
				return false, fmt.Errorf("baseline lost NPC statuses: got %d", len(actor.Statuses))
			}
		}
		accepted, err := w.Endpoint.Send(id, data, delivery)
		if !accepted || err != nil {
			return accepted, err
		}
		seat := largeSnapshotSeat{actor: welcome.ActorId}
		if w.welcomes[seat.actor] != 0 {
			seat.phase = 5
		}
		w.seats[id] = seat
		w.welcomes[seat.actor]++
		return true, nil
	case *wire.Packet_Result:
		if delivery != netcode.Reliable {
			return false, fmt.Errorf("action receipt requested unreliable delivery")
		}
		seat := w.seats[id]
		if seat.actor == 1 && body.Result.Code == wire.ResultCode_RESULT_CODE_APPLIED {
			accepted, err := w.Endpoint.Send(id, data, delivery)
			if accepted && err == nil && body.Result.Sequence > uint64(seat.phase) {
				seat.phase, seat.receiptTick = uint32(body.Result.Sequence), body.Result.Tick
				w.seats[id] = seat
			}
			return accepted, err
		}
	}
	return w.Endpoint.Send(id, data, delivery)
}

func (w *largeSnapshotWire) sendPart(id netcode.Connection, data []byte, delivery netcode.Delivery, part *wire.SnapshotPart) (bool, error) {
	seat := w.seats[id]
	count := (int(part.TotalBytes) + largeSnapshotChunk - 1) / largeSnapshotChunk
	if seat.actor == 0 || delivery != netcode.Unreliable || len(data) > largeSnapshotPartMax ||
		part.TotalBytes <= largeSnapshotPartMax || part.TotalBytes > netcode.MaxPacketBytes ||
		count > len(w.buffer) || int(part.Index) >= count ||
		len(part.Data) != min(largeSnapshotChunk, int(part.TotalBytes)-int(part.Index)*largeSnapshotChunk) {
		return false, fmt.Errorf("snapshot part has invalid bounds or delivery: seat=%d tick=%d index=%d total=%d length=%d delivery=%v",
			seat.actor, part.Tick, part.Index, part.TotalBytes, len(data), delivery)
	}
	if seat.actor != 1 || seat.phase == 0 || seat.phase >= 4 {
		return w.Endpoint.Send(id, data, delivery)
	}
	if seat.phase < 3 {
		// The sender successfully hands off a part that never reaches Alice.
		if part.Index == 1 {
			if part.Tick >= seat.receiptTick {
				w.droppedAt = part.Tick
			}
			return true, nil
		}
		accepted, err := w.Endpoint.Send(id, data, delivery)
		if accepted && part.Tick >= seat.receiptTick {
			w.partialSent = true
		}
		return accepted, err
	}
	if part.Tick < seat.receiptTick || w.reorderedTick != 0 {
		// Alice must commit the single reordered frame before requesting phase 4.
		return true, nil
	}
	if w.bufferTick != part.Tick {
		clear(w.buffer[:])
		w.bufferTick, w.buffered = part.Tick, 0
	}
	if w.buffer[part.Index] != nil {
		return false, fmt.Errorf("server tried snapshot part %d twice at tick %d", part.Index, part.Tick)
	}
	w.buffer[part.Index] = bytes.Clone(data)
	w.buffered++
	if w.buffered != count {
		return true, nil
	}
	for i := count - 1; i >= 0; i-- {
		if sent, err := w.Endpoint.Send(id, w.buffer[i], delivery); !sent || err != nil {
			return false, fmt.Errorf("could not transmit reversed part %d: sent=%v err=%v", i, sent, err)
		}
		if i == count-1 {
			if sent, err := w.Endpoint.Send(id, w.buffer[i], delivery); !sent || err != nil {
				return false, fmt.Errorf("could not transmit duplicate part: sent=%v err=%v", sent, err)
			}
		}
	}
	w.reorderedTick = part.Tick
	return true, nil
}

func TestManagedLargeSnapshotsUDP(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if os.Getenv("ASTRA_NATIVE_DLL") == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test large snapshots over real UDP")
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	endpoint, err := testSockets(t).Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	transport := &largeSnapshotWire{Endpoint: endpoint, seats: make(map[netcode.Connection]largeSnapshotSeat)}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers, roomConfig.SnapshotIntervalTicks = 2, largeSnapshotInterval
	room, err := server.AddRoom(largeSnapshotRoom, netcode.RoomOptions{
		Config: roomConfig,
		NewWorld: func([]byte) (netcode.World, error) {
			world := &largeSnapshotWorld{statuses: make([]netcode.ActorStatus, largeSnapshotStatuses)}
			for i := range world.statuses {
				world.statuses[i] = netcode.ActorStatus{ID: uint32(i + 1), ExpiresAtTick: math.MaxUint64}
			}
			return world, nil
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
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, largeSnapshotRoom, address).CombinedOutput()
	cancel()
	serverErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil || transport.err != nil {
		t.Fatalf("large snapshots over UDP: client=%v server=%v room=%v wire=%v", clientErr, serverErr, room.Err(), transport.err)
	}
	if transport.droppedAt == 0 || !transport.partialSent || transport.reorderedTick <= transport.droppedAt ||
		transport.welcomes != [3]int{0, 2, 1} {
		t.Fatalf("expected incomplete delivery, a later reordered snapshot and same-seat resume: lost=%d partial=%v restored=%d welcomes=%v",
			transport.droppedAt, transport.partialSent, transport.reorderedTick, transport.welcomes)
	}
}
