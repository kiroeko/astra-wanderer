package netcode

import (
	"fmt"
	"maps"
	"math"
	"math/rand"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestSubscriptionSweepMatchesIndependentGridEnumeration(t *testing.T) {
	rng := rand.New(rand.NewSource(20261128))
	for trial := range 80 {
		grid := RecordGrid{CellSize: 1, Radius: uint32(trial % 9)}
		occupied := map[regionCell]int{
			{0, math.MinInt32, math.MinInt32}: 3,
			{1, math.MaxInt32, math.MaxInt32}: 2,
		}
		for range rng.Intn(60) {
			cell := regionCell{uint32(rng.Intn(3)), int64(rng.Intn(30) - 15), int64(rng.Intn(30) - 15)}
			occupied[cell]++
		}
		want, got := make(map[regionCell]int), make(map[regionCell]int)
		for center, count := range occupied {
			grid.visitCells(center, func(cell regionCell) { want[cell] += count })
		}
		scanSubscribedCells(grid, occupied, func(cell regionCell, count int) {
			if got[cell] != 0 {
				t.Fatalf("trial %d visited %+v twice", trial, cell)
			}
			got[cell] = count
		})
		if !maps.Equal(got, want) {
			t.Fatalf("subscriber counts disagree on trial %d: %d cells, want %d", trial, len(got), len(want))
		}
	}
}

func TestRegionMetricsObserveSeatsEditsAndActualQueuedBytes(t *testing.T) {
	grid := RecordGrid{CellSize: 10, Radius: 1}
	world := &regionalTestWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)}, grid: grid}
	for i := range 300 {
		world.seed = append(world.seed, regionalDoor(fmt.Sprintf("gate-%03d", i), 0, 20, 0, "closed"))
	}
	world.seed = append(world.seed, regionalDoor("far", 0, 1000, 0, "closed"))
	world.changes = map[Tick][]RegionChange{10: {regionalDoor("far", 0, 1000, 0, "open")}, 11: {removeDoor("far")}}
	config := DefaultRoomConfig()
	config.PeerInboxSize, config.ReliableQueueSize = 4, 6
	room, err := newRoom("sampled", RoomOptions{Config: config, NewWorld: func([]byte) (World, error) { return world, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.finish(nil) })
	var peers []*peer
	for i := range 4 {
		p, _ := joinTest(t, room, Connection(i+1), fmt.Sprintf("seat-%d", i), nil)
		peers = append(peers, p)
	}
	// Two players in cell 2, one in the neighboring cell and one upstairs.
	world.players[3] = ActorState{ID: 3, X: 30}
	world.players[4] = ActorState{ID: 4, X: 30, Space: 1}
	first := room.Metrics().Region
	if first == nil || first.Tick != 1 || first.ConnectedSeats != 1 || first.PatchPackets != 0 {
		t.Fatalf("bad initial sample: %+v", first)
	}
	advanceTest(t, room, 57)
	stats := room.Metrics().Region
	if stats.Tick != 61 || stats.WindowTicks != 60 || stats.ConnectedSeats != 4 || stats.OccupiedCells != 3 ||
		stats.ResidentCells != 1 || stats.ResidentRecords != 300 || stats.Changes != 2 ||
		stats.TransferringSeats == 0 || stats.BackpressuredSeatTicks == 0 {
		t.Fatalf("unexpected sampling interval, occupancy, changes or pressure: %+v", stats)
	}
	if len(stats.HotCells) != 3 || stats.HotCells[0] != (RegionHotCell{X: 2, Players: 2, Subscribers: 3, Records: 300}) ||
		stats.HotCells[1] != (RegionHotCell{X: 3, Players: 1, Subscribers: 3}) ||
		stats.HotCells[2] != (RegionHotCell{Space: 1, X: 3, Players: 1, Subscribers: 1}) {
		t.Fatalf("wrong hot cells or cross-floor subscriptions: %+v", stats.HotCells)
	}
	var packets, bytes uint64
	for _, p := range peers {
		if len(p.reliable) != 0 {
			t.Fatal("unexpected reliable control messages after subscription setup")
		}
		for len(p.pages) > 0 {
			data := <-p.pages
			var packet wire.Packet
			if err := proto.Unmarshal(data, &packet); err != nil || packet.GetRecords() == nil {
				t.Fatalf("unexpected message in reliable mailbox: %v", err)
			}
			packets++
			bytes += uint64(len(data))
		}
	}
	if packets == 0 || stats.PatchPackets != packets || stats.PatchBytes != bytes {
		t.Fatalf("telemetry reports %d bytes/%d messages, mailboxes have %d/%d", stats.PatchBytes, stats.PatchPackets, bytes, packets)
	}
	stats.HotCells[0].Players = 999
	if room.Metrics().Region.HotCells[0].Players != 2 {
		t.Fatal("scraper changed published room state")
	}
}

