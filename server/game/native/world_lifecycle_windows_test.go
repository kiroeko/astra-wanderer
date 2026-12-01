//go:build windows && amd64

package native

import (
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
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresProductionWorldLifecycles(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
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
	config := filepath.Join(work, "config.json")
	quests := []game.QuestDefinition{
		{Key: "first-steps", Name: "Tutorial", Kind: "main", AutoAccept: true, Required: true,
			Area: &game.QuestArea{Mode: "expedition", Bounds: exploration.Rect{
				Min: exploration.Point{X: -2000, Z: -11000}, Max: exploration.Point{X: -1000, Z: -10000}}},
			Steps: []game.QuestStep{{Key: "waypoint", Text: "Arrive", Mode: "expedition", Scene: "arrival", Dialogue: "greeting"}}},
		{Key: "stone-story", Name: "Stone story", Kind: "main",
			Steps: []game.QuestStep{{Key: "return", Text: "Resume", Mode: "forest-chamber", Scene: "chamber", Dialogue: "second"}}},
	}
	payload, err := json.Marshal(map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"arena", "expedition", "forest-chamber"},
			"worlds": map[string]game.WorldPolicy{"arena": {Lifetime: game.WorldTemporary}}, "quests": quests},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := buildProductionRecoveryHost(t, ctx, work)
	origin, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	call := func(path, token string, input, output any, expected int) {
		t.Helper()
		status, err := nativeRecoveryHTTP(ctx, origin+path, token, input, output)
		if err != nil || status != expected {
			t.Fatalf("%s: got HTTP %d, want %d (%v)", path, status, expected, err)
		}
	}
	player := func() (backend.Session, game.PlayerSave) {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		call("/v1/accounts", "", map[string]string{"username": username, "password": password, "display_name": "Dungeon explorer"}, nil, http.StatusCreated)
		var session backend.Session
		call("/v1/sessions", "", map[string]string{"username": username, "password": password}, &session, http.StatusCreated)
		if _, err := store.DB().ExecContext(ctx, `UPDATE player_quests SET step_key='waypoint',completed=TRUE,entered=FALSE
			WHERE account_id=$1 AND quest_key='first-steps'`, session.ID); err != nil {
			t.Fatal(err)
		}
		var save game.PlayerSave
		call("/v1/player-save", session.AccessToken, nil, &save, http.StatusOK)
		return session, save
	}
	a, aSave := player()
	b, bSave := player()
	var room directory.RoomView
	call("/v1/rooms", a.AccessToken, directory.CreateRoom{Name: "Single run", Mode: "arena"}, &room, http.StatusCreated)
	if room.WorldID != "" || room.Capacity < 2 {
		t.Fatalf("dungeon unexpectedly owns permanent progress or has no co-op seats: %+v", room)
	}
	reserve := func(session backend.Session, save game.PlayerSave) admission.Grant {
		t.Helper()
		var grant admission.Grant
		call("/v1/rooms/"+room.ID+"/reservations", session.AccessToken, map[string]string{"character_id": save.ProtagonistID}, &grant, http.StatusCreated)
		return grant
	}
	sockets := testSockets(t)
	connect := func(grant admission.Grant, resume []byte) (*gns.Endpoint, *wire.Packet) {
		t.Helper()
		endpoint, connection, err := sockets.Dial(grant.Room.Node.UDP, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { endpoint.Close() })
		join := &wire.Join{Version: netcode.ProtocolVersion, Room: grant.Room.ID, ResumeToken: resume}
		if resume == nil {
			join.Ticket, err = base64.RawURLEncoding.DecodeString(grant.Ticket)
			if err != nil {
				t.Fatal(err)
			}
		}
		reply := waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool {
			if event.Kind == netcode.Connected {
				sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_Join{Join: join}})
			}
			return event.Kind == netcode.Message
		}, func(p *wire.Packet) bool { return p.GetWelcome() != nil || p.GetFailure() != nil })
		return endpoint, reply
	}
	aGrant, bGrant := reserve(a, aSave), reserve(b, bSave)
	linkA, packetA := connect(aGrant, nil)
	linkB, packetB := connect(bGrant, nil)
	first, second := packetA.GetWelcome(), packetB.GetWelcome()
	if first == nil || second == nil || first.ActorId == second.ActorId {
		t.Fatalf("could not join the same dungeon: %v / %v", packetA, packetB)
	}
	linkA.Close()
	awaitRecovery(t, ctx, func() bool {
		var active directory.RoomView
		code, _ := nativeRecoveryHTTP(ctx, origin+"/v1/rooms/"+room.ID, b.AccessToken, nil, &active)
		return code == http.StatusOK && active.Connected == 1 && active.Reconnecting == 1
	})
	linkA, resumed := connect(aGrant, first.ResumeToken)
	if resumed.GetWelcome().GetActorId() != first.GetActorId() {
		t.Fatalf("the remaining live teammate did not keep the original seat open: %v", resumed)
	}
	linkA.Close()
	linkB.Close()
	awaitRecovery(t, ctx, func() bool {
		var rooms, seats int
		err := store.DB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM hosted_rooms WHERE id=$1),
			(SELECT count(*) FROM hosted_seats WHERE room_id=$1)`, room.ID).Scan(&rooms, &seats)
		return err == nil && rooms == 0 && seats == 0
	})
	_, stale := connect(aGrant, first.ResumeToken)
	if stale.GetFailure() == nil {
		t.Fatalf("the disposed dungeon accepted a reconnect: %v", stale)
	}
	var continued struct{ Grant admission.Grant }
	call("/v1/player-save/continue", a.AccessToken, struct{}{}, &continued, http.StatusOK)
	if continued.Grant.Room.WorldID != aSave.WorldID || continued.Grant.Room.Mode != aSave.WorldMode {
		t.Fatalf("continuing entered a new dungeon or another world's save: %+v", continued.Grant.Room)
	}
	_, home := connect(continued.Grant, nil)
	welcome := home.GetWelcome()
	returned := false
	for _, actor := range welcome.GetBaseline().GetActors() {
		if actor.Id == welcome.GetActorId() && actor.X == aSave.SafePosition.X && actor.Z == aSave.SafePosition.Z {
			returned = true
			break
		}
	}
	if !returned {
		t.Fatalf("continued actor did not return to the main world's safe point: %v", home)
	}
	otherCharacter, err := store.CreateCharacter(ctx, b.ID, "Second explorer", "vanguard", []byte(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	var bootstrap admission.Grant
	call("/v1/personal-worlds/"+bSave.WorldMode+"/open", b.AccessToken, map[string]string{"character_id": otherCharacter.ID}, &bootstrap, http.StatusOK)
	root := bootstrap.Room
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_quests (account_id,quest_key,step_key,entered,entry_authorized,playing)
		VALUES ($1,'stone-story','return',TRUE,TRUE,TRUE)`, b.ID); err != nil {
		t.Fatal(err)
	}
	secondEntry, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	var story struct {
		Grant    admission.Grant
		Dialogue game.QuestDialogue
	}
	code, err := nativeRecoveryHTTP(ctx, secondEntry+"/v1/player-save/continue", b.AccessToken, struct{}{}, &story)
	otherMap := story.Grant.Room
	if err != nil || code != http.StatusOK || story.Dialogue.Node != "second" || otherMap.Mode != "forest-chamber" ||
		otherMap.ParentRoom != root.ID || otherMap.Node.ID != root.Node.ID || otherMap.WorldID != bSave.WorldID {
		t.Fatalf("could not restore dialogue on the same world's secondary map from another HTTP entry: %+v, HTTP %d, %v", story, code, err)
	}
	_, joined := connect(story.Grant, nil)
	if joined.GetWelcome().GetRoom() != otherMap.ID {
		t.Fatalf("the secondary-map resume grant did not admit the original character: %v", joined)
	}
}
