//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresExplorerReentersAfterProductionPortalHostLoss(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("run with a disposable PostgreSQL fixture and the built GNS/C++ bridge")
	}
	ctx, stop := context.WithTimeout(t.Context(), 55*time.Second)
	defer stop()
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := game.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}

	work := t.TempDir()
	bin := buildProductionRecoveryHost(t, ctx, work)
	settings, err := json.Marshal(map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition", "forest-chamber"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(work, "configured.json")
	if err := os.WriteFile(config, settings, 0600); err != nil {
		t.Fatal(err)
	}
	original, source := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	survivor, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())

	username, password := strings.ToLower(rand.Text()), rand.Text()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Portal explorer", Password: password}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	login, err := store.Login(ctx, username, password)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "Portal explorer", "vanguard",
		json.RawMessage(`{"experience":100,"positions":{"expedition":{"x":5500,"z":-1600}},"attributes":{"max_health":10000}}`))
	if err != nil {
		t.Fatal(err)
	}

	backendCall := func(url string, input, output any) {
		t.Helper()
		if code, err := nativeRecoveryHTTP(ctx, url, login.AccessToken, input, output); err != nil || code != http.StatusCreated {
			t.Fatalf("POST %s: %d %v", url, code, err)
		}
	}
	create := func(origin, name string) roomdirectory.RoomView {
		t.Helper()
		var room roomdirectory.RoomView
		backendCall(origin+"/v1/rooms", roomdirectory.CreateRoom{Name: name, Mode: "expedition"}, &room)
		return room
	}
	reserve := func(origin, room string) admission.Grant {
		t.Helper()
		var grant admission.Grant
		backendCall(origin+"/v1/rooms/"+room+"/reservations", map[string]string{"character_id": character.ID}, &grant)
		return grant
	}
	sockets := testSockets(t)
	join := func(grant admission.Grant, resume []byte) *wire.Packet {
		t.Helper()
		var ticket []byte
		if len(resume) == 0 {
			ticket, err = base64.RawURLEncoding.DecodeString(grant.Ticket)
			if err != nil {
				t.Fatal(err)
			}
		}
		conn, addr, err := sockets.Dial(grant.Room.Node.UDP, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		reply := waitForUDP(t, ctx, conn, func(event netcode.TransportEvent) bool {
			if event.Kind == netcode.Connected {
				sendUDP(t, conn, addr, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
					Version: netcode.ProtocolVersion, Room: grant.Room.ID, Ticket: ticket, ResumeToken: resume,
				}}})
			}
			return event.Kind == netcode.Message
		}, func(packet *wire.Packet) bool { return packet.GetWelcome() != nil || packet.GetFailure() != nil })
		if welcome := reply.GetWelcome(); welcome != nil {
			acknowledgeProductionWelcome(t, conn, addr, welcome)
		}
		return reply
	}
	initial := create(original, "Expedition before crash")
	savedGrant := reserve(survivor, initial.ID)
	first := join(savedGrant, nil).GetWelcome()
	if first == nil {
		t.Fatal("initial GNS join failed")
	}

	if _, err := store.DB().ExecContext(ctx, `CREATE FUNCTION fail_production_portal_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected portal commit failure'; END $$;
		CREATE TRIGGER fail_production_portal_commit BEFORE UPDATE OF committed_at ON room_passages FOR EACH ROW
		WHEN (NEW.request_key = 'production-portal-loss') EXECUTE FUNCTION fail_production_portal_commit()`); err != nil {
		t.Fatal(err)
	}
	defer store.DB().ExecContext(context.WithoutCancel(ctx), `DROP FUNCTION IF EXISTS fail_production_portal_commit() CASCADE`)
	body, err := json.Marshal(map[string]string{"character_id": character.ID})
	if err != nil {
		t.Fatal(err)
	}
	travel := func() (int, string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, survivor+"/v1/rooms/"+initial.ID+"/portals/chamber", bytes.NewReader(body))
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Authorization", "Bearer "+login.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "production-portal-loss")
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer response.Body.Close()
		var payload struct{ Code string }
		err = json.NewDecoder(response.Body).Decode(&payload)
		return response.StatusCode, payload.Code, err
	}
	if status, code, err := travel(); err != nil || status != http.StatusInternalServerError {
		t.Fatalf("expected injected commit failure via forwarded HTTP, got %d %s %v", status, code, err)
	}
	var durableRoom string
	var committed bool
	if err := store.DB().QueryRowContext(ctx, `SELECT s.room_id, p.committed_at IS NOT NULL FROM room_passages p
		JOIN hosted_seats s USING (character_id) WHERE p.character_id = $1 AND p.request_key = 'production-portal-loss'`, character.ID).
		Scan(&durableRoom, &committed); err != nil || durableRoom != initial.ID || committed {
		t.Fatalf("source seat and prepared receipt diverged after failed transaction: %s %t %v", durableRoom, committed, err)
	}
	if reason := join(savedGrant, first.ResumeToken).GetFailure().GetCode(); reason != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
		t.Fatalf("retired source still accepted its old resume bearer: %s", reason)
	}
	crashed := time.Now()
	if err := source.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = source.Wait()
	awaitRecovery(t, ctx, func() bool {
		var expired bool
		err := store.DB().QueryRowContext(ctx, `SELECT NOT EXISTS (
			SELECT 1 FROM room_hosts WHERE id = $1 AND lease_until > clock_timestamp())`, initial.Node.ID).Scan(&expired)
		return err == nil && expired
	})
	if status, code, err := travel(); err != nil || status != http.StatusConflict || code != "portal_reentry_required" {
		t.Fatalf("expired authority did not resolve the old request: %d %s %v", status, code, err)
	}
	t.Logf("survivor reported safe re-entry after the actual host crash in %s", time.Since(crashed).Round(time.Millisecond))

	reopened := create(survivor, "Expedition after crash")
	if reopened.ID == initial.ID || reopened.Node.ID == initial.Node.ID {
		t.Fatal("re-entry reused an expired room or host")
	}
	rejoined := join(reserve(survivor, reopened.ID), nil).GetWelcome()
	if rejoined == nil {
		t.Fatal("GNS re-entry on the surviving host failed")
	}
	for _, actor := range rejoined.GetBaseline().GetActors() {
		if actor.Id == rejoined.ActorId && actor.X == 5500 && actor.Z == -1600 {
			profile, err := store.Character(ctx, account.ID, character.ID)
			var progress struct {
				Experience int `json:"experience"`
			}
			if err != nil || json.Unmarshal(profile.Save.Data, &progress) != nil || progress.Experience != 100 {
				t.Fatalf("safe re-entry lost progression: %s %v", profile.Save.Data, err)
			}
			return
		}
	}
	t.Fatalf("re-entry did not use the persisted expedition position: %v", rejoined.GetBaseline().GetActors())
}
