package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/announcements"
)

const expectedAnnouncementBatch = 128

func TestPostgresAnnouncementPublishAcrossHosts(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	recipient := roomTestSession(t, ctx, store, Player, "game")
	first := announcementTestAPI(t, store)
	second := announcementTestAPI(t, peer)
	path := "/v1/admin/announcements"
	body, err := json.Marshal(announcements.Request{Audience: "account", AccountID: recipient.ID, Title: "维护通知", Body: "玩家可见内容"})
	if err != nil {
		t.Fatal(err)
	}
	requireAnnouncementStatus(t, announcementTestRequest(ctx, first, recipient.AccessToken, "POST", path, "one", body), http.StatusForbidden)
	requireAnnouncementStatus(t, announcementTestRequest(ctx, first, operator.AccessToken, "POST", path, "one", body), http.StatusForbidden)
	requireAnnouncementStatus(t, announcementTestRequest(ctx, first, admin.AccessToken, "POST", path, "", body), http.StatusBadRequest)
	requireAnnouncementStatus(t, announcementTestRequest(ctx, first, admin.AccessToken, "POST", path, "wrong", []byte(`{"audience":"all","account_id":"extra","title":"test","body":"test"}`)), http.StatusBadRequest)
	requireAnnouncementStatus(t, announcementTestRequest(ctx, first, admin.AccessToken, "POST", path, "wrong", []byte(`{"audience":"account","account_id":"bad account","title":"test","body":"test"}`)), http.StatusBadRequest)

	results := make(chan *httptest.ResponseRecorder, 2)
	for _, host := range []*API{first, second} {
		go func() {
			results <- announcementTestRequest(ctx, host, admin.AccessToken, "POST", path, "one", body)
		}()
	}
	created := decodeAnnouncementResponse(t, <-results, http.StatusCreated)
	replayed := decodeAnnouncementResponse(t, <-results, http.StatusCreated)
	if created.ID != replayed.ID || created.CreatedBy != admin.ID || created.Status != "queued" ||
		created.AccountID != recipient.ID || created.Title != "维护通知" {
		t.Fatalf("incorrect publish receipt or replay: %+v, %+v", created, replayed)
	}

	changed := []byte(strings.ReplaceAll(string(body), "玩家可见内容", "不同内容"))
	requireAnnouncementStatus(t, announcementTestRequest(ctx, second, admin.AccessToken, "POST", path, "one", changed), http.StatusConflict)
	published := decodeAnnouncementResponse(t,
		announcementTestRequest(ctx, second, operator.AccessToken, "GET", path+"/"+created.ID, "", nil), http.StatusOK)
	if published.ID != created.ID || published.Body != "玩家可见内容" {
		t.Fatalf("other host returned wrong details: %+v", published)
	}
	next := decodeAnnouncementResponse(t,
		announcementTestRequest(ctx, second, admin.AccessToken, "POST", path, "two", body), http.StatusCreated)
	page := announcementTestRequest(ctx, second, operator.AccessToken, "GET", path+"?limit=1", "", nil)
	requireAnnouncementStatus(t, page, http.StatusOK)
	var list announcements.Page
	if err := json.Unmarshal(page.Body.Bytes(), &list); err != nil || len(list.Announcements) != 1 ||
		list.Announcements[0].ID != next.ID || list.Next != next.ID {
		t.Fatalf("incorrect first page: %s (%v)", page.Body, err)
	}
	page = announcementTestRequest(ctx, second, operator.AccessToken, "GET", path+"?limit=1&before="+list.Next, "", nil)
	requireAnnouncementStatus(t, page, http.StatusOK)
	if err := json.Unmarshal(page.Body.Bytes(), &list); err != nil || len(list.Announcements) != 1 || list.Announcements[0].ID != created.ID {
		t.Fatalf("incorrect second page: %s (%v)", page.Body, err)
	}
	requireAnnouncementStatus(t, announcementTestRequest(ctx, second, operator.AccessToken, "GET", path+"/0", "", nil), http.StatusBadRequest)
	requireAnnouncementStatus(t, announcementTestRequest(ctx, second, operator.AccessToken, "GET", path+"/9223372036854775807", "", nil), http.StatusNotFound)
	requireAnnouncementStatus(t, announcementTestRequest(ctx, second, operator.AccessToken, "GET", path+"?limit=101", "", nil), http.StatusBadRequest)

	deliverTestAnnouncements(t, peer)
	id, _ := httpjson.PositiveInt64(created.ID)
	complete, err := announcements.Get(ctx, store.db, id)
	if err != nil || complete.Status != "complete" || complete.Delivered != 1 || complete.CompletedAt == nil {
		t.Fatalf("incorrect completed state: %+v (%v)", complete, err)
	}
	notices, err := store.Inbox.List(ctx, recipient.ID, 0, true)
	if err != nil || len(notices) != 2 || notices[0].Kind != "announcement" {
		t.Fatalf("unexpected recipient notices: %+v (%v)", notices, err)
	}
	var notice struct {
		FormatVersion uint32 `json:"format_version"`
		Data          struct {
			ID    string `json:"announcement_id"`
			Title string `json:"title"`
			Body  string `json:"body"`
		} `json:"data"`
	}
	if err := json.Unmarshal(notices[0].Data, &notice); err != nil || notice.FormatVersion != 1 ||
		notice.Data.ID != created.ID || notice.Data.Title != created.Title || notice.Data.Body != published.Body {
		t.Fatalf("unexpected announcement envelope: %+v (%v)", notice, err)
	}
	if other, err := peer.Inbox.List(ctx, operator.ID, 0, false); err != nil || len(other) != 0 {
		t.Fatalf("direct announcement reached another account: %+v (%v)", other, err)
	}
	var auditCount, privateContentCount int
	err = peer.db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE details::text LIKE '%玩家可见内容%')
		FROM audit_log WHERE action = 'publish_announcement' AND target = $1`, created.ID).Scan(&auditCount, &privateContentCount)
	if err != nil || auditCount != 1 || privateContentCount != 0 {
		t.Fatalf("incorrect publish audit: count=%d private=%d (%v)", auditCount, privateContentCount, err)
	}

	execAccountPurgeFixture(t, store, `UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, recipient.ID)
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, store.accountDeletion(nil, nil).PurgeTx(ctx, tx, recipient.ID)
	}); err != nil {
		t.Fatalf("purge announcement recipient: %v", err)
	}
	if _, err := announcements.Get(ctx, peer.db, id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("purge should remove direct announcement history: %v", err)
	}
}

