package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func TestPostgresOperatorNotificationsAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	owner := roomTestSession(t, ctx, first, Player, "game")
	other := roomTestSession(t, ctx, first, Player, "game")
	moderator := roomTestSession(t, ctx, first, Moderator, "operator")
	reader := roomTestSession(t, ctx, first, Operator, "operator")
	admin := roomTestSession(t, ctx, first, Admin, "operator")
	adminGame := roomTestSession(t, ctx, first, Admin, "game")
	api, peer := operatorNotificationHost(t, first), operatorNotificationHost(t, second)
	start := func(host *API) *httptest.Server {
		server := httptest.NewServer(host)
		t.Cleanup(server.Close)
		return server
	}
	entry, worker := start(api), start(peer)
	const message = "private-body-must-stay-out-of-audit"
	old, _ := seedOperatorNotification(t, first, owner.ID, "older")
	otherID, _ := seedOperatorNotification(t, second, other.ID, "another-account")
	recent, eventKey := seedOperatorNotification(t, first, owner.ID, message)
	const base = "/v1/admin/notifications"
	const playerInbox = "/v1/social/notifications"
	object := base + "/" + recent
	request := func(host *httptest.Server, actor Session, method, path, body string, want int, output any) {
		t.Helper()
		roomTestRequest(t, ctx, host, method, path, actor.AccessToken, body, want, output)
	}
	request(entry, Session{}, "GET", base, "", 401, nil)
	request(entry, adminGame, "GET", base, "", 403, nil)
	request(entry, moderator, "GET", base, "", 403, nil)
	request(entry, owner, "GET", object, "", 403, nil)
	request(entry, reader, "DELETE", object, `{"reason":"read access only"}`, 403, nil)

	var page inbox.OperatorPage
	request(worker, reader, "GET", base+"?limit=2", "", 200, &page)
	if len(page.Notifications) != 2 || page.Notifications[0].ID != recent ||
		page.Notifications[0].AccountID != owner.ID || page.Notifications[1].ID != otherID || page.Next != otherID {
		t.Fatalf("unexpected global inbox page: %+v", page)
	}
	accountList := base + "?account_id=" + owner.ID + "&limit=1"
	request(entry, reader, "GET", accountList, "", 200, &page)
	if len(page.Notifications) != 1 || page.Notifications[0].ID != recent || page.Next != recent {
		t.Fatalf("unexpected first account inbox page: %+v", page)
	}
	var next inbox.OperatorPage
	request(worker, reader, "GET", accountList+"&before="+page.Next, "", 200, &next)
	if len(next.Notifications) != 1 || next.Notifications[0].ID != old || next.Next != "" {
		t.Fatalf("unexpected second account inbox page: %+v", next)
	}
	for _, query := range []string{"?account_id=bad%2Fid", "?account_id=" + other.ID + "&account_id=" + owner.ID,
		"?limit=101", "?before=0", "?before=9223372036854775808", "?before=%2B123", "?before="} {
		request(entry, reader, "GET", base+query, "", 400, nil)
	}
	request(entry, reader, "GET", base+"/0", "", 400, nil)
	request(entry, reader, "GET", base+"/001", "", 400, nil)
	request(entry, reader, "GET", base+"/9223372036854775807", "", 404, nil)
	request(entry, admin, "DELETE", base+"/9223372036854775807", `{"reason":"not found"}`, 404, nil)
	request(entry, admin, "DELETE", object, `{"reason":"   "}`, 400, nil)
	request(entry, admin, "DELETE", object, `{"reason":"bad\u0000value"}`, 400, nil)

	request(entry, owner, "POST", playerInbox+"/"+recent+"/read", "", 204, nil)
	var detail inbox.OperatorNotice
	request(worker, reader, "GET", object, "", 200, &detail)
	if detail.ID != recent || detail.AccountID != owner.ID || detail.Kind != "operator-notification-fixture" ||
		detail.DeletedAt != nil || detail.ReadAt == nil || detail.CreatedAt.IsZero() || !strings.Contains(string(detail.Data), message) {
		t.Fatalf("unexpected notification detail: %+v", detail)
	}
	revision := operatorNotificationRevision(t, first, owner.ID)

	const reason = "核对后删除重复通知"
	responses := make(chan int, 2)
	begin := make(chan struct{})
	for _, host := range []*API{api, peer} {
		go func() {
			<-begin
			request := httptest.NewRequestWithContext(ctx, "DELETE", object, strings.NewReader(`{"reason":" `+reason+` "}`))
			request.Header.Set("Authorization", "Bearer "+admin.AccessToken)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			host.ServeHTTP(response, request)
			responses <- response.Code
		}()
	}
	close(begin)
	if a, b := <-responses, <-responses; a != 204 || b != 204 {
		t.Fatalf("concurrent deletion returned %d and %d", a, b)
	}
	request(worker, reader, "GET", object, "", 200, &detail)
	if detail.DeletedAt == nil || detail.ReadAt == nil || !strings.Contains(string(detail.Data), message) {
		t.Fatalf("missing operator tombstone: %+v", detail)
	}
	if _, err := InTx(ctx, second, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, inbox.NotifyTx(ctx, tx, owner.ID, eventKey, detail.Kind, "late delivery retry")
	}); err != nil {
		t.Fatal(err)
	}
	if got := operatorNotificationRevision(t, second, owner.ID); got != revision+1 {
		t.Fatalf("the deletion should mark the account inbox once: was %d, got %d", revision, got)
	}
	var visible []inbox.Notification
	request(worker, owner, "GET", playerInbox, "", 200, &visible)
	if len(visible) != 1 || strconv.FormatUint(visible[0].ID, 10) != old {
		t.Fatalf("player inbox did not hide the operator's deletion: %+v", visible)
	}
	page = inbox.OperatorPage{}
	request(worker, reader, "GET", accountList, "", 200, &page)
	if len(page.Notifications) != 1 || page.Notifications[0].ID != old || page.Next != "" {
		t.Fatalf("deleted record remained in operator list: %+v", page)
	}
	request(worker, other, "GET", playerInbox, "", 200, &visible)
	if len(visible) != 1 || strconv.FormatUint(visible[0].ID, 10) != otherID {
		t.Fatalf("operator deletion affected another player: %+v", visible)
	}
	var count int
	var audit []byte
	if err := first.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(details::text) FROM audit_log
		WHERE actor_id = $1 AND action = 'delete_notification' AND target = $2 AND outcome = 'success'`, admin.ID, recent).Scan(&count, &audit); err != nil {
		t.Fatal(err)
	}
	var audited map[string]string
	if err := json.Unmarshal(audit, &audited); err != nil || count != 1 || len(audited) != 2 ||
		audited["account_id"] != owner.ID || audited["reason"] != reason || strings.Contains(string(audit), message) {
		t.Fatalf("unexpected deletion audit (%d rows): %s (%v)", count, audit, err)
	}
}

func TestPostgresOperatorNotificationAuditRollback(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	owner := roomTestSession(t, ctx, store, Player, "game")
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	id, _ := seedOperatorNotification(t, store, owner.ID, "rollback")
	revision := operatorNotificationRevision(t, store, owner.ID)
	// Abort this operator's audit write without affecting other fixture accounts.
	constraint := "notification_audit_failure_" + strings.ToLower(rand.Text())
	query := fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s CHECK (actor_id <> '%s')`, constraint, admin.ID)
	if _, err := store.db.ExecContext(ctx, query); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.db.ExecContext(context.Background(), "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
			t.Errorf("clean up audit fixture: %v", err)
		}
	})
	server := httptest.NewServer(operatorNotificationHost(t, store))
	t.Cleanup(server.Close)
	const base = "/v1/admin/notifications/"
	roomTestRequest(t, ctx, server, "DELETE", base+id, admin.AccessToken, `{"reason":"test rollback"}`, 500, nil)
	var detail inbox.OperatorNotice
	roomTestRequest(t, ctx, server, "GET", base+id, admin.AccessToken, "", 200, &detail)
	if got := operatorNotificationRevision(t, store, owner.ID); detail.DeletedAt != nil || got != revision {
		t.Fatalf("failed audit must roll back both the deletion and inbox revision: %+v, %d (want %d)", detail, got, revision)
	}
}

