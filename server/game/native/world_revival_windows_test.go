//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresVisitorRevivesAtOwnersBeaconAcrossMaps(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	mapFile := filepath.Join(work, "expedition.json")
	if err := os.WriteFile(mapFile, []byte(revivalMaps), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "exploration_config": mapFile,
			"effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition", "lookout", "den"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ownerNode, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	entryNode, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	client := testSockets(t)
	apiBase := entryNode
	request := func(method, path, token, key string, input, output any, want int) {
		t.Helper()
		var body []byte
		if input != nil {
			encoded, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			body = encoded
		}
		req, err := http.NewRequestWithContext(ctx, method, apiBase+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		reply, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		if reply.StatusCode != want {
			text, _ := io.ReadAll(reply.Body)
			t.Fatalf("%s %s got HTTP %d, want %d: %s", method, path, reply.StatusCode, want, text)
		}
		if output != nil {
			if err := json.NewDecoder(reply.Body).Decode(output); err != nil {
				t.Fatal(err)
			}
		}
	}
	player := func() (backend.Session, game.PlayerSave) {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		registerFixtureCampaignPlayer(t, ctx, store, ownerNode, username, password, "Beacon visitor", json.RawMessage(`{"level":1}`))
		var login backend.Session
		request(http.MethodPost, "/v1/sessions", "", "", map[string]string{"username": username, "password": password}, &login, http.StatusCreated)
		var save game.PlayerSave
		request(http.MethodGet, "/v1/player-save", login.AccessToken, "", nil, &save, http.StatusOK)
		return login, save
	}
	owner, ownerSave := player()
	visitor, visitorSave := player()
	// The visitor can make the passage before the first guard hit defeats them.
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health) VALUES ($1,1)`,
		visitorSave.ProtagonistID); err != nil {
		t.Fatal(err)
	}
	ownerInput := map[string]string{"character_id": ownerSave.ProtagonistID}
	visitorInput := map[string]string{"character_id": visitorSave.ProtagonistID}
	var ownerWorld struct{ Grant admission.Grant }
	request(http.MethodPost, "/v1/player-save/continue", owner.AccessToken, "", struct{}{}, &ownerWorld, http.StatusOK)
	// Exercise gameplay HTTP forwarding through the other host.
	if ownerWorld.Grant.Room.Node.API == entryNode {
		apiBase = ownerNode
	}
	joinCampaignFixture(t, ctx, client, ownerWorld.Grant, nil)
	var lookout admission.Grant
	request(http.MethodPost, "/v1/rooms/"+ownerWorld.Grant.Room.ID+"/portals/to-lookout", owner.AccessToken, "owner-to-lookout",
		ownerInput, &lookout, http.StatusOK)
	joinCampaignFixture(t, ctx, client, lookout, nil)
	request(http.MethodPut, "/v1/rooms/"+lookout.Room.ID+"/revival-points/platform", owner.AccessToken, "",
		ownerInput, nil, http.StatusNoContent)
	var latest game.PlayerSave
	request(http.MethodGet, "/v1/player-save", owner.AccessToken, "", nil, &latest, http.StatusOK)
	if latest.RevivalMap != lookout.Room.Mode || latest.RevivalPoint != "platform" {
		t.Fatalf("the manual activation in the linked map was not selected: %+v", latest)
	}
	world := "/v1/personal-worlds/" + ownerSave.WorldID
	request(http.MethodPost, "/v1/player-save/world-visits/"+owner.ID, visitor.AccessToken, "", struct{}{}, nil, http.StatusNoContent)
	request(http.MethodPut, world+"/visit-requests/"+visitor.ID, owner.AccessToken, "",
		map[string]bool{"allow": true}, nil, http.StatusNoContent)
	var visit, den admission.Grant
	request(http.MethodPost, world+"/visit", visitor.AccessToken, "", visitorInput, &visit, http.StatusOK)
	joinCampaignFixture(t, ctx, client, visit, nil)
	request(http.MethodPut, "/v1/rooms/"+visit.Room.ID+"/revive", visitor.AccessToken, "still-alive", visitorInput, nil, http.StatusConflict)
	request(http.MethodPost, "/v1/rooms/"+visit.Room.ID+"/portals/to-den", visitor.AccessToken, "visitor-to-den", visitorInput, &den, http.StatusOK)
	link, _, welcome := joinCampaignFixture(t, ctx, client, den, nil)
	dead := waitForUDP(t, ctx, link, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(p *wire.Packet) bool {
			actor := controlledFixtureActor(p.GetSnapshot())
			return actor != nil && combat.ReadView(netcode.ActorState{Data: actor.GetData()}).GetHealth() == 0
		}).GetSnapshot()
	if controlledFixtureActor(dead).GetId() != welcome.Baseline.GetControlledActorId() {
		t.Fatal("the guard did not defeat the visiting protagonist")
	}

	var first, repeated struct{ Grant admission.Grant }
	path := "/v1/rooms/" + den.Room.ID + "/revive"
	request(http.MethodPut, path, visitor.AccessToken, "visitor-revival", visitorInput, &first, http.StatusOK)
	request(http.MethodPut, path, visitor.AccessToken, "visitor-revival", visitorInput, &repeated, http.StatusOK)
	if first.Grant.Room.ID != lookout.Room.ID || first.Grant.Room.WorldID != ownerSave.WorldID || first.Grant.Room.Node.ID != lookout.Room.Node.ID ||
		first.Grant.Ticket == "" || first.Grant.Ticket != repeated.Grant.Ticket {
		t.Fatalf("revival did not preserve the original world and exact destination ticket: %+v / %+v", first.Grant.Room, repeated.Grant.Room)
	}
	_, _, arrived := joinCampaignFixture(t, ctx, client, first.Grant, nil)
	actor := controlledFixtureActor(arrived.Baseline)
	view := combat.ReadView(netcode.ActorState{Data: actor.GetData()})
	if actor.GetX() != 700 || actor.GetZ() != 0 || view.GetHealth() != view.GetMaxHealth() || view.GetHealth() == 0 {
		t.Fatalf("the revived visitor did not arrive at the room owner's latest beacon: %+v, %v", actor, view)
	}
	request(http.MethodPut, "/v1/rooms/"+lookout.Room.ID+"/revival-points/platform", visitor.AccessToken, "",
		visitorInput, nil, http.StatusForbidden)
	var visitorAfter game.PlayerSave
	request(http.MethodGet, "/v1/player-save", visitor.AccessToken, "", nil, &visitorAfter, http.StatusOK)
	if visitorAfter.WorldID != visitorSave.WorldID || visitorAfter.RevivalMap != "" || visitorAfter.RevivalPoint != "" {
		t.Fatalf("visiting wrote the foreign beacon into the player's own world: %+v", visitorAfter)
	}
	var seatCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM hosted_seats WHERE character_id=$1 AND room_id=$2`,
		visitorSave.ProtagonistID, lookout.Room.ID).Scan(&seatCount); err != nil || seatCount != 1 {
		t.Fatalf("the revived visitor should occupy one durable seat, got %d (%v)", seatCount, err)
	}
}

