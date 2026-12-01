package netcode

import (
	"cmp"
	"slices"
	"sync/atomic"
)

const maxHotCells = 8

// RegionHotCell describes a subscribed grid cell at the sample tick.
// Subscribers includes connected seats in neighboring subscribed cells.
type RegionHotCell struct {
	Space       uint32 `json:"space"`
	X           int64  `json:"x"`
	Z           int64  `json:"z"`
	Players     int    `json:"players"`
	Subscribers int    `json:"subscribers"`
	Records     int    `json:"records"`
	Events      int    `json:"events"`
}

type RegionMetrics struct {
	Tick                   Tick            `json:"tick"`
	TickRate               uint32          `json:"tick_rate"`
	WindowTicks            Tick            `json:"window_ticks"`
	Grid                   RecordGrid      `json:"grid"`
	ResidentCells          int             `json:"resident_cells"`
	ActiveChunks           int             `json:"active_chunks"`
	ResidentRecords        int             `json:"resident_records"`
	OccupiedCells          int             `json:"occupied_cells"`
	ConnectedSeats         int             `json:"connected_seats"`
	TransferringSeats      int             `json:"transferring_seats"`
	Changes                uint64          `json:"changes"`
	Events                 uint64          `json:"events"`
	PatchPackets           uint64          `json:"patch_packets"`
	PatchBytes             uint64          `json:"patch_bytes"`
	BackpressuredSeatTicks uint64          `json:"backpressured_seat_ticks"`
	HotCells               []RegionHotCell `json:"hot_cells"`
	SubscribedHotCells     []RegionHotCell `json:"subscribed_hot_cells"`
}

// The room loop owns the counters and publishes an immutable sample once a
// simulated second. An operator scrape never locks the simulation or the index.
type regionTelemetry struct {
	latest                                 atomic.Pointer[RegionMetrics]
	last                                   Tick
	changes, packets, bytes, backpressured uint64
	events                                 uint64
	eventCells                             map[regionCell]int
}

func (m *regionTelemetry) sent(encodedBytes int) {
	m.packets++
	m.bytes += uint64(encodedBytes)
}

func (m *regionTelemetry) snapshot() *RegionMetrics {
	s := m.latest.Load()
	if s == nil {
		return nil
	}
	result := *s
	result.HotCells = slices.Clone(s.HotCells)
	result.SubscribedHotCells = slices.Clone(s.SubscribedHotCells)
	return &result
}

func (m *regionTelemetry) sample(r *Room, frame Frame, seats []ActorID) {
	index := r.latest.regions
	if index == nil {
		return
	}
	m.changes += uint64(len(frame.RegionChanges))
	for _, event := range frame.Events {
		if area := event.Area; area != nil {
			if m.eventCells == nil {
				m.eventCells = make(map[regionCell]int)
			}
			m.eventCells[index.grid.cell(area.Space, area.X, area.Z)]++
			m.events++
		}
	}
	ticks := r.tick - m.last
	if m.last != 0 && ticks < Tick(r.config.TicksPerSecond) {
		return
	}
	sample := &RegionMetrics{
		Tick: r.tick, TickRate: r.config.TicksPerSecond, WindowTicks: ticks, Grid: index.grid,
		ResidentCells: len(index.cells), ActiveChunks: len(r.chunkActivity.resident), ResidentRecords: len(index.entries), Changes: m.changes,
		Events: m.events, PatchPackets: m.packets, PatchBytes: m.bytes, BackpressuredSeatTicks: m.backpressured,
	}
	occupancy := make(map[regionCell]int, len(seats))
	for _, id := range seats {
		seat := r.seats[id]
		if seat.peer == nil || !seat.welcomed || seat.peer.gone.Load() || seat.peer.stop.Load() {
			continue
		}
		actor, found := findControlledActor(frame.Actors, id)
		if !found {
			continue
		}
		occupancy[index.grid.cell(actor.Space, actor.X, actor.Z)]++
		sample.ConnectedSeats++
		if seat.recordTransfer != nil {
			sample.TransferringSeats++
		}
	}
	sample.OccupiedCells = len(occupancy)
	cells := make([]RegionHotCell, 0, len(occupancy))
	sample.SubscribedHotCells = make([]RegionHotCell, 0, maxHotCells)
	scanSubscribedCells(index.grid, occupancy, func(cell regionCell, watchers int) {
		hot := RegionHotCell{Space: cell.space, X: cell.x, Z: cell.z, Players: occupancy[cell], Subscribers: watchers, Events: m.eventCells[cell]}
		if bucket := index.cells[cell]; bucket != nil {
			hot.Records = len(bucket.records)
		}
		if hot.Players == 0 && hot.Records == 0 && hot.Events == 0 {
			return
		}
		if hot.Players != 0 {
			cells = append(cells, hot)
		}
		sample.SubscribedHotCells = insertSubscribedHotCell(sample.SubscribedHotCells, hot)
	})
	slices.SortFunc(cells, func(a, b RegionHotCell) int {
		return cmp.Or(cmp.Compare(b.Players, a.Players), cmp.Compare(b.Subscribers, a.Subscribers),
			cmp.Compare(a.Space, b.Space), cmp.Compare(a.X, b.X), cmp.Compare(a.Z, b.Z))
	})
	sample.HotCells = cells[:min(len(cells), maxHotCells)]
	m.last = r.tick
	m.changes, m.packets, m.bytes, m.backpressured = 0, 0, 0, 0
	// The bounded window holds at most MaxEventsPerTick * TickRate cells.
	// Release the old map after a burst rather than retaining its high-water size.
	m.events, m.eventCells = 0, nil
	m.latest.Store(sample)
}

