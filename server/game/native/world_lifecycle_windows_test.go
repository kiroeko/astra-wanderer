//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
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
	hostProgram := buildProductionRecoveryHost(t, ctx, work)
	origin, _ := startProductionRecoveryHost(t, ctx, hostProgram, config, work, rand.Text())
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
	connect := func(grant admission.Grant, resume []byte) (*gns.Endpoint, netcode.Connection, *wire.Packet) {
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
		if welcome := reply.GetWelcome(); welcome != nil && welcome.StateLaneRequiresAck {
			sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_WelcomeAck{WelcomeAck: &wire.WelcomeAck{
				Epoch: welcome.Baseline.Epoch, BaselineTick: welcome.Baseline.Tick,
			}}})
		}
		return endpoint, connection, reply
	}
	aGrant, bGrant := reserve(a, aSave), reserve(b, bSave)
	linkA, _, packetA := connect(aGrant, nil)
	linkB, _, packetB := connect(bGrant, nil)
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
	linkA, _, resumed := connect(aGrant, first.ResumeToken)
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
	_, _, stale := connect(aGrant, first.ResumeToken)
	if stale.GetFailure() == nil {
		t.Fatalf("the disposed dungeon accepted a reconnect: %v", stale)
	}
	otherCharacter, err := store.CreateCharacter(ctx, a.ID, "Second explorer", "vanguard", []byte(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	call("/v1/player-save/formations", a.AccessToken, map[string]any{"name": "Empty", "character_ids": []string{}}, nil, http.StatusBadRequest)
	call("/v1/player-save/formations", a.AccessToken, map[string]any{"name": "Duplicate", "character_ids": []string{aSave.ProtagonistID, aSave.ProtagonistID}}, nil, http.StatusBadRequest)
	call("/v1/player-save/formations", a.AccessToken, map[string]any{"name": "Borrowed", "character_ids": []string{bSave.ProtagonistID}}, nil, http.StatusConflict)
	var selected game.Formation
	call("/v1/player-save/formations", a.AccessToken, map[string]any{"name": "Explorers", "character_ids": []string{aSave.ProtagonistID, otherCharacter.ID}}, &selected, http.StatusOK)
	var presets []game.Formation
	call("/v1/player-save/formations", a.AccessToken, nil, &presets, http.StatusOK)
	if len(presets) != 2 || !presets[0].Active || len(presets[0].Characters) != 1 || presets[1].ID != selected.ID {
		t.Fatalf("expected one selected solo formation and an additional preset: %+v", presets)
	}
	put := func(path, token, body string, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		reply, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		if reply.StatusCode != status {
			t.Fatalf("%s returned %d, wanted %d", path, reply.StatusCode, status)
		}
	}
	put("/v1/player-save/formations/"+selected.ID+"/active", a.AccessToken, "", http.StatusOK)
	var continued struct{ Grant admission.Grant }
	call("/v1/player-save/continue", a.AccessToken, struct{}{}, &continued, http.StatusOK)
	if continued.Grant.Room.WorldID != aSave.WorldID || continued.Grant.Room.Mode != aSave.WorldMode {
		t.Fatalf("continuing entered a new dungeon or another world's save: %+v", continued.Grant.Room)
	}
	homeLink, homeConnection, home := connect(continued.Grant, nil)
	welcome := home.GetWelcome()
	returned := false
	for _, actor := range welcome.GetBaseline().GetActors() {
		if actor.Id == welcome.GetBaseline().GetControlledActorId() && actor.X == aSave.SafePosition.X && actor.Z == aSave.SafePosition.Z {
			returned = true
			break
		}
	}
	if !returned {
		t.Fatalf("continued actor did not return to the main world's safe point: %v", home)
	}
	actorA := welcome.Baseline.ControlledActorId
	sendUDP(t, homeLink, homeConnection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: welcome.Baseline.Epoch, Sequence: 1, Kind: combat.SwitchFighterAction, IssuedTick: welcome.Baseline.Tick + 1,
		ControlledActorId: actorA, Payload: []byte{1},
	}}})
	snapshot := waitForUDP(t, ctx, homeLink, func(event netcode.TransportEvent) bool {
		return event.Kind == netcode.Message
	}, func(p *wire.Packet) bool {
		id := p.GetSnapshot().GetControlledActorId()
		return id != 0 && id != actorA
	}).GetSnapshot()
	actorB := snapshot.ControlledActorId
	if !slices.ContainsFunc(snapshot.Actors, func(actor *wire.Actor) bool { return actor.Id == actorA }) {
		t.Fatal("original body immediately disappeared after switching")
	}
	// An action prepared for A must never execute against B.
	sendUDP(t, homeLink, homeConnection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: snapshot.Epoch, Sequence: 2, Kind: ArenaAttackBuff, IssuedTick: snapshot.Tick + 1,
		ControlledActorId: actorA, Payload: binary.LittleEndian.AppendUint32(nil, 1),
	}}})
	staleAction := waitForUDP(t, ctx, homeLink, func(event netcode.TransportEvent) bool {
		return event.Kind == netcode.Message
	}, func(p *wire.Packet) bool { return p.GetResult().GetSequence() == 2 })
	if staleAction.GetResult().GetCode() != wire.ResultCode_RESULT_CODE_REJECTED {
		t.Fatalf("stale A action was applied to B: %v", staleAction)
	}
	homeLink.Close()
	rejoinedLink, _, rejoined := connect(continued.Grant, welcome.ResumeToken)
	if rejoined.GetWelcome().GetActorId() != welcome.GetActorId() ||
		rejoined.GetWelcome().GetBaseline().GetControlledActorId() != actorB {
		t.Fatalf("reconnect did not preserve the seat and the active body: %v", rejoined)
	}
	put("/v1/player-save/formations/"+presets[0].ID+"/active", a.AccessToken, "", http.StatusConflict)
	waitForUDP(t, ctx, rejoinedLink, func(event netcode.TransportEvent) bool {
		return event.Kind == netcode.Message
	}, func(p *wire.Packet) bool {
		frame := p.GetSnapshot()
		return frame != nil && !slices.ContainsFunc(frame.Actors, func(actor *wire.Actor) bool { return actor.Id == actorA })
	})
	draft, err := json.Marshal(map[string]string{"character_id": aSave.ProtagonistID, "formation_id": presets[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	put("/v1/rooms/"+continued.Grant.Room.ID+"/formation", a.AccessToken, string(draft), http.StatusOK)
	waitForUDP(t, ctx, rejoinedLink, func(event netcode.TransportEvent) bool {
		return event.Kind == netcode.Message
	}, func(p *wire.Packet) bool {
		frame := p.GetSnapshot()
		return frame != nil && frame.ControlledActorId != actorB
	})
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_quests (account_id,quest_key,step_key,entered,entry_authorized,playing)
		VALUES ($1,'stone-story','return',TRUE,TRUE,TRUE)`, b.ID); err != nil {
		t.Fatal(err)
	}
	secondEntry, _ := startProductionRecoveryHost(t, ctx, hostProgram, config, work, rand.Text())
	var story struct {
		Grant    admission.Grant
		Dialogue game.QuestDialogue
	}
	code, err := nativeRecoveryHTTP(ctx, secondEntry+"/v1/player-save/continue", b.AccessToken, struct{}{}, &story)
	otherMap := story.Grant.Room
	if err != nil || code != http.StatusOK || story.Dialogue.Node != "second" || otherMap.Mode != "forest-chamber" ||
		otherMap.ParentRoom == "" || otherMap.WorldID != bSave.WorldID {
		t.Fatalf("could not restore dialogue on the same world's secondary map from another HTTP entry: %+v, HTTP %d, %v", story, code, err)
	}
	var root directory.RoomView
	call("/v1/rooms/"+otherMap.ParentRoom, b.AccessToken, nil, &root, http.StatusOK)
	if root.Mode != bSave.WorldMode || root.WorldID != otherMap.WorldID || root.Node.ID != otherMap.Node.ID {
		t.Fatalf("dialogue resumed outside the original world or its room host: %+v / %+v", root, otherMap)
	}
	_, _, joined := connect(story.Grant, nil)
	if joined.GetWelcome().GetRoom() != otherMap.ID {
		t.Fatalf("the secondary-map resume grant did not admit the original character: %v", joined)
	}
}
