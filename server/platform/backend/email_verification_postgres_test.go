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

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresEmailVerificationAcrossHosts(t *testing.T) {
	entryStore, peerStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	type capturedMail struct{ email, code string }
	outbox := make(chan capturedMail, 4)
	send := func(ctx context.Context, email, code string) error {
		select {
		case outbox <- capturedMail{email, code}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	entry := newEmailProofHost(t, ctx, entryStore, send)
	peer := newEmailProofHost(t, ctx, peerStore, send)
	disabled := newEmailProofHost(t, ctx, peerStore, nil)
	owner := roomTestSession(t, ctx, entryStore, Player, "game")
	other := roomTestSession(t, ctx, entryStore, Player, "game")
	operator := roomTestSession(t, ctx, entryStore, Admin, "operator")

	const requestPath = emailVerificationPath + "/requests"
	roomTestRequest(t, ctx, entry, http.MethodGet, emailVerificationPath, "", "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, emailVerificationPath, operator.AccessToken, "", http.StatusForbidden, nil)
	read := func(host *httptest.Server, player Session) emailVerificationView {
		t.Helper()
		var status emailVerificationView
		roomTestRequest(t, ctx, host, http.MethodGet, emailVerificationPath, player.AccessToken, "", http.StatusOK, &status)
		return status
	}
	if actual := read(entry, owner); !actual.Available || actual.Verified || actual.VerifiedAt != nil {
		t.Fatalf("new account started with an unexpected verification state: %+v", actual)
	}
	if actual := read(disabled, owner); actual.Available || actual.Verified {
		t.Fatalf("a host without a sender reported mail availability: %+v", actual)
	}
	var unavailable struct{ Code string }
	roomTestRequest(t, ctx, disabled, http.MethodPost, requestPath, owner.AccessToken, "", http.StatusServiceUnavailable, &unavailable)
	if unavailable.Code != "email_verification_unavailable" {
		t.Fatalf("unexpected unavailable error: %s", unavailable.Code)
	}

	request := func(host *httptest.Server, email string) string {
		t.Helper()
		roomTestRequest(t, ctx, host, http.MethodPost, requestPath, owner.AccessToken, "", http.StatusNoContent, nil)
		select {
		case mail := <-outbox:
			if _, valid := tokenHash(mail.code); mail.email != email || !valid {
				t.Fatal("fixture delivery used the wrong destination or code format")
			}
			return mail.code
		case <-ctx.Done():
			t.Fatal("fixture did not receive email verification")
			return ""
		}
	}
	confirm := func(host *httptest.Server, player Session, code string, accepted bool) {
		t.Helper()
		body, err := json.Marshal(map[string]string{"code": code})
		if err != nil {
			t.Fatal(err)
		}
		if accepted {
			roomTestRequest(t, ctx, host, http.MethodPost, emailVerificationPath, player.AccessToken, string(body), http.StatusNoContent, nil)
			return
		}
		var response struct{ Code string }
		roomTestRequest(t, ctx, host, http.MethodPost, emailVerificationPath, player.AccessToken, string(body), http.StatusBadRequest, &response)
		if response.Code != "invalid_email_verification_code" {
			t.Fatalf("a rejected code exposed a different reason: %s", response.Code)
		}
	}
	first := request(entry, owner.Email)
	if code, err := identity.StartEmailVerification(ctx, peerStore.db, owner.ID, owner.Email); err != nil || code != "" {
		t.Fatalf("a second host bypassed the resend cooldown: %v", err)
	}
	confirm(peer, owner, "not-a-code", false)
	confirm(peer, other, first, false)
	if _, err := entryStore.db.ExecContext(ctx, `UPDATE account_email_verifications SET
		created_at = statement_timestamp() - INTERVAL '2 minutes' WHERE account_id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	replaced := request(peer, owner.Email)
	confirm(entry, owner, first, false)
	if _, err := peerStore.db.ExecContext(ctx, `UPDATE account_email_verifications SET expires_at = statement_timestamp() - INTERVAL '1 second'
		WHERE account_id = $1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	confirm(entry, owner, replaced, false)
	if err := identity.PruneExpiredEmailVerifications(ctx, peerStore.db); err != nil {
		t.Fatal(err)
	}
	final := request(entry, owner.Email)
	confirm(disabled, owner, final, true) // An issued grant can be accepted without local mail delivery.
	verified := read(peer, owner)
	confirm(peer, owner, final, true)
	afterReplay := read(disabled, owner)
	if !verified.Verified || verified.VerifiedAt == nil || !afterReplay.Verified || afterReplay.Available || afterReplay.VerifiedAt == nil ||
		!verified.VerifiedAt.Equal(*afterReplay.VerifiedAt) || read(peer, other).Verified {
		t.Fatal("verification failed to stay scoped, durable, or idempotent across hosts")
	}
	moderator := roomTestSession(t, ctx, peerStore, Moderator, "operator")
	profilePath := "/v1/admin/accounts/" + owner.ID
	var full, limited operatorAccountProfile
	roomTestRequest(t, ctx, disabled, http.MethodGet, profilePath, operator.AccessToken, "", http.StatusOK, &full)
	roomTestRequest(t, ctx, peer, http.MethodGet, profilePath, moderator.AccessToken, "", http.StatusOK, &limited)
	if full.Account.Email != owner.Email || full.Account.EmailVerified == nil || !*full.Account.EmailVerified ||
		limited.Account.Email != "" || limited.Account.EmailVerified != nil {
		t.Fatal("operator profile exposed or hid verification outside the account identity permission")
	}
	if code, err := identity.StartEmailVerification(ctx, peerStore.db, owner.ID, owner.Email); err != nil || code != "" {
		t.Fatalf("a verified address triggered another code: %v", err)
	}

	setEmail := func(email string) {
		t.Helper()
		if _, err := peerStore.db.ExecContext(ctx, `UPDATE accounts SET email = $1 WHERE id = $2`, email, owner.ID); err != nil {
			t.Fatal(err)
		}
	}
	newEmail := strings.ToLower(rand.Text()) + "@example.test"
	setEmail(newEmail)
	if actual := read(peer, owner); actual.Verified || actual.VerifiedAt != nil {
		t.Fatal("a new address inherited verification from the old address")
	}
	confirm(peer, owner, final, false)
	newCode := request(peer, newEmail)
	setEmail(owner.Email)
	setEmail(newEmail)
	confirm(disabled, owner, newCode, false)
	if read(entry, owner).Verified {
		t.Fatal("changing an address back accepted an old proof")
	}
}

func TestPostgresEmailVerificationEnqueueUsesAuthRequestBudget(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	owner := roomTestSession(t, ctx, store, Player, "game")
	started := make(chan struct{}, 1)
	host := newEmailProofHost(t, ctx, store, func(ctx context.Context, _, _ string) error {
		started <- struct{}{}
		<-ctx.Done()
		return nil
	})
	const requestPath = emailVerificationPath + "/requests"
	roomTestRequest(t, ctx, host, http.MethodPost, requestPath, owner.AccessToken, "", http.StatusNoContent, nil)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("delivery worker did not start")
	}
	for range 29 {
		roomTestRequest(t, ctx, host, http.MethodPost, requestPath, owner.AccessToken, "", http.StatusNoContent, nil)
	}
	roomTestRequest(t, ctx, host, http.MethodPost, requestPath, owner.AccessToken, "", http.StatusTooManyRequests, nil)
}

func newEmailProofHost(t *testing.T, ctx context.Context, store *Store, sender EmailVerificationSender) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://" + server.Listener.Addr().String(), UDP: "127.0.0.1:7000"}, []Mode{
		useMatchPolicy("email-proof", MatchPolicy{}),
	})
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI(store, rooms, APIOptions{VerifyEmail: sender, Templates: []CharacterTemplate{
		{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if sender != nil {
		worker, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			api.RunAuthMaintenance(worker)
		}()
		t.Cleanup(func() {
			stop()
			<-done
		})
	}
	server.Config.Handler = api
	server.Start()
	return server
}
