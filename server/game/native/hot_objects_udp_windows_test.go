//go:build windows && amd64

package native

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const hotObjectCount = 192
const hotObjectTicks = 180

type hotObjects struct {
	actors map[netcode.ActorID]netcode.ActorState
	start  netcode.Tick
}

func (*hotObjects) TickRate() uint32 { return 60 }
func (*hotObjects) Close() error     { return nil }
func (*hotObjects) RecordGrid() netcode.RecordGrid {
	return netcode.RecordGrid{CellSize: 8000, Radius: 1, SpatialActors: true}
}

func hotChanges(tick netcode.Tick) []netcode.RegionChange {
	changes := make([]netcode.RegionChange, hotObjectCount)
	for i := range changes {
		changes[i] = netcode.RegionChange{X: int32(i), Record: netcode.RoomRecord{
			Collection: "devices", ID: strconv.Itoa(i), Data: binary.LittleEndian.AppendUint64(nil, uint64(tick))}}
	}
	return changes
}

func (*hotObjects) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{RegionChanges: hotChanges(0)}, nil
}

func (w *hotObjects) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	for _, change := range input.Seats {
		if change.Join {
			x := int32(change.Initial[0]) * 100
			if change.Initial[0] == 2 {
				x = 80000
			}
			w.actors[change.Actor] = netcode.ActorState{ID: change.Actor, X: x, Z: 2000, MoveUnitsPerTick: 1}
		} else {
			delete(w.actors, change.Actor)
		}
	}
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for _, player := range input.Players {
		a := w.actors[player.Actor]
		a.Z += player.Move.Z
		w.actors[player.Actor] = a
		if w.start != 0 && input.Tick-w.start < hotObjectTicks {
			if phase := (input.Tick - w.start) % 12; phase < 6 {
				a.Statuses = []netcode.ActorStatus{{ID: 333, ExpiresAtTick: input.Tick + 6 - phase}}
			}
		}
		frame.Actors = append(frame.Actors, a)
	}
	for i, cmd := range input.Commands {
		switch cmd.Kind {
		case 1:
			if w.start != 0 {
				continue
			}
			w.start = input.Tick
		case 2:
			frame.Events = append(frame.Events, netcode.WorldEvent{Source: cmd.Actor, Kind: 2, Value: int32(cmd.Sequence)})
		default:
			continue
		}
		frame.CommandApplied[i] = true
	}
	if w.start != 0 && input.Tick-w.start < hotObjectTicks {
		frame.RegionChanges = hotChanges(input.Tick)
	}
	return frame, nil
}

// One nearby receiver runs out of room for large datagrams for one second.
// Every accepted packet still goes through GNS and the managed SDK. A small
// action/event datagram would fit even while a 128-object page does not.
type hotObjectLink struct {
	*gns.Endpoint
	slow, distant                     netcode.Connection
	start, end                        time.Time
	refused, snapshots, moves, events int
	receipts, farPages                int
	lastMove                          uint64
}

func (w *hotObjectLink) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	var p wire.Packet
	if err := proto.Unmarshal(data, &p); err != nil {
		return false, err
	}
	if hello := p.GetWelcome(); hello != nil {
		for _, a := range hello.Baseline.Actors {
			if a.Id == hello.ActorId {
				switch a.X {
				case 0:
					w.slow = id
				case 80000:
					w.distant = id
				}
			}
		}
	}
	now := time.Now()
	if id == w.slow && w.start.IsZero() {
		if patch := p.GetRecords(); patch != nil && len(patch.Upserts) > 0 && binary.LittleEndian.Uint64(patch.Upserts[0].Data) > 0 {
			w.start, w.end = now, now.Add(time.Second)
		}
	}
	blocked := id == w.slow && now.Before(w.end)
	if blocked && len(data) > 512 {
		w.refused++
		return false, nil
	}
	ok, err := w.Endpoint.Send(id, data, delivery)
	if !ok || err != nil {
		return ok, err
	}
	if id == w.distant && p.GetRecords() != nil {
		w.farPages++
	}
	if blocked {
		if snap := p.GetSnapshot(); snap != nil {
			w.snapshots++
			if snap.LastMoveSequence > w.lastMove {
				w.moves++
			}
			w.lastMove = snap.LastMoveSequence
		}
		if result := p.GetResult(); result != nil && result.Sequence > 1 {
			w.receipts++
		}
		w.events += len(p.GetEvents().GetItems())
	}
	return ok, nil
}

func TestManagedCombatDuringHotObjectUpdatesUDP(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test regional scheduling with the C# SDK")
	}
	sockets := testSockets(t)
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		if len(ticket) != 1 || ticket[0] > 2 {
			return netcode.Admission{}, fmt.Errorf("unknown test player")
		}
		return netcode.Admission{Principal: strconv.Itoa(int(ticket[0])), ActorData: ticket}, nil
	})
	endpoint, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	link := &hotObjectLink{Endpoint: endpoint}
	server, err := netcode.NewServer(link, config)
	if err != nil {
		link.Close()
		t.Fatal(err)
	}
	defer server.Close()
	room, err := server.AddRoom("hot-objects", netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) {
			return &hotObjects{actors: make(map[netcode.ActorID]netcode.ActorState)}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, "hot-objects", fmt.Sprintf("127.0.0.1:%d", endpoint.Port())).CombinedOutput()
	cancel()
	serverErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil {
		t.Fatalf("SDK=%v server=%v room=%v", clientErr, serverErr, room.Err())
	}
	if link.refused == 0 || link.snapshots < 10 || link.moves < 8 || link.receipts < 3 || link.events < 6 || link.farPages != 0 {
		t.Fatalf("during large-packet pressure: attempts refused=%d snapshots=%d advancing input acks=%d receipts=%d events=%d; distant pages=%d",
			link.refused, link.snapshots, link.moves, link.receipts, link.events, link.farPages)
	}
	t.Logf("hot objects=%d per tick x %d ticks; during one-second pressure: snapshots=%d advancing acks=%d action receipts=%d combat events=%d; distant pages=%d",
		hotObjectCount, hotObjectTicks, link.snapshots, link.moves, link.receipts, link.events, link.farPages)
}