func TestPostgresGodotTutorialRevivesInPlace(t *testing.T) {
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("requires PostgreSQL, GNS, and the Godot .NET console executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	origin, work := startNativeWorldFixture(t, ctx, []string{"expedition", "forest-chamber"}, nil)
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	username, password := strings.ToLower(rand.Text()), rand.Text()
	var account backend.Account
	code, err := nativeRecoveryHTTP(ctx, origin+"/v1/accounts", "", map[string]string{"username": username,
		"password": password, "display_name": "Tutorial revival"}, &account)
	if code != http.StatusCreated || err != nil {
		t.Fatalf("create tutorial player: HTTP %d (%v)", code, err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health)
		SELECT protagonist_id,0 FROM player_saves WHERE account_id=$1`, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_revival_unlocks (world_id,map_key,point_key,unlocked_at,visited_at)
		SELECT world_id,'expedition','camp',statement_timestamp(),statement_timestamp() FROM player_saves WHERE account_id=$1`, account.ID); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, work).CombinedOutput(); err != nil {
		t.Fatalf("prepare the Godot revival scene: %v\n%s", err, output)
	}
	script, err := filepath.Abs("testdata/godot-tutorial-revival.gd")
	if err != nil {
		t.Fatal(err)
	}
	run := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(work, "scene"), "--max-fps", "90", "--script", script)
	run.Env = append(os.Environ(), "ASTRA_REVIVAL_ORIGIN="+origin, "ASTRA_REVIVAL_USERNAME="+username, "ASTRA_REVIVAL_PASSWORD="+password)
	output, err := run.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "TUTORIAL_REVIVAL_GODOT_PASS") {
		t.Fatalf("Godot could not revive in place using the prompt: %v\n%s", err, output)
	}
}

