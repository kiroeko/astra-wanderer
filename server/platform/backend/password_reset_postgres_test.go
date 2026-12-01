package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresPasswordRecoveryConsumesCodeAndRevokesSessions(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	peer := testPostgresStore(t)
	const original = "test-account-password"
	const replacement = "replacement-account-password"
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Recoverable", Password: original, Email: strings.ToLower(rand.Text()) + "@example.test"}, Admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Login(ctx, account.Email, original); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("password login accepted a recovery address: %v", err)
	}
	game, err := store.Login(ctx, account.Username, original)
	if err != nil {
		t.Fatal(err)
	}
	if reset, err := identity.StartPasswordReset(ctx, store.db, account.Username); err != nil || reset.Code != "" {
		t.Fatalf("unverified email issued a reset code: %v", err)
	}
	verifyRecoveryEmail(t, ctx, store, game)
	operator, err := store.login(ctx, account.Username, original, "operator")
	if err != nil {
		t.Fatal(err)
	}
	type mail struct{ address, code string }
	outbox := make(chan mail, 2)
	entry := &API{store: store, mux: http.NewServeMux(), logger: slog.Default(), resetRequests: make(chan string, 4)}
	entry.resetSender = func(_ context.Context, address, code string) error {
		outbox <- mail{address, code}
		return nil
	}
	entry.registerPasswordResetRoutes()
	exit := &API{store: peer, mux: http.NewServeMux(), logger: slog.Default()}
	exit.registerPasswordResetRoutes()
	done := make(chan struct{})
	go func() {
		defer close(done)
		entry.RunAuthMaintenance(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	post := func(api *API, suffix string, params map[string]string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(params)
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/accounts/password-reset"+suffix, bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		return response
	}
	requestCode := func() string {
		t.Helper()
		response := post(entry, "/requests", map[string]string{"username": strings.ToUpper(account.Username)})
		if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("the request did not have the generic success response: %d", response.Code)
		}
		select {
		case message := <-outbox:
			if message.address != account.Email || len(message.code) != 43 {
				t.Fatal("delivery did not contain a code for the normalized address")
			}
			return message.code
		case <-ctx.Done():
			t.Fatal("password reset was not delivered to the test inbox")
			return ""
		}
	}
	if response := post(entry, "/requests", map[string]string{"username": rand.Text()}); response.Code != 204 || response.Body.Len() != 0 {
		t.Fatalf("unknown username received a different response: %d", response.Code)
	}
	expired := requestCode()
	if mail, err := identity.StartPasswordReset(ctx, peer.db, account.Username); err != nil || mail.Code != "" {
		t.Fatalf("a second node bypassed the cooldown: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE password_resets SET expires_at = statement_timestamp() - INTERVAL '1 second',
		created_at = statement_timestamp() - INTERVAL '2 minute' WHERE account_id = $1`, account.ID); err != nil {
		t.Fatal(err)
	}
	if code := post(exit, "", map[string]string{"code": expired, "password": replacement}).Code; code != http.StatusBadRequest {
		t.Fatalf("expired reset code returned %d", code)
	}
	code := requestCode()
	payload := map[string]string{"code": code, "password": replacement}
	statuses := make(chan int, 2)
	for _, api := range []*API{entry, exit} {
		go func() { statuses <- post(api, "", payload).Code }()
	}
	a, b := <-statuses, <-statuses
	if min(a, b) != http.StatusNoContent || max(a, b) != http.StatusBadRequest {
		t.Fatalf("expected one successful use of the reset code, got %d and %d", a, b)
	}
	for _, session := range []Session{game, operator} {
		if _, err := peer.Authenticate(ctx, session.AccessToken); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("previous access token was still accepted: %v", err)
		}
		if _, err := peer.Refresh(ctx, session.RefreshToken); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("previous refresh token was still accepted: %v", err)
		}
	}
	if _, err := store.Login(ctx, account.Username, original); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("old password was accepted: %v", err)
	}
	if _, err := peer.login(ctx, account.Username, replacement, "operator"); err != nil {
		t.Fatalf("sign-in with the new password failed: %v", err)
	}
}

func verifyRecoveryEmail(t *testing.T, ctx context.Context, store *Store, session Session) {
	t.Helper()
	code, err := identity.StartEmailVerification(ctx, store.db, session.ID, session.Email)
	if err != nil || code == "" {
		t.Fatalf("request a contact verification code: %v", err)
	}
	if err := identity.ConfirmEmailVerification(ctx, store.db, session.Identity, code); err != nil {
		t.Fatal(err)
	}
}
