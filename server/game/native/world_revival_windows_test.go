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
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresVisitorRevivesAtPersonalBeaconAcrossMaps(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 170*time.Second)
	defer cancel()
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	mapFile := filepath.Join(work, "expedition.json")
	if err := os.WriteFile(mapFile, []byte(revivalMaps), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"room_defaults": map[string]int{"resume_ticks": 240},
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
	sendRequest := func(t *testing.T, method, path, token, key string, input, output any, want int) {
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
	request := func(method, path, token, key string, input, output any, want int) {
		t.Helper()
		sendRequest(t, method, path, token, key, input, output, want)
	}
	player := func() (backend.Session, game.PlayerSave, sessions.PasswordLogin) {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		registerFixtureCampaignPlayer(t, ctx, store, ownerNode, username, password, "Beacon visitor", json.RawMessage(`{"level":1}`))
		var login backend.Session
		request(http.MethodPost, "/v1/sessions", "", "", map[string]string{"username": username, "password": password}, &login, http.StatusCreated)
		var save game.PlayerSave
		request(http.MethodGet, "/v1/player-save", login.AccessToken, "", nil, &save, http.StatusOK)
		return login, save, sessions.PasswordLogin{Username: username, Password: password}
	}
	owner, ownerSave, _ := player()
	visitor, visitorSave, login := player()
	partner, err := store.CreateCharacter(ctx, visitor.ID, "Beacon partner", "vanguard", json.RawMessage(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], owner.ID, visitor.ID)
	ownerInput := map[string]string{"character_id": ownerSave.ProtagonistID}
	visitorInput := map[string]string{"character_id": visitorSave.ProtagonistID}
	var ownerWorld struct{ Grant admission.Grant }
	var visitorWorld struct{ Grant admission.Grant }
	request(http.MethodPost, "/v1/player-save/continue", visitor.AccessToken, "", struct{}{}, &visitorWorld, http.StatusOK)
	originalLink, originalConn, originalWelcome := joinCampaignFixture(t, ctx, client, visitorWorld.Grant, nil)
	var teams []formations.Preset
	request(http.MethodGet, "/v1/player-save/formations", visitor.AccessToken, "", nil, &teams, http.StatusOK)
	request(http.MethodPut, "/v1/rooms/"+visitorWorld.Grant.Room.ID+"/formation", visitor.AccessToken, "",
		map[string]any{"character_id": visitorSave.ProtagonistID, "formation_id": teams[0].ID,
			"character_ids": []string{visitorSave.ProtagonistID, partner.ID}}, nil, http.StatusOK)
	for _, move := range []struct {
		sequence uint64
		x        int32
	}{{1, 1}, {2, 0}} {
		sendUDP(t, originalLink, originalConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: originalWelcome.Baseline.Epoch, Sequence: move.sequence, X: move.x,
		}}})
		snapshot := waitForUDP(t, ctx, originalLink, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			state := packet.GetSnapshot()
			return state.GetLastMoveSequence() == move.sequence && controlledFixtureActor(state).GetX() >= 100
		}).GetSnapshot()
		if move.x == 0 {
			visitorSave.Position.X = controlledFixtureActor(snapshot).GetX()
			visitorSave.Position.Z = controlledFixtureActor(snapshot).GetZ()
		}
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), visitorSave.ProtagonistID, visitorWorld.Grant.Room.ID)
	request(http.MethodPost, "/v1/player-save/continue", owner.AccessToken, "", struct{}{}, &ownerWorld, http.StatusOK)
	// Exercise gameplay HTTP forwarding through the other host.
	if ownerWorld.Grant.Room.Node.API == entryNode {
		apiBase = ownerNode
	}
	joinCampaignFixture(t, ctx, client, ownerWorld.Grant, nil)
	var lookout admission.Grant
	request(http.MethodPost, "/v1/rooms/"+ownerWorld.Grant.Room.ID+"/portals/to-lookout", owner.AccessToken, "owner-to-lookout",
		ownerInput, &lookout, http.StatusOK)
	ownerLink, _, _ := joinCampaignFixture(t, ctx, client, lookout, nil)
	path := "/v1/rooms/" + lookout.Room.ID + "/exploration?character_id=" + ownerSave.ProtagonistID
	var status game.ExplorationStatus
	request(http.MethodGet, path, owner.AccessToken, "", nil, &status, http.StatusOK)
	if len(status.UnlockedRevivalPoints) != 0 {
		t.Fatal("walking into a locked beacon unlocked it")
	}
	request(http.MethodPut, "/v1/rooms/"+lookout.Room.ID+"/revival-points/platform", owner.AccessToken, "",
		ownerInput, nil, http.StatusNoContent)
	request(http.MethodGet, path, owner.AccessToken, "", nil, &status, http.StatusOK)
	if len(status.UnlockedRevivalPoints) != 1 || status.UnlockedRevivalPoints[0] != "platform" {
		t.Fatalf("the activation status did not expose the unlocked beacon: %+v", status.UnlockedRevivalPoints)
	}
	var latest game.PlayerSave
	request(http.MethodGet, "/v1/player-save", owner.AccessToken, "", nil, &latest, http.StatusOK)
	if latest.RevivalMap != lookout.Room.Mode || latest.RevivalPoint != "platform" {
		t.Fatalf("the manual activation in the linked map was not selected: %+v", latest)
	}
	awaitRecovery(t, ctx, func() bool {
		err := store.DB().QueryRowContext(ctx, `SELECT map_key,x FROM player_world_safe_points WHERE world_id=$1 AND account_id=$2`,
			ownerSave.WorldID, owner.ID).Scan(&latest.SafeMap, &latest.SafePosition.X)
		return err == nil && latest.SafeMap == "lookout" && latest.SafePosition.X == 700
	})
	world := "/v1/personal-worlds/" + ownerSave.WorldID
	request(http.MethodPut, world+"/visit-policy", owner.AccessToken, "", map[string]string{"policy": "anyone_request"}, nil, http.StatusOK)
	request(http.MethodPost, "/v1/player-save/world-visits/"+owner.ID, visitor.AccessToken, "", struct{}{}, nil, http.StatusNoContent)
	request(http.MethodPut, world+"/visit-requests/"+visitor.ID, owner.AccessToken, "",
		map[string]bool{"allow": true}, nil, http.StatusNoContent)
	var visit, trail, den admission.Grant
	front := dungeonRewardFixture{ctx: ctx, store: store, origin: apiBase}
	awaitRecovery(t, ctx, func() bool {
		code, err := front.request(http.MethodGet, "/v1/player-save/world-visits/current", visitor.AccessToken, nil, &visit)
		return err == nil && code == http.StatusOK
	})
	_, _, visited := joinCampaignFixture(t, ctx, client, visit, nil)
	if actor := controlledFixtureActor(visited.Baseline); visit.Room.ID != lookout.Room.ID || actor.GetX() != 700 {
		t.Fatalf("the visit missed the lookout beacon: %+v, %+v", visit.Room, actor)
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), visitorSave.ProtagonistID, visit.Room.ID)
	awaitRecovery(t, ctx, func() bool {
		var exists bool
		err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM player_revival_visits WHERE world_id=$1 AND account_id=$2
			AND map_key='lookout' AND point_key='platform')`, ownerSave.WorldID, visitor.ID).Scan(&exists)
		return err == nil && exists
	})
	request(http.MethodPut, "/v1/rooms/"+visit.Room.ID+"/revive", visitor.AccessToken, "still-alive", visitorInput, nil, http.StatusConflict)
	request(http.MethodPost, "/v1/rooms/"+visit.Room.ID+"/portals/return-trail", visitor.AccessToken, "visitor-to-trail", visitorInput, &trail, http.StatusOK)
	joinCampaignFixture(t, ctx, client, trail, nil)
	request(http.MethodPost, "/v1/rooms/"+trail.Room.ID+"/portals/to-den", visitor.AccessToken, "visitor-to-den", visitorInput, &den, http.StatusOK)
	link, _, welcome := joinCampaignFixture(t, ctx, client, den, nil)
	dead := waitForUDP(t, ctx, link, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(p *wire.Packet) bool {
			actor := controlledFixtureActor(p.GetSnapshot())
			return actor != nil && combat.ReadView(netcode.ActorState{Data: actor.GetData()}).GetReviveAtTick() > 0
		}).GetSnapshot()
	if controlledFixtureActor(dead).GetId() == welcome.Baseline.GetControlledActorId() {
		t.Fatal("the guard did not defeat the visitor's replacement fighter")
	}

	var first, repeated struct{ Grant admission.Grant }
	path = "/v1/rooms/" + den.Room.ID + "/revive"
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
		t.Fatalf("the revived visitor did not arrive at their own last beacon: %+v, %v", actor, view)
	}
	request(http.MethodPut, "/v1/rooms/"+lookout.Room.ID+"/revival-points/platform", visitor.AccessToken, "",
		visitorInput, nil, http.StatusForbidden)
	var visitorAfter game.PlayerSave
	request(http.MethodGet, "/v1/player-save", visitor.AccessToken, "", nil, &visitorAfter, http.StatusOK)
	if visitorAfter.WorldID != visitorSave.WorldID || visitorAfter.RevivalMap == "lookout" || visitorAfter.RevivalPoint == "platform" {
		t.Fatalf("visiting wrote the foreign beacon into the player's own world: %+v", visitorAfter)
	}
	var seatCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM hosted_seats WHERE character_id=$1 AND room_id=$2`,
		visitorSave.ProtagonistID, lookout.Room.ID).Scan(&seatCount); err != nil || seatCount != 1 {
		t.Fatalf("the revived visitor should occupy one durable seat, got %d (%v)", seatCount, err)
	}
	request(http.MethodPost, "/v1/rooms/"+first.Grant.Room.ID+"/portals/return-trail", visitor.AccessToken, "return-to-trail",
		visitorInput, &trail, http.StatusOK)
	joinCampaignFixture(t, ctx, client, trail, nil)
	request(http.MethodPost, "/v1/rooms/"+trail.Room.ID+"/portals/to-den", visitor.AccessToken, "return-to-den", visitorInput, &den, http.StatusOK)
	link, _, _ = joinCampaignFixture(t, ctx, client, den, nil)
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
		body := controlledFixtureActor(p.GetSnapshot())
		return body != nil && combat.ReadView(netcode.ActorState{Data: body.Data}).GetReviveAtTick() != 0
	})
	parent := t
	if !t.Run("AutomaticRevivalSurvivesDeviceTakeover", func(t *testing.T) {
		request := func(method, path, token, key string, input, output any, want int) {
			t.Helper()
			sendRequest(t, method, path, token, key, input, output, want)
		}
		takeover := func(room string) []byte {
			t.Helper()
			var confirmation, replacement sessions.PasswordLoginResult
			login.ReplaceSession = ""
			request(http.MethodPost, "/v1/sessions", "", "", login, &confirmation, http.StatusAccepted)
			if confirmation.ConfirmSession != visitor.SessionID {
				t.Fatal("confirmation must refer to the current device")
			}
			login.ReplaceSession = confirmation.ConfirmSession
			request(http.MethodPost, "/v1/sessions", "", "", login, &replacement, http.StatusCreated)
			if replacement.Session == nil || replacement.Handoff == nil || replacement.Handoff.Room != room {
				t.Fatalf("replacement did not inherit the seat in %s", room)
			}
			request(http.MethodGet, "/v1/player-save/revival", visitor.AccessToken, "", nil, nil, http.StatusUnauthorized)
			visitor = *replacement.Session
			resume, err := base64.RawURLEncoding.DecodeString(replacement.Handoff.ResumeToken)
			if err != nil {
				t.Fatal(err)
			}
			return resume
		}
		awaitGrant := func() admission.Grant {
			t.Helper()
			var grant admission.Grant
			wait, stop := context.WithTimeout(ctx, 22*time.Second)
			defer stop()
			awaitRecovery(t, wait, func() bool {
				code, err := front.request(http.MethodGet, "/v1/player-save/revival", visitor.AccessToken, nil, &grant)
				return err == nil && code == http.StatusOK
			})
			if grant.Room.ID != lookout.Room.ID || grant.Ticket == "" {
				t.Fatalf("automatic revival lost the selected beacon map: %+v", grant.Room)
			}
			return grant
		}

		// Replace the connected source device while the countdown runs.
		resume := takeover(den.Room.ID)
		var bound admission.Grant
		request(http.MethodGet, "/v1/rooms/"+den.Room.ID+"/session-handoff/"+visitorSave.ProtagonistID,
			visitor.AccessToken, "", nil, &bound, http.StatusOK)
		joinCampaignFixture(t, ctx, client, bound, resume)

		// Replace the device again after the target has issued an unused ticket.
		previous := awaitGrant()
		takeover(lookout.Room.ID)
		rebound := awaitGrant()
		if rebound.Ticket == previous.Ticket {
			t.Fatal("the new session reused the previous device's ticket")
		}
		_, _, denied := connectCampaignFixture(t, ctx, client, previous, nil)
		if denied.GetFailure() == nil {
			t.Fatal("an old revival ticket still admits the previous device")
		}
		var effective int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM hosted_seats
			WHERE character_id=$1 AND room_id=$2 AND access_session_id=$3`,
			visitorSave.ProtagonistID, rebound.Room.ID, visitor.SessionID).Scan(&effective); err != nil || effective != 1 {
			t.Fatalf("device replacement did not keep one target seat: %d (%v)", effective, err)
		}
		_, _, ready := joinCampaignFixture(t, ctx, client, rebound, nil)
		body := controlledFixtureActor(ready.Baseline)
		health := combat.ReadView(netcode.ActorState{Data: body.GetData()})
		if body.GetX() != 700 || health.GetHealth() == 0 || health.GetHealth() != health.GetMaxHealth() {
			t.Fatal("rebound ticket did not reach the saved beacon with a living formation")
		}
		awaitRecovery(t, ctx, func() bool {
			var arrived bool
			err := store.DB().QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM player_revival_passages
				WHERE character_id=$1 AND target_room=$2)`, visitorSave.ProtagonistID, rebound.Room.ID).Scan(&arrived)
			return err == nil && arrived
		})

		resume = takeover(rebound.Room.ID)
		request(http.MethodGet, "/v1/player-save/revival", visitor.AccessToken, "", nil, nil, http.StatusNotFound)
		request(http.MethodGet, "/v1/rooms/"+rebound.Room.ID+"/session-handoff/"+visitorSave.ProtagonistID,
			visitor.AccessToken, "", nil, &bound, http.StatusOK)
		_, _, resumed := joinCampaignFixture(parent, ctx, client, bound, resume)
		if resumed.Baseline.GetControlledActorId() != ready.Baseline.GetControlledActorId() {
			t.Fatal("a post-arrival takeover created a different seat")
		}
	}) {
		return
	}
	request(http.MethodPost, "/v1/rooms/"+lookout.Room.ID+"/portals/return-trail", visitor.AccessToken, "fallback-to-trail",
		visitorInput, &trail, http.StatusOK)
	joinCampaignFixture(t, ctx, client, trail, nil)
	request(http.MethodPost, "/v1/rooms/"+trail.Room.ID+"/portals/to-den", visitor.AccessToken, "fallback-to-den", visitorInput, &den, http.StatusOK)
	link, _, _ = joinCampaignFixture(t, ctx, client, den, nil)
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
		body := controlledFixtureActor(p.GetSnapshot())
		return body != nil && combat.ReadView(netcode.ActorState{Data: body.GetData()}).GetReviveAtTick() != 0
	})
	var unarrived admission.Grant
	awaitRecovery(t, ctx, func() bool {
		code, err := front.request(http.MethodGet, "/v1/player-save/revival", visitor.AccessToken, nil, &unarrived)
		return err == nil && code == http.StatusOK
	})
	if unarrived.Room.ID != lookout.Room.ID {
		t.Fatal("the fallback scenario did not first issue a ticket in the visited world")
	}
	link.Close()
	ownerLink.Close()
	if _, err := store.DB().ExecContext(ctx, `UPDATE account_presence SET expires_at=statement_timestamp()-interval '1 second'
		WHERE account_id=$1`, owner.ID); err != nil {
		t.Fatal(err)
	}
	awaitRecovery(t, ctx, func() bool {
		var lost, defeated bool
		err := store.DB().QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM hosted_seats WHERE character_id=$1),
			(SELECT count(*)=2 AND bool_and(health=0) FROM player_character_vitals WHERE character_id IN ($1,$2))`,
			visitorSave.ProtagonistID, partner.ID).Scan(&lost, &defeated)
		return err == nil && lost && defeated
	})
	request(http.MethodGet, "/v1/player-save/revival", visitor.AccessToken, "", nil, nil, http.StatusNotFound)
	var fallback gameEntry
	request(http.MethodPost, "/v1/player-save/continue", visitor.AccessToken, "", struct{}{}, &fallback, http.StatusOK)
	_, _, restarted := joinCampaignFixture(t, ctx, client, fallback.Grant, nil)
	body := controlledFixtureActor(restarted.Baseline)
	health := combat.ReadView(netcode.ActorState{Data: body.GetData()})
	if fallback.Grant.Room.WorldID != visitorSave.WorldID || body.GetX() != visitorSave.Position.X || body.GetZ() != visitorSave.Position.Z ||
		health.GetHealth() == 0 || health.GetHealth() != health.GetMaxHealth() {
		t.Fatalf("defeated visitor did not revive at their exact departure point: %+v %v", body, health)
	}
	awaitRecovery(t, ctx, func() bool {
		var recovered bool
		err := store.DB().QueryRowContext(ctx, `SELECT count(*)=2 AND bool_and(health=$3)
			FROM player_character_vitals WHERE character_id IN ($1,$2)`, visitorSave.ProtagonistID, partner.ID, health.GetMaxHealth()).Scan(&recovered)
		return err == nil && recovered
	})
}

func TestPostgresTutorialReentryRevivesAtHiddenStart(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	origin, _ := startNativeWorldFixture(t, ctx, []string{"expedition", "forest-chamber"}, nil)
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
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_revival_visits (world_id,account_id,map_key,point_key,visited_at)
		SELECT world_id,account_id,'expedition','camp',statement_timestamp() FROM player_saves WHERE account_id=$1`, account.ID); err != nil {
		t.Fatal(err)
	}
	fixture := dungeonRewardFixture{ctx: ctx, origin: origin, store: store}
	var login backend.Session
	fixture.call(t, http.MethodPost, "/v1/sessions", "", map[string]string{"username": username, "password": password}, &login, http.StatusCreated)
	var entry gameEntry
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", login.AccessToken, struct{}{}, &entry, http.StatusOK)
	_, _, welcome := joinCampaignFixture(t, ctx, testSockets(t), entry.Grant, nil)
	actor := controlledFixtureActor(welcome.Baseline)
	state := combat.ReadView(netcode.ActorState{Data: actor.GetData()})
	if actor.GetX() != -1500 || actor.GetZ() != -11000 || state.GetHealth() == 0 || state.GetHealth() != state.GetMaxHealth() {
		t.Fatalf("tutorial did not resume fully healed at its own starting beacon: %+v, %+v", actor, state)
	}
	if bytes.Contains(entry.Grant.Map, []byte("world-start")) {
		t.Fatal("the hidden world start was sent as a public beacon")
	}
}

