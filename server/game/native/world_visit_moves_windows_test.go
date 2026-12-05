//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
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
	giveFixtureVisitAccess(t, ctx, store, game.DefaultPlayerProgressRules().ExperienceThresholds[4], owner.session.ID, guest.session.ID, other.session.ID)
	client := testSockets(t)
	enter := func(pilot dungeonRewardPilot) admission.Grant {
		t.Helper()
		var open gameEntry
		front.call(t, http.MethodPost, "/v1/player-save/continue", pilot.session.AccessToken, struct{}{}, &open, http.StatusOK)
		return open.Grant
	}
	ownerRoot := enter(owner)
	joinCampaignFixture(t, ctx, client, ownerRoot, nil)
	var ownerChild admission.Grant
	second.call(t, http.MethodPost, "/v1/rooms/"+ownerRoot.Room.ID+"/portals/to-hall", owner.session.AccessToken,
		map[string]string{"character_id": owner.character}, &ownerChild, http.StatusOK, "visit-owner-to-hall")
	joinCampaignFixture(t, ctx, client, ownerChild, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), owner.character, ownerChild.Room.ID)
	otherRoot := enter(other)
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
	front.call(t, http.MethodPut, world+"/visit-policy", owner.session.AccessToken, map[string]string{"policy": "anyone_request"}, nil, http.StatusOK)
	front.call(t, http.MethodPost, visits+"/"+owner.session.ID, guest.session.AccessToken, nil, nil, http.StatusNoContent)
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
	_, _, arrived := joinCampaignFixture(t, ctx, client, approved, nil)
	if actor := controlledFixtureActor(arrived.Baseline); actor.GetX() != 0 || actor.GetZ() != 0 {
		t.Fatalf("approval ignored the owner's safe point: %+v", actor)
	}
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, approved.Room.ID)
	front.call(t, http.MethodPost, "/v1/social/friends/"+guest.session.ID+"/request", other.session.AccessToken, nil, nil, http.StatusNoContent)
	front.call(t, http.MethodPost, "/v1/social/friends/"+other.session.ID+"/accept", guest.session.AccessToken, nil, nil, http.StatusNoContent)
	front.call(t, http.MethodPut, "/v1/personal-worlds/"+otherRoot.Room.WorldID+"/visit-policy", other.session.AccessToken,
		map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	var next admission.Grant
	second.call(t, http.MethodPost, visits+"/"+other.session.ID+"/enter", guest.session.AccessToken, nil, &next, http.StatusOK)
	if next.Room.WorldID != otherRoot.Room.WorldID {
		t.Fatalf("the visitor could not move directly to a second owner's world: %+v", next.Room)
	}
	joinCampaignFixture(t, ctx, client, next, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, next.Room.ID)
	otherLink.Close()
	if _, err := store.DB().ExecContext(ctx, `UPDATE account_presence SET expires_at=statement_timestamp()-interval '1 second'
		WHERE account_id=$1`, other.session.ID); err != nil {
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
	if _, err := store.DB().ExecContext(ctx, `UPDATE account_presence SET expires_at=statement_timestamp()-interval '1 second'
		WHERE account_id=$1`, other.session.ID); err != nil {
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
