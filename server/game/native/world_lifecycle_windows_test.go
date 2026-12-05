//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	gamehome "github.com/kiroeko/astra-wanderer/server/game/home"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	gamequests "github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresProductionWorldLifecycles(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 85*time.Second)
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
	const stageMap, stageQuest = "guard-stage-variant", "guard-stage-quest"
	const homeMap = "forest-home"
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	layouts = append(layouts, exploration.Layout{Key: stageMap, Name: "Staged quest map", Capacity: 1,
		Bounds: exploration.Rect{Min: exploration.Point{X: -3000, Z: -3000}, Max: exploration.Point{X: 3000, Z: 3000}},
		Guards: []exploration.Point{{X: 950, Z: 100}, {X: 1170, Z: 120}}, GuardSpawnKeys: []string{"before", "after"},
		RevivalPoints:  []exploration.RevivalPoint{{Key: "stage-entry", Radius: 150, Automatic: true}},
		DetectionRange: 100})
	layoutData, err := json.Marshal(map[string]any{"format_version": 1, "maps": layouts})
	if err != nil {
		t.Fatal(err)
	}
	layoutPath := filepath.Join(work, "maps.json")
	if err := os.WriteFile(layoutPath, layoutData, 0o600); err != nil {
		t.Fatal(err)
	}
	quests := []gamequests.Definition{
		{Key: "first-steps", Name: "Tutorial", Kind: "main", AutoAccept: true, Required: true,
			Area: &gamequests.Area{Mode: "expedition", Bounds: combat.ActivityBounds{
				Min: exploration.Point{X: -2000, Z: -11000}, Max: exploration.Point{X: -1000, Z: -10000}}},
			Steps: []gamequests.Step{{Key: "waypoint", Text: "Arrive", Mode: "expedition", Scene: "arrival", Dialogue: "greeting"}}},
		{Key: "stone-story", Name: "Stone story", Kind: "main", PlayerXP: 2,
			Entry: &gamequests.Entry{Trigger: "interact", Location: &gamequests.EntryLocation{Mode: "expedition",
				Position: netcode.SpatialPosition{X: -1500, Z: -11000}, Radius: 500, Interaction: "stone-guide"}},
			Steps: []gamequests.Step{{Key: "return", Text: "Resume", Mode: "forest-chamber", Scene: "chamber", Dialogue: "second"}}},
		{Key: stageQuest, Name: "Guard stages", Kind: "side", RoomVariant: stageMap, Steps: []gamequests.Step{
			{Key: "before", Text: "First scene", Mode: stageMap, Scene: "scene", Dialogue: "before", StageGuards: []string{"before"}},
			{Key: "after", Text: "Second scene", Mode: stageMap, Scene: "scene", Dialogue: "after", StageGuards: []string{"after"}},
		}},
	}
	progression := progression.DefaultRules()
	for i := range progression.ExperienceThresholds {
		progression.ExperienceThresholds[i] = int64(i)
	}
	progression.BreakthroughQuests[20] = "stone-story"
	payload, err := json.Marshal(map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll, "exploration_config": layoutPath,
			"cluster_key": rand.Text() + rand.Text(), "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"arena", "expedition", "forest-chamber", homeMap, stageMap},
			"worlds": map[string]game.WorldPolicy{"arena": {Lifetime: game.WorldTemporary}}, "quests": quests,
			"player_progression": progression},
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
	logins := make(map[string]map[string]string)
	player := func() (backend.Session, game.PlayerSave) {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		call("/v1/accounts", "", map[string]string{"username": username, "password": password, "display_name": "Dungeon explorer"}, nil, http.StatusCreated)
		var session backend.Session
		login := map[string]string{"username": username, "password": password}
		call("/v1/sessions", "", login, &session, http.StatusCreated)
		logins[session.ID] = login
		finishNativeFixtureTutorial(t, ctx, store, session.ID)
		giveFixtureVisitAccess(t, ctx, store, progression.ExperienceThresholds[4], session.ID)
		var save game.PlayerSave
		call("/v1/player-save", session.AccessToken, nil, &save, http.StatusOK)
		return session, save
	}
	a, aSave := player()
	b, bSave := player()
	c, cSave := player()
	// Start the takeover pilot inside the dummy's melee range.
	pilot, err := store.Character(ctx, a.ID, aSave.ProtagonistID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCharacter(ctx, a.ID, pilot.ID, pilot.Revision,
		json.RawMessage(`{"level":1,"positions":{"arena":{"x":2500,"z":0}},"attributes":{"max_health":10000,"attack_damage":60,"attack_range":1200}}`)); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"arena", "expedition"} {
		call("/v1/rooms", a.AccessToken, directory.CreateRoom{Name: "Player room", Mode: mode}, nil, http.StatusForbidden)
	}
	call("/v1/matchmaking", a.AccessToken, matchmaking.Request{Mode: "expedition", CharacterID: aSave.ProtagonistID}, nil, http.StatusForbidden)
	call("/v1/matchmaking", a.AccessToken, matchmaking.Request{Mode: "arena", CharacterID: aSave.ProtagonistID, MinPlayers: 1}, nil, http.StatusForbidden)
	var activities []game.Activity
	call("/v1/activities", a.AccessToken, nil, &activities, http.StatusOK)
	if len(activities) != 1 || activities[0].Key != "arena" || !activities[0].Solo || !activities[0].Multiplayer {
		t.Fatalf("unexpected activity choices: %+v", activities)
	}
	type activityEntry struct {
		Grant *admission.Grant
		Match *matchmaking.Status
	}
	enter := func(session backend.Session, play string) activityEntry {
		t.Helper()
		var entry activityEntry
		call("/v1/activities/arena/enter", session.AccessToken, map[string]string{"play": play}, &entry, http.StatusOK)
		return entry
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
		if welcome := reply.GetWelcome(); welcome != nil {
			reportSceneReady(t, endpoint, connection, welcome)
		}
		return endpoint, connection, reply
	}
	awaitDisposed := func(room string) {
		t.Helper()
		awaitRecovery(t, ctx, func() bool {
			var rooms, seats int
			err := store.DB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM hosted_rooms WHERE id=$1),
				(SELECT count(*) FROM hosted_seats WHERE room_id=$1)`, room).Scan(&rooms, &seats)
			return err == nil && rooms == 0 && seats == 0
		})
	}
	solo := enter(a, "solo").Grant
	if solo == nil || solo.Room.WorldID != "" || !solo.Room.Unlisted {
		t.Fatalf("expected a transient solo instance: %+v", solo)
	}
	call("/v1/rooms/"+solo.Room.ID+"/reservations", b.AccessToken, map[string]string{"character_id": bSave.ProtagonistID}, nil, http.StatusForbidden)
	link, _, reply := connect(*solo, nil)
	if reply.GetWelcome() == nil {
		t.Fatalf("solo player could not enter: %v", reply)
	}
	link.Close()
	awaitDisposed(solo.Room.ID)
	firstEntry := enter(a, "multiplayer")
	if firstEntry.Grant != nil || firstEntry.Match == nil || firstEntry.Match.State != "queued" || firstEntry.Match.Grant != nil {
		t.Fatalf("the first player should wait for a teammate: %+v", firstEntry)
	}
	enter(b, "multiplayer")
	assigned := func(session backend.Session) admission.Grant {
		t.Helper()
		var match matchmaking.Status
		awaitRecovery(t, ctx, func() bool {
			call("/v1/matchmaking/current", session.AccessToken, nil, &match, http.StatusOK)
			return match.Grant != nil
		})
		if match.State != "matched" {
			t.Fatalf("expected a completed match: %+v", match)
		}
		return *match.Grant
	}
	aGrant, bGrant := assigned(a), assigned(b)
	room := aGrant.Room
	if room.ID == solo.Room.ID || room.ID != bGrant.Room.ID || room.WorldID != "" || !room.Unlisted ||
		aGrant.Character != aSave.ProtagonistID || bGrant.Character != bSave.ProtagonistID {
		t.Fatalf("the queue did not allocate a shared transient dungeon: %+v / %+v", aGrant.Room, bGrant.Room)
	}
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
	linkA, originalConnection, resumed := connect(aGrant, first.ResumeToken)
	if resumed.GetWelcome().GetActorId() != first.GetActorId() {
		t.Fatalf("the remaining live teammate did not keep the original seat open: %v", resumed)
	}
	secondEntry, _ := startProductionRecoveryHost(t, ctx, hostProgram, config, work, rand.Text())
	t.Run("device takeover preserves dungeon", func(t *testing.T) {
		current := a
		var challenge sessions.PasswordLoginResult
		status, err := nativeRecoveryHTTP(ctx, secondEntry+"/v1/sessions", "", logins[current.ID], &challenge)
		if err != nil || status != http.StatusAccepted || challenge.ConfirmSession != current.SessionID ||
			challenge.Session != nil || challenge.Handoff != nil {
			t.Fatalf("the new device did not receive an unauthenticated confirmation: HTTP %d (%v)", status, err)
		}
		call("/v1/player-save", current.AccessToken, nil, nil, http.StatusOK)
		baseline := resumed.GetWelcome().Baseline
		sendUDP(t, linkA, originalConnection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: baseline.Epoch, Sequence: 1, IssuedTick: baseline.Tick, Kind: ArenaAttackBuff, Payload: binary.LittleEndian.AppendUint32(nil, 0),
		}}})
		buff := waitForUDP(t, ctx, linkA, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
			func(p *wire.Packet) bool { return p.GetResult().GetSequence() == 1 }).GetResult()
		if buff.Code != wire.ResultCode_RESULT_CODE_APPLIED {
			t.Fatalf("confirmation interrupted the original player's battle: %v", buff)
		}
		input := sessions.PasswordLogin{Username: logins[current.ID]["username"], Password: logins[current.ID]["password"],
			ReplaceSession: challenge.ConfirmSession}
		var issued sessions.PasswordLoginResult
		status, err = nativeRecoveryHTTP(ctx, secondEntry+"/v1/sessions", "", input, &issued)
		if err != nil || status != http.StatusCreated || issued.Session == nil || issued.SessionID == current.SessionID ||
			issued.Handoff == nil || issued.Handoff.Room != room.ID || issued.Handoff.Character != aGrant.Character {
			t.Fatalf("confirmation did not rebind the same dungeon seat: HTTP %d (%v)", status, err)
		}
		failure := waitForUDP(t, ctx, linkA, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
			func(p *wire.Packet) bool { return p.GetFailure() != nil })
		if failure.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_SESSION_REPLACED {
			t.Fatalf("the old device did not receive the explicit session replacement: %v", failure)
		}
		linkA.Close()
		call("/v1/player-save", current.AccessToken, nil, nil, http.StatusUnauthorized)
		call("/v1/sessions/refresh", "", map[string]string{"refresh_token": current.RefreshToken}, nil, http.StatusUnauthorized)
		call("/v1/sessions", "", input, &challenge, http.StatusAccepted)
		if challenge.ConfirmSession != issued.SessionID {
			t.Fatal("a stale confirmation did not prompt for the new current session")
		}
		staleLink, _, denied := connect(aGrant, first.ResumeToken)
		staleLink.Close()
		if denied.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_RESUME_EXPIRED {
			t.Fatalf("the old UDP resume token remained usable: %v", denied)
		}
		var grant admission.Grant
		status, err = nativeRecoveryHTTP(ctx, secondEntry+"/v1/rooms/"+room.ID+"/session-handoff/"+aGrant.Character,
			issued.AccessToken, nil, &grant)
		if err != nil || status != http.StatusOK || grant.Room.ID != room.ID || grant.Ticket != "" {
			t.Fatalf("replacement session could not locate the existing seat: HTTP %d (%v)", status, err)
		}
		replacementToken, err := base64.RawURLEncoding.DecodeString(issued.Handoff.ResumeToken)
		if err != nil {
			t.Fatal(err)
		}
		var freshConnection netcode.Connection
		linkA, freshConnection, resumed = connect(grant, replacementToken)
		welcome := resumed.GetWelcome()
		if welcome == nil || welcome.ActorId != first.ActorId || welcome.Baseline.Epoch != first.Baseline.Epoch ||
			welcome.Baseline.Tick <= buff.Tick || welcome.LastActionSequence != buff.Sequence ||
			!slices.ContainsFunc(welcome.Baseline.Actors, func(actor *wire.Actor) bool { return actor.Id == second.ActorId }) {
			t.Fatalf("device transfer lost original actor, battle progress or teammate: %v", resumed)
		}
		var fighting *wire.Actor
		control := welcome.Baseline.ControlledActorId
		if control == 0 {
			control = welcome.ActorId
		}
		for _, actor := range welcome.Baseline.Actors {
			if actor.Id == control {
				fighting = actor
				break
			}
		}
		if fighting == nil || !slices.ContainsFunc(fighting.Statuses, func(effect *wire.ActorStatus) bool {
			return effect.Id == ArenaAttackBuffStatus && effect.ExpiresAtTick > welcome.Baseline.Tick
		}) {
			t.Fatalf("device takeover lost the original combat buff: %v", fighting)
		}
		sendUDP(t, linkA, freshConnection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: welcome.Baseline.Epoch, Sequence: 2, IssuedTick: welcome.Baseline.Tick, Kind: ArenaMelee,
			ControlledActorId: fighting.Id, Payload: binary.LittleEndian.AppendUint32(nil, fighting.MotionRevision),
			View: &wire.RenderView{FromTick: welcome.Baseline.Tick, ToTick: welcome.Baseline.Tick},
		}}})
		result := waitForUDP(t, ctx, linkA, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
			func(p *wire.Packet) bool { return p.GetResult().GetSequence() == 2 }).GetResult()
		if result.Code != wire.ResultCode_RESULT_CODE_APPLIED {
			t.Fatalf("the replacement device could not continue fighting: %v", result)
		}
		a = *issued.Session
	})
	linkA.Close()
	linkB.Close()
	awaitDisposed(room.ID)
	_, _, stale := connect(aGrant, first.ResumeToken)
	if stale.GetFailure() == nil {
		t.Fatalf("the disposed dungeon accepted a reconnect: %v", stale)
	}
	t.Run("party matchmaking binds each device", func(t *testing.T) {
		var party backend.Party
		call("/v1/parties", c.AccessToken, map[string]any{"capacity": 2, "join_policy": "open"}, &party, http.StatusCreated)
		call("/v1/parties/"+party.ID+"/join", b.AccessToken, struct{}{}, nil, http.StatusOK)
		if err := store.ReadyParty(ctx, c.ID, party.ID, cSave.ProtagonistID, true); err != nil {
			t.Fatal(err)
		}
		if err := store.ReadyParty(ctx, b.ID, party.ID, bSave.ProtagonistID, true); err != nil {
			t.Fatal(err)
		}
		call("/v1/activities/arena/enter", c.AccessToken, map[string]string{"play": "multiplayer", "party_id": party.ID}, nil, http.StatusOK)
		leader, companion := assigned(c), assigned(b)
		var session string
		err := store.DB().QueryRowContext(ctx, `SELECT access_session_id FROM hosted_seats WHERE room_id=$1 AND character_id=$2`,
			companion.Room.ID, bSave.ProtagonistID).Scan(&session)
		if err != nil || session != b.SessionID || leader.Room.ID != companion.Room.ID {
			t.Fatalf("the companion's original seat cannot follow its login: %v", err)
		}
		leaderLink, _, leaderReply := connect(leader, nil)
		companionLink, _, companionReply := connect(companion, nil)
		if leaderReply.GetWelcome() == nil || companionReply.GetWelcome() == nil {
			t.Fatalf("the party could not enter the allocated room: %v / %v", leaderReply, companionReply)
		}
		leaderLink.Close()
		companionLink.Close()
		awaitDisposed(leader.Room.ID)
	})
	otherCharacter, err := store.CreateCharacter(ctx, a.ID, "Second explorer", "vanguard", []byte(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	var empty formations.Preset
	call("/v1/player-save/formations", a.AccessToken, map[string]any{"name": "Empty", "character_ids": []string{}}, &empty, http.StatusOK)
	call("/v1/player-save/formations", a.AccessToken, map[string]any{"name": "Duplicate", "character_ids": []string{aSave.ProtagonistID, aSave.ProtagonistID}}, nil, http.StatusBadRequest)
	call("/v1/player-save/formations", a.AccessToken, map[string]any{"name": "Borrowed", "character_ids": []string{bSave.ProtagonistID}}, nil, http.StatusConflict)
	var selected formations.Preset
	call("/v1/player-save/formations", a.AccessToken, map[string]any{"name": "Explorers", "character_ids": []string{aSave.ProtagonistID, otherCharacter.ID}}, &selected, http.StatusOK)
	var presets []formations.Preset
	call("/v1/player-save/formations", a.AccessToken, nil, &presets, http.StatusOK)
	if len(presets) != 3 || !presets[0].Active || len(presets[0].Characters) != 1 ||
		presets[1].ID != empty.ID || len(presets[1].Characters) != 0 || presets[2].ID != selected.ID {
		t.Fatalf("expected the active solo formation, an empty preset and an extra formation: %+v", presets)
	}
	request := func(method, path, token, body string, status int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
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
		if status != http.StatusConflict {
			return ""
		}
		var failure struct{ Code string }
		if err := json.NewDecoder(reply.Body).Decode(&failure); err != nil {
			t.Fatalf("decode conflict from %s: %v", path, err)
		}
		return failure.Code
	}
	put := func(path, token, body string, status int) {
		t.Helper()
		request(http.MethodPut, path, token, body, status)
	}
	befriend := func(first, second backend.Session) {
		t.Helper()
		request(http.MethodPost, "/v1/social/friends/"+second.ID+"/request", first.AccessToken, "", http.StatusNoContent)
		request(http.MethodPost, "/v1/social/friends/"+first.ID+"/accept", second.AccessToken, "", http.StatusNoContent)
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
	t.Run("world visits", func(t *testing.T) {
		worldPath := "/v1/personal-worlds/" + aSave.WorldID
		const visits = "/v1/player-save/world-visits"
		requestPath := visits + "/" + a.ID
		enter := requestPath + "/enter"
		request(http.MethodGet, "/v1/social/blocks", a.AccessToken, "", http.StatusNotFound)
		request(http.MethodPost, "/v1/social/blocks/"+b.ID, a.AccessToken, "", http.StatusNotFound)
		request(http.MethodPost, "/v1/social/blocks", a.AccessToken, `{"account_ids":["`+b.ID+`"]}`, http.StatusNotFound)
		request(http.MethodDelete, "/v1/social/blocks/"+b.ID, a.AccessToken, "", http.StatusNotFound)
		request(http.MethodGet, "/v1/social/relations?state=blocked", a.AccessToken, "", http.StatusBadRequest)
		put(worldPath+"/visitors/"+b.ID, a.AccessToken, `{"can_edit":true}`, http.StatusNotFound)
		call("/v1/personal-worlds/"+aSave.WorldMode+"/party/share", a.AccessToken, map[string]string{"party_id": "outside"}, nil, http.StatusNotFound)
		call(worldPath+"/visit", b.AccessToken, map[string]string{"character_id": bSave.ProtagonistID}, nil, http.StatusNotFound)
		var bStart gameEntry
		call("/v1/player-save/continue", b.AccessToken, struct{}{}, &bStart, http.StatusOK)
		joinCampaignFixture(t, ctx, sockets, bStart.Grant, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), bSave.ProtagonistID, bStart.Grant.Room.ID)
		waitForEnteredVisitSeat(t, ctx, store.DB(), aSave.ProtagonistID, continued.Grant.Room.ID)
		put(worldPath+"/visit-policy", a.AccessToken, `{"policy":"anyone_request"}`, http.StatusOK)
		call(requestPath, b.AccessToken, struct{}{}, nil, http.StatusNoContent)
		call(requestPath, b.AccessToken, struct{}{}, nil, http.StatusNoContent)
		var requests []admission.VisitRequest
		call(visits, a.AccessToken, nil, &requests, http.StatusOK)
		if len(requests) != 1 || requests[0].ApplicantID != b.ID || requests[0].WorldID != aSave.WorldID {
			t.Fatalf("repeated applications did not yield one request for the owner: %+v", requests)
		}
		approval := worldPath + "/visit-requests/" + b.ID
		put(approval, c.AccessToken, `{"allow":true}`, http.StatusNotFound)
		put(approval, a.AccessToken, `{"allow":true,"can_edit":true}`, http.StatusBadRequest)
		put(approval, a.AccessToken, `{"allow":true}`, http.StatusNoContent)
		var guest admission.Grant
		awaitRecovery(t, ctx, func() bool {
			status, err := nativeRecoveryHTTP(ctx, origin+visits+"/current", b.AccessToken, nil, &guest)
			return err == nil && status == http.StatusOK
		})
		link, _, joined := joinCampaignFixture(t, ctx, sockets, guest, nil)
		if guest.Room.ID != continued.Grant.Room.ID {
			t.Fatalf("guest did not enter the owner's running world: %+v", guest.Room)
		}
		waitForEnteredVisitSeat(t, ctx, store.DB(), bSave.ProtagonistID, guest.Room.ID)
		var listed []backend.PersonalWorld
		call("/v1/personal-worlds", b.AccessToken, nil, &listed, http.StatusOK)
		if !slices.ContainsFunc(listed, func(world backend.PersonalWorld) bool { return world.ID == aSave.WorldID && !world.CanEdit }) {
			t.Fatal("approved visit did not expose the current world as read-only")
		}
		befriend(a, b)
		put(worldPath+"/visit-policy", b.AccessToken, `{"policy":"friends_request"}`, http.StatusNotFound)
		put(worldPath+"/visit-policy", a.AccessToken, `{"policy":"closed"}`, http.StatusOK)
		link.Close()
		_, _, resumed := joinCampaignFixture(t, ctx, sockets, guest, joined.ResumeToken)
		if resumed.GetActorId() != joined.GetActorId() {
			t.Fatal("closing admission replaced the existing guest's seat")
		}
		var own admission.Grant
		call(visits+"/current/return", b.AccessToken, struct{}{}, &own, http.StatusOK)
		joinCampaignFixture(t, ctx, sockets, own, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), bSave.ProtagonistID, own.Room.ID)
		call(enter, b.AccessToken, struct{}{}, nil, http.StatusConflict)
		put(worldPath+"/visit-policy", a.AccessToken, `{"policy":"friends_open"}`, http.StatusOK)
		var direct, replay admission.Grant
		call(enter, b.AccessToken, struct{}{}, &direct, http.StatusOK)
		call(enter, b.AccessToken, struct{}{}, &replay, http.StatusOK)
		if direct.Room.ID != continued.Grant.Room.ID || direct.Ticket == "" || direct.Ticket != replay.Ticket {
			t.Fatalf("the friend did not receive one reusable reservation for the existing room: %+v / %+v", direct, replay)
		}
		joinCampaignFixture(t, ctx, sockets, direct, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), bSave.ProtagonistID, direct.Room.ID)
		request(http.MethodDelete, "/v1/social/friends/"+b.ID, a.AccessToken, "", http.StatusNoContent)
		awaitRecovery(t, ctx, func() bool {
			var retained directory.RoomView
			call("/v1/rooms/"+continued.Grant.Room.ID, a.AccessToken, nil, &retained, http.StatusOK)
			return retained.Connected == 1 && retained.Reserved == 0 && retained.Reconnecting == 0
		})
	})
	actorA := welcome.Baseline.ControlledActorId
	// The visit checks can outlive the action acceptance window for the welcome tick.
	nonce := welcome.Baseline.Tick + 1
	sendUDP(t, homeLink, homeConnection, &wire.Packet{Body: &wire.Packet_Ping{Ping: &wire.Ping{
		Epoch: welcome.Baseline.Epoch, Nonce: nonce,
	}}})
	clock := waitForUDP(t, ctx, homeLink, func(event netcode.TransportEvent) bool {
		return event.Kind == netcode.Message
	}, func(p *wire.Packet) bool { return p.GetPong().GetNonce() == nonce }).GetPong()
	sendUDP(t, homeLink, homeConnection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: clock.Epoch, Sequence: 1, Kind: combat.SwitchFighterAction, IssuedTick: clock.ServerTick + 1,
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
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health) VALUES ($1,49)
		ON CONFLICT (character_id) DO UPDATE SET health=EXCLUDED.health`, bSave.ProtagonistID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE player_saves SET player_experience=19,world_level=2,unlocked_world_level=2,
		world_level_revision=world_level_revision+1 WHERE account_id=$1`, b.ID); err != nil {
		t.Fatal(err)
	}
	var bEntry struct{ Grant admission.Grant }
	call("/v1/player-save/continue", b.AccessToken, struct{}{}, &bEntry, http.StatusOK)
	bRootLink, _, bJoined := connect(bEntry.Grant, nil)
	if bJoined.GetWelcome() == nil {
		t.Fatalf("could not enter the story's permanent world: %v", bJoined)
	}
	waitForPlayingPresence(t, ctx, store.DB(), b.ID)
	bWorld := "/v1/personal-worlds/" + bSave.WorldID
	bVisits := "/v1/player-save/world-visits/" + b.ID
	joinC := map[string]string{"character_id": cSave.ProtagonistID}
	befriend(b, c)
	put(bWorld+"/visit-policy", b.AccessToken, `{"policy":"friends_open"}`, http.StatusOK)
	var cEntry gameEntry
	call("/v1/player-save/continue", c.AccessToken, struct{}{}, &cEntry, http.StatusOK)
	joinCampaignFixture(t, ctx, sockets, cEntry.Grant, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), cSave.ProtagonistID, cEntry.Grant.Room.ID)
	var cGrant admission.Grant
	call(bVisits+"/enter", c.AccessToken, struct{}{}, &cGrant, http.StatusOK)
	cLink, _, cJoined := connect(cGrant, nil)
	if cJoined.GetWelcome() == nil || cGrant.Room.ID != bEntry.Grant.Room.ID {
		t.Fatalf("the direct visitor did not join the main-world room: %v", cJoined)
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), cSave.ProtagonistID, cGrant.Room.ID)
	bCharacter := `{"character_id":"` + bSave.ProtagonistID + `"}`
	entry := "/v1/rooms/" + bEntry.Grant.Room.ID + "/quests/stone-story/participation"
	interaction := `{"character_id":"` + bSave.ProtagonistID + `","interaction_key":"stone-guide"}`
	put(entry, b.AccessToken, interaction, http.StatusConflict)
	var cHome admission.Grant
	call("/v1/player-save/world-visits/current/return", c.AccessToken, struct{}{}, &cHome, http.StatusOK)
	joinCampaignFixture(t, ctx, sockets, cHome, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), cSave.ProtagonistID, cHome.Room.ID)
	cLink.Close()
	put(entry, b.AccessToken, bCharacter, http.StatusForbidden)
	put(entry, b.AccessToken, interaction, http.StatusOK)
	if code := request(http.MethodPost, bVisits+"/enter", c.AccessToken, "", http.StatusConflict); code != "world_visits_closed" {
		t.Fatalf("an active main quest did not pause friends' direct entry: %s", code)
	}
	call(bWorld+"/visit", c.AccessToken, joinC, nil, http.StatusNotFound)
	call("/v1/activities/arena/enter", b.AccessToken, map[string]string{"play": "solo"}, nil, http.StatusForbidden)
	request(http.MethodDelete, bWorld+"/presence/"+bSave.ProtagonistID, b.AccessToken, "", http.StatusNoContent)
	bRootLink.Close()

	var story struct {
		Grant    admission.Grant
		Dialogue *game.QuestDialogue
	}
	var storySave game.PlayerSave
	call("/v1/player-save", b.AccessToken, nil, &storySave, http.StatusOK)
	bCharacter = fmt.Sprintf(`{"character_id":%q,"attempt":%d}`, bSave.ProtagonistID, storySave.MainQuest.Attempt)
	code, err := nativeRecoveryHTTP(ctx, secondEntry+"/v1/player-save/continue", b.AccessToken, struct{}{}, &story)
	otherMap := story.Grant.Room
	if err != nil || code != http.StatusOK || story.Dialogue != nil || otherMap.Mode != "forest-chamber" ||
		otherMap.ParentRoom == "" || otherMap.WorldID != bSave.WorldID {
		t.Fatalf("could not resume the active quest on the same world's secondary map: %+v, HTTP %d, %v", story, code, err)
	}
	var root directory.RoomView
	call("/v1/rooms/"+otherMap.ParentRoom, b.AccessToken, nil, &root, http.StatusOK)
	if root.Mode != bSave.WorldMode || root.WorldID != otherMap.WorldID || root.Node.ID != otherMap.Node.ID {
		t.Fatalf("dialogue resumed outside the original world or its room host: %+v / %+v", root, otherMap)
	}
	childLink, childConnection, joined := connect(story.Grant, nil)
	if joined.GetWelcome().GetRoom() != otherMap.ID {
		t.Fatalf("the secondary-map resume grant did not admit the original character: %v", joined)
	}
	put("/v1/rooms/"+otherMap.ID+"/quests/stone-story/steps/return/dialogue", b.AccessToken, bCharacter, http.StatusOK)
	request(http.MethodDelete, bWorld+"/presence/"+bSave.ProtagonistID, b.AccessToken, "", http.StatusNoContent)
	childLink.Close()
	awaitDisposed(otherMap.ID)
	code, err = nativeRecoveryHTTP(ctx, secondEntry+"/v1/player-save/continue", b.AccessToken, struct{}{}, &story)
	otherMap = story.Grant.Room
	if err != nil || code != http.StatusOK || story.Dialogue == nil || story.Dialogue.Node != "second" ||
		otherMap.Mode != "forest-chamber" || otherMap.WorldID != bSave.WorldID {
		t.Fatalf("could not resume the saved dialogue node: %+v, HTTP %d, %v", story, code, err)
	}
	childLink, childConnection, joined = connect(story.Grant, nil)
	if joined.GetWelcome().GetRoom() != otherMap.ID {
		t.Fatalf("the resumed dialogue did not admit the original character: %v", joined)
	}
	put("/v1/rooms/"+otherMap.ID+"/quests/stone-story/steps/return/complete", b.AccessToken,
		bCharacter, http.StatusOK)
	var visitsOpen bool
	if err := store.DB().QueryRowContext(ctx, `SELECT visits_open FROM world_states WHERE id=$1`, bSave.WorldID).Scan(&visitsOpen); err != nil || !visitsOpen {
		t.Fatalf("the completed story did not restore the owner's visit preference: %t, %v", visitsOpen, err)
	}
	var ranked game.PlayerSave
	call("/v1/player-save", b.AccessToken, nil, &ranked, http.StatusOK)
	if ranked.PlayerExperience != 21 || ranked.PlayerLevel != 22 || ranked.WorldLevel != 3 ||
		ranked.UnlockedWorldLevel != 3 || ranked.WorldChangeAfter == nil {
		t.Fatalf("the completed story did not apply the new rank immediately: %+v", ranked.WorldProgress)
	}
	put("/v1/player-save/world-level", b.AccessToken, `{"level":2}`, http.StatusConflict)
	if _, err := store.DB().ExecContext(ctx, `UPDATE player_saves SET world_change_after=clock_timestamp()-interval '1 second'
		WHERE account_id=$1`, b.ID); err != nil {
		t.Fatal(err)
	}
	call(bVisits+"/enter", c.AccessToken, struct{}{}, &cGrant, http.StatusOK)
	joinCampaignFixture(t, ctx, sockets, cGrant, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), cSave.ProtagonistID, cGrant.Room.ID)
	put("/v1/player-save/world-level", b.AccessToken, `{"level":2}`, http.StatusConflict)
	call("/v1/player-save/world-visits/current/return", c.AccessToken, struct{}{}, &cHome, http.StatusOK)
	joinCampaignFixture(t, ctx, sockets, cHome, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), cSave.ProtagonistID, cHome.Room.ID)
	put("/v1/player-save/world-level", b.AccessToken, `{"level":2}`, http.StatusOK)
	baseline := joined.GetWelcome().GetBaseline()
	sendUDP(t, childLink, childConnection, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
		Epoch: baseline.GetEpoch(), Sequence: 1, X: -1,
	}}})
	moved := waitForUDP(t, ctx, childLink, func(event netcode.TransportEvent) bool {
		return event.Kind == netcode.Message
	}, func(packet *wire.Packet) bool {
		snapshot := packet.GetSnapshot()
		return slices.ContainsFunc(snapshot.GetActors(), func(actor *wire.Actor) bool {
			return actor.Id == baseline.GetControlledActorId() && actor.X < -100
		})
	}).GetSnapshot()
	childVitals := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(moved).GetData()})
	request(http.MethodDelete, "/v1/personal-worlds/"+bSave.WorldID+"/presence/"+bSave.ProtagonistID,
		b.AccessToken, "", http.StatusNoContent)
	childLink.Close()
	awaitDisposed(otherMap.ID)
	request(http.MethodDelete, "/v1/sessions/current", b.AccessToken, "", http.StatusNoContent)
	var fresh backend.Session
	call("/v1/sessions", "", logins[b.ID], &fresh, http.StatusCreated)
	var saved game.PlayerSave
	call("/v1/player-save", fresh.AccessToken, nil, &saved, http.StatusOK)
	if saved.Dialogue != nil || saved.ResumeMap != otherMap.Mode || saved.WorldID != bSave.WorldID || saved.Away ||
		saved.Position.X >= -100 || saved.SafeMap != otherMap.Mode || saved.SafePosition != saved.Position ||
		saved.Health == nil || *saved.Health != childVitals.GetHealth() ||
		saved.WorldLevel != 2 || saved.UnlockedWorldLevel != 3 {
		t.Fatalf("the saved child bookmark lost authoritative state: %+v", saved)
	}
	var resume struct{ Grant admission.Grant }
	call("/v1/player-save/continue", fresh.AccessToken, struct{}{}, &resume, http.StatusOK)
	if room := resume.Grant.Room; room.WorldID != bSave.WorldID || room.Mode != otherMap.Mode || room.ID == otherMap.ID {
		t.Fatalf("continuing did not recreate the same owned map: %+v", room)
	}
	_, _, resumedPacket := connect(resume.Grant, nil)
	frame := resumedPacket.GetWelcome().GetBaseline()
	if !slices.ContainsFunc(frame.GetActors(), func(actor *wire.Actor) bool {
		return actor.Id == frame.GetControlledActorId() && actor.X == saved.Position.X && actor.Z == saved.Position.Z &&
			combat.ReadView(netcode.ActorState{Data: actor.Data}).GetHealth() == *saved.Health
	}) {
		t.Fatalf("new GNS session did not resume the saved child position and health: %v", resumedPacket)
	}
	t.Run("quest guard stages", func(t *testing.T) {
		stagePlayer, stageSave := player()
		questPath := "/v1/quests/" + stageQuest
		put(questPath, stagePlayer.AccessToken, "", http.StatusOK)
		var questList []gamequests.View
		call("/v1/quests", stagePlayer.AccessToken, nil, &questList, http.StatusOK)
		index := slices.IndexFunc(questList, func(quest gamequests.View) bool { return quest.Key == stageQuest })
		if index < 0 {
			t.Fatal("stage quest missing from its owner's list")
		}
		attempt := questList[index].Attempt
		var stageGrant admission.Grant
		call(questPath+"/enter-world", stagePlayer.AccessToken, map[string]any{"character_id": stageSave.ProtagonistID, "attempt": attempt}, &stageGrant, http.StatusOK)
		stageLink, _, joined := connect(stageGrant, nil)
		defer stageLink.Close()
		exactGuard := func(actors []*wire.Actor, id netcode.ActorID) bool {
			var guards []uint32
			for _, actor := range actors {
				if actor.Id >= uint32(combat.FirstGuardActor) {
					guards = append(guards, actor.Id)
				}
			}
			return slices.Equal(guards, []uint32{uint32(id)})
		}
		if stageGrant.Room.Mode != stageMap || !exactGuard(joined.GetWelcome().GetBaseline().GetActors(), combat.FirstGuardActor) {
			t.Fatalf("first quest stage admitted the wrong guard set: %v", joined)
		}
		actions := "/v1/rooms/" + stageGrant.Room.ID + "/quests/" + stageQuest + "/steps/"
		character := fmt.Sprintf(`{"character_id":%q,"attempt":%d}`, stageSave.ProtagonistID, attempt)
		put(actions+"before/dialogue", stagePlayer.AccessToken, character, http.StatusOK)
		put(actions+"before/complete", stagePlayer.AccessToken, character, http.StatusOK)
		waitForUDP(t, ctx, stageLink, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			return exactGuard(packet.GetSnapshot().GetActors(), combat.FirstGuardActor+1)
		})
		put(actions+"after/dialogue", stagePlayer.AccessToken, character, http.StatusOK)
		put(actions+"after/complete", stagePlayer.AccessToken, character, http.StatusOK)
		awaitDisposed(stageGrant.Room.ID)
	})
	mountMain := func(t *testing.T, session backend.Session, character string) admission.Grant {
		t.Helper()
		var entry gameEntry
		call("/v1/player-save/continue", session.AccessToken, struct{}{}, &entry, http.StatusOK)
		joinCampaignFixture(t, ctx, sockets, entry.Grant, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), character, entry.Grant.Room.ID)
		return entry.Grant
	}
	t.Run("owner presence expires", func(t *testing.T) {
		owner, ownerSave := player()
		visitor, visitorSave := player()
		waiting, waitingSave := player()
		mountMain(t, owner, ownerSave.ProtagonistID)
		mountMain(t, visitor, visitorSave.ProtagonistID)
		waitingRoom := mountMain(t, waiting, waitingSave.ProtagonistID)
		world := "/v1/personal-worlds/" + ownerSave.WorldID
		enter := "/v1/player-save/world-visits/" + owner.ID + "/enter"
		for _, guest := range []backend.Session{visitor, waiting} {
			befriend(owner, guest)
		}
		put(world+"/visit-policy", owner.AccessToken, `{"policy":"friends_open"}`, http.StatusOK)
		var visit admission.Grant
		call(enter, visitor.AccessToken, struct{}{}, &visit, http.StatusOK)
		link, _, welcome := connect(visit, nil)
		if welcome.GetWelcome() == nil {
			t.Fatalf("the guest did not enter the owner's world: %v", welcome)
		}
		waitForEnteredVisitSeat(t, ctx, store.DB(), visitorSave.ProtagonistID, visit.Room.ID)
		link.Close()
		wait, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		var view directory.RoomView
		awaitRecovery(t, wait, func() bool {
			call("/v1/rooms/"+visit.Room.ID, owner.AccessToken, nil, &view, http.StatusOK)
			return view.Reconnecting == 1
		})
		recoverRequest := `{"character_id":"` + visitorSave.ProtagonistID + `","room_id":"` + visit.Room.ID + `"}`
		if code := request(http.MethodPost, world+"/recover", visitor.AccessToken, recoverRequest, http.StatusConflict); code != "world_recovering" {
			t.Fatalf("short guest link loss should retain the visit: %s", code)
		}
		request(http.MethodDelete, "/v1/sessions/current", owner.AccessToken, "", http.StatusNoContent)
		awaitRecovery(t, wait, func() bool {
			var ended bool
			if err := store.DB().QueryRowContext(wait, `SELECT EXISTS (
				SELECT 1 FROM personal_world_memberships m WHERE m.character_id=$1 AND m.room_id=$2
				AND m.token='' AND m.ended_by_owner_offline
				AND NOT EXISTS (SELECT 1 FROM hosted_seats h WHERE h.character_id=m.character_id))`,
				visitorSave.ProtagonistID, visit.Room.ID).Scan(&ended); err != nil {
				t.Fatal(err)
			}
			return ended
		})
		if code := request(http.MethodPost, enter, waiting.AccessToken, "", http.StatusConflict); code != "world_owner_offline" {
			t.Fatalf("direct entry should wait for the owner to be online: %s", code)
		}
		var waitingUnmoved bool
		if err := store.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_seats
			WHERE character_id=$1 AND room_id=$2) AND NOT EXISTS (SELECT 1 FROM player_world_visit_moves WHERE account_id=$3)`,
			waitingSave.ProtagonistID, waitingRoom.Room.ID, waiting.ID).Scan(&waitingUnmoved); err != nil || !waitingUnmoved {
			t.Fatalf("an offline destination interrupted the applicant's own room: %t (%v)", waitingUnmoved, err)
		}
		if code := request(http.MethodPost, world+"/recover", visitor.AccessToken, recoverRequest, http.StatusConflict); code != "world_owner_offline" {
			t.Fatalf("the departed authority lost the reason for the guest's return: %s", code)
		}
		var returned struct{ Grant admission.Grant }
		call("/v1/player-save/continue", visitor.AccessToken, struct{}{}, &returned, http.StatusOK)
		if returned.Grant.Room.WorldID != visitorSave.WorldID || returned.Grant.Room.ID == visit.Room.ID {
			t.Fatalf("the disconnected visitor could not continue their own saved world: %+v", returned.Grant.Room)
		}
	})
	ownHome := func(t *testing.T, session backend.Session, character string) (admission.Grant, *gns.Endpoint) {
		t.Helper()
		var entry gameEntry
		call("/v1/player-save/continue", session.AccessToken, struct{}{}, &entry, http.StatusOK)
		home := entry.Grant
		if home.Room.Mode != homeMap {
			joinCampaignFixture(t, ctx, sockets, entry.Grant, nil)
			waitForEnteredVisitSeat(t, ctx, store.DB(), character, entry.Grant.Room.ID)
			enter := "/v1/player-save/world-visits/" + session.ID + "/maps/" + homeMap + "/enter"
			call(enter, session.AccessToken, struct{}{}, &home, http.StatusOK)
		}
		link, _, _ := joinCampaignFixture(t, ctx, sockets, home, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), character, home.Room.ID)
		return home, link
	}
	t.Run("home visits", func(t *testing.T) {
		owner, ownerSave := player()
		guest, guestSave := player()
		mountMain(t, owner, ownerSave.ProtagonistID)
		var home admission.Grant
		call("/v1/player-save/world-visits/"+owner.ID+"/maps/"+homeMap+"/enter", owner.AccessToken, struct{}{}, &home, http.StatusOK)
		homeLink, homeConn, homeJoined := joinCampaignFixture(t, ctx, sockets, home, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), ownerSave.ProtagonistID, home.Room.ID)
		sendUDP(t, homeLink, homeConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: homeJoined.Baseline.Epoch, Sequence: 1, X: 1,
		}}})
		waitForUDP(t, ctx, homeLink, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
			return controlledFixtureActor(p.GetSnapshot()).GetX() >= 300
		})
		sendUDP(t, homeLink, homeConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: homeJoined.Baseline.Epoch, Sequence: 2}}})
		stopped := waitForUDP(t, ctx, homeLink, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
			return p.GetSnapshot().GetLastMoveSequence() == 2
		}).GetSnapshot()
		savedHomeX, savedHomeZ := controlledFixtureActor(stopped).GetX(), controlledFixtureActor(stopped).GetZ()
		mountMain(t, guest, guestSave.ProtagonistID)
		worldPath := "/v1/personal-worlds/" + home.Room.WorldID
		mapPath := worldPath + "/maps/" + homeMap
		visitPath := "/v1/player-save/world-visits/" + owner.ID + "/maps/" + homeMap
		enterHome := visitPath + "/enter"
		var settings struct{ Policy string }
		call(mapPath+"/visit-policy", owner.AccessToken, nil, &settings, http.StatusOK)
		if settings.Policy != "closed" {
			t.Fatalf("fresh home was not private: %q", settings.Policy)
		}
		put(mapPath+"/visit-policy", owner.AccessToken, `{"policy":"anyone_request"}`, http.StatusBadRequest)
		put(mapPath+"/visit-policy", guest.AccessToken, `{"policy":"friends_open"}`, http.StatusNotFound)
		put(mapPath+"/visit-policy", owner.AccessToken, `{"policy":"friends_open"}`, http.StatusOK)
		call(enterHome, guest.AccessToken, struct{}{}, nil, http.StatusForbidden)
		request(http.MethodPost, "/v1/social/friends/"+guest.ID+"/request", owner.AccessToken, "", http.StatusNoContent)
		request(http.MethodPost, "/v1/social/friends/"+owner.ID+"/accept", guest.AccessToken, "", http.StatusNoContent)
		request(http.MethodDelete, "/v1/sessions/current", owner.AccessToken, "", http.StatusNoContent)
		var grant admission.Grant
		call(enterHome, guest.AccessToken, struct{}{}, &grant, http.StatusOK)
		if grant.Room.WorldID != home.Room.WorldID || grant.Room.WorldID == ownerSave.WorldID || grant.Room.Mode != homeMap || grant.Room.ParentRoom != "" {
			t.Fatalf("direct friend visit did not attach to the independent Home: %+v", grant.Room)
		}
		link, _, joined := connect(grant, nil)
		defer link.Close()
		if joined.GetWelcome() == nil {
			t.Fatalf("the offline owner's home did not accept the granted visit: %v", joined)
		}
		waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, grant.Room.ID)
		call("/v1/personal-worlds/"+ownerSave.WorldID+"/visit", guest.AccessToken, map[string]string{"character_id": guestSave.ProtagonistID}, nil, http.StatusNotFound)
		call("/v1/rooms/"+grant.Room.ID, guest.AccessToken, nil, nil, http.StatusOK)

		activate := func(want int) {
			t.Helper()
			path := origin + "/v1/rooms/" + grant.Room.ID + "/world-objects/garden-lantern"
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, path,
				strings.NewReader(`{"character_id":"`+guestSave.ProtagonistID+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+guest.AccessToken)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "home-lantern")
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != want {
				t.Fatalf("home edit returned HTTP %d, wanted %d", response.StatusCode, want)
			}
			if want == http.StatusOK {
				var receipt exploration.MechanismReceipt
				if err := json.NewDecoder(response.Body).Decode(&receipt); err != nil ||
					receipt.WorldID != home.Room.WorldID || receipt.MapKey != homeMap || !receipt.Active {
					t.Fatalf("house edit did not write to the host's map: %+v (%v)", receipt, err)
				}
			}
		}
		activate(http.StatusForbidden)
		call("/v1/sessions", "", logins[owner.ID], &owner, http.StatusCreated)
		put(mapPath+"/editors/"+guest.ID, owner.AccessToken, `{"can_edit":true}`, http.StatusNoContent)
		request(http.MethodDelete, "/v1/sessions/current", owner.AccessToken, "", http.StatusNoContent)
		activate(http.StatusOK)
		link.Close()
		rejoin, _, rejoined := connect(grant, joined.GetWelcome().GetResumeToken())
		defer rejoin.Close()
		if rejoined.GetWelcome().GetActorId() != joined.GetWelcome().GetActorId() {
			t.Fatalf("the visit did not retain its original seat while the owner was offline: %v", rejoined)
		}
		call("/v1/sessions", "", logins[owner.ID], &owner, http.StatusCreated)
		var continuing struct{ Grant admission.Grant }
		call("/v1/player-save/continue", owner.AccessToken, struct{}{}, &continuing, http.StatusOK)
		_, _, welcome := joinCampaignFixture(t, ctx, sockets, continuing.Grant, nil)
		position := controlledFixtureActor(welcome.Baseline)
		if continuing.Grant.Room.WorldID != home.Room.WorldID || continuing.Grant.Room.Mode != homeMap ||
			position.GetX() != savedHomeX || position.GetZ() != savedHomeZ {
			t.Fatalf("continue lost the owner's last home position: room=%+v position=%+v", continuing.Grant.Room, position)
		}
		waitForEnteredVisitSeat(t, ctx, store.DB(), ownerSave.ProtagonistID, continuing.Grant.Room.ID)
		var main struct{ Grant admission.Grant }
		call("/v1/player-save/world-visits/current/return", owner.AccessToken, struct{}{}, &main.Grant, http.StatusOK)
		mainLink, _, mainWelcome := connect(main.Grant, nil)
		defer mainLink.Close()
		if mainWelcome.GetWelcome() == nil || main.Grant.Room.WorldID != ownerSave.WorldID {
			t.Fatalf("the owner could not continue the outdoor map: %v", mainWelcome)
		}
		if _, err := store.DB().ExecContext(ctx, `UPDATE player_saves SET player_experience=19,world_level=2,unlocked_world_level=2,
			world_level_revision=world_level_revision+1 WHERE account_id=$1`, owner.ID); err != nil {
			t.Fatal(err)
		}
		put("/v1/rooms/"+main.Grant.Room.ID+"/quests/stone-story/participation", owner.AccessToken,
			`{"character_id":"`+ownerSave.ProtagonistID+`","interaction_key":"stone-guide"}`, http.StatusOK)
		activate(http.StatusOK)

		put(mapPath+"/visit-policy", owner.AccessToken, `{"policy":"friends_request"}`, http.StatusOK)
		rejoin.Close()
		retained, _, resumed := connect(grant, rejoined.GetWelcome().GetResumeToken())
		defer retained.Close()
		if resumed.GetWelcome().GetActorId() != joined.GetWelcome().GetActorId() {
			t.Fatalf("switching to approval lost a Home visit already in progress: %v", resumed)
		}
		var ownWorld admission.Grant
		call("/v1/player-save/world-visits/current/return", guest.AccessToken, struct{}{}, &ownWorld, http.StatusOK)
		joinCampaignFixture(t, ctx, sockets, ownWorld, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, ownWorld.Room.ID)
		call(enterHome, guest.AccessToken, struct{}{}, nil, http.StatusForbidden)
		staleLink, _, stale := connect(grant, resumed.GetWelcome().GetResumeToken())
		staleLink.Close()
		if stale.GetFailure() == nil {
			t.Fatalf("a direct visit remained resumable after leaving: %v", stale)
		}
		call(visitPath, guest.AccessToken, struct{}{}, nil, http.StatusNoContent)
		var pending []admission.VisitRequest
		call("/v1/player-save/world-visits", owner.AccessToken, nil, &pending, http.StatusOK)
		if !slices.ContainsFunc(pending, func(request admission.VisitRequest) bool {
			return request.WorldID == home.Room.WorldID && request.MapKey == homeMap && request.ApplicantID == guest.ID && request.VisitsOpen
		}) {
			t.Fatalf("the home application did not keep its map scope during the story: %+v", pending)
		}
		put(mapPath+"/visit-requests/"+guest.ID, owner.AccessToken, `{"allow":true}`, http.StatusNoContent)
		call(enterHome, guest.AccessToken, struct{}{}, &grant, http.StatusOK)
		approved, _, connected := connect(grant, nil)
		defer approved.Close()
		if connected.GetWelcome() == nil || grant.Room.Mode != homeMap {
			t.Fatalf("main story suspension incorrectly affected the approved home guest: %v", connected)
		}
		request(http.MethodDelete, "/v1/social/friends/"+guest.ID, owner.AccessToken, "", http.StatusNoContent)
		wait, cancel := context.WithTimeout(ctx, 7*time.Second)
		defer cancel()
		awaitRecovery(t, wait, func() bool {
			var ended bool
			if err := store.DB().QueryRowContext(wait, `SELECT EXISTS (SELECT 1 FROM personal_world_memberships m
				WHERE m.character_id=$1 AND m.world_id=$2 AND m.visit_map=$3 AND m.token=''
				AND NOT EXISTS (SELECT 1 FROM hosted_seats h WHERE h.character_id=m.character_id))`,
				guestSave.ProtagonistID, home.Room.WorldID, homeMap).Scan(&ended); err != nil {
				t.Fatal(err)
			}
			return ended
		})
		call(worldPath+"/recover", guest.AccessToken, map[string]string{"character_id": guestSave.ProtagonistID, "room_id": grant.Room.ID}, nil, http.StatusNotFound)
	})
	t.Run("home furniture", func(t *testing.T) {
		owner, home := player()
		guest, visiting := player()
		const planter = "forest-planter"
		ownerGrant, ownerLink := ownHome(t, owner, home.ProtagonistID)
		worldID := ownerGrant.Room.WorldID
		world := "/v1/personal-worlds/" + worldID
		settings := world + "/maps/" + homeMap
		enter := "/v1/player-save/world-visits/" + owner.ID + "/maps/" + homeMap + "/enter"
		request(http.MethodPost, "/v1/social/friends/"+guest.ID+"/request", owner.AccessToken, "", http.StatusNoContent)
		request(http.MethodPost, "/v1/social/friends/"+owner.ID+"/accept", guest.AccessToken, "", http.StatusNoContent)
		put(settings+"/visit-policy", owner.AccessToken, `{"policy":"friends_open"}`, http.StatusOK)
		editor := settings + "/editors/" + guest.ID
		ledger, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
		if err != nil {
			t.Fatal(err)
		}
		if err := ledger.CreditReward(ctx, visiting.ProtagonistID, "fixture", "home-planters", nil,
			assets.ItemStack{Key: planter, Quantity: 2}); err != nil {
			t.Fatal(err)
		}
		holdings := func(character string, want int) {
			t.Helper()
			var amount int
			if err := store.DB().QueryRowContext(ctx, `SELECT COALESCE((SELECT quantity FROM item_stacks
				WHERE character_id=$1 AND item_key=$2),0)`, character, planter).Scan(&amount); err != nil || amount != want {
				t.Fatalf("furniture inventory = %d, want %d (%v)", amount, want, err)
			}
		}
		enterSeat := func(session backend.Session) (admission.Grant, *gns.Endpoint, *wire.Welcome) {
			t.Helper()
			mountMain(t, session, visiting.ProtagonistID)
			var grant admission.Grant
			call(enter, session.AccessToken, struct{}{}, &grant, http.StatusOK)
			link, _, packet := connect(grant, nil)
			if packet.GetWelcome() == nil || grant.Room.Mode != homeMap {
				t.Fatalf("expected home seat, got %v", packet)
			}
			return grant, link, packet.GetWelcome()
		}
		// Test the pickup path available in an unmodified playtest.
		call("/v1/rooms/"+ownerGrant.Room.ID+"/collections/garden-crate/claim", owner.AccessToken,
			map[string]any{"character_id": home.ProtagonistID, "generation": 1}, nil, http.StatusOK)
		holdings(home.ProtagonistID, 2)
		put(editor, owner.AccessToken, `{"can_edit":false}`, http.StatusNoContent)
		leave := func(session backend.Session, character string) {
			t.Helper()
			request(http.MethodDelete, world+"/presence/"+character, session.AccessToken, "", http.StatusNoContent)
		}
		leave(owner, home.ProtagonistID)
		ownerLink.Close()
		guestGrant, guestLink, guestWelcome := enterSeat(guest)
		defer guestLink.Close()

		change := func(grant admission.Grant, session backend.Session, key, body string, want int) gamehome.Receipt {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/v1/rooms/"+grant.Room.ID+"/home-furniture", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+session.AccessToken)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != want {
				var failure any
				_ = json.NewDecoder(resp.Body).Decode(&failure)
				t.Fatalf("furniture %s got HTTP %d, want %d (%v)", key, resp.StatusCode, want, failure)
			}
			var result gamehome.Receipt
			if want == http.StatusOK {
				if err := json.NewDecoder(resp.Body).Decode(&result); err != nil || result.ID == "" || result.Furniture.ID == "" {
					t.Fatalf("missing furniture receipt: %+v (%v)", result, err)
				}
			}
			return result
		}
		place := func(x int32) string {
			t.Helper()
			data, err := json.Marshal(map[string]any{"character_id": visiting.ProtagonistID, "operation": "place", "item": planter,
				"position": exploration.Point{X: x, Z: 500}, "heading": 45})
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		reclaim := func(character, item string) string {
			return `{"character_id":"` + character + `","operation":"reclaim","furniture_id":"` + item + `"}`
		}
		change(guestGrant, guest, "no-editor", place(700), http.StatusForbidden)
		put(editor, owner.AccessToken, `{"can_edit":true}`, http.StatusNoContent)
		request(http.MethodDelete, "/v1/sessions/current", owner.AccessToken, "", http.StatusNoContent)
		change(guestGrant, guest, "too-far", place(6000), http.StatusConflict)
		piece := change(guestGrant, guest, "plant-1", place(700), http.StatusOK)
		if replay := change(guestGrant, guest, "plant-1", place(700), http.StatusOK); replay != piece {
			t.Fatalf("idempotent place returned %+v, want %+v", replay, piece)
		}
		change(guestGrant, guest, "plant-1", place(800), http.StatusConflict)
		change(guestGrant, guest, "occupied", place(700), http.StatusConflict)
		holdings(visiting.ProtagonistID, 1)
		second := change(guestGrant, guest, "plant-2", place(-700), http.StatusOK).Furniture
		holdings(visiting.ProtagonistID, 0)
		change(guestGrant, guest, "empty", place(950), http.StatusConflict)
		guestLink.Close()
		reconnected, _, resumed := connect(guestGrant, guestWelcome.ResumeToken)
		defer reconnected.Close()
		if resumed.GetWelcome().GetActorId() != guestWelcome.ActorId {
			t.Fatalf("the short disconnect lost the furniture visitor's seat: %v", resumed)
		}
		call("/v1/sessions", "", logins[owner.ID], &owner, http.StatusCreated)
		ownerGrant, ownerLink = ownHome(t, owner, home.ProtagonistID)
		defer ownerLink.Close()
		visibles := func(grant admission.Grant, session backend.Session, character string) *gamehome.Decorations {
			t.Helper()
			var view game.ExplorationStatus
			call("/v1/rooms/"+grant.Room.ID+"/exploration?character_id="+character, session.AccessToken, nil, &view, http.StatusOK)
			if view.Home == nil {
				t.Fatal("home state is missing")
			}
			return view.Home
		}
		visible := func(items *gamehome.Decorations, item string, reclaimable bool) bool {
			return slices.ContainsFunc(items.Furniture, func(f gamehome.FurnitureView) bool { return f.ID == item && f.Reclaimable == reclaimable })
		}
		if !visible(visibles(ownerGrant, owner, home.ProtagonistID), second.ID, false) ||
			!visible(visibles(guestGrant, guest, visiting.ProtagonistID), second.ID, true) {
			t.Fatal("the furniture did not preserve ownership through the guest's short disconnect")
		}
		change(ownerGrant, owner, "cannot-take", reclaim(home.ProtagonistID, second.ID), http.StatusForbidden)
		put(editor, owner.AccessToken, `{"can_edit":false}`, http.StatusNoContent)
		firstReclaim := reclaim(visiting.ProtagonistID, piece.Furniture.ID)
		if change(guestGrant, guest, "take-1", firstReclaim, http.StatusOK) != change(guestGrant, guest, "take-1", firstReclaim, http.StatusOK) {
			t.Fatal("reclaim retry changed its receipt")
		}
		holdings(visiting.ProtagonistID, 1)
		leave(guest, visiting.ProtagonistID)
		reconnected.Close()
		if !visible(visibles(ownerGrant, owner, home.ProtagonistID), second.ID, true) {
			t.Fatal("the guest's departure did not transfer the remaining furniture")
		}
		newVisit, newLink, _ := enterSeat(guest)
		defer newLink.Close()
		change(newVisit, guest, "cannot-get-gift-back", reclaim(visiting.ProtagonistID, second.ID), http.StatusForbidden)
		change(ownerGrant, owner, "take-gift", reclaim(home.ProtagonistID, second.ID), http.StatusOK)
		holdings(home.ProtagonistID, 3)
		holdings(visiting.ProtagonistID, 1)
		var actions int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM home_furniture_actions WHERE world_id=$1`, worldID).
			Scan(&actions); err != nil || actions != 4 {
			t.Fatalf("got %d successful actions, want four independently committed changes (%v)", actions, err)
		}
	})
	t.Run("godot home furniture", func(t *testing.T) {
		godot := os.Getenv("ASTRA_TEST_GODOT_EXE")
		if godot == "" {
			t.Skip("requires the actual Godot playtest")
		}
		owner, save := player()
		request(http.MethodDelete, "/v1/sessions/current", owner.AccessToken, "", http.StatusNoContent)
		work := t.TempDir()
		command := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, work)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("prepare Godot fixture: %v\n%s", err, output)
		}
		script, err := filepath.Abs("testdata/godot-home-furniture.gd")
		if err != nil {
			t.Fatal(err)
		}
		client := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(work, "scene"), "--script", script)
		credentials := logins[owner.ID]
		// The setup node has used its localhost authentication budget by this point.
		client.Env = append(os.Environ(), "ASTRA_HOME_ORIGIN="+secondEntry, "ASTRA_HOME_USER="+credentials["username"],
			"ASTRA_HOME_PASSWORD="+credentials["password"])
		if output, err := client.CombinedOutput(); err != nil {
			t.Fatalf("playable home furnishing: %v\n%s", err, output)
		}
		var place, reclaim, quantity int
		err = store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE operation='place'), COUNT(*) FILTER (WHERE operation='reclaim'),
			(SELECT quantity FROM item_stacks WHERE character_id=$1 AND item_key='forest-planter')
			FROM home_furniture_actions WHERE character_id=$1 AND world_id=$2`, save.ProtagonistID, save.WorldID).
			Scan(&place, &reclaim, &quantity)
		if err != nil || place != 1 || reclaim != 1 || quantity != 2 {
			t.Fatalf("Godot actions did not update furniture and inventory exactly once: %d %d %d (%v)", place, reclaim, quantity, err)
		}
	})
}
