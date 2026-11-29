//go:build windows && amd64

package native

import (
	"context"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	degradedLinkRoom         = "degraded-link"
	degradedLinkAction       = 62
	degradedLinkImmediate    = 71
	degradedLinkAfterRecords = 72
	degradedLinkNPC          = 100
	degradedLinkStatusCount  = 2400
)

type degradedLinkWorld struct {
	link           *degradedLink
	phase          byte
	marker         byte
	statuses       []netcode.ActorStatus
	playerX        [3]int32
	phaseTicks     [6]netcode.Tick
	blackoutBefore uint64
	blackoutDrops  [2]uint64
}

func newDegradedLinkWorld(link *degradedLink) *degradedLinkWorld {
	w := &degradedLinkWorld{link: link, statuses: make([]netcode.ActorStatus, degradedLinkStatusCount)}
	for index := range w.statuses {
		w.statuses[index] = netcode.ActorStatus{ID: uint32(index + 1), ExpiresAtTick: math.MaxUint64}
	}
	return w
}

func (*degradedLinkWorld) Close() error     { return nil }
func (*degradedLinkWorld) TickRate() uint32 { return 60 }
func (*degradedLinkWorld) RecordGrid() netcode.RecordGrid {
	return netcode.RecordGrid{CellSize: 4096, Radius: 1, SpatialActors: true}
}

func (w *degradedLinkWorld) InitialFrame() (netcode.Frame, error) {
	return w.frame(), nil
}

func (w *degradedLinkWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	applied := make([]bool, len(input.Commands))
	responses := make([][]byte, len(input.Commands))
	var events []netcode.WorldEvent
	for index, command := range input.Commands {
		if command.Actor != 1 || command.Kind != degradedLinkAction || len(command.Payload) != 1 ||
			command.Payload[0] != w.phase+1 || w.phase >= 6 || w.phase == 0 && len(input.Players) != 2 {
			continue
		}
		w.phase++
		w.phaseTicks[w.phase-1] = input.Tick
		applied[index] = true
		responses[index] = []byte{w.phase}
		switch w.phase {
		case 1:
			w.link.SetMode(degradedLinkImpaired)
			w.marker = w.phase
		case 2:
			w.link.SetMode(degradedLinkClean)
		case 3, 5:
			w.blackoutBefore = w.link.Stats().BlackoutDroppedPackets
			w.link.SetMode(degradedLinkBlackout)
			w.marker = w.phase - 1
			events = append(events,
				netcode.WorldEvent{Kind: degradedLinkImmediate, Source: 1, Value: int32(w.marker), Payload: []byte{w.marker}},
				netcode.WorldEvent{Kind: degradedLinkAfterRecords, Source: 1, Value: int32(w.marker), Payload: []byte{w.marker}, AfterRecords: true})
		case 4, 6:
			w.blackoutDrops[(w.phase-4)/2] = w.link.Stats().BlackoutDroppedPackets - w.blackoutBefore
			w.link.SetMode(degradedLinkClean)
		}
	}
	frame := w.frame()
	frame.CommandApplied, frame.CommandResponses, frame.Events = applied, responses, events
	for _, player := range input.Players {
		if player.Actor < 1 || player.Actor > 2 {
			continue
		}
		if player.Move.X > 0 {
			w.playerX[player.Actor] = min(1200, w.playerX[player.Actor]+1)
		} else if player.Move.X < 0 {
			w.playerX[player.Actor] = max(-1200, w.playerX[player.Actor]-1)
		}
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor, X: w.playerX[player.Actor], MoveUnitsPerTick: 1})
	}
	return frame, nil
}

func (w *degradedLinkWorld) frame() netcode.Frame {
	return netcode.Frame{
		Actors:  []netcode.ActorState{{ID: degradedLinkNPC, X: int32(w.marker)*100 + 5, Statuses: w.statuses}},
		Records: []netcode.RoomRecord{{Collection: "fixture", ID: "weak-link", Data: []byte{w.marker}}},
	}
}

func TestManagedDegradedLinkUDP(t *testing.T) {
	testManagedDegradedLink(t, false)
}

func TestManagedGNSLaneRecoveryWithSDK(t *testing.T) {
	testManagedDegradedLink(t, true)
}

func testManagedDegradedLink(t *testing.T, splitLanes bool) {
	t.Helper()
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if os.Getenv("ASTRA_NATIVE_DLL") == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test a physically degraded GNS seat")
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	if splitLanes {
		config.SplitReliableLanes = true
		config.SendBudget = netcode.DefaultSendBudgetConfig()
	}
	endpoint, err := testSockets(t).Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	target := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(endpoint.Port()))
	link := newDegradedLink(t, target)
	observer := newDegradedLinkObserver(endpoint)
	server, err := netcode.NewServer(observer, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	roomConfig := netcode.DefaultRoomConfig()
	// Each snapshot is about 38 KiB. This cadence fits the pinned GNS
	// link's clean-path send rate while still exercising fragmentation.
	roomConfig.MaxPlayers, roomConfig.SnapshotIntervalTicks = 2, 12
	world := newDegradedLinkWorld(link)
	room, err := server.AddRoom(degradedLinkRoom, netcode.RoomOptions{
		Config: roomConfig, Actions: []netcode.ActionRegistration{{Kind: degradedLinkAction, PayloadBytes: []int{1}}},
		NewWorld: func([]byte) (netcode.World, error) { return world, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, degradedLinkRoom, target.String(), link.Address()).CombinedOutput()
	cancel()
	runErr := <-run
	relayErr := link.Close()
	stats := link.Stats()
	t.Logf("%s", output)
	t.Logf("Raw weak-seat UDP relay: %+v", stats)
	t.Logf("Authority ticks for impair/restore/short-drop/restore/long-drop/restore: %v; blackout datagrams dropped before each restore: %v",
		world.phaseTicks, world.blackoutDrops)
	if clientErr != nil || runErr != nil || room.Err() != nil || relayErr != nil || link.Err() != nil {
		t.Fatalf("degraded GNS path: client=%v server=%v room=%v relay=%v/%v", clientErr, runErr, room.Err(), relayErr, link.Err())
	}
	if world.phase != 6 || world.marker != 4 {
		t.Fatalf("world did not apply every phase: phase=%d marker=%d", world.phase, world.marker)
	}
	if stats.ImpairedInputPackets < 10 || stats.ImpairedDroppedPackets == 0 ||
		stats.ImpairedDelayedDeliveredPackets == 0 || stats.ImpairedReorderedPackets == 0 ||
		world.blackoutDrops[0] == 0 || world.blackoutDrops[1] == 0 || stats.QueueOverflowPackets != 0 {
		t.Fatalf("the UDP relay did not exercise the intended physical conditions: %+v", stats)
	}
	observer.Verify(t)
}
