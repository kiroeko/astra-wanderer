package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresOperatorChatRemovalRejectsForeignIDsAndReplays(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorChatRemovalTestAPI(t, store), operatorChatRemovalTestAPI(t, peer)
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	world := chatChannel{scope: "world", key: "global"}
	const privateBody = "do not copy this body into audits"
	post := func() (string, string) {
		t.Helper()
		key := rand.Text()
		message, err := store.sendChat(ctx, player.Identity, world, key, privateBody)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatUint(message.ID, 10), key
	}
	id1, originalRequest := post()
	id2, _ := post()
	foreign := seedOperatorChatRemovalMessage(t, store, player.ID, chatChannel{scope: "room", key: rand.Text()}, time.Now())
	input := operatorChatRemovalInput{Scope: world.scope, Channel: world.key, IDs: []string{id1, foreign}, Reason: " review spam "}
	version := operatorChatRemovalRevision(t, store, world)
	const key = "operator-chat-remove"
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, player, key, input), 403, operatorChatRemovalReceipt{})
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, moderator, "", input), 400, operatorChatRemovalReceipt{})
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, moderator, key, input), 404, operatorChatRemovalReceipt{})
	input.IDs = []string{id1, "9223372036854775807"}
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, moderator, key, input), 404, operatorChatRemovalReceipt{})
	if !operatorChatRemovalMessageActive(t, peer, id1) || operatorChatRemovalRevision(t, peer, world) != version {
		t.Fatal("failed batch hid a message or published a channel change")
	}

	input.IDs = []string{id2, id1, id1}
	results := make(chan *httptest.ResponseRecorder, 2)
	begin := make(chan struct{})
	for _, host := range []*API{first, second} {
		go func() {
			<-begin
			results <- operatorChatRemovalRequest(host, moderator, key, input)
		}()
	}
	close(begin)
	for range 2 {
		checkOperatorChatRemovalResponse(t, <-results, 200, operatorChatRemovalReceipt{Removed: 2})
	}
	input.IDs, input.Reason = []string{id1, id2}, "review spam"
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, moderator, key, input), 200, operatorChatRemovalReceipt{Removed: 2})
	conflict := input
	conflict.Reason = "different reason"
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, moderator, key, conflict), 409, operatorChatRemovalReceipt{})
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, moderator, "already-removed", input), 200, operatorChatRemovalReceipt{})
	if operatorChatRemovalMessageActive(t, peer, id1) || operatorChatRemovalMessageActive(t, peer, id2) ||
		!operatorChatRemovalMessageActive(t, peer, foreign) || operatorChatRemovalRevision(t, peer, world) != version+1 {
		t.Fatal("the batch should hide only the selected rows and publish one channel change")
	}
	if _, err := peer.sendChat(ctx, player.Identity, world, originalRequest, privateBody); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the original player submission must not resurrect the message: %v", err)
	}
	var audits int
	var details string
	err := peer.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(details::text) FROM audit_log WHERE actor_id = $1
		AND action = 'remove_chat_batch' AND target = $2 AND details->>'request_key' = $3`, moderator.ID, chatTopic(world), key).
		Scan(&audits, &details)
	if err != nil || audits != 1 || strings.Contains(details, privateBody) || !strings.Contains(details, `"reason": "review spam"`) {
		t.Fatalf("unexpected removal audit (%d rows): %s (%v)", audits, details, err)
	}
}

func TestPostgresOperatorChatRemovalRangeAndPrivateACL(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorChatRemovalTestAPI(t, store), operatorChatRemovalTestAPI(t, peer)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	room := chatChannel{scope: "room", key: rand.Text()}
	from := time.Date(2026, 1, 2, 15, 0, 0, 123456000, time.UTC)
	before := from.Add(time.Minute)
	outside := seedOperatorChatRemovalMessage(t, store, player.ID, room, from.Add(-time.Microsecond))
	start := seedOperatorChatRemovalMessage(t, store, player.ID, room, from)
	end := seedOperatorChatRemovalMessage(t, store, player.ID, room, before)
	other := seedOperatorChatRemovalMessage(t, store, player.ID, chatChannel{scope: room.scope, key: rand.Text()}, from)
	if _, err := store.db.ExecContext(ctx, `INSERT INTO chat_messages (sender_id, scope, channel_key, client_id, body, created_at)
		SELECT $1, $2, $3::varchar, $3::varchar || '-' || i::text, 'fixture body', $4
		FROM generate_series(1, 101) AS i`, player.ID, room.scope, room.key, from.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	input := operatorChatRemovalInput{Scope: room.scope, Channel: room.key, From: &from, Before: &before, Reason: " time range "}
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, moderator, "range", input), 403, operatorChatRemovalReceipt{})
	bad := input
	nanosecond := from.Add(time.Nanosecond)
	bad.From = &nanosecond
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, operator, "range", bad), 400, operatorChatRemovalReceipt{})
	bad = input
	bad.IDs = []string{start}
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, operator, "range", bad), 400, operatorChatRemovalReceipt{})
	page := operatorChatRemovalReceipt{Removed: 100, More: true}
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, operator, "range", input), 200, page)
	localFrom, localBefore := from.In(time.FixedZone("UTC+8", 8*3600)), before.In(time.FixedZone("UTC+8", 8*3600))
	input.From, input.Before = &localFrom, &localBefore
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, operator, "range", input), 200, page)
	if operatorChatRemovalMessageActive(t, peer, start) || !operatorChatRemovalMessageActive(t, peer, outside) ||
		!operatorChatRemovalMessageActive(t, peer, end) || !operatorChatRemovalMessageActive(t, peer, other) {
		t.Fatal("range selection did not honor timestamp boundaries, oldest-first processing or the chosen channel")
	}
	if got := operatorChatRemovalRevision(t, peer, room); got != 1 {
		t.Fatalf("range should produce one channel revision, got %d", got)
	}
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, admin, "range-last", input), 200, operatorChatRemovalReceipt{Removed: 2})
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, admin, "range-empty", input), 200, operatorChatRemovalReceipt{})
	if got := operatorChatRemovalRevision(t, peer, room); got != 2 {
		t.Fatalf("an empty batch changed the revision: %d", got)
	}
	newer := seedOperatorChatRemovalMessage(t, store, player.ID, room, from.Add(2*time.Second))
	older := seedOperatorChatRemovalMessage(t, store, player.ID, room, from.Add(time.Second))
	overlap := operatorChatRemovalInput{Scope: room.scope, Channel: room.key, IDs: []string{older, newer}, Reason: "selected messages"}
	results := make(chan *httptest.ResponseRecorder, 2)
	begin := make(chan struct{})
	go func() {
		<-begin
		results <- operatorChatRemovalRequest(first, moderator, "overlap-selected", overlap)
	}()
	go func() {
		<-begin
		results <- operatorChatRemovalRequest(second, operator, "overlap-range", input)
	}()
	close(begin)
	var total int
	for range 2 {
		response := <-results
		var result operatorChatRemovalReceipt
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != 200 || result.More ||
			result.Removed != 0 && result.Removed != 2 {
			t.Fatalf("overlapping requests did not serialize: %d %s (%v)", response.Code, response.Body, err)
		}
		total += result.Removed
	}
	if total != 2 || operatorChatRemovalRevision(t, peer, room) != 3 {
		t.Fatal("overlapping requests must remove two messages and publish exactly one more channel revision")
	}

	pair := orderedPair(player.ID, moderator.ID)
	direct := chatChannel{scope: "direct", key: pair.first + "/" + pair.second}
	private := seedOperatorChatRemovalMessage(t, store, player.ID, direct, from)
	removal := operatorChatRemovalInput{Scope: direct.scope, Channel: direct.key, IDs: []string{private}, Reason: "reported message"}
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(first, moderator, "private", removal), 403, operatorChatRemovalReceipt{})
	template, err := store.saveOperatorTemplate(ctx, admin.Identity, staff.Template{
		Key: strings.ToLower(rand.Text()), Name: "Restrict chat remediation", Permissions: []string{"chat.delete"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.assignOperatorTemplate(ctx, admin.Identity, operator.ID, "", template.Key); err != nil {
		t.Fatal(err)
	}
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, operator, "range", input), 403, operatorChatRemovalReceipt{})
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, operator, "private", removal), 403, operatorChatRemovalReceipt{})
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(second, admin, "private", removal), 200, operatorChatRemovalReceipt{Removed: 1})
}

func TestPostgresOperatorChatRemovalAuditRollback(t *testing.T) {
	ctx := t.Context()
	store := testPostgresStore(t)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	room := chatChannel{scope: "room", key: rand.Text()}
	id := seedOperatorChatRemovalMessage(t, store, player.ID, room, time.Now())
	constraint := "chat_removal_audit_failure_" + strings.ToLower(rand.Text())
	query := fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s CHECK (actor_id <> '%s')`, constraint, admin.ID)
	if _, err := store.db.ExecContext(ctx, query); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.db.ExecContext(context.Background(), `ALTER TABLE audit_log DROP CONSTRAINT `+constraint); err != nil {
			t.Errorf("clean up audit fixture: %v", err)
		}
	})
	input := operatorChatRemovalInput{Scope: room.scope, Channel: room.key, IDs: []string{id}, Reason: "rollback"}
	checkOperatorChatRemovalResponse(t, operatorChatRemovalRequest(operatorChatRemovalTestAPI(t, store), admin, "rollback", input), 500, operatorChatRemovalReceipt{})
	var topics, receipts int
	err := store.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM live_topics WHERE topic = $1),
		(SELECT COUNT(*) FROM operator_chat_removal_receipts WHERE actor_id = $2)`, chatTopic(room), admin.ID).
		Scan(&topics, &receipts)
	if err != nil || topics != 0 || receipts != 0 || !operatorChatRemovalMessageActive(t, store, id) {
		t.Fatalf("failed audit did not roll back tombstone, receipt and channel revision: %d/%d (%v)", receipts, topics, err)
	}
}

func operatorChatRemovalTestAPI(t *testing.T, store *Store) *API {
	t.Helper()
	host, err := NewAPI(store, &Rooms{}, APIOptions{Templates: []CharacterTemplate{{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	return host
}

func operatorChatRemovalRequest(host *API, actor Session, key string, input operatorChatRemovalInput) *httptest.ResponseRecorder {
	body, err := json.Marshal(input)
	if err != nil {
		panic(err)
	}
	r := httptest.NewRequest("POST", "/v1/admin/chat/removals", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+actor.AccessToken)
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	host.ServeHTTP(w, r)
	return w
}

func checkOperatorChatRemovalResponse(t *testing.T, response *httptest.ResponseRecorder, status int, expected operatorChatRemovalReceipt) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("operator removal returned %d (want %d): %s", response.Code, status, response.Body)
	}
	if status == 200 {
		var result operatorChatRemovalReceipt
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result != expected {
			t.Fatalf("unexpected operator removal receipt %+v (want %+v): %v", result, expected, err)
		}
	}
}

func seedOperatorChatRemovalMessage(t *testing.T, store *Store, sender string, channel chatChannel, at time.Time) string {
	t.Helper()
	var id string
	err := store.db.QueryRowContext(t.Context(), `INSERT INTO chat_messages (sender_id, scope, channel_key, client_id, body, created_at)
		VALUES ($1, $2, $3, $4, 'fixture body', $5) RETURNING id::text`, sender, channel.scope, channel.key, rand.Text(), at).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func operatorChatRemovalRevision(t *testing.T, store *Store, channel chatChannel) uint64 {
	t.Helper()
	var revision uint64
	if err := store.db.QueryRowContext(t.Context(), `SELECT revision FROM live_topics WHERE topic = $1`, chatTopic(channel)).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

func operatorChatRemovalMessageActive(t *testing.T, store *Store, id string) bool {
	t.Helper()
	var active bool
	if err := store.db.QueryRowContext(t.Context(), `SELECT removed_at IS NULL FROM chat_messages WHERE id = $1::text::bigint`, id).Scan(&active); err != nil {
		t.Fatal(err)
	}
	return active
}
