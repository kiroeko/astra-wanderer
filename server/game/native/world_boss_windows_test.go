//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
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
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresWorldBossReentryUsesOwnerAndNearbyAllies(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and production GNS")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
	defer cancel()
	store, work, executable, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	root := spatialCampaignLayout(t)
	root.SpatialCampaign = false
	camp := spatial.Point{X: -400, Y: 4000}
	campXZ := exploration.Point{X: camp.X, Z: camp.Z}
	root.Spatial.Camp = camp
	root.BossRewards = []exploration.BossRewardRule{{Guard: 2, Radius: 1200, Items: []exploration.Drop{{Item: "ore", Quantity: 1}}}}
	side := root
	side.Key, side.Name, side.Parent = "boss-side", "Boss Side", root.Key
	root.Portals = []exploration.Portal{{Key: "side", Name: "Side", Destination: side.Key, Position: campXZ,
		Height: camp.Y, Arrival: campXZ, ArrivalHeight: camp.Y, Radius: 450}}
	side.Portals = []exploration.Portal{{Key: "back", Name: "Back", Destination: root.Key, Position: campXZ,
		Height: camp.Y, Arrival: campXZ, ArrivalHeight: camp.Y, Radius: 450}}
	write := func(path string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	maps := filepath.Join(work, "boss-maps.json")
	write(maps, map[string]any{"format_version": 1, "maps": []exploration.Layout{root, side}})
	write(config, map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": maps, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"starting_world": root.Key, "enabled_modes": []string{root.Key, side.Key}}})
	origin, _ := startProductionRecoveryHost(t, ctx, executable, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, origin: origin, store: store}
	username, password := strings.ToLower(rand.Text()), rand.Text()
	registerFixtureCampaignPlayer(t, ctx, store, origin, username, password, "Boss owner", json.RawMessage(`{"level":1}`))
	var owner backend.Session
	login := func() {
		fixture.call(t, http.MethodPost, "/v1/sessions", "", map[string]string{"username": username, "password": password},
			&owner, http.StatusCreated)
	}
	login()
	var save game.PlayerSave
	fixture.call(t, http.MethodGet, "/v1/player-save", owner.AccessToken, nil, &save, http.StatusOK)
	guest := fixture.createPilot(t)
	giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], owner.ID, guest.session.ID)
	client := testSockets(t)
	enter := func(session backend.Session) admission.Grant {
		var result gameEntry
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", session.AccessToken, struct{}{}, &result, http.StatusOK)
		return result.Grant
	}
	current := enter(owner)
	link, connection, opened := joinCampaignFixture(t, ctx, client, current, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), save.ProtagonistID, current.Room.ID)
	guestOwn := enter(guest.session)
	joinCampaignFixture(t, ctx, client, guestOwn, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, guestOwn.Room.ID)
	fixture.call(t, http.MethodPost, "/v1/social/friends/"+guest.session.ID+"/request", owner.AccessToken, nil, nil, http.StatusNoContent)
	fixture.call(t, http.MethodPost, "/v1/social/friends/"+owner.ID+"/accept", guest.session.AccessToken, nil, nil, http.StatusNoContent)
	fixture.call(t, http.MethodPut, "/v1/personal-worlds/"+current.Room.WorldID+"/visit-policy", owner.AccessToken,
		map[string]string{"policy": "friends_open"}, nil, http.StatusOK)
	const visits = "/v1/player-save/world-visits"
	visit := func() admission.Grant {
		var next admission.Grant
		fixture.call(t, http.MethodPost, visits+"/"+owner.ID+"/enter", guest.session.AccessToken, nil, &next, http.StatusOK)
		return next
	}
	const bossID = uint32(spatialGuardBase + 1)
	bossView := func(snapshot *wire.Snapshot) (*combat.View, bool) {
		index := slices.IndexFunc(snapshot.GetActors(), func(actor *wire.Actor) bool { return actor.Id == bossID })
		if index < 0 {
			return nil, false
		}
		return combat.ReadView(netcode.ActorState{Data: snapshot.Actors[index].Data}), true
	}
	shot := func(sequence uint64) {
		sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: opened.Baseline.Epoch, Sequence: sequence, Position: &wire.SpatialPosition{X: camp.X, Y: camp.Y, Z: camp.Z},
		}}})
		snapshot := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
			snapshot := p.GetSnapshot()
			actor := controlledFixtureActor(snapshot)
			return actor != nil && snapshot.GetLastMoveSequence() >= sequence &&
				slices.ContainsFunc(combat.ReadView(netcode.ActorState{Data: actor.Data}).ProjectileSkills,
					func(skill *combat.ProjectileSkillView) bool {
						return skill.GetAction() == exploration.OrdinaryArrowAction && skill.GetReadyTick() <= snapshot.GetTick()
					})
		}).GetSnapshot()
		payload := binary.LittleEndian.AppendUint32(nil, 1000)
		payload = binary.LittleEndian.AppendUint64(payload, 0)
		sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: snapshot.Epoch, IssuedTick: snapshot.Tick, Sequence: sequence, Kind: exploration.OrdinaryArrowAction,
			Payload: payload, ControlledActorId: snapshot.ControlledActorId,
		}}})
		result := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
			return p.GetResult().GetSequence() == sequence
		}).GetResult()
		if result.GetCode() != wire.ResultCode_RESULT_CODE_APPLIED {
			t.Fatalf("GNS refused the Boss attack in %s: %v", current.Room.Mode, result)
		}
	}
	damage := func() *combat.View {
		snapshot := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(p *wire.Packet) bool {
			view, present := bossView(p.GetSnapshot())
			return present && view.GetHealth() < view.GetMaxHealth()
		}).GetSnapshot()
		view, _ := bossView(snapshot)
		return view
	}
	check := func(welcome *wire.Welcome, want int32) {
		t.Helper()
		if view, present := bossView(welcome.Baseline); !present || view.GetHealth() != want {
			t.Fatalf("the destination Boss has %v, expected %d HP", view, want)
		}
	}
	handoff := func(key string) {
		t.Helper()
		var destination admission.Grant
		fixture.call(t, http.MethodPost, "/v1/rooms/"+current.Room.ID+"/portals/"+key, owner.AccessToken,
			map[string]string{"character_id": save.ProtagonistID}, &destination, http.StatusOK, rand.Text())
		current = destination
		link, connection, opened = joinCampaignFixture(t, ctx, client, current, nil)
	}
	guestVisit := visit()
	joinCampaignFixture(t, ctx, client, guestVisit, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, guestVisit.Room.ID)
	shot(1)
	wounded := damage()
	if wounded.Health == 0 {
		t.Fatal("the first shot must leave a living, wounded Boss")
	}
	var returned admission.Grant
	fixture.call(t, http.MethodPost, visits+"/current/return", guest.session.AccessToken, nil, &returned, http.StatusOK)
	joinCampaignFixture(t, ctx, client, returned, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, returned.Room.ID)
	guestVisit = visit()
	guestLink, guestConn, guestWelcome := joinCampaignFixture(t, ctx, client, guestVisit, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, guestVisit.Room.ID)
	check(guestWelcome, wounded.Health)
	moveDungeonSpatial(t, ctx, guestLink, guestConn, guestWelcome, 1, spatial.Point{X: 1150, Y: 4000})
	handoff("side")
	handoff("back")
	check(opened, wounded.Health)
	handoff("side")
	moveDungeonSpatial(t, ctx, guestLink, guestConn, guestWelcome, 2, spatial.Point{X: -9000, Y: 4000})
	handoff("back")
	view, present := bossView(opened.Baseline)
	if !present || view.GetHealth() == 0 || view.GetHealth() != view.GetMaxHealth() {
		t.Fatalf("the owner returned to a wounded Boss without nearby guests: %v", view)
	}
	shot(1)
	damage()
	shot(2)
	shot(3)
	awaitRecovery(t, ctx, func() bool {
		var defeated bool
		err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM exploration_guard_refreshes
			WHERE world_id=$1 AND map_key=$2 AND spawn_key='boss-ordinal.2' AND ready_at IS NULL) AND
			EXISTS(SELECT 1 FROM world_boss_rewards WHERE world_id=$1)`, save.WorldID, root.Key).Scan(&defeated)
		return err == nil && defeated
	})
	reopen := func(mode string) {
		t.Helper()
		fixture.call(t, http.MethodDelete, "/v1/sessions/current", owner.AccessToken, nil, nil, http.StatusNoContent)
		awaitRecovery(t, ctx, func() bool {
			var gone bool
			err := store.DB().QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM hosted_seats WHERE character_id=$1)`,
				save.ProtagonistID).Scan(&gone)
			return err == nil && gone
		})
		login()
		current = enter(owner)
		link, connection, opened = joinCampaignFixture(t, ctx, client, current, nil)
		view, present := bossView(opened.Baseline)
		if current.Room.Mode != mode || !present || view.GetHealth() == 0 || view.GetHealth() != view.GetMaxHealth() {
			t.Fatalf("the owner logged back into %s with old Boss state: %v", current.Room.Mode, view)
		}
	}
	reopen(root.Key)
	awaitRecovery(t, ctx, func() bool {
		var reset bool
		err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM exploration_guard_refreshes
			WHERE world_id=$1 AND map_key=$2 AND spawn_key='boss-ordinal.2' AND ready_at=defeated_at) AND
			(SELECT count(*)=1 FROM world_boss_rewards WHERE world_id=$1)`, save.WorldID, root.Key).Scan(&reset)
		return err == nil && reset
	})
	handoff("side")
	waitForEnteredVisitSeat(t, ctx, store.DB(), save.ProtagonistID, current.Room.ID)
	shot(1)
	damage()
	reopen(side.Key)
}
