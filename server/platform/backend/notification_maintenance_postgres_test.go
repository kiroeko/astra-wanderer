package backend

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func TestPostgresNotificationMaintenanceAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 14*time.Second)
	defer stop()
	writer, reader := operatorTestHost(t, first, nil), operatorTestHost(t, second, nil)
	alice := roomTestSession(t, ctx, first, Player, "game")
	bob := roomTestSession(t, ctx, second, Player, "game")

	source, request := rand.Text(), rand.Text()
	batch := []inbox.Delivery{
		{AccountID: alice.ID, Key: "a", Kind: "first_business", Data: []byte(`{"title":"first original"}`)},
		{AccountID: alice.ID, Key: "b", Kind: "second_business", Data: []byte(`{"title":"second original"}`)},
		{AccountID: bob.ID, Key: "c", Kind: "other_business", Data: []byte(`{"title":"other original"}`)},
	}
	if n, err := first.Inbox.SendBatch(ctx, source, request, batch); err != nil || n != 3 {
		t.Fatalf("seed exact inbox entries: count=%d err=%v", n, err)
	}
	const inboxPath = "/v1/social/notifications"
	var aliceOriginal, bobOriginal []inbox.Notification
	roomTestRequest(t, ctx, reader, http.MethodGet, inboxPath, alice.AccessToken, "", http.StatusOK, &aliceOriginal)
	roomTestRequest(t, ctx, reader, http.MethodGet, inboxPath, bob.AccessToken, "", http.StatusOK, &bobOriginal)
	if len(aliceOriginal) != 2 || len(bobOriginal) != 1 {
		t.Fatalf("unexpected initial inboxes: %v / %v", aliceOriginal, bobOriginal)
	}
	aliceOne := inbox.Ref{AccountID: alice.ID, ID: aliceOriginal[0].ID}
	aliceTwo := inbox.Ref{AccountID: alice.ID, ID: aliceOriginal[1].ID}
	bobOne := inbox.Ref{AccountID: bob.ID, ID: bobOriginal[0].ID}
	mismatch := inbox.Ref{AccountID: bob.ID, ID: aliceOne.ID}
	missing := inbox.Ref{AccountID: alice.ID, ID: math.MaxInt64}
	idPath := inboxPath + "/" + strconv.FormatUint(aliceOne.ID, 10)
	roomTestRequest(t, ctx, writer, http.MethodPost, idPath+"/read", alice.AccessToken, "", http.StatusNoContent, nil)
	entries, err := second.Inbox.Lookup(ctx, []inbox.Ref{bobOne, mismatch, aliceTwo, aliceOne, aliceOne, missing})
	if err != nil || len(entries) != 3 {
		t.Fatalf("exact-ID query leaked recipients or duplicates: %+v %v", entries, err)
	}
	expected := []inbox.Ref{aliceOne, aliceTwo, bobOne}
	slices.SortFunc(expected, func(a, b inbox.Ref) int { return cmp.Compare(a.ID, b.ID) })
	var before inbox.Entry
	for i, entry := range entries {
		target := expected[i]
		if entry.ID != target.ID || entry.AccountID != target.AccountID || (entry.ReadAt != nil) != (target == aliceOne) {
			t.Fatalf("exact-ID query changed recipient, order, or read state: %+v", entry)
		}
		if target == aliceOne {
			before = entry
		}
	}
	readAt := before.ReadAt
	selections := []inbox.Correction{
		{Ref: bobOne, Data: []byte(`{"title":"other corrected"}`)},
		{Ref: aliceTwo, Data: []byte(`{"title":"second corrected"}`)},
		{Ref: aliceOne, Data: []byte(`{"title":"first corrected","serial":9007199254740993123456789}`)},
	}
	feed := openOnlineNotificationFeed(t, ctx, reader, alice, "")
	workerAPI := reader.Config.Handler.(*API)
	if err := workerAPI.pollLive(ctx); err != nil {
		t.Fatal(err)
	}
	awaitMaintenanceInboxHint(t, feed.reader)
	go workerAPI.RunLive(ctx)
	go writer.Config.Handler.(*API).RunLive(ctx)

	aliceRevision := operatorNotificationRevision(t, first, alice.ID)
	bobRevision := operatorNotificationRevision(t, first, bob.ID)
	if changed, err := first.Inbox.Correct(ctx, selections); err != nil || changed != 3 {
		t.Fatalf("cross-account correction failed: changed=%d err=%v", changed, err)
	}
	awaitMaintenanceInboxHint(t, feed.reader)
	if changed, err := second.Inbox.Correct(ctx, selections); err != nil || changed != 0 {
		t.Fatalf("same-content replay rewrote rows: count=%d err=%v", changed, err)
	}
	if a, b := operatorNotificationRevision(t, first, alice.ID), operatorNotificationRevision(t, second, bob.ID); a != aliceRevision+1 || b != bobRevision+1 {
		t.Fatalf("one correction did not produce exactly one change per affected inbox: %d %d", a, b)
	}
	var unread []inbox.Notification
	roomTestRequest(t, ctx, reader, http.MethodGet, inboxPath+"?unread=true", alice.AccessToken, "", http.StatusOK, &unread)
	if len(unread) != 1 || unread[0].ID != aliceTwo.ID || !bytes.Contains(unread[0].Data, []byte("second corrected")) {
		t.Fatalf("correction changed read status or failed to refresh player data: %+v", unread)
	}
	entries, err = second.Inbox.Lookup(ctx, []inbox.Ref{aliceOne})
	if err != nil || len(entries) != 1 || entries[0].Kind != before.Kind || !entries[0].CreatedAt.Equal(before.CreatedAt) ||
		entries[0].ReadAt == nil || !entries[0].ReadAt.Equal(*readAt) ||
		!bytes.Contains(entries[0].Data, []byte("9007199254740993123456789")) {
		t.Fatalf("correction changed notice identity or JSON precision: %+v %v", entries, err)
	}
	var body struct {
		FormatVersion int                    `json:"format_version"`
		Data          struct{ Title string } `json:"data"`
	}
	if err := json.Unmarshal(entries[0].Data, &body); err != nil || body.FormatVersion != 1 || body.Data.Title != "first corrected" {
		t.Fatalf("business payload lost its versioned envelope: %s", entries[0].Data)
	}

	roomTestRequest(t, ctx, reader, http.MethodDelete, inboxPath, bob.AccessToken,
		fmt.Sprintf(`{"ids":[%d,18446744073709551615]}`, aliceOne.ID), http.StatusNoContent, nil)
	if changed, err := first.Inbox.DeleteByID(ctx, []inbox.Ref{mismatch, missing, aliceOne, aliceOne, bobOne}); err != nil || changed != 2 {
		t.Fatalf("scoped delete count=%d err=%v", changed, err)
	}
	awaitMaintenanceInboxHint(t, feed.reader)
	if changed, err := second.Inbox.DeleteByID(ctx, []inbox.Ref{aliceOne, bobOne, mismatch}); err != nil || changed != 0 {
		t.Fatalf("deleted entries were not idempotent: count=%d err=%v", changed, err)
	}
	if a, b := operatorNotificationRevision(t, first, alice.ID), operatorNotificationRevision(t, second, bob.ID); a != aliceRevision+2 || b != bobRevision+2 {
		t.Fatalf("unmatched or repeated deletion rewrote inbox revisions: %d %d", a, b)
	}
	if _, err := second.Inbox.Correct(ctx, []inbox.Correction{selections[2]}); !errors.Is(err, inbox.ErrNotFound) {
		t.Fatalf("correction resurrected a deleted notice: %v", err)
	}
	if n, err := second.Inbox.SendBatch(ctx, source, request, batch); err != nil || n != 3 {
		t.Fatalf("original business send retry no longer has a stable receipt: %d %v", n, err)
	}
	entries, err = first.Inbox.Lookup(ctx, []inbox.Ref{aliceOne, bobOne, aliceTwo})
	if err != nil || len(entries) != 1 || entries[0].ID != aliceTwo.ID || !bytes.Contains(entries[0].Data, []byte("second corrected")) {
		t.Fatalf("send retry restored deleted rows or overwrote corrected content: %+v %v", entries, err)
	}
	var keptReadAt, deletedAt time.Time
	var originalKey string
	err = first.db.QueryRowContext(ctx, `SELECT read_at, deleted_at, event_key FROM notifications WHERE id = $1`, aliceOne.ID).
		Scan(&keptReadAt, &deletedAt, &originalKey)
	if err != nil || !keptReadAt.Equal(*readAt) || deletedAt.IsZero() || originalKey != "business:"+source+":"+request+":a" {
		t.Fatalf("tombstone did not retain delivery identity: %s %v %v %v", originalKey, keptReadAt, deletedAt, err)
	}
}