func TestPostgresAnnouncementBroadcastResumesFromBoundedBatch(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	prefix := strings.ToLower(rand.Text()) + "-"
	if _, err := store.db.ExecContext(ctx, `INSERT INTO accounts (id, email, display_name, password_hash)
		SELECT $1 || n::text, $1 || n::text || '@example.test', '测试账号', '\x00'::bytea
		FROM generate_series(1, $2) n`, prefix, 2*expectedAnnouncementBatch); err != nil {
		t.Fatal(err)
	}
	created, err := store.publishAnnouncement(ctx, admin.ID, "broadcast",
		announcements.Request{Audience: "all", Title: "更新公告", Body: "测试批次和恢复"})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := httpjson.PositiveInt64(created.ID)
	newAccount := roomTestSession(t, ctx, peer, Player, "game")
	work, err := store.deliverAnnouncementBatch(ctx)
	if err != nil || !work {
		t.Fatalf("first batch did not complete: worked=%v (%v)", work, err)
	}
	progress, err := announcements.Get(ctx, peer.db, id)
	if err != nil || progress.Status != "sending" || progress.Delivered != expectedAnnouncementBatch {
		t.Fatalf("first batch was not bounded or durable: %+v (%v)", progress, err)
	}

	event := "announcement:" + created.ID
	var firstID uint64
	var firstAccount string
	err = store.db.QueryRowContext(ctx, `SELECT id, account_id FROM notifications WHERE event_key = $1 ORDER BY id LIMIT 1`,
		event).Scan(&firstID, &firstAccount)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Inbox.Delete(ctx, firstAccount, []uint64{firstID}); err != nil {
		t.Fatal(err)
	}
	// A concurrent dispatcher skips the job while its claim is locked. Closing
	// that connection rolls back the claim and lets a replacement continue.
	claim, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer claim.Rollback()
	if _, err := claim.ExecContext(ctx, `SELECT id FROM announcements WHERE id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	if worked, err := peer.deliverAnnouncementBatch(ctx); err != nil || worked {
		t.Fatalf("a second dispatcher processed a locked announcement: worked=%v (%v)", worked, err)
	}
	if err := claim.Rollback(); err != nil {
		t.Fatal(err)
	}
	deliverTestAnnouncements(t, peer)
	complete, err := announcements.Get(ctx, store.db, id)
	if err != nil || complete.Status != "complete" || complete.Delivered <= 2*expectedAnnouncementBatch || complete.CompletedAt == nil {
		t.Fatalf("replacement did not finish broadcast: %+v (%v)", complete, err)
	}

	var createdBefore, delivered, live, unknown, tombstoned int64
	err = peer.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM accounts WHERE created_at <= $2),
		count(*), count(*) FILTER (WHERE l.topic IS NOT NULL),
		count(*) FILTER (WHERE n.account_id = $3),
		count(*) FILTER (WHERE n.id = $4 AND n.deleted_at IS NOT NULL)
		FROM notifications n LEFT JOIN live_topics l ON l.topic = $5 || n.account_id WHERE n.event_key = $1`,
		event, created.CreatedAt, newAccount.ID, firstID, inbox.Topic("")).Scan(&createdBefore, &delivered, &live, &unknown, &tombstoned)
	if err != nil || delivered != createdBefore || delivered != complete.Delivered || live != delivered ||
		unknown != 0 || tombstoned != 1 {
		t.Fatalf("broadcast cohort, live topics, or tombstone incorrect: cohort=%d delivered=%d live=%d new=%d tombstoned=%d (%v)",
			createdBefore, delivered, live, unknown, tombstoned, err)
	}
}

