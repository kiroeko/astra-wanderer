package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func TestPostgresBusinessNotificationsOnlineAcrossHosts(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	entry, worker := chatPresenceFixtureHosts(t, ctx, entryStore, workerStore)
	owner, secondLogin := presenceTestSessions(t, ctx, entryStore)
	other := roomTestSession(t, ctx, workerStore, Player, "game")
	offline := roomTestSession(t, ctx, workerStore, Player, "game")
	admin := roomTestSession(t, ctx, entryStore, Admin, "operator")
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/live?online_notifications=true", "", "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/live?online_notifications=true", admin.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/social/notifications", owner.AccessToken, "{}", http.StatusMethodNotAllowed, nil)
	first := openOnlineNotificationFeed(t, ctx, entry, owner, "")
	second := openOnlineNotificationFeed(t, ctx, worker, secondLogin, "")
	different := openOnlineNotificationFeed(t, ctx, worker, other, "&account_id="+owner.ID)
	send := func(store *Store, count int, batch ...inbox.Delivery) {
		t.Helper()
		if got, err := store.SendOnlineNotifications(ctx, batch); err != nil || got != count {
			t.Fatalf("online feeds queued=%d want=%d: %v", got, count, err)
		}
	}
	notice := func(account, key, kind string) inbox.Delivery {
		return inbox.Delivery{AccountID: account, Key: key, Kind: kind, Data: []byte(`{"serial":9007199254740993}`)}
	}
	send(entryStore, 2, notice(owner.ID, "b", "second"), notice(offline.ID, "a", "offline_only"), notice(owner.ID, "a", "first"))
	for _, feed := range []*bufio.Reader{first.reader, second.reader} {
		items := assertOnlineNoticeKinds(t, feed, "first", "second")
		if !strings.Contains(string(items[0].Data), "9007199254740993") || items[0].CreatedAt.IsZero() {
			t.Fatalf("online notification changed data or time: %+v", items)
		}
	}
	send(entryStore, 1, notice(other.ID, "a", "other_own"))
	assertOnlineNoticeKinds(t, different.reader, "other_own")
	newFeed := openOnlineNotificationFeed(t, ctx, worker, offline, "")
	if count, err := workerStore.BroadcastOnlineNotification(ctx, "cluster_event", []byte(`{}`)); err != nil || count != 4 {
		t.Fatalf("broadcast updated %d feeds: %v", count, err)
	}
	for _, feed := range []*bufio.Reader{first.reader, second.reader, different.reader, newFeed.reader} {
		assertOnlineNoticeKinds(t, feed, "cluster_event")
	}
	if _, err := workerStore.SendOnlineNotifications(ctx, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty targeted list became a broadcast: %v", err)
	}

	if err := first.body.Close(); err != nil {
		t.Fatal(err)
	}
	awaitNotificationSubscriptions(t, ctx, entryStore, owner.ID, 1)
	send(workerStore, 1, notice(owner.ID, "a", "missed_before_reconnect"))
	assertOnlineNoticeKinds(t, second.reader, "missed_before_reconnect")
	reconnected := openOnlineNotificationFeed(t, ctx, worker, owner, "")
	send(entryStore, 2, notice(owner.ID, "a", "live_after_reconnect"))
	assertOnlineNoticeKinds(t, reconnected.reader, "live_after_reconnect")
	assertOnlineNoticeKinds(t, second.reader, "live_after_reconnect")

	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/sessions/current", secondLogin.AccessToken, "", http.StatusNoContent, nil)
	send(entryStore, 1, notice(owner.ID, "a", "only_current_session"))
	assertOnlineNoticeKinds(t, reconnected.reader, "only_current_session")
	for _, player := range []Session{owner, other, offline} {
		var messages []inbox.Notification
		roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/social/notifications", player.AccessToken, "", http.StatusOK, &messages)
		if len(messages) != 0 {
			t.Fatalf("online messages leaked to offline-readable inbox: %+v", messages)
		}
	}
}

