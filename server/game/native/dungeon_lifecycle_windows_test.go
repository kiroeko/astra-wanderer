//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresDungeonMatchRejectsIneligibleQueuedPlayerBeforeProposal(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll, dungeonRewardSetup{splitHosts: true})
	first, second := fixture.createPilot(t), fixture.createPilot(t)
	entry := "/v1/activities/trial-station/enter"
	join := map[string]string{"play": "multiplayer"}
	fixture.call(t, http.MethodPost, entry, first.session.AccessToken, join, nil, http.StatusOK)
	if _, err := fixture.store.DB().ExecContext(ctx, `INSERT INTO dungeon_reward_usage(account_id,activity_key,period,claims)
		VALUES($1,'trial-station','total',1)`, first.session.ID); err != nil {
		t.Fatal(err)
	}
	fixture.call(t, http.MethodPost, entry, second.session.AccessToken, join, nil, http.StatusOK)
	awaitRecovery(t, ctx, func() bool {
		var state matchmaking.Status
		fixture.call(t, http.MethodGet, "/v1/matchmaking/current", first.session.AccessToken, nil, &state, http.StatusOK)
		return state.State == "failed" && state.Confirmation == nil && state.Grant == nil
	})
	var state matchmaking.Status
	fixture.call(t, http.MethodGet, "/v1/matchmaking/current", second.session.AccessToken, nil, &state, http.StatusOK)
	if state.State != "queued" || state.Confirmation != nil {
		t.Fatalf("the ineligible player should leave valid opponents in the queue: %+v", state)
	}
	fixture.call(t, http.MethodDelete, "/v1/matchmaking/current", second.session.AccessToken, nil, nil, http.StatusNoContent)
}

