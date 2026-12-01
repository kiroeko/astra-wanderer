//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestPostgresGodotGameDeviceHandoff(t *testing.T) {
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("requires PostgreSQL, GNS and Godot")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	origin, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	player := createPersonalRecoveryPlayer(t, ctx, store, origin)
	if output, err := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, work).CombinedOutput(); err != nil {
		t.Fatalf("prepare Godot fixture: %v\n%s", err, output)
	}
	script, err := filepath.Abs("testdata/godot-device-handoff.gd")
	if err != nil {
		t.Fatal(err)
	}
	launch := func(device string) (*exec.Cmd, *bytes.Buffer) {
		t.Helper()
		client := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(work, "scene"), "--script", script)
		client.Env = append(os.Environ(), "ASTRA_DEVICE_ROLE="+device, "ASTRA_DEVICE_ORIGIN="+origin,
			"ASTRA_DEVICE_USER="+player.Username, "ASTRA_DEVICE_PASSWORD="+player.Password, "ASTRA_DEVICE_WORK="+work)
		log := new(bytes.Buffer)
		client.Stdout, client.Stderr = log, log
		if err := client.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if client.ProcessState == nil {
				_ = client.Process.Kill()
				_ = client.Wait()
			}
			if t.Failed() {
				t.Logf("Godot device %s: %s", device, log.String())
			}
		})
		return client, log
	}
	previous, priorLog := launch("old")
	firstReady, stopWait := context.WithTimeout(ctx, 16*time.Second)
	defer stopWait()
	awaitRecovery(t, firstReady, func() bool {
		_, err := os.Stat(filepath.Join(work, "old-device-connected"))
		return err == nil
	})
	var originalRoom, originalSession string
	if err := store.DB().QueryRowContext(ctx, `SELECT room_id,access_session_id FROM hosted_seats WHERE character_id=$1`,
		player.Character).Scan(&originalRoom, &originalSession); err != nil {
		t.Fatal(err)
	}
	next, nextLog := launch("new")
	if err := next.Wait(); err != nil {
		t.Fatalf("new Godot device did not take over: %v\n%s", err, nextLog.String())
	}
	if err := previous.Wait(); err != nil {
		t.Fatalf("old Godot device did not return to the login page: %v\n%s", err, priorLog.String())
	}
	var currentRoom, newSession, membershipSession string
	var logins int
	err = store.DB().QueryRowContext(ctx, `SELECT s.room_id,s.access_session_id,m.session_id,
		(SELECT count(*) FROM auth_sessions a WHERE a.account_id=c.account_id AND a.scope='game' AND a.revoked_at IS NULL)
		FROM hosted_seats s JOIN personal_world_memberships m ON m.character_id=s.character_id
		JOIN characters c ON c.id=s.character_id WHERE s.character_id=$1`, player.Character).
		Scan(&currentRoom, &newSession, &membershipSession, &logins)
	if err != nil || currentRoom != originalRoom || newSession == originalSession || newSession != membershipSession || logins != 1 {
		t.Fatalf("device switch did not preserve one active seat and save: %s %s %d (%v)", currentRoom, originalRoom, logins, err)
	}
}
