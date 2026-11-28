package backend

import (
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestTickMetricsRetainClosedRooms(t *testing.T) {
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	server, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	h := server.TickDurations()
	var metrics strings.Builder
	writeTickDurations(&metrics, h)
	if !strings.Contains(metrics.String(), "# TYPE astra_room_tick_duration_seconds histogram\n") ||
		!strings.Contains(metrics.String(), "astra_room_tick_duration_seconds_bucket{le=\"0.00005\"} 0\n") ||
		!strings.Contains(metrics.String(), "astra_room_tick_duration_seconds_bucket{le=\"+Inf\"} 0\nastra_room_tick_duration_seconds_sum 0\nastra_room_tick_duration_seconds_count 0\n") ||
		strings.Contains(metrics.String(), "room=") {
		t.Fatalf("empty node histogram: %s", metrics.String())
	}
	options := netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }}
	first, err := server.AddRoom("first", options)
	if err != nil {
		t.Fatal(err)
	}
	second, err := server.AddRoom("second", options)
	if err != nil {
		t.Fatal(err)
	}
	run := make(chan error, 1)
	go func() { run <- server.Run(t.Context()) }()
	deadline := time.Now().Add(2 * time.Second)
	for first.Metrics().Tick < 2 || second.Metrics().Tick < 2 {
		if time.Now().After(deadline) {
			t.Fatal("both rooms must advance")
		}
		time.Sleep(2 * time.Millisecond)
	}
	before := server.TickDurations()
	for _, name := range []string{"first", "second"} {
		if err := server.RemoveRoom(name); err != nil {
			t.Fatal(err)
		}
	}
	after := server.TickDurations()
	if want := first.Metrics().Tick + second.Metrics().Tick; after.Count != want || after.Count < before.Count || after.SumSeconds < before.SumSeconds {
		t.Fatalf("histogram before closure %+v, after %+v, want %d observations", before, after, want)
	}
	for i, bucket := range before.Buckets {
		if after.Buckets[i].Count < bucket.Count {
			t.Fatalf("closing rooms removed bucket %d samples", i)
		}
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-run; err != nil {
		t.Fatal(err)
	}
}