func TestPostgresBusinessNotificationsOnlineQueueAndLeaseBounds(t *testing.T) {
	store := testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	player := roomTestSession(t, ctx, store, Player, "game")
	access, _ := tokenHash(player.AccessToken)
	id, err := store.subscribeOnlineNotifications(ctx, player.Identity, access)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxPendingOnlineNotificationBatches + 3 {
		kind := fmt.Sprintf("bounded_%d", i)
		if count, err := store.SendOnlineNotifications(ctx, []inbox.Delivery{{AccountID: player.ID, Key: "a", Kind: kind, Data: []byte(`{}`)}}); err != nil || count != 1 {
			t.Fatalf("queued %d: %v", count, err)
		}
	}
	rows, err := store.takeOnlineNotifications(ctx, id)
	if err != nil || len(rows) != maxPendingOnlineNotificationBatches || rows[0].Kind != "bounded_3" || rows[len(rows)-1].Kind != "bounded_10" {
		t.Fatalf("overload preserved the wrong batches: %+v %v", rows, err)
	}
	if again, err := store.takeOnlineNotifications(ctx, id); err != nil || len(again) != 0 {
		t.Fatalf("already drained payload was delivered again: %+v %v", again, err)
	}
	if _, err := store.SendOnlineNotifications(ctx, []inbox.Delivery{{AccountID: player.ID, Key: "a", Kind: "short_lived", Data: []byte(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE online_notification_deliveries SET expires_at = statement_timestamp() - INTERVAL '1 second'
		WHERE subscription_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if after, err := store.takeOnlineNotifications(ctx, id); err != nil || len(after) != 0 {
		t.Fatalf("expired message was delivered: %+v %v", after, err)
	}
	if err := store.renewOnlineNotifications(ctx, id); err != nil {
		t.Fatalf("current lease did not renew: %v", err)
	}
	for range maxOnlineNotificationSubscriptions - 1 {
		if _, err := store.subscribeOnlineNotifications(ctx, player.Identity, access); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.subscribeOnlineNotifications(ctx, player.Identity, access); !errors.Is(err, errRateLimited) {
		t.Fatalf("account could exceed its feed limit: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE online_notification_subscriptions SET expires_at = statement_timestamp() - INTERVAL '1 second'
		WHERE account_id = $1`, player.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.renewOnlineNotifications(ctx, id); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired feed regained its lease: %v", err)
	}
	if removed, err := store.BroadcastOnlineNotification(ctx, "expired_only", []byte(`{}`)); err != nil || removed != 0 {
		t.Fatalf("expired feeds were selected: %d %v", removed, err)
	}
	if err := store.pruneOnlineNotifications(ctx); err != nil {
		t.Fatal(err)
	}
	awaitNotificationSubscriptions(t, ctx, store, player.ID, 0)
}

func openOnlineNotificationFeed(t *testing.T, ctx context.Context, host *httptest.Server, session Session, querySuffix string) chatPresenceFixtureStream {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/v1/live?online_notifications=true"+querySuffix, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	resp, err := host.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("online subscription status=%d content type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	feed := chatPresenceFixtureStream{resp.Body, bufio.NewReader(resp.Body)}
	readPresenceEvent(t, feed.reader, "ready", &struct{}{})
	return feed
}

func assertOnlineNoticeKinds(t *testing.T, feed *bufio.Reader, expected ...string) []OnlineNotification {
	t.Helper()
	var event, data string
	for {
		line, err := feed.ReadString('\n')
		if err != nil {
			t.Fatalf("waiting for online notifications %v: %v", expected, err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "":
			if event == "online_notifications" {
				var result struct{ Notifications []OnlineNotification }
				if err := json.Unmarshal([]byte(data), &result); err != nil {
					t.Fatal(err)
				}
				actual := make([]string, 0, len(result.Notifications))
				for _, item := range result.Notifications {
					actual = append(actual, item.Kind)
				}
				if !slices.Equal(actual, expected) {
					t.Fatalf("online kinds %v want %v", actual, expected)
				}
				return result.Notifications
			}
			event, data = "", ""
		}
	}
}

func awaitNotificationSubscriptions(t *testing.T, ctx context.Context, store *Store, account string, expected int) {
	t.Helper()
	for {
		var count int
		if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM online_notification_subscriptions WHERE account_id = $1`, account).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == expected {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("online subscriptions = %d, want %d", count, expected)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestPostgresBusinessNotificationBroadcastSnapshotAndLimit(t *testing.T) {
	entry, worker := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	early := roomTestSession(t, ctx, entry, Player, "game")
	late := roomTestSession(t, ctx, worker, Player, "game")
	attach := func(player Session) string {
		t.Helper()
		access, _ := tokenHash(player.AccessToken)
		id, err := worker.subscribeOnlineNotifications(ctx, player.Identity, access)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { worker.closeOnlineNotifications(context.Background(), id) })
		return id
	}
	earlyID := attach(early)
	blocker, err := entry.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if err := lockAccounts(ctx, blocker, early.ID); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := blocker.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	type result struct {
		count int
		err   error
	}
	complete := make(chan result, 1)
	go func() {
		count, err := worker.BroadcastOnlineNotification(ctx, "before_late_subscriber", []byte(`{}`))
		complete <- result{count, err}
	}()
	for {
		var publishing bool
		err := entry.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity a
			WHERE $1::integer = ANY(pg_blocking_pids(a.pid)) AND a.query LIKE '%FOR NO KEY UPDATE%')`, pid).Scan(&publishing)
		if err != nil {
			t.Fatal(err)
		}
		if publishing {
			break
		}
		select {
		case result := <-complete:
			t.Fatalf("the broadcast did not snapshot and lock its audience: %+v", result)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	lateID := attach(late)
	if err := blocker.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-complete:
		if result.err != nil || result.count != 1 {
			t.Fatalf("broadcast included a later connection: %+v", result)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if messages, err := entry.takeOnlineNotifications(ctx, earlyID); err != nil || len(messages) != 1 || messages[0].Kind != "before_late_subscriber" {
		t.Fatalf("original feed missed its broadcast: %+v %v", messages, err)
	}
	if messages, err := entry.takeOnlineNotifications(ctx, lateID); err != nil || len(messages) != 0 {
		t.Fatalf("new feed could read earlier broadcast: %+v %v", messages, err)
	}

	// Seed subscriptions directly on the isolated database to exercise the
	// cluster broadcast budget without opening thousands of real sockets.
	access, _ := tokenHash(early.AccessToken)
	seed := "broadcast-overload-" + early.SessionID
	_, err = entry.db.ExecContext(ctx, `INSERT INTO online_notification_subscriptions (id, account_id, session_id, access_hash, expires_at)
		SELECT substring(md5($5 || i::text) FROM 1 FOR 26), $1, $2, $3, statement_timestamp() + INTERVAL '30 seconds'
		FROM generate_series(1, $4::integer) AS generated(i)`, early.ID, early.SessionID, access[:], maxOnlineBroadcastSubscriptions, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = entry.db.ExecContext(context.Background(), "DELETE FROM online_notification_subscriptions WHERE account_id = $1", early.ID)
	})
	if count, err := worker.BroadcastOnlineNotification(ctx, "bounded_overload", []byte(`{}`)); count != 0 || !errors.Is(err, errRateLimited) {
		t.Fatalf("over-budget broadcast counted %d: %v", count, err)
	}
	var queued int
	if err := entry.db.QueryRowContext(ctx, `SELECT count(*) FROM online_notification_deliveries d
		JOIN online_notification_subscriptions s ON s.id = d.subscription_id WHERE s.account_id IN ($1,$2)`, early.ID, late.ID).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("over-budget broadcast partially queued %d deliveries: %v", queued, err)
	}
}
