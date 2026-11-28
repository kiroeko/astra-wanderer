package backend

import (
	"fmt"
	"io"
)

// Cell coordinates and room IDs belong in the authenticated dashboard. Expose
// only host aggregates here so that player movement creates no new time series.
func writeRegionMetrics(w io.Writer, rooms []ManagedRoom) {
	var regional, occupied, activeChunks, resident, seats, transferring, hottest, mostSubscribers int
	var changes, events, packets, bytes, backpressured float64
	for _, room := range rooms {
		sample := room.Metrics.Region
		if sample == nil || sample.WindowTicks == 0 {
			continue
		}
		regional++
		occupied += sample.OccupiedCells
		activeChunks += sample.ActiveChunks
		resident += sample.ResidentRecords
		seats += sample.ConnectedSeats
		transferring += sample.TransferringSeats
		if len(sample.HotCells) > 0 {
			hottest = max(hottest, sample.HotCells[0].Players)
		}
		if len(sample.SubscribedHotCells) > 0 {
			mostSubscribers = max(mostSubscribers, sample.SubscribedHotCells[0].Subscribers)
		}
		// Each room can run its own tick rate. The initial sample also
		// covers a shorter interval than a steady-state sample.
		scale := float64(sample.TickRate) / float64(sample.WindowTicks)
		changes += float64(sample.Changes) * scale
		events += float64(sample.Events) * scale
		packets += float64(sample.PatchPackets) * scale
		bytes += float64(sample.PatchBytes) * scale
		backpressured += float64(sample.BackpressuredSeatTicks) * scale
	}
	gauge := func(name string, value any) {
		fmt.Fprintf(w, "# TYPE astra_region_%s gauge\nastra_region_%s %v\n", name, name, value)
	}
	gauge("rooms", regional)
	gauge("connected_seats", seats)
	gauge("occupied_cells", occupied)
	gauge("active_chunks", activeChunks)
	gauge("resident_records", resident)
	gauge("hottest_cell_players", hottest)
	gauge("transferring_seats", transferring)
	gauge("hottest_cell_subscribers", mostSubscribers)
	gauge("events_per_simulated_second", events)
	gauge("changes_per_simulated_second", changes)
	gauge("patch_packets_per_simulated_second", packets)
	gauge("patch_bytes_per_simulated_second", bytes)
	gauge("backpressured_seat_ticks_per_simulated_second", backpressured)
}
