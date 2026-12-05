//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresWorldVisitApprovalMovesAcrossHostsAndPreservesOrigin(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, stop := context.WithTimeout(t.Context(), 55*time.Second)
	defer stop()
	store, work, executable, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	maps := filepath.Join(work, "visit-maps.json")
	if err := os.WriteFile(maps, []byte(dungeonFixtureMaps), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, _ := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"room_defaults": map[string]int{"resume_ticks": 240},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": maps, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition", "entry-hall"}}})
	if err := os.WriteFile(config, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	a, _ := startProductionRecoveryHost(t, ctx, executable, config, work, rand.Text())
	b, _ := startProductionRecoveryHost(t, ctx, executable, config, work, rand.Text())
	front := dungeonRewardFixture{ctx: ctx, store: store, origin: a}
	second := dungeonRewardFixture{ctx: ctx, store: store, origin: b}
	owner, guest, other := front.createPilot(t), front.createPilot(t), front.createPilot(t)
	giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], owner.session.ID, guest.session.ID, other.session.ID)
	client := testSockets(t)
	enter := func(pilot dungeonRewardPilot) admission.Grant {
		t.Helper()
		var open gameEntry
		front.call(t, http.MethodPost, "/v1/player-save/continue", pilot.session.AccessToken, struct{}{}, &open, http.StatusOK)
		return open.Grant
	}
	ownerRoot := enter(owner)
	otherRoot := enter(other)
	if ownerRoot.Room.Node.ID == otherRoot.Room.Node.ID {
		t.Fatal("the two visit destinations must be on different hosts")
	}
	otherLink, _, otherWelcome := joinCampaignFixture(t, ctx, client, otherRoot, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), other.character, otherRoot.Room.ID)
	const visits = "/v1/player-save/world-visits"
	front.call(t, http.MethodPost, visits+"/"+owner.session.ID, guest.session.AccessToken, nil, nil, http.StatusConflict)
	first := enter(guest)
	link, conn, welcome := joinCampaignFixture(t, ctx, client, first, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, first.Room.ID)
	move := func(sequence uint64, direction int32) {
		sendUDP(t, link, conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: welcome.Baseline.Epoch, Sequence: sequence, X: direction}}})
	}
	move(1, 1)
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return controlledFixtureActor(packet.GetSnapshot()).GetX() >= 300
	})
	move(2, 0)
	stopped := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return packet.GetSnapshot().GetLastMoveSequence() == 2
	}).GetSnapshot()
	origin := controlledFixtureActor(stopped)
	world := "/v1/personal-worlds/" + ownerRoot.Room.WorldID
	front.call(t, http.MethodPost, "/v1/social/friends/"+guest.session.ID+"/request", owner.session.AccessToken, nil, nil, http.StatusNoContent)
	front.call(t, http.MethodPost, "/v1/social/friends/"+owner.session.ID+"/accept", guest.session.AccessToken, nil, nil, http.StatusNoContent)
	front.call(t, http.MethodPut, world+"/visit-policy", owner.session.AccessToken, map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	front.call(t, http.MethodPost, visits+"/"+owner.session.ID+"/enter", guest.session.AccessToken, nil, nil, http.StatusConflict)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, first.Room.ID)
	front.call(t, http.MethodPut, world+"/visit-policy", owner.session.AccessToken, map[string]string{"policy": "anyone_request"}, nil, http.StatusOK)
	front.call(t, http.MethodPost, visits+"/"+owner.session.ID, guest.session.AccessToken, nil, nil, http.StatusNoContent)
	second.call(t, http.MethodPut, world+"/visit-requests/"+guest.session.ID, owner.session.AccessToken,
		map[string]bool{"allow": true}, nil, http.StatusConflict)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, first.Room.ID)
	joinCampaignFixture(t, ctx, client, ownerRoot, nil)
	var ownerChild admission.Grant
	second.call(t, http.MethodPost, "/v1/rooms/"+ownerRoot.Room.ID+"/portals/to-hall", owner.session.AccessToken,
		map[string]string{"character_id": owner.character}, &ownerChild, http.StatusOK, "visit-owner-to-hall")
	joinCampaignFixture(t, ctx, client, ownerChild, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), owner.character, ownerChild.Room.ID)
	waitForPlayingPresence(t, ctx, store.DB(), owner.session.ID)
	second.call(t, http.MethodPut, world+"/visit-requests/"+guest.session.ID, owner.session.AccessToken,
		map[string]bool{"allow": true}, nil, http.StatusNoContent)
	var approved admission.Grant
	awaitRecovery(t, ctx, func() bool {
		status, err := second.request(http.MethodGet, visits+"/current", guest.session.AccessToken, nil, &approved)
		return err == nil && status == http.StatusOK
	})
	if approved.Room.ID != ownerChild.Room.ID {
		t.Fatalf("approval landed outside the owner's safe map: %+v", approved.Room)
	}
	replacement := replaceDungeonDevice(t, second, guest)
	if replacement.Handoff == nil || replacement.Handoff.Room != approved.Room.ID {
		t.Fatal("device replacement lost the newly approved visit")
	}
	var freshVisit admission.Grant
	second.call(t, http.MethodGet, "/v1/rooms/"+approved.Room.ID+"/session-handoff/"+guest.character,
		replacement.AccessToken, nil, &freshVisit, http.StatusOK)
	if freshVisit.Ticket == "" || freshVisit.Ticket == approved.Ticket || freshVisit.Room.ID != approved.Room.ID {
		t.Fatalf("new device did not receive a rotated ticket for the approved room: %+v", freshVisit.Room)
	}
	second.call(t, http.MethodGet, visits+"/current", guest.session.AccessToken, nil, nil, http.StatusUnauthorized)
	guest.session = *replacement.Session
	approved = freshVisit
	_, _, arrived := joinCampaignFixture(t, ctx, client, approved, nil)
	if actor := controlledFixtureActor(arrived.Baseline); actor.GetX() != 0 || actor.GetZ() != 0 {
		t.Fatalf("approval ignored the owner's safe point: %+v", actor)
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, approved.Room.ID)
	awaitRecovery(t, ctx, func() bool {
		var arrived bool
		err := store.DB().QueryRowContext(ctx, `SELECT arrived FROM player_world_visit_moves WHERE account_id=$1 AND session_id=$2 AND target_room=$3`,
			guest.session.ID, guest.session.SessionID, approved.Room.ID).Scan(&arrived)
		return err == nil && arrived
	})
	front.call(t, http.MethodPost, "/v1/social/friends/"+guest.session.ID+"/request", other.session.AccessToken, nil, nil, http.StatusNoContent)
	front.call(t, http.MethodPost, "/v1/social/friends/"+other.session.ID+"/accept", guest.session.AccessToken, nil, nil, http.StatusNoContent)
	front.call(t, http.MethodPut, "/v1/personal-worlds/"+otherRoot.Room.WorldID+"/visit-policy", other.session.AccessToken,
		map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	// Close the destination when the request commits the source departure.
	// Both rooms stay live, so the rest of the transfer uses the production APIs.
	if _, err := store.DB().ExecContext(ctx, `CREATE FUNCTION close_visit_destination_after_departure() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN
		UPDATE world_states SET visit_policy='closed' WHERE id=NEW.target_world;
		RETURN NEW;
		END $$`); err != nil {
		t.Fatal(err)
	}
	removeClosure := func() {
		t.Helper()
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := store.DB().ExecContext(cleanup, `DROP TRIGGER IF EXISTS close_visit_destination ON player_world_visit_moves;
			DROP FUNCTION IF EXISTS close_visit_destination_after_departure()`); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(removeClosure)
	if _, err := store.DB().ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER close_visit_destination AFTER UPDATE OF released
		ON player_world_visit_moves FOR EACH ROW WHEN (NEW.released AND NOT OLD.released AND NEW.target_world='%s')
		EXECUTE FUNCTION close_visit_destination_after_departure()`, otherRoot.Room.WorldID)); err != nil {
		t.Fatal(err)
	}
	var safeReturn, replay admission.Grant
	entryPath := visits + "/" + other.session.ID + "/enter"
	second.call(t, http.MethodPost, entryPath, guest.session.AccessToken, nil, &safeReturn, http.StatusOK)
	second.call(t, http.MethodPost, entryPath, guest.session.AccessToken, nil, &replay, http.StatusOK)
	if safeReturn.Room.WorldID != first.Room.WorldID || safeReturn.Ticket == "" || replay.Ticket != safeReturn.Ticket {
		t.Fatalf("destination closure did not produce a repeatable return home: %+v", safeReturn.Room)
	}
	_, _, safeWelcome := joinCampaignFixture(t, ctx, client, safeReturn, nil)
	if actor := controlledFixtureActor(safeWelcome.Baseline); actor.GetX() != origin.GetX() || actor.GetZ() != origin.GetZ() {
		t.Fatalf("destination closure lost the guest's original departure point: %+v, expected %+v", actor, origin)
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, safeReturn.Room.ID)
	var seats int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM hosted_seats WHERE character_id=$1`, guest.character).Scan(&seats); err != nil || seats != 1 {
		t.Fatalf("destination closure left %d seats, want one (%v)", seats, err)
	}
	removeClosure()
	front.call(t, http.MethodPut, "/v1/personal-worlds/"+otherRoot.Room.WorldID+"/visit-policy", other.session.AccessToken,
		map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	var withdrawn admission.Grant
	second.call(t, http.MethodPost, entryPath, guest.session.AccessToken, nil, &withdrawn, http.StatusOK)
	front.call(t, http.MethodPut, "/v1/personal-worlds/"+otherRoot.Room.WorldID+"/visit-policy", other.session.AccessToken,
		map[string]string{"policy": "closed"}, nil, http.StatusOK)
	staleLink, staleConn, err := client.Dial(withdrawn.Room.Node.UDP, true)
	if err != nil {
		t.Fatal(err)
	}
	defer staleLink.Close()
	ticket, err := base64.RawURLEncoding.DecodeString(withdrawn.Ticket)
	if err != nil {
		t.Fatal(err)
	}
	denied := waitForUDP(t, ctx, staleLink, func(event netcode.TransportEvent) bool {
		if event.Kind == netcode.Connected {
			sendUDP(t, staleLink, staleConn, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
				Version: netcode.ProtocolVersion, Room: withdrawn.Room.ID, Ticket: ticket,
			}}})
		}
		return event.Kind == netcode.Message
	}, func(p *wire.Packet) bool { return p.GetFailure() != nil || p.GetWelcome() != nil })
	if denied.GetFailure() == nil {
		t.Fatalf("the withdrawn destination accepted its old ticket: %v", denied)
	}
	awaitRecovery(t, ctx, func() bool {
		status, err := second.request(http.MethodGet, visits+"/current", guest.session.AccessToken, nil, &safeReturn)
		return err == nil && status == http.StatusOK
	})
	continued := enter(guest)
	if safeReturn.Ticket == withdrawn.Ticket || safeReturn.Room.WorldID != first.Room.WorldID || continued.Ticket != safeReturn.Ticket {
		t.Fatalf("current visit and continue did not replay the same return: %+v / %+v", safeReturn.Room, continued.Room)
	}
	_, _, safeWelcome = joinCampaignFixture(t, ctx, client, safeReturn, nil)
	if actor := controlledFixtureActor(safeWelcome.Baseline); actor.GetX() != origin.GetX() || actor.GetZ() != origin.GetZ() {
		t.Fatalf("withdrawal after issue lost the original position: %+v", actor)
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, safeReturn.Room.ID)
	front.call(t, http.MethodPut, "/v1/personal-worlds/"+otherRoot.Room.WorldID+"/visit-policy", other.session.AccessToken,
		map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	front.call(t, http.MethodPut, world+"/visit-policy", owner.session.AccessToken, map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	front.call(t, http.MethodPost, visits+"/"+owner.session.ID+"/enter", guest.session.AccessToken, nil, &approved, http.StatusOK)
	joinCampaignFixture(t, ctx, client, approved, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, approved.Room.ID)

	var next admission.Grant
	second.call(t, http.MethodPost, entryPath, guest.session.AccessToken, nil, &next, http.StatusOK)
	if next.Room.WorldID != otherRoot.Room.WorldID {
		t.Fatalf("the visitor could not move directly to a second owner's world: %+v", next.Room)
	}
	joinCampaignFixture(t, ctx, client, next, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, next.Room.ID)
	otherLink.Close()
	if _, err := store.DB().ExecContext(ctx, `UPDATE account_presence SET play_until=statement_timestamp()-interval '1 second'
		WHERE account_id=$1`, other.session.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, other.session.Identity); err != nil {
		t.Fatal(err)
	}
	// Let the live room maintenance observe the expired HTTP presence before
	// verifying the guest and then reattaching the owner's original link.
	deadline := time.Now().Add(1500 * time.Millisecond)
	awaitRecovery(t, ctx, func() bool { return !time.Now().Before(deadline) })
	var stillHeld string
	if err := store.DB().QueryRowContext(ctx, `SELECT room_id FROM authorized_personal_world_memberships
		WHERE character_id=$1`, guest.character).Scan(&stillHeld); err != nil || stillHeld != next.Room.ID {
		t.Fatalf("short owner disconnect ended the guest seat: %s (%v)", stillHeld, err)
	}
	reattached, _, backOnline := joinCampaignFixture(t, ctx, client, otherRoot, otherWelcome.ResumeToken)
	if backOnline.ActorId != otherWelcome.ActorId {
		t.Fatal("owner reconnect replaced the original seat")
	}
	var back admission.Grant
	second.call(t, http.MethodPost, visits+"/current/return", guest.session.AccessToken, nil, &back, http.StatusOK)
	_, _, returned := joinCampaignFixture(t, ctx, client, back, nil)
	if actor := controlledFixtureActor(returned.Baseline); back.Room.WorldID != first.Room.WorldID ||
		actor.GetX() != origin.GetX() || actor.GetZ() != origin.GetZ() {
		t.Fatalf("the visitor did not return to their original point: %+v, expected %+v", actor, origin)
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, back.Room.ID)
	front.call(t, http.MethodPost, visits+"/"+other.session.ID+"/enter", guest.session.AccessToken, nil, &next, http.StatusOK)
	joinCampaignFixture(t, ctx, client, next, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, next.Room.ID)
	reattached.Close()
	if _, err := store.DB().ExecContext(ctx, `UPDATE account_presence SET play_until=statement_timestamp()-interval '1 second'
		WHERE account_id=$1`, other.session.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, other.session.Identity); err != nil {
		t.Fatal(err)
	}
	awaitRecovery(t, ctx, func() bool {
		var expired bool
		err := store.DB().QueryRowContext(ctx, `SELECT ended_by_owner_offline AND token='' AND NOT EXISTS (
			SELECT 1 FROM hosted_seats s WHERE s.character_id=$1) FROM personal_world_memberships WHERE character_id=$1`, guest.character).Scan(&expired)
		return err == nil && expired
	})
	recovered := enter(guest)
	_, _, afterExpiry := joinCampaignFixture(t, ctx, client, recovered, nil)
	if actor := controlledFixtureActor(afterExpiry.Baseline); recovered.Room.WorldID != first.Room.WorldID ||
		actor.GetX() != origin.GetX() || actor.GetZ() != origin.GetZ() {
		t.Fatalf("owner reconnect expiry lost the visitor's original point: %+v, expected %+v", actor, origin)
	}
}

func waitForPlayingPresence(t *testing.T, ctx context.Context, db *sql.DB, account string) {
	t.Helper()
	awaitRecovery(t, ctx, func() bool {
		var playing bool
		err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM online_game_presence WHERE account_id=$1 AND in_game)", account).Scan(&playing)
		return err == nil && playing
	})
}

