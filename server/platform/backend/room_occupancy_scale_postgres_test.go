package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type occupancyQueryCounter struct {
	mu         sync.Mutex
	queries    int
	firstPatch string
}

func (c *occupancyQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.firstPatch == "" && len(data.Args) > 0 {
		c.firstPatch, _ = data.Args[0].(string)
	}
	c.queries++
	return ctx
}

func (*occupancyQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *occupancyQueryCounter) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries, c.firstPatch = 0, ""
}

func (c *occupancyQueryCounter) measured() (int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.queries, c.firstPatch
}

func TestPostgresRoomOccupancyBatches(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const rooms = 3*roomOccupancyBatchSize + 2
	const batches = 4
	account := roomTestSession(t, ctx, store, Player, "game")
	var counter occupancyQueryCounter
	config := store.livePublisherConfig.Copy()
	config.Tracer = &counter
	counted := &Store{db: stdlib.OpenDB(*config)}
	t.Cleanup(func() { counted.db.Close() })
	host, views := occupancyScaleHost(t, ctx, counted, account.ID, rooms)
	other, foreign := occupancyScaleHost(t, ctx, counted, account.ID, 1)
	dir := host.directory
	head, tail := views[0], views[rooms-1]
	topic := roomdirectory.ModeTopic(head.Mode)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	drift := func(id string) {
		t.Helper()
		exec(`UPDATE hosted_rooms SET snapshot = snapshot || '{"capacity":0,"reservation_seconds":0,"accepting":false,"connected":11,"reconnecting":12,"reserved":13}'::jsonb
			WHERE host_id = $1 OR id = $1`, id)
	}
	revision := func() uint64 {
		t.Helper()
		var revision uint64
		if err := store.db.QueryRowContext(ctx, `SELECT revision FROM live_topics WHERE topic = $1`, topic).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		return revision
	}
	checkRoom := func(expected roomdirectory.RoomView, dirty bool) {
		t.Helper()
		got, err := roomdirectory.ScanRoom(store.db.QueryRowContext(ctx, `SELECT snapshot FROM hosted_rooms WHERE id = $1`, expected.ID))
		want := roomdirectory.RoomOccupancy(expected)
		if dirty {
			want = roomdirectory.Occupancy{Connected: 11, Reconnecting: 12, Reserved: 13}
		}
		if err != nil || roomdirectory.RoomOccupancy(got) != want || got.Unlisted || got.Labels["phase"] != "database" ||
			got.ID != expected.ID || got.Name != expected.Name || got.Node != expected.Node || got.Mode != expected.Mode || got.Owner != account.ID {
			t.Fatalf("occupancy or listing for %s: got %+v, want occupancy %+v, %v", expected.ID, got, want, err)
		}
	}
	refresh := func() error {
		work, done := context.WithTimeout(ctx, time.Second)
		defer done()
		return host.refreshOccupancy(work)
	}
	baseline := func() error {
		for _, view := range views {
			if err := publishOccupancyRowByRow(ctx, dir, view); err != nil {
				return err
			}
		}
		return nil
	}
	measure := func(label string, queries int, f func() error) {
		t.Helper()
		counter.reset()
		started := time.Now()
		if err := f(); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if calls, _ := counter.measured(); calls != queries {
			t.Fatalf("%s: sent %d statements, want %d", label, calls, queries)
		}
		t.Logf("%s: %d rooms, %d SQL calls in %s", label, rooms, queries, time.Since(started))
	}

	exec(`INSERT INTO live_topics (topic) VALUES ($1) ON CONFLICT DO NOTHING`, topic)
	before := revision()
	measure("stable row by row", rooms, baseline)
	measure("stable batches", 3*batches, refresh)
	if revision() != before {
		t.Fatal("stable occupancy advanced the live topic")
	}
	drift(host.node.ID)
	measure("dirty row by row", 2*rooms, baseline)
	if got := revision(); got != before+rooms {
		t.Fatalf("row-by-row baseline advanced revision %d times", got-before)
	}
	drift(host.node.ID)
	before = revision()
	measure("dirty batches", 3*batches, refresh)
	if got := revision(); got != before+batches {
		t.Fatalf("dirty batches advanced revision %d times", got-before)
	}
	checkRoom(head, false)
	checkRoom(tail, false)

	drift(head.ID)
	drift(tail.ID)
	blocked, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Rollback()
	if _, err := blocked.ExecContext(ctx, `SELECT revision FROM live_topics WHERE topic = $1 FOR UPDATE`, topic); err != nil {
		t.Fatal(err)
	}
	work, done := context.WithTimeout(ctx, 100*time.Millisecond)
	err = host.refreshOccupancy(work)
	done()
	if !errors.Is(err, context.DeadlineExceeded) || dir.occupancyAfter != views[roomOccupancyBatchSize-1].ID {
		t.Fatalf("timeout did not advance beyond its first batch: cursor=%q err=%v", dir.occupancyAfter, err)
	}
	if err := blocked.Rollback(); err != nil {
		t.Fatal(err)
	}
	checkRoom(head, true)
	if revision() != before+batches {
		t.Fatal("cancelled batch advanced the live topic")
	}

	roomLock, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer roomLock.Rollback()
	if _, err := roomLock.ExecContext(ctx, `SELECT id FROM hosted_rooms WHERE id = $1 FOR UPDATE`, head.ID); err != nil {
		t.Fatal(err)
	}
	counter.reset()
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	var firstPatch map[string]roomdirectory.Occupancy
	_, data := counter.measured()
	if err := json.Unmarshal([]byte(data), &firstPatch); err != nil {
		t.Fatal(err)
	}
	if _, resumed := firstPatch[views[roomOccupancyBatchSize].ID]; !resumed {
		t.Fatal("maintenance restarted at the head after timing out")
	}
	checkRoom(head, true)
	checkRoom(tail, false)
	if err := roomLock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	checkRoom(head, false)

	drift(tail.ID)
	drift(foreign[0].ID)
	patches := map[string]roomdirectory.Occupancy{tail.ID: roomdirectory.RoomOccupancy(tail), foreign[0].ID: roomdirectory.RoomOccupancy(foreign[0])}
	before = revision()
	stale := roomDirectory{node: dir.node, incarnation: rand.Text()}
	if err := roomdirectory.PatchOccupancy(ctx, store.db, stale.node.ID, stale.incarnation, patches); err != nil {
		t.Fatal(err)
	}
	checkRoom(tail, true)
	checkRoom(foreign[0], true)
	if revision() != before {
		t.Fatal("stale incarnation advanced the live topic")
	}
	if err := roomdirectory.PatchOccupancy(ctx, store.db, dir.node.ID, dir.incarnation, patches); err != nil {
		t.Fatal(err)
	}
	checkRoom(tail, false)
	checkRoom(foreign[0], true)
	exec(`UPDATE room_hosts SET lease_until = clock_timestamp() - interval '1 second' WHERE id = $1`, other.node.ID)
	if err := roomdirectory.PatchOccupancy(ctx, store.db, other.directory.node.ID, other.directory.incarnation, patches); err != nil {
		t.Fatal(err)
	}
	checkRoom(foreign[0], true)
	if revision() != before+1 {
		t.Fatal("foreign or expired rooms advanced the live topic")
	}
}

