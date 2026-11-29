package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func TestPostgresBusinessNotificationBatchIsAtomicAndIdempotent(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	entry, worker := chatPresenceFixtureHosts(t, ctx, entryStore, workerStore)
	first := roomTestSession(t, ctx, entryStore, Player, "game")
	second := roomTestSession(t, ctx, workerStore, Player, "game")
	bystander := roomTestSession(t, ctx, workerStore, Player, "game")
	source, batchKey := rand.Text(), "room-rewards"
	const serial = "9007199254740993123456789"
	batch := []inbox.Delivery{
		{AccountID: first.ID, Key: "b", Kind: "challenge_complete", Data: []byte(`{"nested":{"s":` + serial + `},"points":2}`)},
		{AccountID: second.ID, Key: "a", Kind: "reward_ready", Data: []byte(`{"map":"forest"}`)},
		{AccountID: first.ID, Key: "a", Kind: "challenge_started", Data: []byte(`{}`)},
	}
	reordered := slices.Clone(batch)
	slices.Reverse(reordered)
	reordered[2].Data = []byte(`{ "points":2,"nested":{ "s": ` + serial + `} }`)
	results := make(chan error, 2)
	var sends sync.WaitGroup
	for index, store := range []*Store{entryStore, workerStore} {
		sends.Go(func() {
			request := batch
			if index != 0 {
				request = reordered
			}
			count, err := store.Inbox.SendBatch(ctx, source, batchKey, request)
			if err != nil || count != len(batch) {
				results <- fmt.Errorf("notification batch count=%d: %w", count, err)
			}
		})
	}
	sends.Wait()
	close(results)
	for err := range results {
		t.Fatal(err)
	}
	const inboxPath = "/v1/social/notifications"
	var inboxFirst, inboxSecond, unrelated []inbox.Notification
	roomTestRequest(t, ctx, worker, http.MethodGet, inboxPath+"?account_id="+second.ID, first.AccessToken, "", http.StatusOK, &inboxFirst)
	roomTestRequest(t, ctx, entry, http.MethodGet, inboxPath, second.AccessToken, "", http.StatusOK, &inboxSecond)
	roomTestRequest(t, ctx, worker, http.MethodGet, inboxPath, bystander.AccessToken, "", http.StatusOK, &unrelated)
	if len(inboxFirst) != 2 || inboxFirst[0].Kind != "challenge_started" || inboxFirst[1].Kind != "challenge_complete" ||
		!strings.Contains(string(inboxFirst[1].Data), serial) || len(inboxSecond) != 1 || inboxSecond[0].Kind != "reward_ready" || len(unrelated) != 0 {
		t.Fatalf("recipient, ordering, or number changed: %v %v %v", inboxFirst, inboxSecond, unrelated)
	}
	var version uint64
	if err := workerStore.db.QueryRowContext(ctx, "SELECT revision FROM live_topics WHERE topic = $1", inbox.Topic(first.ID)).Scan(&version); err != nil || version != 1 {
		t.Fatalf("two source items and one retry produced the wrong revision: %d %v", version, err)
	}
	changed := slices.Clone(batch)
	changed[2].Kind = "other_business_event"
	if _, err := workerStore.Inbox.SendBatch(ctx, source, batchKey, changed); !errors.Is(err, inbox.ErrConflict) {
		t.Fatalf("idempotency accepted a changed body: %v", err)
	}
	if err := entryStore.Inbox.Delete(ctx, first.ID, []uint64{inboxFirst[0].ID}); err != nil {
		t.Fatal(err)
	}
	if count, err := workerStore.Inbox.SendBatch(ctx, source, batchKey, reordered); err != nil || count != 3 {
		t.Fatalf("retry after deletion: %d %v", count, err)
	}
	if after, err := entryStore.Inbox.List(ctx, first.ID, 0, false); err != nil || len(after) != 1 || after[0].ID != inboxFirst[1].ID {
		t.Fatalf("retry silently resurrected deleted data: %v %v", after, err)
	}
	invalid := slices.Clone(batch)
	invalid = append(invalid, invalid[0])
	if _, err := entryStore.Inbox.SendBatch(ctx, source, "duplicate-entry", invalid); !errors.Is(err, inbox.ErrInvalid) {
		t.Fatalf("same recipient/key did not reject whole batch: %v", err)
	}
	if _, err := entryStore.Inbox.SendBatch(ctx, source, "bad-object", []inbox.Delivery{
		{AccountID: first.ID, Key: "a", Kind: "valid", Data: []byte(`{}`)}, {AccountID: second.ID, Key: "b", Kind: "invalid", Data: []byte(`[]`)},
	}); !errors.Is(err, inbox.ErrInvalid) {
		t.Fatalf("malformed payload accepted: %v", err)
	}
	if _, err := entryStore.Inbox.SendBatch(ctx, source, "missing-account", []inbox.Delivery{
		{AccountID: first.ID, Key: "a", Kind: "valid", Data: []byte(`{}`)}, {AccountID: rand.Text(), Key: "b", Kind: "valid", Data: []byte(`{}`)},
	}); !errors.Is(err, inbox.ErrNotFound) {
		t.Fatalf("unknown account was silently dropped: %v", err)
	}

	// A disposable-database check fails the live revision after the write
	// CTE. SQL must roll back both complete inboxes and the reserved receipt.
	constraint := "notice_fixture_" + strings.ToLower(rand.Text())
	exec := func(query string) {
		t.Helper()
		if _, err := entryStore.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(fmt.Sprintf("ALTER TABLE live_topics ADD CONSTRAINT %s CHECK (topic <> '%s') NOT VALID", constraint, inbox.Topic(bystander.ID)))
	defer exec("ALTER TABLE live_topics DROP CONSTRAINT " + constraint)
	late := []inbox.Delivery{
		{AccountID: first.ID, Key: "a", Kind: "valid", Data: []byte(`{}`)}, {AccountID: bystander.ID, Key: "a", Kind: "valid", Data: []byte(`{}`)},
	}
	if _, err := entryStore.Inbox.SendBatch(ctx, source, "late-failure", late); SQLState(err) != "23514" {
		t.Fatalf("fixture did not reach a late SQL failure: %v", err)
	}
	var notices, receipts int
	err := workerStore.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM notifications WHERE event_key LIKE $1),
		(SELECT count(*) FROM business_notification_batches WHERE source = $2)`,
		"business:"+source+":late-failure:%", source).Scan(&notices, &receipts)
	if err != nil || notices != 0 || receipts != 1 {
		t.Fatalf("failed batch leaked inbox rows or receipt: %d %d %v", notices, receipts, err)
	}
}
