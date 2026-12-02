//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresCommandProvisioning(t *testing.T) {
	dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("use server/scripts/test_postgresql.py for an isolated PostgreSQL instance")
	}
	t.Setenv("ASTRA_POSTGRES_DSN", "unused-old-connection")
	t.Setenv("ASTRA_ADMIN_PASSWORD", "unused-old-secret")
	primary := backend.AdministratorDefinition{Username: "ops-" + strings.ToLower(rand.Text()),
		DisplayName: "Developer fixture", Password: rand.Text(), Email: strings.ToLower(rand.Text()) + "@example.test"}
	secondary := backend.AdministratorDefinition{Username: "ops-" + strings.ToLower(rand.Text()),
		DisplayName: "Second fixture", Password: rand.Text()}
	config, err := json.Marshal(map[string]any{
		"format_version": 1,
		"database": map[string]any{"dsn": dsn, "pool": map[string]any{
			"max_open_connections": 6, "max_idle_connections": 2, "max_idle_time": "45s", "max_lifetime": "10m",
		}},
		"administrators": []backend.AdministratorDefinition{primary, secondary},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := writeServeConfig(t, string(config))
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, nil))
	for range 2 {
		if err := run([]string{"init-db", "-config", path}, logger); err != nil {
			t.Fatalf("init-db command: %v", err)
		}
	}
	settings, err := loadServeSettings([]string{"-config", path})
	if err != nil {
		t.Fatal(err)
	}
	store, err := settings.Database.openStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	checkDatabasePoolLimit(t, store.DB())
	if err := store.CheckSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := game.CheckSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{
		Templates: []backend.CharacterTemplate{{Key: "idle", Name: "Idle", Initial: json.RawMessage(`{}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	login := func(identifier, password string, want int) backend.Session {
		t.Helper()
		body, err := json.Marshal(map[string]string{"identifier": identifier, "password": password})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/admin/sessions", bytes.NewReader(body))
		response := httptest.NewRecorder()
		api.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("operator login returned %d (want %d)", response.Code, want)
		}
		var session backend.Session
		if want == http.StatusCreated {
			if err := json.Unmarshal(response.Body.Bytes(), &session); err != nil {
				t.Fatal(err)
			}
		}
		return session
	}
	if err := checkConfig([]string{"-config", path}, &output); err != nil {
		t.Fatal(err)
	}
	login(primary.Username, primary.Password, http.StatusUnauthorized)
	login(secondary.Username, secondary.Password, http.StatusUnauthorized)
	provision := func() {
		t.Helper()
		if err := run([]string{"provision-admin", "-config", path}, logger); err != nil {
			t.Fatalf("provision-admin command: %v", err)
		}
	}
	provision()
	withEmail := login(primary.Username, primary.Password, http.StatusCreated)
	withoutEmail := login(secondary.Username, secondary.Password, http.StatusCreated)
	if withEmail.Role != backend.Admin || withoutEmail.Role != backend.Admin || withEmail.ID == withoutEmail.ID || withoutEmail.Email != "" {
		t.Fatal("JSON did not create two separate administrators")
	}
	reportRequest := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/admin/host/config", nil)
	reportRequest.Header.Set("Authorization", "Bearer "+withEmail.AccessToken)
	report := httptest.NewRecorder()
	api.ServeHTTP(report, reportRequest)
	var pool struct {
		MaxOpenConnections int    `json:"database_max_connections"`
		MaxIdleConnections int    `json:"database_max_idle_connections"`
		MaxIdleTime        string `json:"database_max_idle_time"`
		MaxLifetime        string `json:"database_max_lifetime"`
	}
	if err := json.Unmarshal(report.Body.Bytes(), &pool); err != nil || report.Code != http.StatusOK ||
		pool.MaxOpenConnections != 6 || pool.MaxIdleConnections != 2 || pool.MaxIdleTime != "45s" || pool.MaxLifetime != "10m0s" {
		t.Fatalf("incorrect effective host pool: HTTP %d, %+v (%v)", report.Code, pool, err)
	}
	provision()
	login(primary.Email, primary.Password, http.StatusUnauthorized)
	if again := login(primary.Username, primary.Password, http.StatusCreated); again.ID != withEmail.ID {
		t.Fatal("provisioning retry changed the account or its configured username login")
	}
	for _, secret := range []string{dsn, primary.Username, primary.Password, primary.Email, secondary.Username, secondary.Password} {
		if bytes.Contains(output.Bytes(), []byte(secret)) {
			t.Fatal("command emitted private administrator settings or database credentials")
		}
	}
}

func checkDatabasePoolLimit(t *testing.T, pool *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var held []*sql.Conn
	for range 6 {
		connection, err := pool.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer connection.Close()
		held = append(held, connection)
	}
	blocked, finish := context.WithTimeout(ctx, 75*time.Millisecond)
	err := pool.PingContext(blocked)
	finish()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("seventh connection should wait for the pool: %v", err)
	}
	stats := pool.Stats()
	if stats.MaxOpenConnections != 6 || stats.InUse != 6 || stats.WaitCount == 0 {
		t.Fatalf("incorrect saturated pool: %+v", stats)
	}
	for _, connection := range held {
		if err := connection.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if stats := pool.Stats(); stats.OpenConnections != 2 || stats.Idle != 2 || stats.MaxIdleClosed != 4 {
		t.Fatalf("incorrect pool after returning all connections: %+v", stats)
	}
}