func TestPostgresDungeonMatchCanWithdrawReady(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll, dungeonRewardSetup{splitHosts: true})
	first, second := fixture.createPilot(t), fixture.createPilot(t)
	for _, pilot := range []dungeonRewardPilot{first, second} {
		fixture.call(t, http.MethodPost, "/v1/activities/trial-free/enter", pilot.session.AccessToken,
			map[string]string{"play": "multiplayer"}, nil, http.StatusOK)
	}
	var match matchmaking.Status
	awaitRecovery(t, ctx, func() bool {
		fixture.call(t, http.MethodGet, "/v1/matchmaking/current", first.session.AccessToken, nil, &match, http.StatusOK)
		return match.State == "confirming" && match.Confirmation != nil
	})
	batch := match.Confirmation.ID
	decision := "/v1/matchmaking/tickets/" + match.ID + "/confirmations/" + batch
	fixture.call(t, http.MethodPost, decision, first.session.AccessToken, map[string]bool{"accept": true}, nil, http.StatusOK)
	for range 2 {
		fixture.call(t, http.MethodPost, decision, first.session.AccessToken, map[string]bool{"accept": false}, &match, http.StatusOK)
		if match.State != "confirming" || match.Confirmation == nil || match.Confirmation.ID != batch || match.Confirmation.Confirmed {
			t.Fatalf("the first player did not keep the same proposal while withdrawing ready: %+v", match)
		}
	}
	fixture.call(t, http.MethodPost, decision, first.session.AccessToken, map[string]any{"accept": true,
		"selection": game.DungeonSelection{Slots: []game.DungeonSlot{{Character: second.character}}}}, nil, http.StatusNotFound)
	bag, err := assets.NewRepository(fixture.store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, first.character, "test", "ready-badge", nil, assets.ItemStack{Key: "forest-supply", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	equipment := "/v1/characters/" + first.character + "/growth/equipment"
	fixture.call(t, http.MethodPost, "/v1/characters/"+first.character+"/growth/experience", first.session.AccessToken,
		map[string]any{}, nil, http.StatusConflict, "upgrade-while-proposed")
	var badge struct {
		Instance string `json:"instance_id"`
	}
	fixture.call(t, http.MethodPost, equipment+"/craft", first.session.AccessToken,
		map[string]string{"item": "trail-emblem"}, &badge, http.StatusOK, "craft-ready-badge")
	if badge.Instance == "" {
		t.Fatal("missing crafted light cone")
	}
	fixture.call(t, http.MethodPost, equipment, first.session.AccessToken,
		map[string]string{"slot": "light-cone", "item": badge.Instance}, nil, http.StatusOK, "equip-ready-badge")
	fixture.call(t, http.MethodPost, decision, first.session.AccessToken, map[string]any{"accept": true,
		"selection": game.DungeonSelection{Slots: []game.DungeonSlot{{Character: first.character}}}}, nil, http.StatusOK)
	fixture.call(t, http.MethodPost, equipment, first.session.AccessToken,
		map[string]string{"slot": "light-cone", "item": ""}, nil, http.StatusConflict, "unequip-ready-badge")
	if _, err := fixture.store.DB().ExecContext(ctx, `INSERT INTO player_character_vitals(character_id,health) VALUES($1,137)
		ON CONFLICT (character_id) DO UPDATE SET health=EXCLUDED.health`, first.character); err != nil {
		t.Fatal(err)
	}
	fixture.call(t, http.MethodPost, decision, first.session.AccessToken, map[string]bool{"accept": true}, nil, http.StatusOK)
	fixture.call(t, http.MethodGet, "/v1/matchmaking/current", first.session.AccessToken, nil, &match, http.StatusOK)
	if match.State != "confirming" || match.Confirmation.Accepted != 1 || match.Grant != nil {
		t.Fatalf("the group launched before the second player confirmed: %+v", match)
	}
	fixture.readyMatch(t, second)
	awaitRecovery(t, ctx, func() bool {
		fixture.call(t, http.MethodGet, "/v1/matchmaking/current", first.session.AccessToken, nil, &match, http.StatusOK)
		return match.Grant != nil && match.Grant.Room.Capacity == 2
	})
	if match.Grant.Room.Node.API == fixture.origin {
		t.Fatal("the dungeon was not allocated on a separate room host")
	}
	_, _, welcome := joinCampaignFixture(t, ctx, testSockets(t), *match.Grant, nil)
	actor := controlledFixtureActor(welcome.Baseline)
	if view := combat.ReadView(netcode.ActorState{Data: actor.GetData()}); view.GetAttackDamage() != 255 || view.GetHealth() != 137 {
		t.Fatalf("the room did not use the confirmed equipment and current health: %v", view)
	}
}

func TestPostgresDungeonSoloUsesSelectedFormationAcrossHosts(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll, dungeonRewardSetup{splitHosts: true})
	pilot := fixture.createPilot(t)
	partner, err := fixture.store.CreateCharacter(ctx, pilot.session.ID, "Support pilot", "vanguard",
		json.RawMessage(`{"attributes":{"attack_damage":77}}`))
	if err != nil {
		t.Fatal(err)
	}
	var saved formations.Preset
	fixture.call(t, http.MethodPost, "/v1/player-save/formations", pilot.session.AccessToken,
		map[string]any{"name": "Support", "character_ids": []string{partner.ID}}, &saved, http.StatusOK)
	var opened struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, "/v1/activities/trial-free/enter", pilot.session.AccessToken,
		map[string]any{"play": "solo", "lineup": game.DungeonSelection{FormationID: saved.ID}}, &opened, http.StatusOK)
	_, _, welcome := joinCampaignFixture(t, ctx, testSockets(t), opened.Grant, nil)
	view := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(welcome.Baseline).GetData()})
	if opened.Grant.Room.Node.API == fixture.origin || view.GetCharacterId() != partner.ID || view.GetAttackDamage() != 77 {
		t.Fatalf("the room host lost the selected solo formation: %v", view)
	}
	var teams []formations.Preset
	fixture.call(t, http.MethodGet, "/v1/player-save/formations", pilot.session.AccessToken, nil, &teams, http.StatusOK)
	if len(teams) != 2 || !teams[0].Active || teams[0].Characters[0] != pilot.character || teams[1].ID != saved.ID {
		t.Fatalf("selecting a dungeon team changed the world formation: %+v", teams)
	}
}

