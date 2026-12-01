//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresGodotReturnsVisitorWhenWorldOwnerLogsOut(t *testing.T) {
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("requires the PostgreSQL, GNS and Godot fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	origin, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	owner := createPersonalRecoveryPlayer(t, ctx, store, origin)
	visitor := createPersonalRecoveryPlayer(t, ctx, store, origin)
	if output, err := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, work).CombinedOutput(); err != nil {
		t.Fatalf("prepare Godot fixture: %v\n%s", err, output)
	}

	call := func(path, token string, data, output any, expected int) {
		t.Helper()
		status, err := nativeRecoveryHTTP(ctx, origin+path, token, data, output)
		if err != nil || status != expected {
			t.Fatalf("%s returned HTTP %d, expected %d (%v)", path, status, expected, err)
		}
	}
	signIn := func(player personalRecoveryPlayer) (backend.Session, game.PlayerSave) {
		var login backend.Session
		var save game.PlayerSave
		call("/v1/sessions", "", map[string]string{"username": player.Username, "password": player.Password}, &login, http.StatusCreated)
		call("/v1/player-save", login.AccessToken, nil, &save, http.StatusOK)
		return login, save
	}
	ownerLogin, ownerSave := signIn(owner)
	visitorLogin, visitorSave := signIn(visitor)
	call("/v1/player-save/world-visits/"+ownerLogin.ID, visitorLogin.AccessToken, struct{}{}, nil, http.StatusNoContent)
	change := func(method, path, token, body string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, method, origin+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("%s %s returned %d", method, path, response.StatusCode)
		}
	}
	change(http.MethodPut, "/v1/personal-worlds/"+ownerSave.WorldID+"/visit-requests/"+visitorLogin.ID, ownerLogin.AccessToken, `{"allow":true}`)
	change(http.MethodDelete, "/v1/sessions/current", visitorLogin.AccessToken, "")
	script, err := filepath.Abs("testdata/godot-visitor-return.gd")
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(work, "visitor-connected")
	client := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(work, "scene"), "--script", script)
	client.Env = append(os.Environ(), "ASTRA_VISIT_ORIGIN="+origin, "ASTRA_VISIT_USER="+visitor.Username,
		"ASTRA_VISIT_PASSWORD="+visitor.Password, "ASTRA_VISIT_READY="+ready)
	var log bytes.Buffer
	client.Stdout, client.Stderr = &log, &log
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if client.ProcessState == nil {
			_ = client.Process.Kill()
			_ = client.Wait()
		}
		if t.Failed() {
			t.Logf("Godot visitor: %s", log.String())
		}
	})
	wait, stopWait := context.WithTimeout(ctx, 18*time.Second)
	defer stopWait()
	awaitRecovery(t, wait, func() bool {
		_, err := os.Stat(ready)
		return err == nil
	})
	var entered string
	if err := store.DB().QueryRowContext(ctx, `SELECT r.world_id FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
		WHERE s.character_id=$1`, visitor.Character).Scan(&entered); err != nil || entered != ownerSave.WorldID {
		t.Fatalf("Godot did not reach the owner's world: %q (%v)", entered, err)
	}
	change(http.MethodDelete, "/v1/sessions/current", ownerLogin.AccessToken, "")
	if err := client.Wait(); err != nil {
		t.Fatalf("Godot did not finish the automatic visit return: %v", err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT r.world_id FROM hosted_seats s JOIN hosted_rooms r ON r.id=s.room_id
		WHERE s.character_id=$1`, visitor.Character).Scan(&entered); err != nil || entered != visitorSave.WorldID {
		t.Fatalf("Godot did not reach its own saved world: %q (%v)", entered, err)
	}
}
