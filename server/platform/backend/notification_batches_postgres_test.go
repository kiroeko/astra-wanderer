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
	batch := []BusinessNotification{
		{first.ID, "b", "challenge_complete", []byte(`{"nested":{"s":` + serial + `},"points":2}`)},
		{second.ID, "a", "reward_ready", []byte(`{"map":"forest"}`)},
		{first.ID, "a", "challenge_started", []byte(`{}`)},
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
			count, err := store.SendNotificationBatch(ctx, source, batchKey, request)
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
	const inbox = "/v1/social/notifications"
	var inboxFirst, inboxSecond, unrelated []Notification
	roomTestRequest(t, ctx, worker, http.MethodGet, inbox+"?account_id="+second.ID, first.AccessToken, "", http.StatusOK, &inboxFirst)
	roomTestRequest(t, ctx, entry, http.MethodGet, inbox, second.AccessToken, "", http.StatusOK, &inboxSecond)
	roomTestRequest(t, ctx, worker, http.MethodGet, inbox, bystander.AccessToken, "", http.StatusOK, &unrelated)
	if len(inboxFirst) != 2 || inboxFirst[0].Kind != "challenge_started" || inboxFirst[1].Kind != "challenge_complete" ||
		!strings.Contains(string(inboxFirst[1].Data), serial) || len(inboxSecond) != 1 || inboxSecond[0].Kind != "reward_ready" || len(unrelated) != 0 {
		t.Fatalf("recipient, ordering, or number changed: %v %v %v", inboxFirst, inboxSecond, unrelated)
	}
	var version uint64
	if err := workerStore.db.QueryRowContext(ctx, "SELECT revision FROM live_topics WHERE topic = $1", inboxTopic(first.ID)).Scan(&version); err != nil || version != 1 {
		t.Fatalf("two source items and one retry produced the wrong revision: %d %v", version, err)
	}
	changed := slices.Clone(batch)
	changed[2].Kind = "other_business_event"
	if _, err := workerStore.SendNotificationBatch(ctx, source, batchKey, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("idempotency accepted a changed body: %v", err)
	}
	if err := entryStore.DeleteNotifications(ctx, first.ID, []uint64{inboxFirst[0].ID}); err != nil {
		t.Fatal(err)
	}
	if count, err := workerStore.SendNotificationBatch(ctx, source, batchKey, reordered); err != nil || count != 3 {
		t.Fatalf("retry after deletion: %d %v", count, err)
	}
	if after, err := entryStore.Notifications(ctx, first.ID, 0, false); err != nil || len(after) != 1 || after[0].ID != inboxFirst[1].ID {
		t.Fatalf("retry silently resurrected deleted data: %v %v", after, err)
	}
	invalid := slices.Clone(batch)
	invalid = append(invalid, invalid[0])
	if _, err := entryStore.SendNotificationBatch(ctx, source, "duplicate-entry", invalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("same recipient/key did not reject whole batch: %v", err)
	}
	if _, err := entryStore.SendNotificationBatch(ctx, source, "bad-object", []BusinessNotification{
		{first.ID, "a", "valid", []byte(`{}`)}, {second.ID, "b", "invalid", []byte(`[]`)},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("malformed payload accepted: %v", err)
	}
	if _, err := entryStore.SendNotificationBatch(ctx, source, "missing-account", []BusinessNotification{
		{first.ID, "a", "valid", []byte(`{}`)}, {rand.Text(), "b", "valid", []byte(`{}`)},
	}); !errors.Is(err, ErrNotFound) {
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
	exec(fmt.Sprintf("ALTER TABLE live_topics ADD CONSTRAINT %s CHECK (topic <> '%s') NOT VALID", constraint, inboxTopic(bystander.ID)))
	defer exec("ALTER TABLE live_topics DROP CONSTRAINT " + constraint)
	late := []BusinessNotification{
		{first.ID, "a", "valid", []byte(`{}`)}, {bystander.ID, "a", "valid", []byte(`{}`)},
	}
	if _, err := entryStore.SendNotificationBatch(ctx, source, "late-failure", late); SQLState(err) != "23514" {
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
