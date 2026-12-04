package assembly

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func emptyDB(t *testing.T, environment string) (context.Context, *sql.DB) {
	t.Helper()
	dsn := os.Getenv(environment)
	if dsn == "" {
		t.Skipf("set %s to a separate empty test database", environment)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	db, _, err := postgres.Open(ctx, dsn, postgres.DefaultPool())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	checkTables(t, ctx, db)
	return ctx, db
}

func checkTables(t *testing.T, ctx context.Context, db *sql.DB, want ...string) {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname = current_schema() ORDER BY tablename`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("installed tables = %v, want %v", got, want)
	}
}

func installTwice(t *testing.T, ctx context.Context, db *sql.DB, components ...schema.Component) {
	t.Helper()
	for range 2 {
		if err := schema.Install(ctx, db, components...); err != nil {
			t.Fatal(err)
		}
	}
	if err := schema.CheckSelection(ctx, db, components...); err != nil {
		t.Fatal(err)
	}
}

type routes struct {
	mux      *http.ServeMux
	public   httpapi.Public
	player   httpapi.Player
	operator httpapi.Operator
}

func newRoutes(t *testing.T, db *sql.DB, passwords *credentials.Passwords) routes {
	t.Helper()
	mux := http.NewServeMux()
	public := func(pattern string, handle httpapi.Endpoint) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := handle(w, r); err != nil {
				status := responseStatus(err)
				if status == http.StatusInternalServerError {
					t.Errorf("%s: %v", pattern, err)
				}
				httpjson.Write(w, status, nil)
			}
		})
	}
	authenticate := func(r *http.Request) (identity.Identity, error) {
		return httpapi.AuthenticateBearer(r, func(ctx context.Context, token string) (identity.Identity, error) {
			return identity.Authenticate(ctx, db, token)
		})
	}
	player := func(pattern string, handle httpapi.AccountEndpoint) {
		public(pattern, func(w http.ResponseWriter, r *http.Request) error {
			user, err := authenticate(r)
			if err != nil {
				return err
			}
			if user.Scope != "game" {
				return identity.ErrForbidden
			}
			return handle(w, r, user)
		})
	}
	operator := func(pattern, permission string, handle httpapi.AccountEndpoint) {
		public(pattern, func(w http.ResponseWriter, r *http.Request) error {
			user, err := authenticate(r)
			if err != nil {
				return err
			}
			if err := staff.Authorize(r.Context(), db, user, permission); err != nil {
				return err
			}
			return handle(w, r, user)
		})
	}
	err := sessions.RegisterPassword(public, player, sessions.PasswordUseCases{
		Create: func(ctx context.Context, input identity.PasswordRegistration) (identity.Account, error) {
			return identity.CreatePasswordAccount(ctx, db, passwords, input, identity.Player)
		},
		Login: func(ctx context.Context, username, password string) (identity.Session, error) {
			return identity.LoginGamePassword(ctx, db, passwords, username, password)
		},
		Refresh: func(ctx context.Context, token string) (identity.Session, error) {
			return identity.Refresh(ctx, db, token)
		},
		Logout: func(ctx context.Context, user identity.Identity) error {
			return identity.Logout(ctx, db, user)
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return routes{mux, public, player, operator}
}

func responseStatus(err error) int {
	switch {
	case errors.Is(err, httpjson.ErrInvalid), errors.Is(err, postgres.ErrInvalid), errors.Is(err, identity.ErrInvalidAccount):
		return http.StatusBadRequest
	case errors.Is(err, identity.ErrUnauthorized):
		return http.StatusUnauthorized
	case errors.Is(err, identity.ErrForbidden), errors.Is(err, identity.ErrAccountProofRejected):
		return http.StatusForbidden
	case errors.Is(err, postgres.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, postgres.ErrConflict):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

type testClient struct {
	ctx  context.Context
	host *httptest.Server
}

func newClient(t *testing.T, ctx context.Context, handler http.Handler) testClient {
	t.Helper()
	host := httptest.NewServer(handler)
	t.Cleanup(host.Close)
	return testClient{ctx, host}
}

func (c testClient) request(t *testing.T, method, path, token, body string, want int, out any, requestKey ...string) {
	t.Helper()
	r, err := http.NewRequestWithContext(c.ctx, method, c.host.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if len(requestKey) != 0 {
		r.Header.Set("Idempotency-Key", requestKey[0])
	}
	res, err := c.host.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("%s %s status = %d, want %d (%s)", method, path, res.StatusCode, want, raw)
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

const testPassword = "standalone-test-only-password"

func (c testClient) login(t *testing.T, name string) identity.Session {
	t.Helper()
	username := name
	credentials, err := json.Marshal(identity.PasswordRegistration{Username: username, DisplayName: name, Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	var account identity.Account
	c.request(t, http.MethodPost, "/v1/accounts", "", string(credentials), http.StatusCreated, &account)
	var session identity.Session
	c.request(t, http.MethodPost, "/v1/sessions", "", `{"username":"`+username+`","password":"`+testPassword+`"}`, http.StatusCreated, &session)
	if session.ID != account.ID || session.AccessToken == "" {
		t.Fatal("session does not identify the registered account")
	}
	return session
}

func operatorSession(t *testing.T, ctx context.Context, db *sql.DB, passwords *credentials.Passwords) identity.Session {
	t.Helper()
	const username = "operator"
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, identity.EnsurePasswordAdminTx(ctx, tx, passwords, username, "Operator", testPassword)
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := identity.LoginPasswordOnlyOperator(ctx, db, passwords, username, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func enableDeletion(t *testing.T, app routes, db *sql.DB, passwords *credentials.Passwords, effects deletion.Effects) *deletion.Service {
	t.Helper()
	service := deletion.New(db, passwords, effects)
	if err := sessions.RegisterDeletion(app.public, app.player, service, nil); err != nil {
		t.Fatal(err)
	}
	return service
}

func (c testClient) deleteAccount(t *testing.T, db *sql.DB, service *deletion.Service, account identity.Session) {
	t.Helper()
	key, _ := credentials.NewToken()
	body := `{"confirm_account_id":"` + account.ID + `","deletion_key":"` + key + `","password":"` + testPassword + `"}`
	c.request(t, http.MethodDelete, "/v1/accounts/me", account.AccessToken, body, http.StatusAccepted, nil)
	if _, err := db.ExecContext(c.ctx, `UPDATE account_deletions SET purge_after = statement_timestamp(),
		cancel_until = statement_timestamp() WHERE account_id = $1`, account.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.ProcessNext(c.ctx); err != nil {
		t.Fatal(err)
	}
	var result deletion.Status
	c.request(t, http.MethodGet, "/v1/account-deletions/current", key, "", http.StatusOK, &result)
	if result.State != "complete" || result.CompletedAt == nil {
		t.Fatalf("deletion did not complete: %+v", result)
	}
}

func checkCount(t *testing.T, ctx context.Context, db *sql.DB, want int, query string, args ...any) {
	t.Helper()
	var got int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&got); err != nil || got != want {
		t.Fatalf("count = %d, want %d (%v) for %s", got, want, err, query)
	}
}
