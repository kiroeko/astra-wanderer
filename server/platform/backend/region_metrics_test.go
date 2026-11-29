package backend

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestRegionOperationalMetricsBoundedSeriesAndDashboardDetails(t *testing.T) {
	first := ManagedRoom{RoomView: roomdirectory.RoomView{ID: "private-room"}, Metrics: netcode.RoomMetrics{Region: &netcode.RegionMetrics{
		WindowTicks: 30, TickRate: 60, Changes: 12, Events: 4, PatchPackets: 6, PatchBytes: 100, BackpressuredSeatTicks: 3,
		HotCells:           []netcode.RegionHotCell{{Space: 3, X: -175, Z: 9, Players: 5, Subscribers: 7}},
		SubscribedHotCells: []netcode.RegionHotCell{{Space: 3, X: -174, Z: 9, Subscribers: 8, Records: 15}},
		ConnectedSeats:     7, OccupiedCells: 3, TransferringSeats: 2, ActiveChunks: 9, ResidentRecords: 900,
	}}}
	second := ManagedRoom{Metrics: netcode.RoomMetrics{Region: &netcode.RegionMetrics{
		WindowTicks: 20, TickRate: 20, Changes: 2, PatchPackets: 3, PatchBytes: 500, BackpressuredSeatTicks: 1,
		HotCells: []netcode.RegionHotCell{{Players: 2}}, ConnectedSeats: 2, OccupiedCells: 1, ResidentRecords: 70,
	}}}
	var metrics strings.Builder
	writeRegionMetrics(&metrics, []ManagedRoom{first, second, {}})
	want := "astra_region_rooms 2\nastra_region_connected_seats 9\nastra_region_occupied_cells 4\n" +
		"astra_region_active_chunks 9\nastra_region_resident_records 970\nastra_region_hottest_cell_players 5\nastra_region_transferring_seats 2\n" +
		"astra_region_hottest_cell_subscribers 8\nastra_region_events_per_simulated_second 8\n" +
		"astra_region_changes_per_simulated_second 26\nastra_region_patch_packets_per_simulated_second 15\n" +
		"astra_region_patch_bytes_per_simulated_second 700\nastra_region_backpressured_seat_ticks_per_simulated_second 7\n"
	var expected strings.Builder
	for line := range strings.Lines(want) {
		name, _, _ := strings.Cut(line, " ")
		expected.WriteString("# TYPE " + name + " gauge\n" + line)
	}
	if metrics.String() != expected.String() {
		t.Fatalf("unexpected host series:\n%s", metrics.String())
	}
	payload, err := json.Marshal(Dashboard{Rooms: []ManagedRoom{first}})
	if err != nil || !strings.Contains(string(payload), `"hot_cells":[{"space":3,"x":-175,"z":9,"players":5,"subscribers":7,`) {
		t.Fatalf("dashboard did not include per-cell diagnostics: %s (%v)", payload, err)
	}
}