// Sweep each horizontal row of the subscribed rectangles. A start edge adds
// watchers and an exclusive end edge removes them. This visits each subscribed
// cell once, with O(occupied centers * (2R+1)) temporary space instead of
// retaining a hash table of every cell in every player's square.
func scanSubscribedCells(grid RecordGrid, centers map[regionCell]int, visit func(regionCell, int)) {
	if grid.Radius == 0 || len(centers) <= 1 {
		for center, seats := range centers {
			grid.visitCells(center, func(cell regionCell) { visit(cell, seats) })
		}
		return
	}
	type edge struct {
		cell  regionCell
		delta int
	}
	r := int64(grid.Radius)
	edges := make([]edge, 0, len(centers)*2*int(2*r+1))
	for center, seats := range centers {
		for z := center.z - r; z <= center.z+r; z++ {
			edges = append(edges, edge{regionCell{center.space, center.x - r, z}, seats},
				edge{regionCell{center.space, center.x + r + 1, z}, -seats})
		}
	}
	slices.SortFunc(edges, func(a, b edge) int {
		return cmp.Or(cmp.Compare(a.cell.space, b.cell.space), cmp.Compare(a.cell.z, b.cell.z), cmp.Compare(a.cell.x, b.cell.x))
	})
	var previous regionCell
	watchers := 0
	for _, edge := range edges {
		// Every row balances to zero before moving to another row/space.
		if watchers > 0 {
			for x := previous.x; x < edge.cell.x; x++ {
				visit(regionCell{previous.space, x, previous.z}, watchers)
			}
		}
		watchers += edge.delta
		previous = edge.cell
	}
}

func compareSubscriptionPressure(a, b RegionHotCell) int {
	return cmp.Or(cmp.Compare(b.Subscribers, a.Subscribers), cmp.Compare(b.Events, a.Events),
		cmp.Compare(b.Records, a.Records), cmp.Compare(b.Players, a.Players),
		cmp.Compare(a.Space, b.Space), cmp.Compare(a.X, b.X), cmp.Compare(a.Z, b.Z))
}

func insertSubscribedHotCell(top []RegionHotCell, next RegionHotCell) []RegionHotCell {
	if len(top) == maxHotCells && compareSubscriptionPressure(next, top[maxHotCells-1]) >= 0 {
		return top
	}
	i, _ := slices.BinarySearchFunc(top, next, compareSubscriptionPressure)
	if len(top) < maxHotCells {
		top = append(top, RegionHotCell{})
	}
	copy(top[i+1:], top[i:])
	top[i] = next
	return top
}
