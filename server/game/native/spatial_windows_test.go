//go:build windows && amd64

package native

import (
	"bytes"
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
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
)

func TestPostgresSkywayNativeClient(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if client == "" {
		t.Skip("run the PostgreSQL fixture with --client")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	host, _ := startNativeWorldFixture(t, ctx, []string{"skyway"}, []string{"skyway"})
	store, err := backend.OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	username, password := strings.ToLower(rand.Text()), rand.Text()
	registerFixtureCampaignPlayer(t, ctx, store, host, username, password, "Spatial witness", nil)
	command := exec.CommandContext(ctx, "dotnet", client, "skyway", host)
	command.Env = append(os.Environ(), "ASTRA_SKYWAY_USERNAME="+username, "ASTRA_SKYWAY_PASSWORD="+password)
	output, err := command.CombinedOutput()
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
	host, work := startNativeWorldFixture(t, ctx, []string{"skyway", "expedition", "forest-chamber"}, nil, admin)
	var session struct {
		AccessToken string `json:"access_token"`
	}
	code, err := nativeRecoveryHTTP(ctx, host+"/v1/admin/sessions", "",
		map[string]string{"identifier": admin.Username, "password": admin.Password}, &session)
	if err != nil || code != http.StatusCreated || session.AccessToken == "" {
		t.Fatalf("sign in as Skyway operator: HTTP %d, %v", code, err)
	}
	store, err := backend.OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	command := exec.CommandContext(ctx, "python", "-B", "-u", "../../scripts/godot_skyway.py", godot, host, work)
	command.Stdin = bytes.NewReader(fixtureCampaignCredentials(t, ctx, store, host, "Skyway upper", "Skyway lower"))
	command.Env = append(os.Environ(), "ASTRA_SKYWAY_OPERATOR_TOKEN="+session.AccessToken)
	output, err := command.CombinedOutput()
	t.Logf("%s", output)
	if err != nil || !strings.Contains(string(output), "SKYWAY_TWO_GODOT_PASS") ||
		!strings.Contains(string(output), "SKYWAY_PROTECTION_ANALYTICS_PASS") {
		t.Fatalf("two Skyway Godot clients: %v", err)
	}
}

func TestPostgresGodotFirstPlayerArrival(t *testing.T) {
	godot := os.Getenv("ASTRA_TEST_GODOT_EXE")
	if godot == "" {
		t.Skip("set ASTRA_TEST_GODOT_EXE to the Godot .NET console executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	host, work := startNativeWorldFixture(t, ctx, []string{"expedition", "forest-chamber"}, nil)

	username, password := strings.ToLower(rand.Text()), rand.Text()
	code, err := nativeRecoveryHTTP(ctx, host+"/v1/accounts", "",
		map[string]string{"username": username, "password": password, "display_name": "Arrival pilot"}, nil)
	if err != nil || code != http.StatusCreated {
		t.Fatalf("register first player: HTTP %d, %v", code, err)
	}
	if output, err := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, work).CombinedOutput(); err != nil {
		t.Fatalf("prepare Godot arrival scene: %v\n%s", err, output)
	}
	script, err := filepath.Abs("testdata/godot-player-arrival.gd")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(work, "scene"), "--max-fps", "90", "--script", script)
	command.Env = append(os.Environ(), "ASTRA_ARRIVAL_ORIGIN="+host, "ASTRA_ARRIVAL_USERNAME="+username, "ASTRA_ARRIVAL_PASSWORD="+password)
	output, err := command.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "PLAYER_ARRIVAL_GODOT_PASS") {
		t.Fatalf("Godot opening camera: %v\n%s", err, output)
	}
	var prompt sessions.PasswordLoginResult
	login := sessions.PasswordLogin{Username: username, Password: password}
	code, err = nativeRecoveryHTTP(ctx, host+"/v1/sessions", "", login, &prompt)
	if err != nil || code != http.StatusAccepted || prompt.ConfirmSession == "" || prompt.Session != nil {
		t.Fatalf("request a confirmed login after the Godot process exits: HTTP %d, %v", code, err)
	}
	login.ReplaceSession = prompt.ConfirmSession
	var session backend.Session
	code, err = nativeRecoveryHTTP(ctx, host+"/v1/sessions", "", login, &session)
	if err != nil || code != http.StatusCreated {
		t.Fatalf("login to the existing save: HTTP %d, %v", code, err)
	}
	var save struct {
		RequiredQuest *struct {
			Current struct{ Key string }
		} `json:"required_quest"`
		Position struct{ X, Y, Z int32 }
	}
	code, err = nativeRecoveryHTTP(ctx, host+"/v1/player-save", session.AccessToken, nil, &save)
	if err != nil || code != http.StatusOK || save.RequiredQuest != nil || save.Position.X != -1500 || save.Position.Z <= -10500 {
		t.Fatalf("expected a completed tutorial and a save beyond the opening spawn: %+v, HTTP %d, %v", save, code, err)
	}
}

func startNativeWorldFixture(t *testing.T, ctx context.Context, modes, special []string, administrators ...backend.AdministratorDefinition) (string, string) {
	t.Helper()
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	work := t.TempDir()
	config := filepath.Join(work, "config.json")
	gameplay := map[string]any{"enabled_modes": modes, "expedition_recovery": true}
	if len(special) != 0 {
		gameplay["special_room_modes"] = special
	}
	settings := map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": gameplay,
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