func occupiedRegionForMetrics(count int) (*Room, Frame, []ActorID) {
	grid := RecordGrid{CellSize: 10, Radius: 8}
	room := &Room{config: DefaultRoomConfig(), seats: make(map[ActorID]*seat), latest: newHistory(4, Frame{RegionGrid: &grid})}
	var frame Frame
	var ids []ActorID
	for i := range count {
		id := ActorID(i + 1)
		ids = append(ids, id)
		frame.Actors = append(frame.Actors, ActorState{ID: id, X: int32(i-count) * 1000})
		room.seats[id] = &seat{id: id, welcomed: true, peer: newPeer(Connection(id), 1)}
	}
	return room, frame, ids
}

func TestRegionMetricsBoundedTieOrderAndDepartures(t *testing.T) {
	room, frame, ids := occupiedRegionForMetrics(64)
	room.seats[1].peer.gone.Store(true)
	room.seats[2].peer = nil
	room.seats[3].peer.stop.Store(true)
	room.tick = 1
	room.regionTelemetry.sample(room, frame, ids)
	sample := room.Metrics().Region
	if sample.ConnectedSeats != 61 || sample.OccupiedCells != 61 || len(sample.HotCells) != maxHotCells || len(sample.SubscribedHotCells) != maxHotCells {
		t.Fatalf("departure or top limit mismatch: %+v", sample)
	}
	for i, cell := range sample.HotCells {
		if cell.X != int64(-61+i)*100 || cell.Subscribers != 1 || cell.Players != 1 {
			t.Fatalf("unstable tie order or incorrect subscriber count: %+v", sample.HotCells)
		}
	}
}

func TestRegionMetricsFindUnoccupiedSubscribedDeviceAndEventCells(t *testing.T) {
	room, frame, ids := occupiedRegionForMetrics(4)
	grid := RecordGrid{CellSize: 10, Radius: 1}
	room.latest = newHistory(4, Frame{RegionGrid: &grid, RegionChanges: []RegionChange{
		regionalDoor("a", 0, -1, 10, "open"), regionalDoor("b", 0, -1, 10, "closed"),
		regionalDoor("far", 0, 90, 90, "open"),
	}})
	frame.Actors = []ActorState{{ID: 1}, {ID: 2}, {ID: 3, Z: 20}, {ID: 4, Space: 1}}
	room.tick = 1
	room.regionTelemetry.sample(room, frame, ids)
	room.tick = 2
	frame.Events = []WorldEvent{
		{Kind: 1, Area: &EventPosition{Z: 10}},
		{Kind: 1, Area: &EventPosition{Z: 10}},
		{Kind: 1, Area: &EventPosition{X: 90, Z: 90}},
		{Kind: 1}, // global event
	}
	room.regionTelemetry.sample(room, frame, ids)
	frame.Events = nil
	room.tick = 61
	room.regionTelemetry.sample(room, frame, ids)
	s := room.Metrics().Region
	if s.Events != 3 || len(s.SubscribedHotCells) != 5 || s.SubscribedHotCells[0] != (RegionHotCell{Z: 1, Subscribers: 3, Events: 2}) ||
		s.SubscribedHotCells[1] != (RegionHotCell{X: -1, Z: 1, Subscribers: 3, Records: 2}) || s.HotCells[0].Players != 2 {
		t.Fatalf("missed subscribed device/event cell, included distant content, or counted the wrong space: %+v", s)
	}
	room.tick = 121
	room.regionTelemetry.sample(room, frame, ids)
	if next := room.Metrics().Region; next.Events != 0 || next.SubscribedHotCells[0].Records != 2 || len(next.SubscribedHotCells) != 4 {
		t.Fatalf("stale ephemeral event cell survived its sampling window: %+v", next)
	}
}

func BenchmarkRegionTelemetrySample64OccupiedCells(b *testing.B) {
	for _, populated := range []bool{false, true} {
		b.Run(fmt.Sprintf("populated=%t", populated), func(b *testing.B) {
			room, frame, ids := occupiedRegionForMetrics(64)
			if populated {
				// Every one of the 64 disjoint 17x17 neighborhoods has
				// content. The sample reads bucket lengths, not payloads.
				index := room.latest.regions
				bucket := &regionBucket{records: []RoomRecord{{ID: "gate"}}}
				for _, actor := range frame.Actors {
					index.grid.visitCells(index.grid.cell(actor.Space, actor.X, actor.Z), func(cell regionCell) {
						index.cells[cell] = bucket
					})
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				room.tick += Tick(room.config.TicksPerSecond)
				room.regionTelemetry.sample(room, frame, ids)
			}
		})
	}
}
