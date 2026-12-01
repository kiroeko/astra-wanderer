package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestOperatorFactorReference(t *testing.T) {
	seed := []byte("12345678901234567890")
	now := time.Unix(59, 0)
	if counter, ok := acceptedCounter(seed, "287082", now, -1); !ok || counter != 1 {
		t.Fatalf("RFC 6238 vector = %d, %t", counter, ok)
	}
	if _, ok := acceptedCounter(seed, "287082", now, 1); ok {
		t.Fatal("consumed counter accepted")
	}
}

func operatorTestHost(t *testing.T, db *Store, mfa *OperatorMFA, platforms ...PlatformConfig) *httptest.Server {
	t.Helper()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { network.Close() })
	rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://127.0.0.1:8081", UDP: "127.0.0.1:7777"}, []Mode{
		{Key: "test", Options: netcode.RoomOptions{NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
			Config: netcode.DefaultRoomConfig()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI(db, rooms, APIOptions{OperatorMFA: mfa, Platforms: platforms,
		Templates: []CharacterTemplate{{Key: "test", Name: "Test", Initial: []byte(`{}`)}}})
	if err != nil {
		t.Fatal(err)
	}
	prepareTestPersistence(t, api)
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	return server
}

func TestPostgresOperatorFactorAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peer, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	var key [32]byte
	rand.Read(key[:])
	configured, err := NewOperatorMFA(key[:])
	if err != nil {
		t.Fatal(err)
	}
	first, second, disabled := operatorTestHost(t, store, configured), operatorTestHost(t, peer, configured), operatorTestHost(t, peer, nil)
	username, password := strings.ToLower(rand.Text()), rand.Text()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Operator factor fixture", Password: password}, Operator)
	if err != nil {
		t.Fatal(err)
	}
	call := func(host *httptest.Server, path string, values map[string]string, status int, result any) {
		t.Helper()
		raw, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		roomTestRequest(t, ctx, host, http.MethodPost, path, "", string(raw), status, result)
	}
	const login, enroll = "/v1/admin/sessions", "/v1/admin/mfa/enrollment"
	passwordBody := map[string]string{"identifier": username, "password": password}
	var old Session
	call(first, login, passwordBody, 201, &old)
	var previous, enrollment operatorEnrollment
	call(first, enroll, passwordBody, 200, &previous)
	call(second, enroll, passwordBody, 200, &enrollment)
	call(first, enroll+"/confirm", map[string]string{"challenge": previous.Challenge, "code": "000000"}, 401, nil)

	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(enrollment.Secret)
	if err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := store.DB().QueryRowContext(ctx, "SELECT statement_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	counter := now.Unix() / 30
	pin := operatorCode(seed, counter)
	input := map[string]string{"challenge": enrollment.Challenge, "code": pin}
	var result operatorEnrollmentResult
	call(first, enroll+"/confirm", input, 200, &result)
	if len(result.RecoveryCodes) != 8 || result.Session.AccessToken == "" {
		t.Fatal("missing recovery material")
	}
	call(second, enroll+"/confirm", input, 401, nil)
	call(second, login, passwordBody, 401, nil)
	call(disabled, login, passwordBody, 503, nil)
	if _, err := peer.Authenticate(ctx, old.AccessToken); err != ErrUnauthorized {
		t.Fatal("password-only operator session survived enrollment")
	}
	var storedSeed []byte
	if err := store.DB().QueryRowContext(ctx, "SELECT seed FROM operator_factors WHERE account_id = $1", account.ID).Scan(&storedSeed); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(seed, storedSeed) || bytes.Contains(storedSeed, seed) {
		t.Fatal("operator factor seed was stored unsealed")
	}
	call(second, login, map[string]string{"identifier": username, "password": password, "code": pin}, 401, nil)
	// Both hosts try to consume the same code. Only the transaction that
	// deletes the recovery hash can issue a session.
	body, _ := json.Marshal(map[string]string{"identifier": username, "password": password, "code": result.RecoveryCodes[0]})
	codes := make(chan int, 2)
	var wg sync.WaitGroup
	for _, host := range []*httptest.Server{first, second} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := host.Client().Post(host.URL+login, "application/json", bytes.NewReader(body))
			if err != nil {
				codes <- 0
				return
			}
			defer res.Body.Close()
			codes <- res.StatusCode
		}()
	}
	wg.Wait()
	a, b := <-codes, <-codes
	if a != 201 && b != 201 || a != 401 && b != 401 {
		t.Fatalf("concurrent recovery consumption returned %d and %d", a, b)
	}
	bad := map[string]string{"identifier": username, "password": password, "code": "invalid"}
	for range operatorCodeAttempts - 1 {
		call(first, login, bad, 401, nil)
	}
	call(second, login, bad, 429, nil)

	adminUsername, adminPassword := strings.ToLower(rand.Text()), rand.Text()
	adminAccount, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: adminUsername, DisplayName: "Factor admin", Password: adminPassword}, Admin)
	if err != nil {
		t.Fatal(err)
	}
	var admin Session
	call(second, login, map[string]string{"identifier": adminUsername, "password": adminPassword}, 201, &admin)
	policyPath := "/v1/admin/accounts/" + account.ID + "/mfa"
	var policy operatorFactorPolicy
	roomTestRequest(t, ctx, second, http.MethodPatch, policyPath, admin.AccessToken, `{"required":true}`, 200, &policy)
	if !policy.Required || !policy.Enabled {
		t.Fatalf("required enrollment must preserve existing factor: %+v", policy)
	}
	if _, err := peer.Authenticate(ctx, result.Session.AccessToken); err != ErrUnauthorized {
		t.Fatal("operator session survived policy change")
	}
	roomTestRequest(t, ctx, first, http.MethodDelete, policyPath, admin.AccessToken, "", 200, &policy)
	if !policy.Required || policy.Enabled {
		t.Fatalf("reset must require enrollment: %+v", policy)
	}
	call(second, login, passwordBody, 403, nil)
	call(disabled, login, passwordBody, 503, nil)
	call(second, login, map[string]string{"identifier": username, "password": password, "code": result.RecoveryCodes[1]}, 403, nil)
	roomTestRequest(t, ctx, first, http.MethodDelete, "/v1/admin/accounts/"+adminAccount.ID+"/mfa",
		admin.AccessToken, "", 403, nil)
	var replacement operatorEnrollment
	call(second, enroll, passwordBody, 200, &replacement)
	if replacement.Secret == enrollment.Secret {
		t.Fatal("reset reused the old authenticator secret")
	}
}