func TestPostgresDungeonReturnResumesWhenWorldReopens(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	pilot := createDungeonPilotWithLowHealth(t, fixture)
	token := pilot.session.AccessToken
	var opened struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, "/v1/activities/trial-combat/enter", token,
		map[string]string{"play": "solo"}, &opened, http.StatusOK)
	joinCampaignFixture(t, ctx, testSockets(t), opened.Grant, nil)
	room := opened.Grant.Room.ID
	observe := "/v1/rooms/" + room + "/exploration?character_id=" + pilot.character
	awaitRecovery(t, ctx, func() bool {
		var status game.ExplorationStatus
		fixture.call(t, http.MethodGet, observe, token, nil, &status, http.StatusOK)
		return status.DungeonRun != nil && status.DungeonRun.Phase == combat.DungeonFailed
	})
	if _, err := fixture.store.DB().ExecContext(ctx, `INSERT INTO mode_admission(mode_key,paused)
		VALUES('expedition',TRUE) ON CONFLICT(mode_key) DO UPDATE SET paused=TRUE`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = fixture.store.DB().Exec("DELETE FROM mode_admission WHERE mode_key='expedition'")
	})
	awaitRecovery(t, ctx, func() bool {
		var queued bool
		err := fixture.store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dungeon_returns
			WHERE source_room=$1 AND character_id=$2 AND completed_at IS NULL AND next_attempt>created_at)
			AND NOT EXISTS(SELECT 1 FROM hosted_rooms WHERE id=$1)`, room, pilot.character).Scan(&queued)
		return err == nil && queued
	})
	path := "/v1/rooms/" + room + "/activity-exit"
	input := map[string]string{"character_id": pilot.character}
	fixture.call(t, http.MethodPut, path, token, input, nil, http.StatusServiceUnavailable)
	replacement := replaceDungeonDevice(t, fixture, pilot)
	fixture.call(t, http.MethodPut, path, token, input, nil, http.StatusUnauthorized)
	token = replacement.AccessToken
	var pendingSession string
	if err := fixture.store.DB().QueryRowContext(ctx, `SELECT session_id FROM dungeon_returns
		WHERE source_room=$1 AND character_id=$2 AND completed_at IS NULL`, room, pilot.character).
		Scan(&pendingSession); err != nil || pendingSession != replacement.SessionID {
		t.Fatalf("the durable pending return did not follow the active device: %q (%v)", pendingSession, err)
	}
	if err := fixture.host.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = fixture.host.Wait()
	fixture.origin, _ = startProductionRecoveryHost(t, ctx, fixture.binary, fixture.config, fixture.work, rand.Text())
	if _, err := fixture.store.DB().ExecContext(ctx, "DELETE FROM mode_admission WHERE mode_key='expedition'"); err != nil {
		t.Fatal(err)
	}
	awaitRecovery(t, ctx, func() bool {
		var seated bool
		err := fixture.store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dungeon_returns d
			JOIN hosted_seats s ON s.character_id=d.character_id JOIN hosted_rooms h ON h.id=s.room_id
			WHERE d.source_room=$1 AND d.character_id=$2 AND d.target_room=s.room_id AND d.completed_at IS NULL AND h.world_id=d.world_id)`,
			room, pilot.character).Scan(&seated)
		return err == nil && seated
	})
	var returned admission.Grant
	fixture.call(t, http.MethodPut, path, token, input, &returned, http.StatusOK)
	if !returned.Room.Personal || returned.Room.Owner != pilot.session.ID {
		t.Fatalf("pending return resolved to the wrong world: %+v", returned.Room)
	}
	joinCampaignFixture(t, ctx, testSockets(t), returned, nil)
}

