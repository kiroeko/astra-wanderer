//go:build windows && amd64

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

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
		"database":       map[string]string{"dsn": dsn},
		"administrators": []backend.AdministratorDefinition{primary, secondary},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := writeServeConfig(t, string(config))
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, nil))
	for range 2 {
		if err := run([]string{"migrate", "-config", path}, logger); err != nil {
			t.Fatalf("migrate command: %v", err)
		}
	}
	store, err := backend.OpenPostgreSQL(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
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
	provision()
	if again := login(primary.Email, primary.Password, http.StatusCreated); again.ID != withEmail.ID {
		t.Fatal("provisioning retry changed the account or its configured email login")
	}
	for _, secret := range []string{dsn, primary.Username, primary.Password, primary.Email, secondary.Username, secondary.Password} {
		if bytes.Contains(output.Bytes(), []byte(secret)) {
			t.Fatal("command emitted private administrator settings or database credentials")
		}
	}
}