func TestPostgresSpatialAccidentAndTimedRevival(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	root := spatialCampaignLayout(t)
	root.SpatialCampaign = false
	safe := spatial.Point{X: -17_000}
	fall := spatial.Point{X: -16_000, Y: -3_000}
	root.RecoveryHazards = []exploration.RecoveryHazard{{Cause: "fall", Bounds: spatial.Between(
		fall.Sub(spatial.Point{X: 200, Y: 200, Z: 200}), fall.Add(spatial.Point{X: 200, Y: 200, Z: 200}))}}
	root.Spatial.Simulation.Regions[0].Guards[0].Strike = &spatial.GuardStrike{Damage: 1_000, Range: 900, CooldownMS: 200}
	data, err := json.Marshal(map[string]any{"format_version": 1, "maps": []exploration.Layout{root}})
	if err != nil {
		t.Fatal(err)
	}
	mapFile := filepath.Join(work, "revival-spatial.json")
	if err := os.WriteFile(mapFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "exploration_config": mapFile,
			"effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"starting_world": root.Key, "enabled_modes": []string{root.Key}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
	front, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, store: store, origin: front}
	pilot := fixture.createPilot(t)
	var entry gameEntry
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", pilot.session.AccessToken, struct{}{}, &entry, http.StatusOK)
	lib := testSockets(t)
	link, conn, welcome := joinCampaignFixture(t, ctx, lib, entry.Grant, nil)
	moveDungeonSpatial(t, ctx, link, conn, welcome, 1, safe)
	awaitRecovery(t, ctx, func() bool {
		var x int32
		err := store.DB().QueryRowContext(ctx, `SELECT x FROM player_world_safe_points WHERE world_id=$1 AND account_id=$2`,
			entry.Grant.Room.WorldID, pilot.session.ID).Scan(&x)
		return err == nil && x == safe.X
	})
	moveDungeonSpatial(t, ctx, link, conn, welcome, 2, fall)
	waitActor := func(link *gns.Endpoint, ready func(*wire.Actor, *combat.View) bool) *wire.Snapshot {
		t.Helper()
		return waitForUDP(t, ctx, link, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
			func(packet *wire.Packet) bool {
				actor := controlledFixtureActor(packet.GetSnapshot())
				return actor != nil && ready(actor, combat.ReadView(netcode.ActorState{Data: actor.GetData()}))
			}).GetSnapshot()
	}
	rescued := waitActor(link, func(actor *wire.Actor, view *combat.View) bool {
		return actor.GetX() == safe.X && actor.GetY() == safe.Y && view.GetHealth() == combat.AccidentRecoveryHealth(view.GetMaxHealth()) &&
			view.GetRecoveryAccident() == ""
	})
	reportObservedSnapshot(t, link, conn, rescued)
	death := spatial.Point{X: 500}
	moveDungeonSpatial(t, ctx, link, conn, welcome, 3, death)
	dead := waitActor(link, func(_ *wire.Actor, view *combat.View) bool {
		return view.GetHealth() == 0 && view.GetReviveAtTick() > 0 && view.GetRecoveryAccident() == ""
	})
	link.Close()
	link, conn, reattached := joinCampaignFixture(t, ctx, lib, entry.Grant, welcome.ResumeToken)
	if reattached.ActorId != welcome.ActorId {
		t.Fatal("a lost link was replaced with a new seat")
	}
	start := root.StartPosition()
	fullAtStart := func(actor *wire.Actor, view *combat.View) bool {
		return actor.GetX() == start.X && actor.GetY() == start.Y && view.GetHealth() == view.GetMaxHealth() && view.GetHealth() > 0
	}
	again := waitActor(link, fullAtStart)
	deadBefore := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(dead).GetData()})
	if again.Tick >= deadBefore.GetReviveAtTick() {
		t.Fatal("the reattached formation waited until the old countdown expired")
	}
	reportObservedSnapshot(t, link, conn, again)
	moveDungeonSpatial(t, ctx, link, conn, reattached, 4, death)
	countdown := waitActor(link, func(_ *wire.Actor, view *combat.View) bool {
		return view.GetHealth() == 0 && view.GetReviveAtTick() > 0
	})
	due := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(countdown).GetData()}).GetReviveAtTick()
	afterCountdown := waitActor(link, fullAtStart)
	if afterCountdown.Tick < due {
		t.Fatalf("automatic recovery happened before the countdown: got %d, want >=%d", afterCountdown.Tick, due)
	}
}

