//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresSkywayNativeClient(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if client == "" {
		t.Skip("run the PostgreSQL fixture with --client")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	host, _ := startSkywayHost(t, ctx)
	output, err := exec.CommandContext(ctx, "dotnet", client, "skyway", host).CombinedOutput()
	t.Logf("%s", output)
	if err != nil || !strings.Contains(string(output), "SKYWAY_GNS_PASS") {
		t.Fatalf("Skyway C# client: %v", err)
	}
}

func TestPostgresSkywayGodotSceneStreaming(t *testing.T) {
	godot := os.Getenv("ASTRA_TEST_GODOT_EXE")
	if godot == "" {
		t.Skip("set ASTRA_TEST_GODOT_EXE to the Godot .NET console executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 115*time.Second)
	defer cancel()
	admin := backend.AdministratorDefinition{Username: "fixture_" + strings.ToLower(rand.Text()[:16]),
		DisplayName: "Skyway operator", Password: rand.Text()}
	host, work := startSkywayHost(t, ctx, admin)
	var session struct {
		AccessToken string `json:"access_token"`
	}
	code, err := nativeRecoveryHTTP(ctx, host+"/v1/admin/sessions", "",
		map[string]string{"identifier": admin.Username, "password": admin.Password}, &session)
	if err != nil || code != http.StatusCreated || session.AccessToken == "" {
		t.Fatalf("sign in as Skyway operator: HTTP %d, %v", code, err)
	}
	command := exec.CommandContext(ctx, "python", "-B", "-u", "../../scripts/godot_skyway.py", godot, host, work)
	command.Env = append(os.Environ(), "ASTRA_SKYWAY_OPERATOR_TOKEN="+session.AccessToken)
	output, err := command.CombinedOutput()
	t.Logf("%s", output)
	if err != nil || !strings.Contains(string(output), "SKYWAY_TWO_GODOT_PASS") ||
		!strings.Contains(string(output), "SKYWAY_PROTECTION_ANALYTICS_PASS") {
		t.Fatalf("two Skyway Godot clients: %v", err)
	}
}

func startSkywayHost(t *testing.T, ctx context.Context, administrators ...backend.AdministratorDefinition) (string, string) {
	t.Helper()
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	work := t.TempDir()
	config := filepath.Join(work, "config.json")
	settings := map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"skyway"}, "expedition_recovery": true},
	}
	if len(administrators) != 0 {
		settings["administrators"] = administrators
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := buildProductionRecoveryHost(t, ctx, work)
	if output, err := exec.CommandContext(ctx, binary, "migrate", "-config", config).CombinedOutput(); err != nil {
		t.Fatalf("migrate Skyway fixture: %v\n%s", err, output)
	}
	if len(administrators) != 0 {
		if output, err := exec.CommandContext(ctx, binary, "provision-admin", "-config", config).CombinedOutput(); err != nil {
			t.Fatalf("provision Skyway operator: %v\n%s", err, output)
		}
	}
	host, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	return host, work
}
