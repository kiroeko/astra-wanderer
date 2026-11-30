package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func analyticsEventually(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("analytics fixture timed out")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestPostgresSeatAnalyticsJournalRecovery(t *testing.T) {
	store, reader := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	blocked, err := reader.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Rollback()
	if _, err := blocked.ExecContext(ctx, `LOCK TABLE analytics_events IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "analytics.db")
	room := rand.Text()
	item := netcode.SeatLifecycleEvent{Room: room, Epoch: 1 << 63, Actor: 1,
		Sequence: 1, Link: 1, Tick: 10, Kind: netcode.SeatJoined, ObservedAt: time.Now().UTC()}
	leave := item
	leave.Kind, leave.Sequence, leave.Tick, leave.Reason = netcode.SeatLeft, 2, 15, netcode.SeatAuthorityLost
	first, err := OpenRoomAnalytics(store, path, "test-host", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close(context.Background()) })
	first.SeatObserver("quest")(item)
	first.SeatObserver("quest")(leave)
	analyticsEventually(t, ctx, func() bool { return first.Stats().Journaled == 2 })
	if first.Stats().Pending != 2 {
		t.Fatalf("database lock did not leave journaled observations pending: %+v", first.Stats())
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := blocked.Rollback(); err != nil {
		t.Fatal(err)
	}
	second, err := OpenRoomAnalytics(reader, path, "test-host", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	analyticsEventually(t, ctx, func() bool { return second.Stats().Pending == 0 })
	check := func() []AnalyticsRecord {
		t.Helper()
		page, err := store.ReadAnalytics(ctx, AnalyticsQuery{Room: room})
		if err != nil || len(page.Events) != 2 || page.Events[0].Kind != seatLeftAnalytics || page.Events[1].Kind != seatJoinedAnalytics ||
			page.Events[0].Account != "" || !strings.Contains(string(page.Events[0].Properties), `"epoch": "9223372036854775808"`) {
			t.Fatalf("unexpected recovered observations: %+v %v", page, err)
		}
		return page.Events
	}
	prior := check()
	second.SeatObserver("quest")(item)
	second.SeatObserver("quest")(leave)
	analyticsEventually(t, ctx, func() bool { return second.Stats().Journaled == 2 && second.Stats().Pending == 0 })
	current := check()
	if prior[0].Sequence != current[0].Sequence || prior[1].Sequence != current[1].Sequence {
		t.Fatal("replaying durable observations changed their persisted identities")
	}
	newAuthority := item
	newAuthority.Epoch++
	second.SeatObserver("quest")(newAuthority)
	analyticsEventually(t, ctx, func() bool { return second.Stats().Journaled == 3 && second.Stats().Pending == 0 })
	page, err := store.ReadAnalytics(ctx, AnalyticsQuery{Room: room, Kind: seatJoinedAnalytics})
	if err != nil || len(page.Events) != 2 || page.Events[0].Key == page.Events[1].Key {
		t.Fatalf("a new authority epoch must not reuse old seat identity: %+v %v", page, err)
	}
}

func TestSeatAnalyticsDoesNotWaitForSaturatedIntake(t *testing.T) {
	r := &RoomAnalytics{input: make(chan roomObservation, 1), stopping: make(chan struct{})}
	observe := r.SeatObserver("mode")
	observe(netcode.SeatLifecycleEvent{Room: "first"})
	observe(netcode.SeatLifecycleEvent{Room: "second"})
	close(r.stopping)
	observe(netcode.SeatLifecycleEvent{Room: "third"})
	if queued, dropped := r.queued.Load(), r.dropped.Load(); queued != 1 || dropped != 2 || len(r.input) != 1 {
		t.Fatalf("bounded intake counters: queued %d, dropped %d, buffered %d", queued, dropped, len(r.input))
	}
}

func TestPostgresOperatorAnalyticsAcrossHosts(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	limited := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	key := "analytics-" + strings.ToLower(rand.Text())
	template, err := store.saveOperatorTemplate(ctx, admin.Identity, staff.Template{Key: key, Name: "Analytics fixture",
		Permissions: []string{operatorAnalyticsPermission}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.assignOperatorTemplate(ctx, admin.Identity, limited.ID, "", key); err != nil {
		t.Fatal(err)
	}
	kind, room := "fixture."+rand.Text(), rand.Text()
	if err := store.RegisterAnalyticsKinds(ctx, []string{kind}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := store.TrackAnalytics(ctx, AnalyticsEvent{Kind: kind, Key: rand.Text(), Mode: "farm", Room: room,
			Account: player.ID, Properties: json.RawMessage(`{"count":9007199254740993}`)}); err != nil {
			t.Fatal(err)
		}
	}
	base := "/v1/admin/analytics?kind=" + kind + "&limit=1"
	roomTestRequest(t, ctx, first, http.MethodGet, base, player.AccessToken, "", 403, nil)
	roomTestRequest(t, ctx, first, http.MethodGet, base, "", "", 401, nil)
	var visible, masked AnalyticsPage
	roomTestRequest(t, ctx, second, http.MethodGet, base, admin.AccessToken, "", 200, &visible)
	roomTestRequest(t, ctx, first, http.MethodGet, base, limited.AccessToken, "", 200, &masked)
	if len(visible.Events) != 1 || len(masked.Events) != 1 || visible.Events[0].Account != player.ID || masked.Events[0].Account != "" ||
		visible.Events[0].Sequence != masked.Events[0].Sequence || visible.NextCursor == "" || visible.NextCursor != masked.NextCursor ||
		!strings.Contains(string(visible.Events[0].Properties), "9007199254740993") {
		t.Fatalf("incorrect analytics access or page: %+v %+v", visible, masked)
	}
	cursor := url.QueryEscape(masked.NextCursor)
	roomTestRequest(t, ctx, second, http.MethodGet, base+"&after="+cursor+"&room="+room, limited.AccessToken, "", 400, nil)
	roomTestRequest(t, ctx, second, http.MethodGet, base+"&limit=2", limited.AccessToken, "", 400, nil)
	masked = AnalyticsPage{}
	roomTestRequest(t, ctx, second, http.MethodGet, base+"&after="+cursor, limited.AccessToken, "", 200, &masked)
	if len(masked.Events) != 1 || masked.Events[0].Account != "" || masked.Events[0].Sequence == visible.Events[0].Sequence || masked.NextCursor != "" {
		t.Fatalf("incorrect cross-host analytics continuation: %+v", masked)
	}
	template.Permissions = []string{"accounts.read"}
	if _, err := store.saveOperatorTemplate(ctx, admin.Identity, template, false); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, second, http.MethodGet, base, limited.AccessToken, "", 403, nil)
}