func TestPostgresSoloAndPublicDungeonReturnUseTheDepartedWorld(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll, dungeonRewardSetup{splitHosts: true})
	owner, guest, opponent := fixture.createPilot(t), fixture.createPilot(t), fixture.createPilot(t)
	sockets := testSockets(t)
	worldEntry := func(pilot dungeonRewardPilot) admission.Grant {
		t.Helper()
		var result gameEntry
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", pilot.session.AccessToken, struct{}{}, &result, http.StatusOK)
		joinCampaignFixture(t, ctx, sockets, result.Grant, nil)
		waitForEnteredVisitSeat(t, ctx, fixture.store.DB(), pilot.character, result.Grant.Room.ID)
		return result.Grant
	}
	ownGrant, guestWorld := worldEntry(owner), worldEntry(guest)
	waitForPlayingPresence(t, ctx, fixture.store.DB(), owner.session.ID)
	giveFixtureVisitAccess(t, ctx, fixture.store, progression.DefaultRules().ExperienceThresholds[4], owner.session.ID, guest.session.ID)
	fixture.call(t, http.MethodPost, "/v1/social/friends/"+guest.session.ID+"/request", owner.session.AccessToken, nil, nil, http.StatusNoContent)
	fixture.call(t, http.MethodPost, "/v1/social/friends/"+owner.session.ID+"/accept", guest.session.AccessToken, nil, nil, http.StatusNoContent)
	world := "/v1/personal-worlds/" + ownGrant.Room.WorldID
	fixture.call(t, http.MethodPost, "/v1/player-save/world-visits/"+owner.session.ID, guest.session.AccessToken, struct{}{}, nil, http.StatusNoContent)
	fixture.call(t, http.MethodPut, world+"/visit-requests/"+guest.session.ID,
		owner.session.AccessToken, map[string]bool{"allow": true}, nil, http.StatusNoContent)
	var visiting admission.Grant
	awaitRecovery(t, ctx, func() bool {
		status, err := fixture.request(http.MethodGet, "/v1/player-save/world-visits/current", guest.session.AccessToken, nil, &visiting)
		return status == http.StatusOK && err == nil
	})
	link, conn, welcome := joinCampaignFixture(t, ctx, sockets, visiting, nil)
	waitForEnteredVisitSeat(t, ctx, fixture.store.DB(), guest.character, visiting.Room.ID)
	var sequence uint64
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		actor := controlledFixtureActor(packet.GetSnapshot())
		if actor == nil {
			return false
		}
		sequence++
		var direction int32 = 1
		if actor.X >= 600 {
			direction = 0
		}
		sendUDP(t, link, conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: welcome.Baseline.Epoch, Sequence: sequence, X: direction,
		}}})
		return direction == 0
	})
	const enter = "/v1/activities/trial-free/enter"
	var solo struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, enter, guest.session.AccessToken,
		map[string]string{"play": "solo"}, &solo, http.StatusOK)
	_, _, beforeHandoff := joinCampaignFixture(t, ctx, sockets, solo.Grant, nil)
	var recorded int32
	if err := fixture.store.DB().QueryRowContext(ctx, `SELECT x FROM player_world_safe_points
		WHERE world_id=$1 AND account_id=$2`, ownGrant.Room.WorldID, guest.session.ID).Scan(&recorded); err != nil || recorded < 600 {
		t.Fatalf("solo entry did not commit the guest's last actual safe position: %d (%v)", recorded, err)
	}
	next := replaceDungeonDevice(t, fixture, guest)
	if next.Handoff == nil || next.Handoff.Room != solo.Grant.Room.ID || next.Handoff.Character != guest.character {
		t.Fatal("new session did not retain the dungeon seat")
	}
	var resumeGrant admission.Grant
	fixture.call(t, http.MethodGet, "/v1/rooms/"+next.Handoff.Room+"/session-handoff/"+next.Handoff.Character,
		next.AccessToken, nil, &resumeGrant, http.StatusOK)
	token, err := base64.RawURLEncoding.DecodeString(next.Handoff.ResumeToken)
	if err != nil {
		t.Fatal(err)
	}
	_, _, afterHandoff := joinCampaignFixture(t, ctx, sockets, resumeGrant, token)
	if afterHandoff.ActorId != beforeHandoff.ActorId {
		t.Fatal("device replacement created a second dungeon actor")
	}
	fixture.call(t, http.MethodPut, "/v1/rooms/"+solo.Grant.Room.ID+"/activity-exit", guest.session.AccessToken,
		map[string]string{"character_id": guest.character}, nil, http.StatusUnauthorized)
	guest.session = *next.Session
	exit := func(grant admission.Grant) admission.Grant {
		t.Helper()
		var result admission.Grant
		fixture.call(t, http.MethodPut, "/v1/rooms/"+grant.Room.ID+"/activity-exit", guest.session.AccessToken,
			map[string]string{"character_id": guest.character}, &result, http.StatusOK)
		return result
	}
	returned := exit(solo.Grant)
	returnDevice := replaceDungeonDevice(t, fixture, guest)
	if returnDevice.Handoff == nil || returnDevice.Handoff.Room != returned.Room.ID {
		t.Fatal("device replacement lost the unmounted return seat")
	}
	var freshReturn admission.Grant
	fixture.call(t, http.MethodGet, "/v1/rooms/"+returned.Room.ID+"/session-handoff/"+guest.character,
		returnDevice.AccessToken, nil, &freshReturn, http.StatusOK)
	if freshReturn.Ticket == "" || freshReturn.Ticket == returned.Ticket || freshReturn.Room.WorldID != returned.Room.WorldID {
		t.Fatalf("new device did not get a fresh ticket for the original destination: %+v", freshReturn.Room)
	}
	fixture.call(t, http.MethodPut, "/v1/rooms/"+solo.Grant.Room.ID+"/activity-exit", guest.session.AccessToken,
		map[string]string{"character_id": guest.character}, nil, http.StatusUnauthorized)
	guest.session = *returnDevice.Session
	var continued gameEntry
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", guest.session.AccessToken, struct{}{}, &continued, http.StatusOK)
	if retry := exit(solo.Grant); retry.Ticket != freshReturn.Ticket || continued.Grant.Ticket != freshReturn.Ticket {
		t.Fatal("continue and exit retry allocated different return tickets")
	}
	returned = freshReturn
	_, _, at := joinCampaignFixture(t, ctx, sockets, returned, nil)
	if returned.Room.WorldID != ownGrant.Room.WorldID || controlledFixtureActor(at.Baseline).GetX() != recorded {
		t.Fatalf("solo return did not resume the approved visit at its own safe point: %+v, %v", returned.Room, at)
	}
	waitForEnteredVisitSeat(t, ctx, fixture.store.DB(), guest.character, returned.Room.ID)
	awaitRecovery(t, ctx, func() bool {
		var arrived bool
		err := fixture.store.DB().QueryRowContext(ctx, `SELECT completed_at IS NOT NULL FROM dungeon_returns WHERE source_room=$1 AND character_id=$2`,
			solo.Grant.Room.ID, guest.character).Scan(&arrived)
		return err == nil && arrived
	})
	for _, player := range []dungeonRewardPilot{guest, opponent} {
		fixture.call(t, http.MethodPost, enter, player.session.AccessToken, map[string]string{"play": "multiplayer"}, nil, http.StatusOK)
	}
	fixture.readyMatch(t, guest)
	fixture.readyMatch(t, opponent)
	assigned := func(pilot dungeonRewardPilot) admission.Grant {
		t.Helper()
		var status matchmaking.Status
		awaitRecovery(t, ctx, func() bool {
			fixture.call(t, http.MethodGet, "/v1/matchmaking/current", pilot.session.AccessToken, nil, &status, http.StatusOK)
			return status.Grant != nil
		})
		return *status.Grant
	}
	matched := assigned(guest)
	joinCampaignFixture(t, ctx, sockets, matched, nil)
	joinCampaignFixture(t, ctx, sockets, assigned(opponent), nil)
	fixture.call(t, http.MethodPut, world+"/visit-policy", owner.session.AccessToken,
		map[string]string{"policy": "closed"}, nil, http.StatusOK)
	returned = exit(matched)
	if returned.Room.WorldID != guestWorld.Room.WorldID {
		t.Fatalf("a public run resumed a visit after its destination closed: %+v", returned.Room)
	}
	joinCampaignFixture(t, ctx, sockets, returned, nil)
}

