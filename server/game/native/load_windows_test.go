//go:build windows && amd64

package native

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type loadPeer struct {
	*gns.Endpoint
	connection       netcode.Connection
	room             *netcode.Room
	ticket           [32]byte
	last, initial    uint64
	acknowledged     uint64
	snapshots, bytes uint64
}

func TestExpeditionManyRooms(t *testing.T) {
	raw := os.Getenv("ASTRA_LOAD_ROOMS")
	if raw == "" {
		t.Skip("set ASTRA_LOAD_ROOMS to run the sustained UDP load fixture")
	}
	number, err := strconv.Atoi(raw)
	if err != nil || number < 2 || number > 32 {
		t.Fatal("ASTRA_LOAD_ROOMS must be between 2 and 32")
	}
	lib := expeditionLibrary(t)
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(layouts, func(layout exploration.Layout) bool { return layout.Key == "expedition" })
	if index < 0 {
		t.Fatal("the default exploration catalog has no expedition map")
	}
	initial, err := layouts[index].RoomInitial()
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	seats := layouts[index].Capacity
	config.MaxConnections = number * seats

	sockets := testSockets(t)
	transport, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	address := fmt.Sprintf("127.0.0.1:%d", transport.Port())
	rooms := make([]*netcode.Room, 0, number)
	peers := make([]loadPeer, 0, config.MaxConnections)
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = seats
	for n := range number {
		room, err := server.AddRoom(fmt.Sprintf("load-%d", n), netcode.RoomOptions{
			Config: roomConfig, NewWorld: lib.NewExpedition, Initial: initial, Ruleset: ExpeditionRuleset,
		})
		if err != nil {
			t.Fatal(err)
		}
		rooms = append(rooms, room)
		admissions := make([]netcode.Admission, seats)
		for i := range admissions {
			admissions[i].Principal = fmt.Sprintf("load-%d-%d", n, i)
		}
		grants, err := room.ReserveSeats(ctx, admissions, 20*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		for _, grant := range grants {
			ep, connection, err := sockets.Dial(address, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ep.Close() })
			peers = append(peers, loadPeer{Endpoint: ep, connection: connection, room: room, ticket: grant.Ticket})
		}
	}
	for count := 0; count != len(peers); {
		if ctx.Err() != nil {
			t.Fatalf("only %d of %d clients joined", count, len(peers))
		}
		count = pumpLoadPeers(t, peers)
		time.Sleep(4 * time.Millisecond)
	}
	for i := range peers {
		peers[i].initial = peers[i].last
		peers[i].snapshots, peers[i].bytes = 0, 0
	}
	started := time.Now()
	nextMove := started
	var sequence, acceptedMoves uint64
	for time.Since(started) < 8*time.Second && ctx.Err() == nil {
		pumpLoadPeers(t, peers)
		if now := time.Now(); !now.Before(nextMove) {
			sequence++
			nextMove = now.Add(33 * time.Millisecond)
			for _, peer := range peers {
				data, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
					Epoch: peer.room.Epoch(), Sequence: sequence, X: int32(sequence/15%2*2) - 1,
				}}})
				if err != nil {
					t.Fatal(err)
				}
				accepted, err := peer.Send(peer.connection, data, netcode.Unreliable)
				if err != nil {
					t.Fatal(err)
				}
				if accepted {
					acceptedMoves++
				}
			}
		}
		time.Sleep(4 * time.Millisecond)
	}
	seconds := time.Since(started).Seconds()
	minSnapshots, maxSnapshots := peers[0].snapshots, peers[0].snapshots
	var payload, snapshots uint64
	for _, peer := range peers {
		if peer.last-peer.initial < 300 || peer.acknowledged+24 < sequence {
			t.Fatalf("client in %s starved: %d ticks, input %d of %d acknowledged", peer.room.Name(),
				peer.last-peer.initial, peer.acknowledged, sequence)
		}
		payload += peer.bytes
		snapshots += peer.snapshots
		minSnapshots = min(minSnapshots, peer.snapshots)
		maxSnapshots = max(maxSnapshots, peer.snapshots)
	}
	var slow uint64
	var peak float64
	for _, room := range rooms {
		metrics := room.Metrics()
		slow += metrics.SlowSteps
		peak = max(peak, metrics.PeakStepMillis)
	}
	seatSeconds := float64(len(peers)) * seconds
	t.Logf("%d expedition rooms and %d UDP clients in one process, %.2fs, %.2f movement batches/s, %.2f transport-accepted moves/s per seat",
		number, len(peers), seconds, float64(sequence)/seconds, float64(acceptedMoves)/seatSeconds)
	t.Logf("%d received snapshots, %.2f/s per seat (min %.2f, max %.2f), %d snapshot payload bytes; room lifetime: %d slow ticks, peak tick %.2f ms",
		snapshots, float64(snapshots)/seatSeconds, float64(minSnapshots)/seconds, float64(maxSnapshots)/seconds, payload, slow, peak)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func pumpLoadPeers(t *testing.T, peers []loadPeer) int {
	t.Helper()
	if err := peers[0].Pump(); err != nil {
		t.Fatal(err)
	}
	count := 0
	for i := range peers {
		peer := &peers[i]
		for {
			event, found, err := peer.Read()
			if err != nil {
				t.Fatal(err)
			}
			if !found {
				break
			}
			switch event.Kind {
			case netcode.Connected:
				sendUDP(t, peer.Endpoint, peer.connection, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
					Version: netcode.ProtocolVersion, Room: peer.room.Name(), Ticket: peer.ticket[:],
				}}})
			case netcode.Disconnected:
				t.Fatalf("client in %s disconnected: %d", peer.room.Name(), event.Reason)
			case netcode.Message:
				var packet wire.Packet
				if err := proto.Unmarshal(event.Data, &packet); err != nil {
					t.Fatal(err)
				}
				if failure := packet.GetFailure(); failure != nil {
					t.Fatal(failure)
				}
				if welcome := packet.GetWelcome(); welcome != nil {
					peer.readLoadSnapshot(t, welcome.Baseline, len(event.Data))
				}
				if snapshot := packet.GetSnapshot(); snapshot != nil {
					peer.readLoadSnapshot(t, snapshot, len(event.Data))
				}
			}
		}
		if peer.last > 0 {
			count++
		}
	}
	return count
}

func (peer *loadPeer) readLoadSnapshot(t *testing.T, snapshot *wire.Snapshot, size int) {
	t.Helper()
	if snapshot.GetEpoch() != peer.room.Epoch() {
		t.Fatal("snapshot escaped the assigned room")
	}
	peer.snapshots++
	peer.bytes += uint64(size)
	if snapshot.Tick > peer.last {
		peer.last, peer.acknowledged = snapshot.Tick, snapshot.LastMoveSequence
	}
}