func TestPostgresAnnouncementRollbackLeavesBatchQueued(t *testing.T) {
	store, replacement := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	recipient := roomTestSession(t, ctx, store, Player, "game")
	created, err := store.publishAnnouncement(ctx, admin.ID, "rollback",
		announcements.Request{Audience: "account", AccountID: recipient.ID, Title: "批次失败测试", Body: "从持久进度恢复"})
	if err != nil {
		t.Fatal(err)
	}
	topic := inbox.Topic(recipient.ID)
	const constraint = "test_announcement_inbox_write_failure"
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE live_topics ADD CONSTRAINT `+constraint+` CHECK (topic <> '`+topic+`')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.db.ExecContext(context.Background(), `ALTER TABLE live_topics DROP CONSTRAINT IF EXISTS `+constraint); err != nil {
			t.Error(err)
		}
	})
	if _, err := store.deliverAnnouncementBatch(ctx); SQLState(err) != "23514" {
		t.Fatalf("expected deliberate inbox update failure, got %v", err)
	}
	id, _ := httpjson.PositiveInt64(created.ID)
	item, err := announcements.Get(ctx, replacement.db, id)
	if err != nil || item.Status != "queued" || item.Delivered != 0 {
		t.Fatalf("failed inbox batch advanced job state: %+v (%v)", item, err)
	}
	notices, err := replacement.Inbox.List(ctx, recipient.ID, 0, false)
	if err != nil || len(notices) != 0 {
		t.Fatalf("inbox entries escaped rolled back batch: %+v (%v)", notices, err)
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE live_topics DROP CONSTRAINT `+constraint); err != nil {
		t.Fatal(err)
	}
	deliverTestAnnouncements(t, replacement)
	item, err = announcements.Get(ctx, store.db, id)
	if err != nil || item.Status != "complete" || item.Delivered != 1 {
		t.Fatalf("replacement failed to deliver original job: %+v (%v)", item, err)
	}
}

func TestPostgresAnnouncementHistoryUsesNumericCursorOrder(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	recipient := roomTestSession(t, ctx, store, Player, "game")
	t.Cleanup(func() {
		if _, err := store.db.ExecContext(context.Background(), `DELETE FROM announcements WHERE created_by = $1`, admin.ID); err != nil {
			t.Error(err)
		}
	})

	// Explicit IDs make the decimal boundary independent of the shared test database's sequence.
	for _, id := range []int64{9007199254740999, 90071992547410000} {
		if _, err := store.db.ExecContext(ctx, `INSERT INTO announcements
			(id, created_by, request_key, audience, account_id, title, body) OVERRIDING SYSTEM VALUE
			VALUES ($1, $2, $1::bigint::text, 'account', $3, 'Test title', 'Test message')`, id, admin.ID, recipient.ID); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/v1/admin/announcements?limit=1"
	var page announcements.Page
	first := announcementTestRequest(ctx, announcementTestAPI(t, store), admin.AccessToken, "GET", path, "", nil)
	requireAnnouncementStatus(t, first, http.StatusOK)
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil || len(page.Announcements) != 1 ||
		page.Announcements[0].ID != "90071992547410000" || page.Next != "90071992547410000" {
		t.Fatalf("wrong newest announcement: %s (%v)", first.Body, err)
	}
	second := announcementTestRequest(ctx, announcementTestAPI(t, peer), admin.AccessToken, "GET", path+"&before="+page.Next, "", nil)
	requireAnnouncementStatus(t, second, http.StatusOK)
	if err := json.Unmarshal(second.Body.Bytes(), &page); err != nil || len(page.Announcements) != 1 ||
		page.Announcements[0].ID != "9007199254740999" {
		t.Fatalf("wrong next announcement: %s (%v)", second.Body, err)
	}
}

func announcementTestAPI(t *testing.T, store *Store) *API {
	t.Helper()
	host, err := NewAPI(store, &Rooms{}, APIOptions{
		Templates: []CharacterTemplate{{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return host
}

func announcementTestRequest(ctx context.Context, host *API, token, method, path, requestKey string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+token)
	if requestKey != "" {
		req.Header.Set("Idempotency-Key", requestKey)
	}
	recorder := httptest.NewRecorder()
	host.ServeHTTP(recorder, req)
	return recorder
}

func requireAnnouncementStatus(t *testing.T, recorder *httptest.ResponseRecorder, status int) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", recorder.Code, status, recorder.Body)
	}
}

func decodeAnnouncementResponse(t *testing.T, recorder *httptest.ResponseRecorder, status int) announcements.Announcement {
	t.Helper()
	requireAnnouncementStatus(t, recorder, status)
	var item announcements.Announcement
	if err := json.Unmarshal(recorder.Body.Bytes(), &item); err != nil {
		t.Fatal(err)
	}
	return item
}

func deliverTestAnnouncements(t *testing.T, store *Store) {
	t.Helper()
	for {
		work, err := store.deliverAnnouncementBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !work {
			return
		}
	}
}