func TestPostgresOperatorNotificationNumericCursor(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	owner := roomTestSession(t, ctx, store, Player, "game")
	reader := roomTestSession(t, ctx, store, Operator, "operator")
	// Exercise a digit boundary above JavaScript's safe integer range.
	const newer int64 = 10000000000000000
	const older int64 = newer - 1
	if _, err := store.db.ExecContext(ctx, `INSERT INTO notifications (id, account_id, event_key, kind, body)
		VALUES ($1, $3, 'numeric-newer', 'fixture', '{}'), ($2, $3, 'numeric-older', 'fixture', '{}')`, newer, older, owner.ID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.db.ExecContext(context.Background(), "DELETE FROM notifications WHERE account_id = $1", owner.ID); err != nil {
			t.Errorf("remove numeric cursor fixture: %v", err)
		}
	})
	server := httptest.NewServer(operatorNotificationHost(t, store))
	t.Cleanup(server.Close)
	path := "/v1/admin/notifications?limit=1&account_id=" + owner.ID
	var first, second inbox.OperatorPage
	roomTestRequest(t, ctx, server, "GET", path, reader.AccessToken, "", 200, &first)
	if len(first.Notifications) != 1 || first.Notifications[0].ID != strconv.FormatInt(newer, 10) || first.Next != first.Notifications[0].ID {
		t.Fatalf("unexpected first numeric page: %+v", first)
	}
	roomTestRequest(t, ctx, server, "GET", path+"&before="+first.Next, reader.AccessToken, "", 200, &second)
	if len(second.Notifications) != 1 || second.Notifications[0].ID != strconv.FormatInt(older, 10) || second.Next != "" {
		t.Fatalf("unexpected second numeric page: %+v", second)
	}
}

func operatorNotificationHost(t *testing.T, store *Store) *API {
	t.Helper()
	host, err := NewAPI(store, &Rooms{}, APIOptions{Templates: []CharacterTemplate{{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	return host
}

func seedOperatorNotification(t *testing.T, store *Store, owner, body string) (string, string) {
	t.Helper()
	ctx, eventKey := t.Context(), rand.Text()
	id, err := InTx(ctx, store, func(tx *sql.Tx) (string, error) {
		if err := inbox.NotifyTx(ctx, tx, owner, eventKey, "operator-notification-fixture", body); err != nil {
			return "", err
		}
		var id string
		err := tx.QueryRowContext(ctx, "SELECT id::text FROM notifications WHERE account_id = $1 AND event_key = $2", owner, eventKey).Scan(&id)
		return id, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id, eventKey
}

func operatorNotificationRevision(t *testing.T, store *Store, owner string) uint64 {
	t.Helper()
	var revision uint64
	if err := store.db.QueryRowContext(t.Context(), "SELECT revision FROM live_topics WHERE topic = $1", inbox.Topic(owner)).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}
