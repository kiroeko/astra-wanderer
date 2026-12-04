package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPostgresOperatorAccountDeletionAcrossHosts(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	entrance := guestTestHost(t, left, enableGuestFixture)
	worker := guestTestHost(t, right, enableGuestFixture)
	admin := roomTestSession(t, ctx, left, Admin, "operator")
	moderator := roomTestSession(t, ctx, left, Moderator, "operator")
	key := guestTestKey()
	owner := startGuestFixture(t, ctx, entrance, key, "Departing account")
	otherSession := startGuestFixture(t, ctx, worker, key, "")
	character, err := left.CreateCharacter(ctx, owner.ID, "Departing character", "guest-fixture", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	peerKey := guestTestKey()
	peer := startGuestFixture(t, ctx, worker, peerKey, "Remaining account")
	const path = "/v1/admin/accounts/"
	const reason = "approved support case"
	requestKey := rand.Text()

	remove := func(host *httptest.Server, token, target, confirmation, idempotency, explanation string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"confirm_account_id": confirmation, "reason": explanation})
		r := httptest.NewRequestWithContext(ctx, http.MethodDelete, path+target, strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", idempotency)
		response := httptest.NewRecorder()
		host.Config.Handler.ServeHTTP(response, r)
		return response
	}
	type outcome struct {
		AccountDeletionStatus
		Receipt string
	}
	expect := func(response *httptest.ResponseRecorder, want int) outcome {
		t.Helper()
		if response.Code != want {
			t.Fatalf("account deletion returned HTTP %d, want %d: %s", response.Code, want, response.Body)
		}
		var status outcome
		if want == http.StatusAccepted {
			raw := response.Body.Bytes()
			if err := json.Unmarshal(raw, &status); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "deletion_key") || status.RequestedAt.IsZero() {
				t.Fatalf("invalid deletion receipt: %s", raw)
			}
		}
		return status
	}
	expect(remove(entrance, owner.AccessToken, owner.ID, owner.ID, requestKey, reason), http.StatusForbidden)
	expect(remove(worker, moderator.AccessToken, owner.ID, owner.ID, requestKey, reason), http.StatusForbidden)
	expect(remove(entrance, admin.AccessToken, owner.ID, peer.ID, requestKey, reason), http.StatusBadRequest)
	expect(remove(entrance, admin.AccessToken, owner.ID, owner.ID, "", reason), http.StatusBadRequest)
	expect(remove(worker, admin.AccessToken, owner.ID, owner.ID, requestKey, " "), http.StatusBadRequest)
	expect(remove(worker, admin.AccessToken, admin.ID, admin.ID, requestKey, reason), http.StatusForbidden)
	expect(remove(worker, admin.AccessToken, moderator.ID, moderator.ID, requestKey, reason), http.StatusForbidden)
	unknown := rand.Text()
	expect(remove(worker, admin.AccessToken, unknown, unknown, requestKey, reason), http.StatusNotFound)
	receiptPath := path + owner.ID + "/deletion"
	guestTestRequest(t, ctx, worker, http.MethodGet, receiptPath, admin.AccessToken, nil, http.StatusNotFound, nil)
	guestTestRequest(t, ctx, worker, http.MethodGet, "/v1/accounts/me", otherSession.AccessToken, nil, http.StatusOK, nil)

	results := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for _, host := range []*httptest.Server{entrance, worker} {
		go func() {
			<-start
			results <- remove(host, admin.AccessToken, owner.ID, owner.ID, requestKey, " "+reason+" ")
		}()
	}
	close(start)
	first := expect(<-results, http.StatusAccepted)
	duplicate := expect(<-results, http.StatusAccepted)
	if first.State != "pending" || first.CompletedAt != nil || !first.RequestedAt.Equal(duplicate.RequestedAt) {
		t.Fatalf("concurrent submitted receipts: first %+v duplicate %+v", first, duplicate)
	}
	guestTestRequest(t, ctx, worker, http.MethodGet, receiptPath, moderator.AccessToken, nil, http.StatusForbidden, nil)
	guestTestRequest(t, ctx, worker, http.MethodGet, "/v1/accounts/me", otherSession.AccessToken, nil, http.StatusUnauthorized, nil)
	guestTestRequest(t, ctx, entrance, http.MethodPost, "/v1/sessions/refresh", "", map[string]string{
		"refresh_token": owner.RefreshToken,
	}, http.StatusUnauthorized, nil)
	guestTestRequest(t, ctx, worker, http.MethodPost, guestFixtureLogin, "", map[string]string{
		"guest_key": key,
	}, http.StatusUnauthorized, nil)

	var pending AccountDeletionStatus
	guestTestRequest(t, ctx, worker, http.MethodGet, receiptPath, admin.AccessToken, nil, http.StatusOK, &pending)
	if pending.State != "pending" || !pending.RequestedAt.Equal(first.RequestedAt) {
		t.Fatalf("pending receipt on second host: %+v", pending)
	}
	if first.Receipt == "" || first.Receipt != duplicate.Receipt {
		t.Fatalf("opaque receipt differs across hosts: %+v, %+v", first, duplicate)
	}
	if err := worker.Config.Handler.(*API).deletions.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	var complete AccountDeletionStatus
	guestTestRequest(t, ctx, entrance, http.MethodGet, receiptPath, admin.AccessToken, nil, http.StatusNotFound, nil)
	receiptPath = "/v1/admin/account-deletions/" + first.Receipt
	guestTestRequest(t, ctx, entrance, http.MethodGet, receiptPath, admin.AccessToken, nil, http.StatusOK, &complete)
	if complete.State != "complete" || complete.CompletedAt == nil || complete.CompletedAt.Before(first.RequestedAt) {
		t.Fatalf("completed receipt: %+v", complete)
	}
	retry := expect(remove(worker, admin.AccessToken, owner.ID, owner.ID, requestKey, reason), http.StatusAccepted)
	if retry.State != "complete" || retry.CompletedAt == nil || !retry.CompletedAt.Equal(*complete.CompletedAt) {
		t.Fatalf("idempotent retry after purge: %+v", retry)
	}
	expect(remove(worker, admin.AccessToken, owner.ID, owner.ID, requestKey, "other reason"), http.StatusConflict)
	guestTestRequest(t, ctx, worker, http.MethodGet, "/v1/accounts/me", peer.AccessToken, nil, http.StatusOK, nil)

	var accounts, characters, audits, linkedReceipts int
	err = right.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM accounts WHERE id = $1),
		(SELECT count(*) FROM characters WHERE id = $2), COUNT(*),
		(SELECT count(*) FROM account_deletions WHERE account_id = $1) FROM audit_log
		WHERE actor_id = $3 AND action = $4 AND target = $1`, owner.ID, character.ID, admin.ID, deletePlayerAccountAction).
		Scan(&accounts, &characters, &audits, &linkedReceipts)
	if err != nil || accounts != 0 || characters != 0 || audits != 0 || linkedReceipts != 0 {
		t.Fatalf("retained personal records: accounts %d, characters %d, audits %d, linked receipts %d (%v)",
			accounts, characters, audits, linkedReceipts, err)
	}

	execAccountPurgeFixture(t, right, `UPDATE account_deletions SET completed_at =
		statement_timestamp() - INTERVAL '30 days 1 second' WHERE operator_receipt = $1`, first.Receipt)
	guestTestRequest(t, ctx, worker, http.MethodGet, receiptPath, admin.AccessToken, nil, http.StatusNotFound, nil)

	selfReceipt := guestTestKey()
	guestTestRequest(t, ctx, worker, http.MethodDelete, "/v1/accounts/me", peer.AccessToken, map[string]string{
		"confirm_account_id": peer.ID, "guest_key": peerKey, "deletion_key": selfReceipt,
	}, http.StatusAccepted, nil)
	status := expect(remove(worker, admin.AccessToken, peer.ID, peer.ID, rand.Text(), reason), http.StatusAccepted)
	if status.State != "pending" || time.Until(status.PurgeAfter) > time.Minute {
		t.Fatalf("operator did not expedite the cooldown: %+v", status)
	}
	guestTestRequest(t, ctx, worker, http.MethodPost, "/v1/account-deletions/current/cancel", selfReceipt,
		map[string]string{"guest_key": peerKey}, http.StatusConflict, nil)
	if err := worker.Config.Handler.(*API).deletions.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
}