func replaceDungeonDevice(t *testing.T, fixture dungeonRewardFixture, pilot dungeonRewardPilot) sessions.PasswordLoginResult {
	t.Helper()
	login := sessions.PasswordLogin{Username: pilot.username, Password: pilot.password}
	var prompt, next sessions.PasswordLoginResult
	fixture.call(t, http.MethodPost, "/v1/sessions", "", login, &prompt, http.StatusAccepted)
	if prompt.ConfirmSession == "" {
		t.Fatal("device replacement was not confirmed")
	}
	login.ReplaceSession = prompt.ConfirmSession
	fixture.call(t, http.MethodPost, "/v1/sessions", "", login, &next, http.StatusCreated)
	if next.Session == nil || next.SessionID == pilot.session.SessionID {
		t.Fatal("device replacement did not issue a new game session")
	}
	return next
}

func TestPostgresDungeonRewardClockStartsWhenRewardOpens(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	pilot := fixture.createPilot(t)
	token := pilot.session.AccessToken
	var opened struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, "/v1/activities/trial-free/enter", token,
		map[string]string{"play": "solo"}, &opened, http.StatusOK)
	link, connection, _ := joinCampaignFixture(t, ctx, testSockets(t), opened.Grant, nil)
	tx, err := fixture.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE dungeon_completions IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	defeatDungeonWarden(t, ctx, link, connection)
	path := "/v1/rooms/" + opened.Grant.Room.ID + "/exploration?character_id=" + pilot.character
	var view game.ExplorationStatus
	awaitRecovery(t, ctx, func() bool {
		view = game.ExplorationStatus{}
		fixture.call(t, http.MethodGet, path, token, nil, &view, http.StatusOK)
		return view.DungeonRun != nil && view.DungeonRun.Phase == combat.DungeonCleared
	})
	if view.Dungeon != nil || view.DungeonRun.DeadlineTick != 0 {
		t.Fatal("reward and its deadline must wait until the claim roster commits")
	}
	select {
	case <-time.After(3 * time.Second):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	released := time.Now()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	awaitRecovery(t, ctx, func() bool {
		fixture.call(t, http.MethodGet, path, token, nil, &view, http.StatusOK)
		return view.Dungeon != nil && view.Dungeon.Reward != nil
	})
	if view.Dungeon.ClaimUntil.Before(released.Add(179 * time.Second)) {
		t.Fatalf("delayed settlement consumed time from the player's claim window: %+v", view.Dungeon)
	}
}
