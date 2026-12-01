package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPostgresTrustedAccountLookupAcrossHosts(t *testing.T) {
	entryStore, workerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	operator := roomTestSession(t, ctx, entryStore, Operator, "operator")
	moderator := roomTestSession(t, ctx, entryStore, Moderator, "operator")
	first := roomTestSession(t, ctx, entryStore, Player, "game")
	second := roomTestSession(t, ctx, workerStore, Player, "game")
	entry, worker := guestTestHost(t, entryStore, nil), guestTestHost(t, workerStore, nil)
	ids := []string{second.ID, rand.Text(), first.ID, second.ID}
	encoded, err := json.Marshal(map[string][]string{"account_ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	const path = "/v1/admin/accounts/lookup"
	roomTestRequest(t, ctx, entry, http.MethodPost, path, first.AccessToken, string(encoded), http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodPost, path, "", string(encoded), http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, entry, http.MethodPost, path, operator.AccessToken,
		`{"account_ids":["invalid id"]}`, http.StatusBadRequest, nil)
	if _, err := entryStore.LookupAccounts(ctx, make([]string, maxAccountLookup+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized lookup: %v", err)
	}
	empty, err := workerStore.LookupAccounts(ctx, nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty trusted lookup: %+v, %v", empty, err)
	}

	var redacted struct{ Accounts []map[string]json.RawMessage }
	roomTestRequest(t, ctx, entry, http.MethodPost, path, moderator.AccessToken, string(encoded), 200, &redacted)
	if len(redacted.Accounts) != 2 {
		t.Fatalf("moderator account aliases did not deduplicate: %v", redacted.Accounts)
	}
	for _, object := range redacted.Accounts {
		for _, field := range []string{"email", "email_verified", "username", "acl_template", "password", "password_hash", "guest_key_hash"} {
			if _, found := object[field]; found {
				t.Fatalf("private field %s reached moderation projection", field)
			}
		}
	}
	var private struct{ Accounts []AccountDetails }
	roomTestRequest(t, ctx, worker, http.MethodPost, path, operator.AccessToken, string(encoded), 200, &private)
	if len(private.Accounts) != 2 || private.Accounts[0].ID != second.ID || private.Accounts[0].Username != second.Username ||
		private.Accounts[1].ID != first.ID || private.Accounts[1].Username != first.Username {
		t.Fatalf("authorized batch order or identity differs: %+v", private.Accounts)
	}

	// Both statuses become visible together at the commit boundary, on a
	// different database connection and a different HTTP host.
	tx, err := entryStore.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET banned_until = statement_timestamp() + INTERVAL '10 minutes'
		WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET deletion_requested_at = statement_timestamp()
		WHERE id = $1`, second.ID); err != nil {
		t.Fatal(err)
	}
	before, err := workerStore.LookupAccounts(ctx, ids)
	if err != nil || len(before) != 2 || before[1].BannedUntil != nil {
		t.Fatalf("lookup observed an uncommitted account change: %+v, %v", before, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, path, operator.AccessToken, string(encoded), 200, &private)
	after, err := entryStore.LookupAccounts(ctx, ids)
	if err != nil || len(after) != 1 || len(private.Accounts) != 1 || after[0].ID != first.ID ||
		after[0].BannedUntil == nil || private.Accounts[0].BannedUntil == nil {
		t.Fatalf("private projection retained a deleting account or lost the ban: %+v / %+v (%v)", after, private.Accounts, err)
	}
	var publiclyVisible []PublicAccount
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/social/accounts/lookup", first.AccessToken, string(encoded), 401, nil)
	viewer := roomTestSession(t, ctx, workerStore, Player, "game")
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/social/accounts/lookup", viewer.AccessToken, string(encoded), 200, &publiclyVisible)
	if len(publiclyVisible) != 0 {
		t.Fatalf("public projection revealed unavailable accounts: %+v", publiclyVisible)
	}
	raw, err := json.Marshal(private)
	if err != nil || slices.ContainsFunc([]string{"password_hash", "guest_key_hash", "access_token", "refresh_token"}, func(field string) bool {
		return strings.Contains(string(raw), field)
	}) {
		t.Fatalf("lookup projection included credentials: %v", err)
	}
}