func joinCampaignFixture(t *testing.T, ctx context.Context, lib *gns.Library, grant admission.Grant, resume []byte) (*gns.Endpoint, netcode.Connection, *wire.Welcome) {
	t.Helper()
	endpoint, connection, err := lib.Dial(grant.Room.Node.UDP, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = endpoint.Close() })
	var ticket []byte
	if len(resume) == 0 {
		ticket, err = base64.RawURLEncoding.DecodeString(grant.Ticket)
		if err != nil {
			t.Fatal(err)
		}
	}
	packet := waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool {
		if event.Kind == netcode.Connected {
			sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
				Version: netcode.ProtocolVersion, Room: grant.Room.ID, Ticket: ticket, ResumeToken: resume,
			}}})
		}
		return event.Kind == netcode.Message
	}, func(p *wire.Packet) bool { return p.GetWelcome() != nil || p.GetFailure() != nil })
	welcome := packet.GetWelcome()
	if welcome == nil {
		t.Fatalf("the authority refused the campaign fixture: %v", packet.GetFailure())
	}
	acknowledgeProductionWelcome(t, endpoint, connection, welcome)
	reportObservedSnapshot(t, endpoint, connection, welcome.Baseline)
	return endpoint, connection, welcome
}

func reportObservedSnapshot(t *testing.T, endpoint *gns.Endpoint, connection netcode.Connection, snapshot *wire.Snapshot) {
	t.Helper()
	sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_Ping{Ping: &wire.Ping{
		Epoch: snapshot.Epoch, Nonce: snapshot.Tick, ObservedSnapshotTick: snapshot.Tick,
	}}})
}

func controlledFixtureActor(snapshot *wire.Snapshot) *wire.Actor {
	for _, actor := range snapshot.GetActors() {
		if actor.GetId() == snapshot.GetControlledActorId() {
			return actor
		}
	}
	return nil
}

const revivalMaps = `{"format_version":1,"maps":[
  {"key":"expedition","name":"Trail","capacity":4,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
   "camp":{"x":0,"z":0},"detection_range":1500,"guards":[{"x":4500,"z":0}],
   "revival_points":[{"key":"camp","position":{"x":0,"z":0},"radius":300,"automatic":true}],
   "portals":[
     {"key":"to-lookout","name":"Lookout","destination":"lookout","position":{"x":0,"z":0},"arrival":{"x":700,"z":0},"radius":400},
     {"key":"to-den","name":"Den","destination":"den","position":{"x":0,"z":0},"arrival":{"x":0,"z":0},"radius":400}]},
  {"key":"lookout","name":"Lookout","parent":"expedition","capacity":4,"bounds":{"min":{"x":-4000,"z":-2000},"max":{"x":4000,"z":2000}},
   "camp":{"x":0,"z":0},"detection_range":1000,"guards":[{"x":-3000,"z":0}],
   "revival_points":[{"key":"platform","position":{"x":700,"z":0},"radius":300}],
   "portals":[{"key":"return-trail","name":"Trail","destination":"expedition","position":{"x":-1000,"z":0},"arrival":{"x":0,"z":0},"radius":300}]},
  {"key":"den","name":"Den","parent":"expedition","capacity":4,"bounds":{"min":{"x":-4000,"z":-2000},"max":{"x":4000,"z":2000}},
   "camp":{"x":0,"z":0},"detection_range":1800,"guards":[{"x":600,"z":0}],
   "portals":[{"key":"return-trail","name":"Trail","destination":"expedition","position":{"x":-1000,"z":0},"arrival":{"x":0,"z":0},"radius":300}]}]}`