func occupancyScaleHost(t *testing.T, ctx context.Context, store *Store, owner string, count int) (*Rooms, []roomdirectory.RoomView) {
	t.Helper()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations, config.MaxRooms = true, count
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	mode := Mode{Key: "arena", Options: netcode.RoomOptions{
		Config:   netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
	}}
	node := roomdirectory.Node{ID: rand.Text(), API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"}
	host, err := NewRooms(network, node, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	if err := publishTestCluster(ctx, host, store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.ReleaseHost(context.Background()) })
	views := make([]roomdirectory.RoomView, count)
	ids := make([]string, count)
	for i := range count {
		id := fmt.Sprintf("%s-%04d", node.ID, i)
		room, err := network.AddRoom(id, mode.Options)
		if err != nil {
			t.Fatal(err)
		}
		item := roomInstance{control: newRoomControlGate(), room: room, definition: roomdirectory.CreateRoom{Name: "Occupancy fixture", Mode: mode.Key, Labels: map[string]string{"phase": "runtime"}, Unlisted: true}, owner: owner}
		host.items[id] = item
		ids[i], views[i] = id, host.view(item)
	}
	example := views[0]
	example.Unlisted, example.Labels = false, map[string]string{"phase": "database"}
	data, err := json.Marshal(example)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture models rooms owned by many players without issuing one
	// application allocation request (and creating an account) for every room.
	if _, err := store.db.ExecContext(ctx, `INSERT INTO hosted_rooms (id, host_id, owner_id, mode_key, unlisted, snapshot)
		SELECT id, $2, $3, $4, false, $5::jsonb || jsonb_build_object('id', id) FROM unnest($1::text[]) id`,
		ids, node.ID, owner, mode.Key, string(data)); err != nil {
		t.Fatal(err)
	}
	return host, views
}

// Compare with the original per-room patch and subsequent live revision update.
func publishOccupancyRowByRow(ctx context.Context, d *roomDirectory, view roomdirectory.RoomView) error {
	data, err := json.Marshal(map[string]any{
		"accepting": view.Accepting, "capacity": view.Capacity, "connected": view.Connected,
		"reconnecting": view.Reconnecting, "reserved": view.Reserved, "reservation_seconds": view.ReservationSeconds,
	})
	if err != nil {
		return err
	}
	result, err := d.store.db.ExecContext(ctx, `UPDATE hosted_rooms r SET snapshot = r.snapshot || $1::jsonb
		FROM room_hosts h WHERE h.id = r.host_id AND r.id = $2 AND h.id = $3 AND h.incarnation = $4
		AND h.lease_until > clock_timestamp() AND NOT r.snapshot @> $1::jsonb`,
		string(data), view.ID, d.node.ID, d.incarnation)
	return markLiveChange(ctx, d.store.db, roomdirectory.ModeTopic(view.Mode), result, err)
}
