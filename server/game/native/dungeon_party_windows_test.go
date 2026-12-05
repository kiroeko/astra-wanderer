//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresDungeonPartyAdmissionAndReturn(t *testing.T) {
	exerciseDungeonParty(t, false, false, false)
}

func TestPostgresLinkedDungeonWaitsForEligibleLateTeammate(t *testing.T) {
	exerciseDungeonParty(t, true, false, false)
}

func TestPostgresDungeonOwnerVoluntaryRoomLeaveReturnsParty(t *testing.T) {
	exerciseDungeonParty(t, false, true, false)
}

func TestPostgresDungeonPartyReadyFromIndependentHome(t *testing.T) {
	exerciseDungeonParty(t, false, false, true)
}

func exerciseDungeonParty(t *testing.T, lateEntry, ownerLeaves, fromHome bool) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, stop := context.WithTimeout(t.Context(), 55*time.Second)
	defer stop()
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	mapFile := filepath.Join(work, "dungeon-maps.json")
	maps := dungeonFixtureMaps
	modes := []string{"expedition", "entry-hall", "trial"}
	if fromHome {
		modes = append(modes, "forest-home")
		maps = strings.TrimSuffix(maps, `]}`) + `,{"key":"forest-home","name":"Home","home":true,"capacity":4,
		  "camp":{"x":0,"z":0},"bounds":{"min":{"x":-3000,"z":-2000},"max":{"x":3000,"z":2000}},"detection_range":1000}]}`
	}
	if lateEntry {
		maps = strings.Replace(maps, `"guards":[{"x":3000,"z":0}],"guard_spawn_keys"`, `"guards":[{"x":-1100,"z":0}],"guard_spawn_keys"`, 1)
	}
	if err := os.WriteFile(mapFile, []byte(maps), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := exploration.Load(mapFile); err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": mapFile, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": modes,
			"activities": map[string]game.ActivityRule{"trial": {Solo: true, Multiplayer: true, Players: 2, Dungeon: &dungeons.Rule{
				Entrances: []dungeons.Entrance{{Key: "stone-arch", Map: "entry-hall", Position: spatial.Point{X: 200}, Radius: 600}},
				Reward: &dungeons.Reward{Delivery: dungeons.RewardStation, Point: &dungeons.RewardPoint{
					Position: spatial.Point{X: -1600}, Radius: 900}, Grant: dungeons.Assets{Item: assets.ItemStack{Key: "trial-medal", Quantity: 1}}},
			}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	hostA, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	hostB, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	httpEntry := hostA
	request := func(method, path, token, key string, input, output any, status int) {
		t.Helper()
		var body []byte
		if input != nil {
			var err error
			body, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, httpEntry+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		reply, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer reply.Body.Close()
		if reply.StatusCode != status {
			text, _ := io.ReadAll(reply.Body)
			t.Fatalf("%s %s returned %d, expected %d: %s", method, path, reply.StatusCode, status, text)
		}
		if output != nil {
			if err := json.NewDecoder(reply.Body).Decode(output); err != nil {
				t.Fatal(err)
			}
		}
	}
	player := func(name string) (backend.Session, game.PlayerSave) {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		registerFixtureCampaignPlayer(t, ctx, store, hostA, username, password, name, nil)
		var login backend.Session
		var save game.PlayerSave
		request(http.MethodPost, "/v1/sessions", "", "", map[string]string{"username": username, "password": password}, &login, http.StatusCreated)
		request(http.MethodGet, "/v1/player-save", login.AccessToken, "", nil, &save, http.StatusOK)
		return login, save
	}
	owner, ownerSave := player("Dungeon host")
	guest, guestSave := player("Dungeon visitor")
	outsider, outsiderSave := player("Dungeon outsider")
	giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], owner.ID, guest.ID, outsider.ID)
	if lateEntry {
		if _, err := store.DB().ExecContext(ctx, "INSERT INTO player_character_vitals(character_id,health) VALUES($1,1)", ownerSave.ProtagonistID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, "INSERT INTO player_character_vitals(character_id,health) VALUES($1,137)", guestSave.ProtagonistID); err != nil {
		t.Fatal(err)
	}
	ownerInput := map[string]string{"character_id": ownerSave.ProtagonistID}
	guestInput := map[string]string{"character_id": guestSave.ProtagonistID}
	outsiderInput := map[string]string{"character_id": outsiderSave.ProtagonistID}
	client := testSockets(t)
	var opening struct{ Grant admission.Grant }
	request(http.MethodPost, "/v1/player-save/continue", owner.AccessToken, "", struct{}{}, &opening, http.StatusOK)
	root := opening.Grant
	if root.Room.Node.API == hostA {
		httpEntry = hostB
	}
	joinCampaignFixture(t, ctx, client, root, nil)
	world := "/v1/personal-worlds/" + ownerSave.WorldID
	request(http.MethodPost, "/v1/social/friends/"+guest.ID+"/request", owner.AccessToken, "", nil, nil, http.StatusNoContent)
	request(http.MethodPost, "/v1/social/friends/"+owner.ID+"/accept", guest.AccessToken, "", nil, nil, http.StatusNoContent)
	request(http.MethodPost, "/v1/presence", guest.AccessToken, "", nil, nil, http.StatusNoContent)
	awaitRecovery(t, ctx, func() bool {
		var fromGuest, fromOwner []backend.PublicAccount
		request(http.MethodGet, "/v1/social/friends", guest.AccessToken, "", nil, &fromGuest, http.StatusOK)
		request(http.MethodGet, "/v1/social/friends", owner.AccessToken, "", nil, &fromOwner, http.StatusOK)
		return len(fromGuest) == 1 && fromGuest[0].Online && len(fromOwner) == 1 && !fromOwner[0].Online
	})
	request(http.MethodPut, world+"/visit-policy", owner.AccessToken, "", map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	var guestDeparture gameEntry
	request(http.MethodPost, "/v1/player-save/continue", guest.AccessToken, "", struct{}{}, &guestDeparture, http.StatusOK)
	joinCampaignFixture(t, ctx, client, guestDeparture.Grant, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, guestDeparture.Grant.Room.ID)
	var guestRoot admission.Grant
	request(http.MethodPost, "/v1/player-save/world-visits/"+owner.ID+"/enter", guest.AccessToken, "", nil, &guestRoot, http.StatusOK)
	guestPeer, _, guestSeat := joinCampaignFixture(t, ctx, client, guestRoot, nil)
	portal := "/v1/rooms/" + root.Room.ID + "/portals/to-hall"
	var hall, guestHall admission.Grant
	request(http.MethodPost, portal, owner.AccessToken, "to-hall-owner", ownerInput, &hall, http.StatusOK)
	joinCampaignFixture(t, ctx, client, hall, nil)
	if !lateEntry {
		request(http.MethodPost, portal, guest.AccessToken, "to-hall-guest", guestInput, &guestHall, http.StatusOK)
		guestPeer, _, guestSeat = joinCampaignFixture(t, ctx, client, guestHall, nil)
	}
	guestHealth := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(guestSeat.Baseline).GetData()}).GetHealth()
	if !lateEntry && !ownerLeaves && !fromHome {
		awaitRecovery(t, ctx, func() bool {
			var count int
			err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM player_world_safe_points
				WHERE world_id=$1 AND map_key='entry-hall' AND x=0 AND account_id=ANY($2::varchar[])`,
				ownerSave.WorldID, []string{owner.ID, guest.ID}).Scan(&count)
			return err == nil && count == 2
		})
		request(http.MethodPut, world+"/visit-policy", owner.AccessToken, "", map[string]string{"policy": "closed"}, nil, http.StatusOK)
		request(http.MethodPost, world+"/visit", outsider.AccessToken, "", outsiderInput, nil, http.StatusNotFound)
		guestPeer.Close()
		_, _, rejoined := joinCampaignFixture(t, ctx, client, guestHall, guestSeat.ResumeToken)
		if rejoined.ActorId != guestSeat.ActorId {
			t.Fatal("closing new visits removed an existing guest's reconnect seat")
		}
		request(http.MethodPut, world+"/visit-policy", owner.AccessToken, "", map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	}

	var badge string
	equipment := "/v1/characters/" + guestSave.ProtagonistID + "/growth/equipment"
	roomGrowth := "/v1/rooms/" + hall.Room.ID + "/character-growth"
	if lateEntry {
		roomGrowth = "/v1/rooms/" + guestRoot.Room.ID + "/character-growth"
	}
	changeGear := func(key string, change map[string]string, status ...int) {
		t.Helper()
		change["character"] = guestSave.ProtagonistID
		want := http.StatusOK
		if len(status) != 0 {
			want = status[0]
		}
		request(http.MethodPost, roomGrowth, guest.AccessToken, key,
			map[string]any{"seat_character_id": guestSave.ProtagonistID, "change": change}, nil, want)
	}
	if !lateEntry && !ownerLeaves && !fromHome {
		bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
		if err != nil {
			t.Fatal(err)
		}
		if err := bag.CreditReward(ctx, guestSave.ProtagonistID, "test", "prepare-badge", nil,
			assets.ItemStack{Key: "forest-supply", Quantity: 1}); err != nil {
			t.Fatal(err)
		}
		var crafted struct {
			Instance string `json:"instance_id"`
		}
		request(http.MethodPost, equipment+"/craft", guest.AccessToken, "craft-badge",
			map[string]string{"item": "trail-emblem"}, &crafted, http.StatusOK)
		if crafted.Instance == "" {
			t.Fatal("missing crafted light cone")
		}
		badge = crafted.Instance
		changeGear("equip-badge", map[string]string{"operation": "equipment", "slot": "light-cone", "item": badge})
	}

	parties := "/v1/rooms/" + hall.Room.ID + "/dungeon-parties"
	invite := map[string]any{"activity": "trial", "entrance": "stone-arch", "guests": []string{guest.ID}, "character_id": ownerSave.ProtagonistID}
	var cancelled dungeons.Party
	request(http.MethodPost, parties, owner.AccessToken, "removed-visit", invite, &cancelled, http.StatusOK)
	request(http.MethodDelete, parties+"/"+cancelled.ID+"/members/"+guest.ID, owner.AccessToken, "", nil, &cancelled, http.StatusOK)
	var retryInvite dungeons.Party
	request(http.MethodPost, parties, owner.AccessToken, "removed-visit", invite, &retryInvite, http.StatusOK)
	if len(cancelled.Members) != 1 || retryInvite.ID != cancelled.ID || len(retryInvite.Members) != 1 {
		t.Fatal("the preparation roster changed after the original invitation was replayed")
	}
	var disconnectOwner func()
	var resumeOwner func()
	var homeID string
	var homeX, homeZ int32
	start := func(key string) (dungeons.Party, admission.Grant, admission.Grant) {
		t.Helper()
		var party dungeons.Party
		request(http.MethodPost, parties, owner.AccessToken, key, invite, &party, http.StatusOK)
		var duplicate dungeons.Party
		request(http.MethodPost, parties, owner.AccessToken, key, invite, &duplicate, http.StatusOK)
		if duplicate.ID != party.ID || len(party.Members) != 2 || party.Started {
			t.Fatalf("unexpected invitation or retry: %+v / %+v", party, duplicate)
		}
		partyPath := parties + "/" + party.ID
		guestReadyPath := partyPath + "/ready"
		if lateEntry {
			guestReadyPath = "/v1/rooms/" + guestRoot.Room.ID + "/dungeon-parties/" + party.ID + "/ready"
		}
		accept := "/v1/dungeon-parties/" + party.ID + "/accept"
		var notices []struct {
			Kind string
			Data struct {
				Data struct {
					PartyID string `json:"party_id"`
				}
			}
		}
		request(http.MethodGet, "/v1/social/notifications", guest.AccessToken, "", nil, &notices, http.StatusOK)
		notifications := 0
		for _, notice := range notices {
			if notice.Kind == "dungeon_party_invite" && notice.Data.Data.PartyID == party.ID {
				notifications++
			}
		}
		if notifications != 1 {
			t.Fatalf("expected one invitation notification after retry, got %d", notifications)
		}
		request(http.MethodPost, partyPath+"/start", owner.AccessToken, "", ownerInput, nil, http.StatusConflict)
		request(http.MethodPut, partyPath+"/ready", outsider.AccessToken, "", map[string]any{
			"ready": true, "character_id": outsiderSave.ProtagonistID}, nil, http.StatusNotFound)
		request(http.MethodPut, guestReadyPath, guest.AccessToken, "", map[string]any{
			"ready": true, "character_id": guestSave.ProtagonistID}, nil, http.StatusConflict)
		request(http.MethodPost, accept, outsider.AccessToken, "", nil, nil, http.StatusNotFound)
		for range 2 {
			request(http.MethodPost, accept, guest.AccessToken, "", nil, &party, http.StatusOK)
		}
		checkAccepted := false
		for _, member := range party.Members {
			if member.Account == guest.ID {
				checkAccepted = member.Accepted && member.Character == ""
			}
		}
		if !checkAccepted {
			t.Fatalf("accepted member did not enter preparation: %+v", party)
		}
		var home admission.Grant
		var awayHealth int32
		if fromHome {
			waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, guestHall.Room.ID)
			enterHome := "/v1/player-save/world-visits/" + guest.ID + "/maps/forest-home/enter"
			request(http.MethodPost, enterHome, guest.AccessToken, "", nil, &home, http.StatusOK)
			homeLink, homeConn, welcome := joinCampaignFixture(t, ctx, client, home, nil)
			waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, home.Room.ID)
			body := controlledFixtureActor(welcome.Baseline)
			view := combat.ReadView(netcode.ActorState{Data: body.GetData()})
			if home.Room.ParentRoom != "" || home.Room.WorldID == guestSave.WorldID || view.GetMaxHealth() != 0 || view.GetHealth() != 0 ||
				view.GetAwaitingFormationSwitch() || view.GetReviveAtTick() != 0 {
				t.Fatalf("home was not independent and free of health state: %+v %v", home.Room, view)
			}
			// The starter beacon may heal the first adventure admission.
			// Seed a wounded adventure save while the Home seat is active.
			awayHealth = 137
			if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_character_vitals(character_id,health) VALUES($1,$2)
				ON CONFLICT(character_id) DO UPDATE SET health=EXCLUDED.health`, guestSave.ProtagonistID, awayHealth); err != nil {
				t.Fatal(err)
			}
			sendUDP(t, homeLink, homeConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: welcome.Baseline.Epoch, Sequence: 1, X: 1}}})
			waitForUDP(t, ctx, homeLink, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
				return controlledFixtureActor(p.GetSnapshot()).GetX() >= 200
			})
			sendUDP(t, homeLink, homeConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: welcome.Baseline.Epoch, Sequence: 2}}})
			stopped := waitForUDP(t, ctx, homeLink, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
				return p.GetSnapshot().GetLastMoveSequence() == 2
			}).GetSnapshot()
			body = controlledFixtureActor(stopped)
			homeID, homeX, homeZ = home.Room.WorldID, body.GetX(), body.GetZ()
			var outsiderWorld gameEntry
			request(http.MethodPost, "/v1/player-save/continue", outsider.AccessToken, "", struct{}{}, &outsiderWorld, http.StatusOK)
			joinCampaignFixture(t, ctx, client, outsiderWorld.Grant, nil)
			waitForEnteredVisitSeat(t, ctx, store.DB(), outsiderSave.ProtagonistID, outsiderWorld.Grant.Room.ID)
			visitOther := "/v1/player-save/world-visits/" + outsider.ID + "/maps/forest-home"
			var otherHome admission.Grant
			request(http.MethodPost, visitOther+"/enter", outsider.AccessToken, "", nil, &otherHome, http.StatusOK)
			joinCampaignFixture(t, ctx, client, otherHome, nil)
			waitForEnteredVisitSeat(t, ctx, store.DB(), outsiderSave.ProtagonistID, otherHome.Room.ID)
			homeSettings := "/v1/personal-worlds/" + otherHome.Room.WorldID + "/maps/forest-home"
			request(http.MethodPut, homeSettings+"/visit-policy", outsider.AccessToken, "", map[string]string{"policy": "anyone_request"},
				nil, http.StatusBadRequest)
			request(http.MethodPut, homeSettings+"/visit-policy", outsider.AccessToken, "", map[string]string{"policy": "friends_request"},
				nil, http.StatusOK)
			request(http.MethodPost, visitOther+"/enter", guest.AccessToken, "", nil, nil, http.StatusForbidden)
			request(http.MethodPost, "/v1/social/friends/"+guest.ID+"/request", outsider.AccessToken, "", nil, nil, http.StatusNoContent)
			request(http.MethodPost, "/v1/social/friends/"+outsider.ID+"/accept", guest.AccessToken, "", nil, nil, http.StatusNoContent)
			request(http.MethodPost, visitOther, guest.AccessToken, "", nil, nil, http.StatusNoContent)
			request(http.MethodPut, homeSettings+"/visit-requests/"+guest.ID, outsider.AccessToken, "",
				map[string]bool{"allow": true}, nil, http.StatusNoContent)
			request(http.MethodDelete, "/v1/sessions/current", outsider.AccessToken, "", nil, nil, http.StatusNoContent)
			var visiting admission.Grant
			request(http.MethodPost, visitOther+"/enter", guest.AccessToken, "", nil, &visiting, http.StatusOK)
			joinCampaignFixture(t, ctx, client, visiting, nil)
			waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, visiting.Room.ID)
			if visiting.Room.WorldID != otherHome.Room.WorldID {
				t.Fatal("Home-to-Home travel selected the host's adventure world")
			}
			request(http.MethodPost, "/v1/player-save/world-visits/current/return", guest.AccessToken, "", nil, &home, http.StatusOK)
			_, _, resumed := joinCampaignFixture(t, ctx, client, home, nil)
			waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, home.Room.ID)
			body = controlledFixtureActor(resumed.Baseline)
			if home.Room.WorldID != homeID || body.GetX() != homeX || body.GetZ() != homeZ {
				t.Fatalf("the Home visit did not resume from the original position: %+v", body)
			}
			guestReadyPath = "/v1/rooms/" + home.Room.ID + "/dungeon-parties/" + party.ID + "/ready"
		}
		request(http.MethodPut, guestReadyPath, guest.AccessToken, "", map[string]any{
			"ready": true, "character_id": guestSave.ProtagonistID,
			"lineup": game.DungeonSelection{Slots: []game.DungeonSlot{{Character: ownerSave.ProtagonistID}}},
		}, nil, http.StatusNotFound)
		guestReady := map[string]any{"ready": true, "character_id": guestSave.ProtagonistID,
			"lineup": game.DungeonSelection{Slots: []game.DungeonSlot{{Character: guestSave.ProtagonistID}}}}
		if key == "first-visit-trial" && !fromHome {
			for _, operation := range []string{"experience", "breakthrough", "skill", "constellation", "equipment-upgrade", "equipment-breakthrough", "equipment-refine"} {
				changeGear("preparing-"+operation, map[string]string{"operation": operation}, http.StatusConflict)
			}
		}
		request(http.MethodPut, guestReadyPath, guest.AccessToken, "", guestReady, nil, http.StatusOK)
		if badge != "" && key == "first-visit-trial" {
			request(http.MethodPost, equipment+"/"+badge+"/lock", guest.AccessToken, "unlock-before-start",
				map[string]bool{"locked": false}, nil, http.StatusOK)
			changeGear("destroy-while-ready", map[string]string{"operation": "equipment-destroy", "item": badge}, http.StatusConflict)
			request(http.MethodPut, partyPath+"/ready", guest.AccessToken, "", map[string]any{
				"ready": false, "character_id": guestSave.ProtagonistID}, nil, http.StatusOK)
			changeGear("destroy-before-start", map[string]string{"operation": "equipment-destroy", "item": badge})
			request(http.MethodPut, partyPath+"/ready", guest.AccessToken, "", guestReady, nil, http.StatusOK)
		}
		request(http.MethodPut, partyPath+"/ready", owner.AccessToken, "", map[string]any{
			"ready": true, "character_id": ownerSave.ProtagonistID}, nil, http.StatusOK)
		request(http.MethodPut, partyPath+"/ready", owner.AccessToken, "", map[string]any{
			"ready": false, "character_id": ownerSave.ProtagonistID}, nil, http.StatusOK)
		request(http.MethodPut, partyPath+"/ready", owner.AccessToken, "", map[string]any{
			"ready": true, "character_id": ownerSave.ProtagonistID,
			"lineup": game.DungeonSelection{Slots: []game.DungeonSlot{{Character: ownerSave.ProtagonistID}}}}, nil, http.StatusOK)
		request(http.MethodPost, partyPath+"/start", owner.AccessToken, "", ownerInput, &party, http.StatusOK)
		var a, b, repeated admission.Grant
		request(http.MethodPut, partyPath+"/enter", owner.AccessToken, "", ownerInput, &a, http.StatusOK)
		link, _, welcome := joinCampaignFixture(t, ctx, client, a, nil)
		disconnectOwner = func() { link.Close() }
		resumeOwner = func() {
			t.Helper()
			_, _, resumed := joinCampaignFixture(t, ctx, client, a, welcome.ResumeToken)
			if resumed.ActorId != welcome.ActorId || resumed.Baseline.Epoch != welcome.Baseline.Epoch {
				t.Fatal("the host lost the original seat after dropping its transport")
			}
		}
		if lateEntry {
			initialHealth := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(welcome.Baseline).GetData()}).GetHealth()
			waitForUDP(t, ctx, link, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message }, func(packet *wire.Packet) bool {
				frame := packet.GetSnapshot()
				if frame == nil || frame.Tick < welcome.Baseline.Tick+2*uint64(welcome.TicksPerSecond) {
					return false
				}
				fighter := controlledFixtureActor(frame)
				if fighter == nil || combat.ReadView(netcode.ActorState{Data: fighter.Data}).GetHealth() != initialHealth || fighter.MoveUnitsPerTick != 0 {
					t.Fatal("the dungeon started while the invited teammate was still loading")
				}
				return true
			})
			gather := "/v1/rooms/" + guestRoot.Room.ID + "/dungeon-parties/" + party.ID + "/enter"
			var staged, stagedAgain admission.Grant
			request(http.MethodPut, gather, guest.AccessToken, "", guestInput, &staged, http.StatusOK)
			request(http.MethodPut, gather, guest.AccessToken, "", guestInput, &stagedAgain, http.StatusOK)
			if staged.Room.ID != hall.Room.ID || staged.Ticket != stagedAgain.Ticket {
				t.Fatalf("the prepared guest did not receive a stable stop at the entrance: %+v", staged)
			}
			_, _, gathered := joinCampaignFixture(t, ctx, client, staged, nil)
			if location := controlledFixtureActor(gathered.Baseline); location.GetX() != 200 {
				t.Fatalf("the group transfer landed outside the entrance: %+v", location)
			}
		}
		if fromHome {
			path := "/v1/rooms/" + home.Room.ID + "/dungeon-parties/" + party.ID + "/enter"
			var staged, retry admission.Grant
			request(http.MethodPut, path, guest.AccessToken, "", guestInput, &staged, http.StatusOK)
			request(http.MethodPut, path, guest.AccessToken, "", guestInput, &retry, http.StatusOK)
			if staged.Room.ID != hall.Room.ID || retry.Ticket != staged.Ticket {
				t.Fatalf("the prepared Home member did not receive a replayable entrance ticket: %+v", staged)
			}
			_, _, gathered := joinCampaignFixture(t, ctx, client, staged, nil)
			body := controlledFixtureActor(gathered.Baseline)
			if body.GetX() != 200 || combat.ReadView(netcode.ActorState{Data: body.GetData()}).GetHealth() != awayHealth {
				t.Fatalf("the party gather lost the entrance or adventure health: %+v", body)
			}
		}
		request(http.MethodPut, partyPath+"/enter", guest.AccessToken, "", guestInput, &b, http.StatusOK)
		request(http.MethodPut, partyPath+"/enter", guest.AccessToken, "", guestInput, &repeated, http.StatusOK)
		if lateEntry {
			var location int32
			if err := store.DB().QueryRowContext(ctx, `SELECT x FROM player_world_safe_points
				WHERE world_id=$1 AND account_id=$2 AND map_key='entry-hall'`, ownerSave.WorldID, guest.ID).Scan(&location); err != nil || location != 200 {
				t.Fatalf("the guest's actual stop did not become their safe point before entry: %d (%v)", location, err)
			}
		}
		if a.Room.ID != b.Room.ID || party.ActivityRoom != a.Room.ID || a.Room.ParentRoom != hall.Room.ID ||
			a.Room.WorldID != "" || a.Room.Personal || !a.Room.Unlisted || a.Room.Node.ID != hall.Room.Node.ID ||
			repeated.Ticket != b.Ticket || b.Ticket == "" {
			t.Fatalf("the invited group did not receive one independent instance: %+v / %+v", a.Room, b.Room)
		}
		if !fromHome {
			request(http.MethodPost, "/v1/rooms/"+a.Room.ID+"/reservations", outsider.AccessToken, "", outsiderInput, nil, http.StatusForbidden)
		}
		return party, a, b
	}
	party, a, b := start("first-visit-trial")
	peer, connection, first := joinCampaignFixture(t, ctx, client, b, nil)
	if fromHome {
		var backA, backB, own admission.Grant
		exit := "/v1/rooms/" + party.ActivityRoom + "/activity-exit"
		request(http.MethodPut, exit, guest.AccessToken, "", guestInput, &backB, http.StatusOK)
		joinCampaignFixture(t, ctx, client, backB, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, backB.Room.ID)
		request(http.MethodPut, exit, owner.AccessToken, "", ownerInput, &backA, http.StatusOK)
		joinCampaignFixture(t, ctx, client, backA, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), ownerSave.ProtagonistID, backA.Room.ID)
		request(http.MethodPost, "/v1/player-save/world-visits/current/return", guest.AccessToken, "", nil, &own, http.StatusOK)
		_, _, backHome := joinCampaignFixture(t, ctx, client, own, nil)
		body := controlledFixtureActor(backHome.Baseline)
		if own.Room.WorldID != homeID || body.GetX() != homeX || body.GetZ() != homeZ {
			t.Fatalf("the guest's original Home departure coordinates were lost: %+v", body)
		}
		waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, own.Room.ID)
		var guestVisit admission.Grant
		request(http.MethodPost, "/v1/player-save/world-visits/"+owner.ID+"/enter", guest.AccessToken, "", nil, &guestVisit, http.StatusOK)
		joinCampaignFixture(t, ctx, client, guestVisit, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), guestSave.ProtagonistID, guestVisit.Room.ID)
		request(http.MethodDelete, "/v1/sessions/current", owner.AccessToken, "", nil, nil, http.StatusNoContent)
		awaitRecovery(t, ctx, func() bool {
			var ended bool
			err := store.DB().QueryRowContext(ctx, `SELECT ended_by_owner_offline AND token='' AND NOT EXISTS (
				SELECT 1 FROM hosted_seats h WHERE h.character_id=$1) FROM personal_world_memberships WHERE character_id=$1`,
				guestSave.ProtagonistID).Scan(&ended)
			return err == nil && ended
		})
		var recovered gameEntry
		request(http.MethodPost, "/v1/player-save/continue", guest.AccessToken, "", struct{}{}, &recovered, http.StatusOK)
		_, _, resumed := joinCampaignFixture(t, ctx, client, recovered.Grant, nil)
		body = controlledFixtureActor(resumed.Baseline)
		if recovered.Grant.Room.WorldID != homeID || body.GetX() != homeX || body.GetZ() != homeZ {
			t.Fatalf("losing the guest seat did not restore the Home origin: %+v", body)
		}
		return
	}
	request(http.MethodDelete, "/v1/social/friends/"+owner.ID, guest.AccessToken, "", nil, nil, http.StatusConflict)
	for _, operation := range []string{"equipment", "experience", "equipment-upgrade"} {
		request(http.MethodPost, "/v1/rooms/"+b.Room.ID+"/character-growth", guest.AccessToken, "in-dungeon-"+operation,
			map[string]any{"seat_character_id": guestSave.ProtagonistID,
				"change": map[string]string{"character": guestSave.ProtagonistID, "operation": operation}}, nil, http.StatusConflict)
	}
	if ownerLeaves {
		source := "/v1/rooms/" + a.Room.ID
		observe := source + "/exploration?character_id=" + guestSave.ProtagonistID
		awaitRecovery(t, ctx, func() bool {
			var status game.ExplorationStatus
			request(http.MethodGet, observe, guest.AccessToken, "", nil, &status, http.StatusOK)
			return status.DungeonRun != nil && status.DungeonRun.Phase == combat.DungeonFighting
		})
		request(http.MethodDelete, source+"/members/"+ownerSave.ProtagonistID, owner.AccessToken, "", nil, nil, http.StatusNoContent)
		awaitRecovery(t, ctx, func() bool {
			var held string
			err := store.DB().QueryRowContext(ctx, "SELECT room_id FROM hosted_seats WHERE character_id=$1",
				guestSave.ProtagonistID).Scan(&held)
			return err == nil && held == hall.Room.ID
		})
		var back admission.Grant
		request(http.MethodPut, source+"/activity-exit", guest.AccessToken, "", guestInput, &back, http.StatusOK)
		joinCampaignFixture(t, ctx, client, back, nil)
		return
	}
	if lateEntry {
		observe := "/v1/rooms/" + a.Room.ID + "/exploration?character_id=" + guestSave.ProtagonistID
		awaitRecovery(t, ctx, func() bool {
			var status game.ExplorationStatus
			request(http.MethodGet, observe, guest.AccessToken, "", nil, &status, http.StatusOK)
			return status.DungeonRun != nil && status.DungeonRun.Phase == combat.DungeonFighting
		})
		disconnectOwner()
		defeatDungeonWarden(t, ctx, peer, connection)
		var status game.ExplorationStatus
		request(http.MethodGet, observe, guest.AccessToken, "", nil, &status, http.StatusOK)
		if status.DungeonRun == nil || status.DungeonRun.Phase != combat.DungeonFighting {
			t.Fatalf("the host's dropped transport changed the guest's encounter: %+v", status.DungeonRun)
		}
		resumeOwner()
		return
	}

	var public struct{ Match *matchmaking.Status }
	request(http.MethodPost, "/v1/activities/trial/enter", outsider.AccessToken, "", map[string]string{"play": "multiplayer"}, &public, http.StatusOK)
	if public.Match == nil || public.Match.State != "queued" || public.Match.Grant != nil {
		t.Fatalf("public matchmaking treated the private world party as an available instance: %+v", public.Match)
	}
	request(http.MethodDelete, "/v1/matchmaking/current", outsider.AccessToken, "", nil, nil, http.StatusNoContent)
	var solo struct{ Grant admission.Grant }
	request(http.MethodPost, "/v1/activities/trial/enter", outsider.AccessToken, "", map[string]string{"play": "solo"}, &solo, http.StatusOK)
	if solo.Grant.Room.ID == a.Room.ID || solo.Grant.Room.ParentRoom != "" || solo.Grant.Room.WorldID != "" {
		t.Fatalf("solo was not allocated independently: %+v", solo.Grant.Room)
	}
	joinCampaignFixture(t, ctx, client, solo.Grant, nil)
	var soloReturn admission.Grant
	request(http.MethodPut, "/v1/rooms/"+solo.Grant.Room.ID+"/activity-exit", outsider.AccessToken, "", outsiderInput, &soloReturn, http.StatusOK)
	if soloReturn.Room.WorldID != outsiderSave.WorldID || !soloReturn.Room.Personal {
		t.Fatalf("the solo player did not return to their own world: %+v", soloReturn.Room)
	}
	joinCampaignFixture(t, ctx, client, soloReturn, nil)
	check := func() int32 {
		t.Helper()
		actor := controlledFixtureActor(first.Baseline)
		view := combat.ReadView(netcode.ActorState{Data: actor.GetData()})
		if actor.GetX() != -1600 || view.GetHealth() != guestHealth {
			t.Fatalf("the guest's health and dungeon spawn did not transfer: %+v", actor)
		}
		if view.GetAttackDamage() != 10 {
			t.Fatalf("the fresh ready confirmation did not apply the updated equipment: %v", view)
		}
		return view.GetHealth()
	}
	check()
	// Let both saved-map runtimes pass through maintenance with every
	// player in the nested transient instance.
	waitForUDP(t, ctx, peer, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool { return packet.GetSnapshot().GetTick() >= first.Baseline.GetTick()+180 })
	var held int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM hosted_rooms WHERE id IN ($1,$2)",
		root.Room.ID, hall.Room.ID).Scan(&held); err != nil || held != 2 {
		t.Fatalf("an active dungeon lost its linked source or root map: %d (%v)", held, err)
	}
	peer.Close()
	_, _, resumed := joinCampaignFixture(t, ctx, client, b, first.ResumeToken)
	if resumed.ActorId != first.ActorId || resumed.Baseline.Epoch != first.Baseline.Epoch {
		t.Fatal("the guest did not resume the same dungeon seat")
	}
	exit := "/v1/rooms/" + party.ActivityRoom + "/activity-exit"
	var backA, backB, replayB admission.Grant
	request(http.MethodPut, exit, guest.AccessToken, "", guestInput, &backB, http.StatusOK)
	request(http.MethodPut, exit, guest.AccessToken, "", guestInput, &replayB, http.StatusOK)
	if backB.Room.ID != hall.Room.ID || backB.Room.WorldID != ownerSave.WorldID || replayB.Ticket != backB.Ticket {
		t.Fatalf("the visitor did not receive an idempotent return to the original map: %+v", backB.Room)
	}
	_, _, welcome := joinCampaignFixture(t, ctx, client, backB, nil)
	returned := controlledFixtureActor(welcome.Baseline)
	if returned.GetX() != 0 || combat.ReadView(netcode.ActorState{Data: returned.GetData()}).GetHealth() != guestHealth {
		t.Fatalf("the visitor did not return to their recorded safe point with existing health: %+v", returned)
	}
	request(http.MethodPut, exit, owner.AccessToken, "", ownerInput, &backA, http.StatusOK)
	joinCampaignFixture(t, ctx, client, backA, nil)
	awaitRecovery(t, ctx, func() bool {
		var disposed bool
		err := store.DB().QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM hosted_rooms WHERE id=$1)", a.Room.ID).Scan(&disposed)
		return err == nil && disposed
	})
	party, _, b = start("second-visit-trial")
	_, _, later := joinCampaignFixture(t, ctx, client, b, nil)
	if view := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(later.Baseline).GetData()}); view.GetAttackDamage() != 10 {
		t.Fatalf("a new party kept equipment from the previous run: %v", view)
	}
	request(http.MethodDelete, "/v1/sessions/current", owner.AccessToken, "", nil, nil, http.StatusNoContent)
	exit = "/v1/rooms/" + party.ActivityRoom + "/activity-exit"
	var safe admission.Grant
	request(http.MethodPut, exit, guest.AccessToken, "", guestInput, &safe, http.StatusOK)
	if !safe.Room.Personal || safe.Room.WorldID != guestSave.WorldID || safe.Room.Mode != "expedition" {
		t.Fatalf("the guest of an offline owner did not return to their own safe world: %+v", safe.Room)
	}
	joinCampaignFixture(t, ctx, client, safe, nil)
	var count int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM hosted_seats WHERE character_id=$1 AND room_id=$2",
		guestSave.ProtagonistID, safe.Room.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("extra or missing durable seat on return: %d (%v)", count, err)
	}
}

const dungeonFixtureMaps = `{"format_version":1,"maps":[
  {"key":"expedition","name":"Forest","capacity":4,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
   "camp":{"x":0,"z":0},"guards":[{"x":4200,"z":0}],"detection_range":1000,"portals":[{"key":"to-hall","name":"Hall","destination":"entry-hall","position":{"x":0,"z":0},"arrival":{"x":0,"z":0},"radius":1600}]},
  {"key":"entry-hall","name":"Hall","parent":"expedition","capacity":4,"bounds":{"min":{"x":-4000,"z":-2000},"max":{"x":4000,"z":2000}},
   "camp":{"x":0,"z":0},"guards":[{"x":3000,"z":0}],"detection_range":1000,
   "portals":[{"key":"to-forest","name":"Forest","destination":"expedition","position":{"x":-1000,"z":0},"arrival":{"x":0,"z":0},"radius":400}]},
  {"key":"trial","name":"Stone Trial","capacity":4,"bounds":{"min":{"x":-4000,"z":-2000},"max":{"x":4000,"z":2000}},
   "camp":{"x":-1600,"z":0},"guards":[{"x":3000,"z":0}],"guard_spawn_keys":["warden"],"detection_range":1000}]}`
