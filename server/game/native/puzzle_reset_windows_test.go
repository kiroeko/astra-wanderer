//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresWorldPuzzleResetsForBothPlayers(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and production GNS")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	maps := filepath.Join(work, "reset-maps.json")
	const source = `{"format_version":1,"maps":[{"key":"expedition","name":"Puzzle test","capacity":2,
		"bounds":{"min":{"x":-4500,"z":-4500},"max":{"x":4500,"z":4500}},
		"camp":{"x":0,"z":0},"guards":[{"x":3900,"z":0}],"detection_range":100,
		"world_objects":[
			{"key":"left","name":"Left","position":{"x":0,"z":0},"radius":200,"reset_group":"gate","interaction":"owner","player_xp":1},
			{"key":"right","name":"Right","position":{"x":0,"z":0},"radius":200,"reset_group":"gate","interaction":"owner"},
			{"key":"unlocked","name":"Permanent","position":{"x":0,"z":0},"radius":200,"interaction":"owner"}
		]}]}`
	if err := os.WriteFile(maps, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": maps, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	origin, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, origin: origin, store: store}
	owner, guest := fixture.createPilot(t), fixture.createPilot(t)
	giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], owner.session.ID, guest.session.ID)
	sockets := testSockets(t)
	mount := func(player dungeonRewardPilot) admission.Grant {
		t.Helper()
		var entry gameEntry
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", player.session.AccessToken, struct{}{}, &entry, http.StatusOK)
		return entry.Grant
	}
	home := mount(owner)
	ownLink, ownConn, ownWelcome := joinCampaignFixture(t, ctx, sockets, home, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), owner.character, home.Room.ID)
	waitForPlayingPresence(t, ctx, store.DB(), owner.session.ID)
	ownToken, guestToken := owner.session.AccessToken, guest.session.AccessToken
	fixture.call(t, http.MethodPost, "/v1/social/friends/"+guest.session.ID+"/request", ownToken, nil, nil, http.StatusNoContent)
	fixture.call(t, http.MethodPost, "/v1/social/friends/"+owner.session.ID+"/accept", guestToken, nil, nil, http.StatusNoContent)
	fixture.call(t, http.MethodPut, "/v1/personal-worlds/"+home.Room.WorldID+"/visit-policy", ownToken,
		map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	solo := mount(guest)
	joinCampaignFixture(t, ctx, sockets, solo, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, solo.Room.ID)
	var visit admission.Grant
	fixture.call(t, http.MethodPost, "/v1/player-save/world-visits/"+owner.session.ID+"/enter", guestToken, nil, &visit, http.StatusOK)
	guestLink, _, _ := joinCampaignFixture(t, ctx, sockets, visit, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, home.Room.ID)
	base := "/v1/rooms/" + home.Room.ID
	body := map[string]string{"character_id": owner.character}
	action := func(object, key string, expected int) {
		t.Helper()
		fixture.call(t, http.MethodPost, base+"/world-objects/"+object, ownToken, body, nil, expected, key)
	}
	for _, object := range []string{"left", "right", "unlocked"} {
		action(object, "open-"+object, http.StatusOK)
	}
	watch := func(link *gns.Endpoint, active bool, ids ...string) {
		t.Helper()
		require := make(map[string]bool)
		for _, id := range ids {
			require[id+"."+id+".active"] = true
		}
		want := "false"
		if active {
			want = "true"
		}
		waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			for _, item := range packet.GetRecords().GetUpserts() {
				if item.GetKey().GetCollection() == exploration.WorldObjectsGraphCollection && string(item.GetData()) == want {
					delete(require, item.GetKey().GetId())
				}
			}
			return len(require) == 0
		})
	}
	for _, link := range []*gns.Endpoint{ownLink, guestLink} {
		watch(link, true, "m0", "m1", "m2")
	}
	reset := base + "/puzzles/gate/reset"
	fixture.call(t, http.MethodPost, reset, guestToken, map[string]string{"character_id": guest.character}, nil, http.StatusForbidden, "not-owner")
	fixture.call(t, http.MethodPost, reset, ownToken, body, nil, http.StatusConflict, "open-left")
	sendUDP(t, ownLink, ownConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: ownWelcome.Baseline.Epoch, Sequence: 1, X: 1}}})
	waitForUDP(t, ctx, ownLink, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
		return controlledFixtureActor(p.GetSnapshot()).GetX() > 400
	})
	sendUDP(t, ownLink, ownConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: ownWelcome.Baseline.Epoch, Sequence: 2}}})
	var first, retry exploration.MechanismReceipt
	fixture.call(t, http.MethodPost, reset, ownToken, body, &first, http.StatusOK, "reset-gate")
	fixture.call(t, http.MethodPost, reset, ownToken, body, &retry, http.StatusOK, "reset-gate")
	if first.ID == "" || first.Active || first != retry {
		t.Fatalf("reset did not keep its receipt: %+v / %+v", first, retry)
	}
	for _, link := range []*gns.Endpoint{ownLink, guestLink} {
		watch(link, false, "m0", "m1")
	}
	unlocked, err := exploration.ReadOpenMechanisms(ctx, store.DB(), home.Room.WorldID, home.Room.Mode)
	if err != nil || len(unlocked) != 1 || !unlocked["unlocked"] {
		t.Fatalf("reset changed state outside the puzzle: %+v (%v)", unlocked, err)
	}
	var saved game.PlayerSave
	fixture.call(t, http.MethodGet, "/v1/player-save", ownToken, nil, &saved, http.StatusOK)
	if saved.PlayerExperience != progression.DefaultRules().ExperienceThresholds[4]+1 {
		t.Fatalf("initial activation reward was lost: %+v", saved.WorldProgress)
	}
}
