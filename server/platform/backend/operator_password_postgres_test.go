package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresOperatorPasswordPolicyAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	peer, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	var key [32]byte
	rand.Read(key[:])
	mfa, err := NewOperatorMFA(key[:])
	if err != nil {
		t.Fatal(err)
	}
	first, second := operatorTestHost(t, store, mfa), operatorTestHost(t, peer, mfa)
	create := func(role Role) (Account, string) {
		t.Helper()
		password := rand.Text()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Password policy test", Password: password}, role)
		if err != nil {
			t.Fatal(err)
		}
		return account, password
	}
	target, oldPassword := create(Operator)
	admin, adminPassword := create(Admin)
	adminPlayerScope, err := store.Login(ctx, admin.Username, adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	request := func(host *httptest.Server, path, token string, input any, status int, out any) {
		t.Helper()
		var payload []byte
		if input != nil {
			payload, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		roomTestRequest(t, ctx, host, http.MethodPost, path, token, string(payload), status, out)
	}
	credentials := func(identifier, password string) map[string]string {
		return map[string]string{"identifier": identifier, "password": password}
	}
	const login, enroll = "/v1/admin/sessions", "/v1/admin/mfa/enrollment"
	oldCredentials := credentials(target.Username, oldPassword)
	badCredentials := credentials(strings.ToUpper(target.Username), "wrong")
	var oldOperator, adminSession, gameSession Session
	request(first, login, "", oldCredentials, 201, &oldOperator)
	request(second, login, "", credentials(admin.Username, adminPassword), 201, &adminSession)
	for range 4 {
		request(first, login, "", badCredentials, 401, nil)
	}
	request(second, enroll, "", badCredentials, 401, nil)
	request(second, login, "", oldCredentials, 429, nil)
	request(first, enroll, "", oldCredentials, 429, nil)
	request(second, login, "", badCredentials, 401, nil)
	request(second, "/v1/sessions", "", map[string]string{"username": target.Username, "password": oldPassword}, 201, &gameSession)
	if _, err := peer.Authenticate(ctx, oldOperator.AccessToken); err != nil {
		t.Fatal("failed sign-in revoked an existing operator session", err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE accounts SET operator_password_lock = statement_timestamp(),
		operator_password_window = statement_timestamp() WHERE id = $1`, target.ID); err != nil {
		t.Fatal(err)
	}
	request(first, login, "", oldCredentials, 201, &oldOperator)
	var failures int
	if err := peer.DB().QueryRowContext(ctx, "SELECT operator_password_failures FROM accounts WHERE id = $1", target.ID).Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("successful login did not clear failures: %d, %v", failures, err)
	}
	var enrollment operatorEnrollment
	request(first, enroll, "", oldCredentials, 200, &enrollment)

	issue := "/v1/admin/accounts/" + target.ID + "/password-reset"
	request(first, issue, adminPlayerScope.AccessToken, nil, 403, nil)
	request(second, issue, oldOperator.AccessToken, nil, 403, nil)
	request(first, "/v1/admin/accounts/"+admin.ID+"/password-reset", adminSession.AccessToken, nil, 403, nil)
	var replaced, expired, grant identity.OperatorPasswordReset
	request(first, issue, adminSession.AccessToken, nil, 200, &replaced)
	request(second, issue, adminSession.AccessToken, nil, 200, &expired)
	if _, err := peer.Authenticate(ctx, oldOperator.AccessToken); err != ErrUnauthorized {
		t.Fatal("operator session survived reset issue", err)
	}
	if _, err := peer.Authenticate(ctx, gameSession.AccessToken); err != nil {
		t.Fatal("reset issue revoked the game session prematurely", err)
	}
	request(second, login, "", oldCredentials, 403, nil)
	request(second, enroll, "", oldCredentials, 403, nil)
	request(second, enroll+"/confirm", "", map[string]string{"challenge": enrollment.Challenge, "code": "000000"}, 401, nil)
	if _, err := store.DB().ExecContext(ctx, "UPDATE operator_password_resets SET expires_at = statement_timestamp() WHERE account_id = $1", target.ID); err != nil {
		t.Fatal(err)
	}
	const redeem = "/v1/admin/password-reset"
	newPassword := rand.Text()
	redemption := func(code string) map[string]string { return map[string]string{"code": code, "password": newPassword} }
	request(first, redeem, "", redemption(replaced.Code), 400, nil)
	request(first, redeem, "", redemption(expired.Code), 400, nil)
	request(first, issue, adminSession.AccessToken, nil, 200, &grant)
	var stored []byte
	if err := peer.DB().QueryRowContext(ctx, "SELECT token_hash FROM operator_password_resets WHERE account_id = $1", target.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	hash, _ := tokenHash(grant.Code)
	if !bytes.Equal(stored, hash[:]) {
		t.Fatal("issued password reset grant did not store only its digest")
	}
	auditFailed := errors.New("test audit failed")
	err = identity.RedeemOperatorPasswordReset(ctx, peer.db, peer.passwords, grant.Code, newPassword,
		func(_ context.Context, _ *sql.Tx, account string) error {
			if account != target.ID {
				t.Errorf("credential callback was for %s, want %s", account, target.ID)
			}
			return auditFailed
		})
	if !errors.Is(err, auditFailed) {
		t.Fatalf("failed audit did not abort password reset: %v", err)
	}
	if _, err := store.Authenticate(ctx, gameSession.AccessToken); err != nil {
		t.Fatal("the failed audit revoked the game session", err)
	}
	raw, _ := json.Marshal(redemption(grant.Code))
	statuses := make(chan int, 2)
	for _, host := range []*httptest.Server{first, second} {
		go func() {
			res, err := host.Client().Post(host.URL+redeem, "application/json", bytes.NewReader(raw))
			if err != nil {
				statuses <- 0
				return
			}
			res.Body.Close()
			statuses <- res.StatusCode
		}()
	}
	a, b := <-statuses, <-statuses
	if !((a == 204 && b == 400) || (a == 400 && b == 204)) {
		t.Fatalf("concurrent reset redemption statuses %d, %d", a, b)
	}
	if _, err := peer.Authenticate(ctx, gameSession.AccessToken); err != ErrUnauthorized {
		t.Fatal("game session survived replacement of the shared password", err)
	}
	request(second, login, "", oldCredentials, 401, nil)
	request(first, login, "", credentials(target.Username, newPassword), 201, nil)
	var audited int
	err = peer.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target = $1 AND outcome = 'success'
		AND action IN ('issue_operator_password_reset', 'redeem_operator_password_reset')`, target.ID).Scan(&audited)
	if err != nil || audited != 4 {
		t.Fatalf("expected three issues and one redemption in audit, got %d, %v", audited, err)
	}
}
