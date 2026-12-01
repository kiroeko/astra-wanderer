package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/analytics"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresAnalyticsAcrossHosts(t *testing.T) {
	first, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const kind = "fixture.quest.completed"
	if err := first.RegisterAnalyticsKinds(ctx, []string{kind}); err != nil {
		t.Fatal(err)
	}
	if err := peer.RegisterAnalyticsKinds(ctx, []string{kind}); err != nil {
		t.Fatal(err)
	}
	if err := first.RegisterAnalyticsKinds(ctx, []string{"invalid spaces"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid kind registration: %v", err)
	}
	if err := first.RegisterAnalyticsKinds(ctx, []string{roomCreatedAnalytics}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("reserved kind registration: %v", err)
	}
	account, err := first.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Analytics fixture", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	event := AnalyticsEvent{
		Kind: kind, Key: rand.Text(), Room: rand.Text(), Mode: "quest", Account: account.ID,
		Properties: json.RawMessage(`{"count":9007199254740993,"win":true}`),
	}
	type attempt struct {
		record AnalyticsRecord
		err    error
	}
	outcomes := make(chan attempt, 2)
	for _, database := range []*Store{first, peer} {
		go func() {
			record, err := database.TrackAnalytics(ctx, event)
			outcomes <- attempt{record, err}
		}()
	}
	a, b := <-outcomes, <-outcomes
	if a.err != nil || b.err != nil || a.record.Sequence == "" || a.record.Sequence != b.record.Sequence || !a.record.RecordedAt.Equal(b.record.RecordedAt) {
		t.Fatalf("concurrent cross-host retry produced incorrect records: %+v %+v", a, b)
	}
	canonical := event
	canonical.Properties = json.RawMessage(`{ "win": true, "count": 9007199254740993.0 }`)
	if prior, err := peer.TrackAnalytics(ctx, canonical); err != nil || prior.Sequence != a.record.Sequence {
		t.Fatalf("equivalent JSONB did not replay the event: %+v %v", prior, err)
	}
	canonical.Properties = json.RawMessage(`{"count":9007199254740992,"win":true}`)
	if _, err := peer.TrackAnalytics(ctx, canonical); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed numeric payload should conflict: %v", err)
	}
	for _, malformed := range []json.RawMessage{[]byte(`[]`), []byte(`null`), []byte(`{"invalid":"\u0000"}`),
		[]byte(`{"expanded":1e10000}`), []byte(`{"too_deep":` + strings.Repeat("[", 16) + "0" + strings.Repeat("]", 16) + "}"),
		[]byte(`{"too_long":"` + strings.Repeat("x", analytics.MaxPropertyBytes) + `"}`)} {
		bad := event
		bad.Key, bad.Properties = rand.Text(), malformed
		if _, err := first.TrackAnalytics(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted malformed analytics payload (%d bytes): %v", len(malformed), err)
		}
	}
	unknown := event
	unknown.Kind = "unregistered." + rand.Text()
	if _, err := peer.TrackAnalytics(ctx, unknown); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown analytics kind: %v", err)
	}
	unknown.Kind = roomRemovedAnalytics
	if _, err := peer.TrackAnalytics(ctx, unknown); !errors.Is(err, ErrInvalid) {
		t.Fatalf("public runtime API accepted built-in kind: %v", err)
	}
	newest := event
	newest.Key, newest.Properties, newest.Account = rand.Text(), nil, ""
	latest, err := first.TrackAnalytics(ctx, newest)
	if err != nil {
		t.Fatal(err)
	}
	scope := AnalyticsQuery{Kind: kind, Mode: event.Mode, Room: event.Room, Limit: 1}
	page, err := peer.ReadAnalytics(ctx, scope)
	if err != nil || len(page.Events) != 1 || page.Events[0].Sequence != latest.Sequence || page.NextCursor == "" {
		t.Fatalf("analytics first page: %+v %v", page, err)
	}
	scope.After = page.NextCursor
	page, err = first.ReadAnalytics(ctx, scope)
	if err != nil || len(page.Events) != 1 || page.Events[0].Sequence != a.record.Sequence || page.NextCursor != "" ||
		!bytes.Contains(page.Events[0].Properties, []byte("9007199254740993")) {
		t.Fatalf("analytics continuation: %+v %v", page, err)
	}
	wrongScope := scope
	wrongScope.Room = rand.Text()
	if _, err := peer.ReadAnalytics(ctx, wrongScope); !errors.Is(err, ErrInvalid) {
		t.Fatalf("analytics cursor portable across filters: %v", err)
	}
	if _, err := first.db.ExecContext(ctx, `DELETE FROM accounts WHERE id = $1`, account.ID); err != nil {
		t.Fatal(err)
	}
	page, err = peer.ReadAnalytics(ctx, scope)
	if err != nil || len(page.Events) != 1 || page.Events[0].Account != "" {
		t.Fatalf("deleted account's event identity retained: %+v %v", page, err)
	}
	if _, err := first.db.ExecContext(ctx, `UPDATE analytics_events SET recorded_at = statement_timestamp() - INTERVAL '31 days' WHERE sequence = $1`, a.record.Sequence); err != nil {
		t.Fatal(err)
	}
	page, err = first.ReadAnalytics(ctx, scope)
	if err != nil || len(page.Events) != 0 {
		t.Fatalf("expired analytics returned before cleanup: %+v %v", page, err)
	}
	if err := peer.pruneAnalytics(ctx); err != nil {
		t.Fatal(err)
	}
	var remains bool
	if err := first.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM analytics_events WHERE sequence = $1)`, a.record.Sequence).Scan(&remains); err != nil || remains {
		t.Fatalf("analytics cleanup failed: %v %v", remains, err)
	}
}

func TestPostgresRoomAnalyticsLifecycle(t *testing.T) {
	store, observer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first, peer, _ := roomTestHosts(t, ctx, store)
	owner := roomTestSession(t, ctx, store, Player, "game")
	check := func(room, source string, kinds ...string) {
		t.Helper()
		page, err := observer.ReadAnalytics(ctx, AnalyticsQuery{Room: room})
		if err != nil || len(page.Events) != len(kinds) {
			t.Fatalf("room %s expected %v analytics: %+v %v", room, kinds, page, err)
		}
		for i, kind := range kinds {
			event := page.Events[i]
			var properties struct {
				Host     string
				Source   string
				TopLevel bool `json:"top_level"`
			}
			if err := json.Unmarshal(event.Properties, &properties); err != nil || properties.Source != source || !properties.TopLevel ||
				properties.Host == "" || event.Kind != kind || event.Room != room || event.Key != room || event.Account != "" || event.Mode == "" {
				t.Fatalf("invalid lifecycle event %+v / %+v / %v", event, properties, err)
			}
		}
	}
	request := roomdirectory.CreateRoom{Name: "Observed lifecycle", Mode: "listing"}
	requestID := rand.Text()
	room, err := first.Create(ctx, owner.ID, request, requestID)
	if err != nil {
		t.Fatal(err)
	}
	if retry, err := peer.Create(ctx, owner.ID, request, requestID); err != nil || retry.ID != room.ID {
		t.Fatalf("second host lost idempotent create: %+v %v", retry, err)
	}
	check(room.ID, "directory", roomCreatedAnalytics)
	createdThenRolledBack := rand.Text()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO hosted_rooms(id, host_id, owner_id, mode_key, unlisted, snapshot)
		SELECT $1, host_id, owner_id, mode_key, unlisted, snapshot FROM hosted_rooms WHERE id = $2`, createdThenRolledBack, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	check(createdThenRolledBack, "directory")
	if err := first.Close(ctx, room.ID, owner.ID, false); err != nil {
		t.Fatal(err)
	}
	check(room.ID, "directory", roomRemovedAnalytics, roomCreatedAnalytics)
	expired, err := first.Create(ctx, owner.ID, request, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = statement_timestamp() - INTERVAL '1 second' WHERE id = $1`, first.node.ID); err != nil {
		t.Fatal(err)
	}
	if err := peer.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	check(expired.ID, "directory", roomRemovedAnalytics, roomCreatedAnalytics)
	local := guestTestHost(t, store, nil)
	var standalone roomdirectory.RoomView
	roomTestRequest(t, ctx, local, http.MethodPost, "/v1/rooms", owner.AccessToken,
		`{"name":"Standalone analytics", "mode":"guest-fixture"}`, http.StatusCreated, &standalone)
	check(standalone.ID, "local", roomCreatedAnalytics)
	roomTestRequest(t, ctx, local, http.MethodDelete, "/v1/rooms/"+standalone.ID, owner.AccessToken, "", http.StatusNoContent, nil)
	check(standalone.ID, "local", roomRemovedAnalytics, roomCreatedAnalytics)
	localRooms := local.Config.Handler.(*API).rooms
	if n := localRooms.LocalRoomAnalyticsFailures(); n != 0 {
		t.Fatalf("successful standalone room counted %d analytics failures", n)
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE analytics_events ADD CONSTRAINT analytics_fixture_reject_local
		CHECK (mode_key IS DISTINCT FROM 'guest-fixture') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.db.ExecContext(context.Background(), `ALTER TABLE analytics_events DROP CONSTRAINT analytics_fixture_reject_local`); err != nil {
			t.Error(err)
		}
	})
	roomTestRequest(t, ctx, local, http.MethodPost, "/v1/rooms", owner.AccessToken,
		`{"name":"Analytics unavailable", "mode":"guest-fixture"}`, http.StatusCreated, &standalone)
	roomTestRequest(t, ctx, local, http.MethodDelete, "/v1/rooms/"+standalone.ID, owner.AccessToken, "", http.StatusNoContent, nil)
	check(standalone.ID, "local")
	if n := localRooms.LocalRoomAnalyticsFailures(); n != 2 {
		t.Fatalf("failed standalone writes counted %d failures, want two", n)
	}
	if err := localRooms.Close(ctx, standalone.ID, owner.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed analytics left a closed room registered: %v", err)
	}
}