func TestPostgresNotificationMaintenanceCorrectionRollbackAndConcurrentRetry(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	alice := roomTestSession(t, ctx, first, Player, "game")
	bob := roomTestSession(t, ctx, second, Player, "game")
	batch := []inbox.Delivery{
		{AccountID: alice.ID, Key: "a", Kind: "fixture", Data: []byte(`{"state":"original"}`)},
		{AccountID: bob.ID, Key: "b", Kind: "fixture", Data: []byte(`{"state":"original"}`)},
	}
	if _, err := first.Inbox.SendBatch(ctx, rand.Text(), rand.Text(), batch); err != nil {
		t.Fatal(err)
	}
	savedNative, _ := seedOperatorNotification(t, first, alice.ID, "native text")
	nativeID, err := strconv.ParseUint(savedNative, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	var selections []inbox.Correction
	for _, user := range []Session{alice, bob} {
		entries, err := second.Inbox.List(ctx, user.ID, 0, false)
		if err != nil || len(entries) == 0 || entries[0].Kind != "fixture" {
			t.Fatalf("fixture inbox seed: %+v %v", entries, err)
		}
		selections = append(selections, inbox.Correction{Ref: inbox.Ref{AccountID: user.ID, ID: entries[0].ID}, Data: []byte(`{"state":"corrected"}`)})
	}
	ref := selections[0].Ref
	tests := []struct {
		name   string
		target inbox.Correction
		status error
	}{
		{"missing", inbox.Correction{Ref: inbox.Ref{AccountID: bob.ID, ID: math.MaxInt64}, Data: []byte(`{}`)}, inbox.ErrNotFound},
		{"wrong owner", inbox.Correction{Ref: inbox.Ref{AccountID: alice.ID, ID: selections[1].ID}, Data: []byte(`{}`)}, inbox.ErrNotFound},
		{"duplicate", selections[0], inbox.ErrInvalid},
		{"native attribution", inbox.Correction{Ref: inbox.Ref{AccountID: alice.ID, ID: nativeID}, Data: []byte(`{}`)}, inbox.ErrForbidden},
		{"not object", inbox.Correction{Ref: selections[1].Ref, Data: []byte(`[]`)}, inbox.ErrInvalid},
		{"PostgreSQL rejects null byte", inbox.Correction{Ref: selections[1].Ref, Data: []byte(`{"x":"\u0000"}`)}, inbox.ErrInvalid},
	}
	before := operatorNotificationRevision(t, first, alice.ID)
	checkUnchanged := func() {
		t.Helper()
		entries, err := second.Inbox.Lookup(ctx, []inbox.Ref{ref})
		if err != nil || len(entries) != 1 || !bytes.Contains(entries[0].Data, []byte("original")) ||
			operatorNotificationRevision(t, first, alice.ID) != before {
			t.Fatalf("invalid batch partially changed a sibling or its revision: %+v %v", entries, err)
		}
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if n, err := first.Inbox.Correct(ctx, []inbox.Correction{selections[0], tc.target}); !errors.Is(err, tc.status) || n != 0 {
				t.Fatalf("count=%d err=%v wanted %v", n, err, tc.status)
			}
			checkUnchanged()
		})
	}
	// A failed inbox revision must roll back notification changes.
	constraint := "notification_correction_" + strings.ToLower(rand.Text())
	exec := func(query string) {
		t.Helper()
		if _, err := first.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(fmt.Sprintf("ALTER TABLE live_topics ADD CONSTRAINT %s CHECK (topic <> '%s') NOT VALID", constraint, inbox.Topic(bob.ID)))
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = first.db.ExecContext(cleanup, "ALTER TABLE live_topics DROP CONSTRAINT IF EXISTS "+constraint)
	})
	if changed, err := first.Inbox.Correct(ctx, selections); SQLState(err) != "23514" || changed != 0 {
		t.Fatalf("expected revision constraint to abort transaction: changed=%d err=%v", changed, err)
	}
	checkUnchanged()
	exec("ALTER TABLE live_topics DROP CONSTRAINT " + constraint)

	reversed := slices.Clone(selections)
	slices.Reverse(reversed)
	type result struct {
		changed int
		err     error
	}
	results := make(chan result, 2)
	go func() { n, err := first.Inbox.Correct(ctx, selections); results <- result{n, err} }()
	go func() { n, err := second.Inbox.Correct(ctx, reversed); results <- result{n, err} }()
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.changed+b.changed != 2 ||
		operatorNotificationRevision(t, first, alice.ID) != before+1 {
		t.Fatalf("reordered cross-host replay did not serialize once: %+v %+v", a, b)
	}
}

func awaitMaintenanceInboxHint(t *testing.T, stream *bufio.Reader) {
	t.Helper()
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatalf("waiting for notification invalidation: %v", err)
		}
		if strings.TrimSpace(line) == "event: notifications" {
			payload, err := stream.ReadString('\n')
			if err != nil || strings.TrimSpace(payload) != "data: {}" {
				t.Fatalf("unexpected notification invalidation payload: %q %v", payload, err)
			}
			return
		}
	}
}
