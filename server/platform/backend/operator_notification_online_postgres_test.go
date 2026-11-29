package backend

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func TestPostgresOperatorOnlineNotificationsAcrossHosts(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
	defer stop()
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	entry, worker := chatPresenceFixtureHosts(t, ctx, entryStore, workerStore)
	admin := roomTestSession(t, ctx, entryStore, Admin, "operator")
	reader := roomTestSession(t, ctx, entryStore, Operator, "operator")
	target := roomTestSession(t, ctx, workerStore, Player, "game")
	offline := roomTestSession(t, ctx, workerStore, Player, "game")
	unselected := roomTestSession(t, ctx, entryStore, Player, "game")
	targetFeed := openOnlineNotificationFeed(t, ctx, worker, target, "")
	otherFeed := openOnlineNotificationFeed(t, ctx, entry, unselected, "")

	const endpoint = "/v1/admin/notifications/online"
	call := func(host *httptest.Server, token, key string, input operatorOnlineNotice, status int) operatorOnlineNoticeReceipt {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, host.URL+endpoint, strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		response, err := host.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("online notice status = %d, want %d", response.StatusCode, status)
		}
		var receipt operatorOnlineNoticeReceipt
		if status == http.StatusOK {
			if err := json.NewDecoder(response.Body).Decode(&receipt); err != nil {
				t.Fatal(err)
			}
		}
		return receipt
	}
	read := func(feed *bufio.Reader, title string) {
		t.Helper()
		notice := assertOnlineNoticeKinds(t, feed, "operator_notice")[0]
		var payload struct {
			Version int `json:"format_version"`
			Data    struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			} `json:"data"`
		}
		if err := json.Unmarshal(notice.Data, &payload); err != nil || payload.Version != 1 ||
			payload.Data.Title != title || payload.Data.Body != "Ephemeral private body" || notice.CreatedAt.IsZero() {
			t.Fatalf("online notice content or timestamp changed: %s %v", notice.Data, err)
		}
	}

	input := operatorOnlineNotice{Audience: "accounts", AccountIDs: []string{target.ID, offline.ID}, Title: "Targeted",
		Body: "Ephemeral private body", Reason: "Check temporary operator notices"}
	key := rand.Text()
	call(entry, reader.AccessToken, key, input, http.StatusForbidden)
	call(worker, target.AccessToken, key, input, http.StatusForbidden)
	call(entry, admin.AccessToken, "", input, http.StatusBadRequest)
	duplicate := input
	duplicate.AccountIDs = []string{target.ID, target.ID}
	call(entry, admin.AccessToken, key, duplicate, http.StatusBadRequest)
	incorrect := input
	incorrect.Audience = "all"
	call(entry, admin.AccessToken, key, incorrect, http.StatusBadRequest)
	first := call(entry, admin.AccessToken, key, input, http.StatusOK)
	if first.QueuedFeeds != 1 {
		t.Fatalf("targeted queued feeds = %d, want one currently subscribed feed", first.QueuedFeeds)
	}
	read(targetFeed.reader, "Targeted")
	late := openOnlineNotificationFeed(t, ctx, worker, offline, "")
	input.AccountIDs = []string{offline.ID, target.ID}
	if replay := call(worker, admin.AccessToken, key, input, http.StatusOK); replay != first {
		t.Fatalf("replay used a fresh subscription snapshot: %+v", replay)
	}
	changed := input
	changed.Title = "Changed title"
	call(worker, admin.AccessToken, key, changed, http.StatusConflict)

	failedKey := rand.Text()
	constraint := "online_notice_audit_failure_" + strings.ToLower(rand.Text())
	query := fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s CHECK (details->>'request_key' IS DISTINCT FROM '%s')`,
		constraint, failedKey)
	if _, err := entryStore.db.ExecContext(ctx, query); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := entryStore.db.ExecContext(context.Background(), "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
			t.Errorf("remove audit fixture: %v", err)
		}
	})
	call(entry, admin.AccessToken, failedKey, changed, http.StatusInternalServerError)
	var failedReceipt bool
	if err := entryStore.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM operator_mutation_receipts
		WHERE actor_id = $1 AND request_key = $2)`, admin.ID, failedKey).Scan(&failedReceipt); err != nil || failedReceipt {
		t.Fatalf("failed audit left a permanent receipt: %v, %v", failedReceipt, err)
	}

	input.Audience, input.AccountIDs, input.Title = "all", nil, "Current broadcast"
	if receipt := call(worker, admin.AccessToken, rand.Text(), input, http.StatusOK); receipt.QueuedFeeds != 3 {
		t.Fatalf("broadcast queued feeds = %d, want three currently subscribed feeds", receipt.QueuedFeeds)
	}
	for _, feed := range []*bufio.Reader{targetFeed.reader, otherFeed.reader, late.reader} {
		read(feed, "Current broadcast")
	}
	for _, player := range []Session{target, offline, unselected} {
		var inboxPage []inbox.Notification
		roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/social/notifications", player.AccessToken, "", http.StatusOK, &inboxPage)
		if len(inboxPage) != 0 {
			t.Fatal("temporary operator notice entered the durable inbox")
		}
	}
	var count int
	err := entryStore.db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE actor_id = $1 AND action = $2
		AND details->>'request_key' = $3 AND details->'change'->>'recipient_count' = '2'
		AND details::text NOT LIKE '%Ephemeral private body%' AND details::text NOT LIKE '%' || $4 || '%'`,
		admin.ID, sendOnlineNotificationAction, key, target.ID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("operator audit count = %d, want one entry without private fields: %v", count, err)
	}
}