func TestPostgresRecoverVisitedWorldUsesEachPlayersSafePoint(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	maps := strings.Replace(personalRecoveryMap, `"world_objects":[`,
		`"world_objects":[{"key":"guest-beacon","name":"Shared beacon","position":{"x":0,"z":0},"radius":1200,
			"interaction":"members","reward_to":"owner","player_xp":17},`, 1)
	const coldMechanisms = 3_200
	var cold strings.Builder
	for i := range coldMechanisms {
		fmt.Fprintf(&cold, `{"key":"cold-%05d","name":"Cold mechanism","position":{"x":%d,"z":%d},"radius":200},`,
			i, 40_000+i%40*4_200, 30_000+i/40*4_200)
	}
	maps = strings.Replace(maps, `"world_objects":[`, `"world_objects":[`+cold.String(), 1)
	maps = strings.Replace(maps, `"max":{"x":8000,"z":8000}`, `"max":{"x":300000,"z":410000}`, 1)
	maps = strings.Replace(maps, `"guards":[{"x":500,"z":0},{"x":1050,"z":0}], "detection_range":100,`,
		`"guards":[{"x":500,"z":0},{"x":600,"z":1500}], "detection_range":250,
		"revival_points":[{"key":"quest-rest","position":{"x":0,"z":700},"radius":200,"automatic":true}],`, 1)
	if err := os.WriteFile(filepath.Join(work, "expedition.json"), []byte(maps), 0o600); err != nil {
		t.Fatal(err)
	}
	rawConfig, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(rawConfig, &settings); err != nil {
		t.Fatal(err)
	}
	var host map[string]json.RawMessage
	if err := json.Unmarshal(settings["host"], &host); err != nil {
		t.Fatal(err)
	}
	delete(host, "udp_ca")
	host["direct_ip"] = json.RawMessage("true")
	settings["host"], _ = json.Marshal(host)
	settings["gameplay"] = json.RawMessage(`{"enabled_modes":["expedition"],"quests":[{
		"key":"first-steps","kind":"main","name":"First steps","auto_accept":true,"required":true,
		"area":{"mode":"expedition","bounds":{"min":{"x":-500,"z":-500},"max":{"x":500,"z":500}}},
		"steps":[{"key":"waypoint","mode":"expedition","text":"Find camp","reach":{"position":{"x":0,"z":0},"radius":200}}]
	},{
		"key":"bounded-side","kind":"side","name":"Bounded side quest","entry":{"trigger":"on_accept"},
		"area":{"mode":"expedition","bounds":{"min":{"x":-800,"z":400},"max":{"x":800,"z":2200}}},
		"steps":[{"key":"hunt","mode":"expedition","text":"Defeat a guard","defeats":1}]
	}]}`)
	rawConfig, err = json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, rawConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	origin, process := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	front := dungeonRewardFixture{ctx: ctx, store: store, origin: origin}
	owner, guest := front.createPilot(t), front.createPilot(t)
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO expedition_object_states(world_id,map_key,object_key,revision)
		SELECT w.id,w.mode_key,'cold-'||lpad(i::text,5,'0'),w.revision
		FROM world_states w JOIN player_saves s ON s.world_id=w.id CROSS JOIN generate_series(0,$2::integer-1) i WHERE s.account_id=$1`,
		owner.session.ID, coldMechanisms); err != nil {
		t.Fatal(err)
	}
	giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], owner.session.ID, guest.session.ID)
	sockets := testSockets(t)
	enter := func(pilot dungeonRewardPilot) (admission.Grant, *wire.Welcome) {
		var entry gameEntry
		front.call(t, http.MethodPost, "/v1/player-save/continue", pilot.session.AccessToken, struct{}{}, &entry, http.StatusOK)
		_, _, welcome := joinCampaignFixture(t, ctx, sockets, entry.Grant, nil)
		waitForEnteredVisitSeat(t, ctx, store.DB(), pilot.character, entry.Grant.Room.ID)
		return entry.Grant, welcome
	}
	front.call(t, http.MethodPut, "/v1/quests/bounded-side", guest.session.AccessToken, nil, nil, http.StatusForbidden)
	original, _ := enter(owner)
	enter(guest)
	waitForPlayingPresence(t, ctx, store.DB(), owner.session.ID)
	worldPath := "/v1/personal-worlds/" + original.Room.WorldID
	front.call(t, http.MethodPost, "/v1/social/friends/"+guest.session.ID+"/request", owner.session.AccessToken, nil, nil, http.StatusNoContent)
	front.call(t, http.MethodPost, "/v1/social/friends/"+owner.session.ID+"/accept", guest.session.AccessToken, nil, nil, http.StatusNoContent)
	front.call(t, http.MethodPut, worldPath+"/visit-policy", owner.session.AccessToken, map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	var visit admission.Grant
	front.call(t, http.MethodPost, "/v1/player-save/world-visits/"+owner.session.ID+"/enter", guest.session.AccessToken, nil, &visit, http.StatusOK)
	joinCampaignFixture(t, ctx, sockets, visit, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, visit.Room.ID)
	if visit.Room.ID != original.Room.ID {
		t.Fatal("guest did not share the source authority")
	}
	experience := func(player dungeonRewardPilot) int64 {
		var current int64
		if err := store.DB().QueryRowContext(ctx, "SELECT player_experience FROM player_saves WHERE account_id=$1", player.session.ID).
			Scan(&current); err != nil {
			t.Fatal(err)
		}
		return current
	}
	ownerXP, guestXP := experience(owner), experience(guest)
	action := "/v1/rooms/" + visit.Room.ID + "/world-objects/"
	input := map[string]string{"character_id": guest.character}
	front.call(t, http.MethodPost, action+"survey-beacon", guest.session.AccessToken, input, nil, http.StatusForbidden, "closed-mechanism")
	var activated exploration.MechanismReceipt
	front.call(t, http.MethodPost, action+"guest-beacon", guest.session.AccessToken, input, &activated, http.StatusOK, "shared-mechanism")
	if activated.Revision == 0 || experience(owner) != ownerXP+17 || experience(guest) != guestXP {
		t.Fatalf("shared mechanism credited the wrong player: %+v", activated)
	}
	front.call(t, http.MethodPost, action+"guest-beacon", guest.session.AccessToken, input, nil, http.StatusOK, "shared-mechanism")
	if experience(owner) != ownerXP+17 {
		t.Fatal("replaying the mechanism awarded experience twice")
	}
	returning := front.createPilot(t)
	if _, err := store.DB().ExecContext(ctx, `UPDATE personal_world_positions SET z=1000 WHERE character_id=$1`, returning.character); err != nil {
		t.Fatal(err)
	}
	enter(returning)
	var returningQuest quests.View
	front.call(t, http.MethodPut, "/v1/quests/bounded-side", returning.session.AccessToken, nil, &returningQuest, http.StatusOK)

	replacement, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = process.Wait()
	// Seed the saved locations of the two players on the stopped authority.
	for _, record := range []struct {
		pilot dungeonRewardPilot
		z     int32
	}{{owner, -1500}, {guest, 1500}} {
		if _, err := store.DB().ExecContext(ctx, `UPDATE player_world_safe_points SET map_key=$3,x=0,y=0,z=$4
			WHERE world_id=$1 AND account_id=$2`, original.Room.WorldID, record.pilot.session.ID, original.Room.Mode, record.z); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO player_character_vitals(character_id,health) VALUES ($1,1),($2,0)
		ON CONFLICT (character_id) DO UPDATE SET health=EXCLUDED.health`, guest.character, returning.character); err != nil {
		t.Fatal(err)
	}
	for _, record := range []struct{ statement, id string }{
		{`UPDATE personal_world_positions SET z=0 WHERE character_id=$1`, returning.character},
		{`UPDATE player_world_safe_points SET z=0 WHERE account_id=$1`, returning.session.ID},
	} {
		if _, err := store.DB().ExecContext(ctx, record.statement, record.id); err != nil {
			t.Fatal(err)
		}
	}
	target := dungeonRewardFixture{ctx: ctx, store: store, origin: replacement}
	recoverPlayer := func(pilot dungeonRewardPilot) admission.Grant {
		t.Helper()
		var grant admission.Grant
		var lastCode int
		awaitRecovery(t, ctx, func() bool {
			status, err := target.request(http.MethodPost, worldPath+"/recover", pilot.session.AccessToken,
				map[string]string{"character_id": pilot.character, "room_id": original.Room.ID}, &grant)
			if status != lastCode {
				t.Logf("recover %s HTTP %d (%v)", pilot.character, status, err)
				lastCode = status
			}
			return err == nil && status == http.StatusOK
		})
		return grant
	}
	ownerRecovered, guestRecovered := recoverPlayer(owner), recoverPlayer(guest)
	checkLanding := func(grant admission.Grant, welcome *wire.Welcome, z int32) {
		t.Helper()
		actor := controlledFixtureActor(welcome.Baseline)
		if grant.Room.WorldID != original.Room.WorldID || grant.Room.ID == original.Room.ID || actor.GetZ() != z {
			t.Fatalf("recover reported the wrong world or safe point: room=%+v actor=%+v want Z=%d", grant.Room, actor, z)
		}
	}
	guestLink, guestConn, guestWelcome := joinCampaignFixture(t, ctx, sockets, guestRecovered, nil)
	checkLanding(guestRecovered, guestWelcome, 1500)
	_, _, ownerWelcome := joinCampaignFixture(t, ctx, sockets, ownerRecovered, nil)
	checkLanding(ownerRecovered, ownerWelcome, -1500)
	if ownerRecovered.Room.ID != guestRecovered.Room.ID {
		t.Fatal("recovery allocated two rooms for the same world")
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, guestRecovered.Room.ID)
	target.call(t, http.MethodPost, "/v1/rooms/"+guestRecovered.Room.ID+"/world-objects/guest-beacon",
		guest.session.AccessToken, input, &activated, http.StatusOK, "shared-mechanism")
	if experience(owner) != ownerXP+17 {
		t.Fatal("the reopened room lost the existing mechanism receipt")
	}
	var savedCold int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM expedition_object_states
		WHERE world_id=$1 AND map_key=$2 AND object_key LIKE 'cold-%'`, original.Room.WorldID, original.Room.Mode).Scan(&savedCold); err != nil || savedCold != coldMechanisms {
		t.Fatalf("the world did not retain all %d cold mechanisms: %d (%v)", coldMechanisms, savedCold, err)
	}
	target.call(t, http.MethodPut, "/v1/quests/bounded-side", owner.session.AccessToken, nil, nil, http.StatusConflict)
	var view quests.View
	target.call(t, http.MethodPut, "/v1/quests/bounded-side", guest.session.AccessToken, nil, &view, http.StatusOK)
	if view.Status != "entered" || view.Attempt == 0 {
		t.Fatalf("accepting from the live activity area did not start the quest: %+v", view)
	}
	var hasReceipt bool
	if err := store.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM player_quests
		WHERE account_id=$1 AND quest_key='bounded-side')`, owner.session.ID).Scan(&hasReceipt); err != nil || hasReceipt {
		t.Fatalf("rejected outside acceptance persisted a quest: %t (%v)", hasReceipt, err)
	}

	move := func(sequence uint64, x int32) {
		sendUDP(t, guestLink, guestConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: guestWelcome.Baseline.Epoch, Sequence: sequence, X: x,
		}}})
	}
	message := func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message }
	move(1, 1)
	waitForUDP(t, ctx, guestLink, message, func(packet *wire.Packet) bool {
		actor := controlledFixtureActor(packet.GetSnapshot())
		return actor != nil && combat.ReadView(netcode.ActorState{Data: actor.GetData()}).GetReviveAtTick() != 0
	})
	move(2, 0)
	target.call(t, http.MethodPut, "/v1/rooms/"+guestRecovered.Room.ID+"/revive", guest.session.AccessToken,
		input, nil, http.StatusOK, "bounded-revival")
	waitForUDP(t, ctx, guestLink, message, func(packet *wire.Packet) bool {
		actor := controlledFixtureActor(packet.GetSnapshot())
		if actor == nil || actor.GetX() != 0 || actor.GetZ() != 700 {
			return false
		}
		fighter := combat.ReadView(netcode.ActorState{Data: actor.GetData()})
		return fighter.GetHealth() > 0 && fighter.GetHealth() == fighter.GetMaxHealth()
	})
	var attempt int64
	var step string
	if err := store.DB().QueryRowContext(ctx, `SELECT attempt,step_key FROM player_quests
		WHERE account_id=$1 AND quest_key='bounded-side' AND entered`, guest.session.ID).Scan(&attempt, &step); err != nil ||
		attempt != view.Attempt || step != "hunt" {
		t.Fatalf("revival replaced the active quest: %d %s (%v)", attempt, step, err)
	}

	var entry gameEntry
	target.call(t, http.MethodPost, "/v1/player-save/continue", returning.session.AccessToken, struct{}{}, &entry, http.StatusOK)
	_, _, rejoined := joinCampaignFixture(t, ctx, sockets, entry.Grant, nil)
	actor := controlledFixtureActor(rejoined.Baseline)
	fighter := combat.ReadView(netcode.ActorState{Data: actor.GetData()})
	if actor.GetZ() != 700 || fighter.GetHealth() == 0 || fighter.GetHealth() != fighter.GetMaxHealth() {
		t.Fatalf("a defeated player rejoined away from the active task's beacon: %+v (%v)", actor, fighter)
	}
	var resumed game.PlayerSave
	target.call(t, http.MethodGet, "/v1/player-save", returning.session.AccessToken, nil, &resumed, http.StatusOK)
	if len(resumed.ActiveQuests) != 1 || resumed.ActiveQuests[0].Attempt != returningQuest.Attempt || resumed.ActiveQuests[0].Status != "entered" {
		t.Fatalf("rejoining after defeat lost the active task: %+v", resumed.ActiveQuests)
	}
}

type gameEntry struct{ Grant admission.Grant }

func waitForEnteredVisitSeat(t *testing.T, ctx context.Context, db *sql.DB, character, room string) {
	t.Helper()
	awaitRecovery(t, ctx, func() bool {
		var mounted bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM personal_world_memberships
			WHERE character_id=$1 AND entered_room=$2 AND room_id=$2 AND token<>'')`, character, room).Scan(&mounted)
		return err == nil && mounted
	})
}