func joinCampaignFixture(t *testing.T, ctx context.Context, lib *gns.Library, grant admission.Grant, resume []byte) (*gns.Endpoint, netcode.Connection, *wire.Welcome) {
	t.Helper()
	endpoint, connection, packet := connectCampaignFixture(t, ctx, lib, grant, resume)
	welcome := packet.GetWelcome()
	if welcome == nil {
		t.Fatalf("the authority refused the campaign fixture: %v", packet.GetFailure())
	}
	acknowledgeProductionWelcome(t, endpoint, connection, welcome)
	reportObservedSnapshot(t, endpoint, connection, welcome.Baseline)
	reportSceneReady(t, endpoint, connection, welcome)
	return endpoint, connection, welcome
}

func reportSceneReady(t *testing.T, endpoint *gns.Endpoint, connection netcode.Connection, welcome *wire.Welcome) {
	t.Helper()
	sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_SceneReady{SceneReady: &wire.SceneReady{
		Epoch: welcome.Baseline.Epoch, BaselineTick: welcome.Baseline.Tick,
	}}})
}

func connectCampaignFixture(t *testing.T, ctx context.Context, lib *gns.Library, grant admission.Grant, resume []byte) (*gns.Endpoint, netcode.Connection, *wire.Packet) {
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
	return endpoint, connection, packet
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
     {"key":"to-den","name":"Den","destination":"den","position":{"x":700,"z":0},"arrival":{"x":0,"z":0},"radius":400}]},
  {"key":"lookout","name":"Lookout","parent":"expedition","capacity":4,"bounds":{"min":{"x":-4000,"z":-2000},"max":{"x":4000,"z":2000}},
   "camp":{"x":0,"z":0},"detection_range":1000,"guards":[{"x":-3000,"z":0}],
   "revival_points":[{"key":"platform","position":{"x":700,"z":0},"radius":300}],
   "portals":[{"key":"return-trail","name":"Trail","destination":"expedition","position":{"x":700,"z":0},"arrival":{"x":700,"z":0},"radius":300}]},
  {"key":"den","name":"Den","parent":"expedition","capacity":4,"bounds":{"min":{"x":-4000,"z":-2000},"max":{"x":4000,"z":2000}},
   "camp":{"x":0,"z":0},"detection_range":1800,"guards":[{"x":600,"z":0}],
   "portals":[{"key":"return-trail","name":"Trail","destination":"expedition","position":{"x":-1000,"z":0},"arrival":{"x":0,"z":0},"radius":300}]}]}`
