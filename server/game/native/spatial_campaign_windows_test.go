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
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresSpatialCampaignTravelFormationAndBeacon(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined GNS and C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
	defer cancel()
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	root := spatialCampaignLayout(t)
	root.SpatialCampaign = false // This field is compiled from the saved world policy.
	spawn := root.Spatial.Camp
	mechanism := spatial.Point{X: -17_600, Y: 4000}
	portal := spatial.Point{X: -15_800, Y: 4000}
	beacon := spatial.Point{X: -18_000, Y: 7000}
	mechanismBounds := spatial.Box{Min: spatial.Point{X: -17_000, Y: 3500, Z: -900},
		Max: spatial.Point{X: -16_900, Y: 6500, Z: 900}}
	side := root
	side.Key, side.Name, side.Parent = "skyway-sanctum", "Sanctum", root.Key
	side.RevivalPoints = []exploration.RevivalPoint{{Key: "sky-beacon", Position: exploration.Point{X: beacon.X, Z: beacon.Z},
		Height: beacon.Y, Radius: 800, Automatic: true}}
	side.Portals = []exploration.Portal{{Key: "back", Name: "Return", Position: exploration.Point{X: beacon.X},
		Height: beacon.Y, Arrival: exploration.Point{X: portal.X}, ArrivalHeight: portal.Y, Radius: 500, Destination: root.Key}}
	root.Portals = []exploration.Portal{{Key: "sanctum", Name: "Sanctum", Position: exploration.Point{X: portal.X},
		Height: portal.Y, Arrival: exploration.Point{X: beacon.X}, ArrivalHeight: beacon.Y, Radius: 500, Destination: side.Key}}
	root.WorldObjects = []exploration.WorldObject{{Key: "bridge-gate", Name: "Bridge gate", Position: exploration.Point{X: mechanism.X},
		Height: mechanism.Y, Radius: 450, OpensVolume: &mechanismBounds}}
	root.SpatialSafeReturns = []spatial.Box{{Min: spatial.Point{X: -16_100, Y: 3800, Z: -500},
		Max: spatial.Point{X: -15_300, Y: 4500, Z: 500}}}
	root.Spatial.Simulation.Regions[1].Guards[0].Strike = &spatial.GuardStrike{Damage: 120, Range: 900, CooldownMS: 1800}
	portalTarget := portal.Add(spatial.Point{X: 2000})
	root.Spatial.Simulation.Regions = append(root.Spatial.Simulation.Regions, spatial.SimulationRegion{
		ID: "portal-target", Bounds: spatial.Box{Min: portalTarget.Add(spatial.Point{X: -500, Y: -500, Z: -500}),
			Max: portalTarget.Add(spatial.Point{X: 500, Y: 1800, Z: 500})},
		Guards: []spatial.Guard{{Position: portalTarget, Health: 45}},
	})
	ordinary := root.RangedSkills[exploration.OrdinaryArrowAction]
	ordinary.Speed, ordinary.LifetimeMS = 1000, 4000
	root.RangedSkills[exploration.OrdinaryArrowAction] = ordinary
	rawMaps, err := json.Marshal(map[string]any{"format_version": 1, "maps": []exploration.Layout{root, side}})
	if err != nil {
		t.Fatal(err)
	}
	mapFile := filepath.Join(work, "spatial-campaign.json")
	if err := os.WriteFile(mapFile, rawMaps, 0o600); err != nil {
		t.Fatal(err)
	}
	rawSettings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "exploration_config": mapFile,
			"effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"starting_world": root.Key, "enabled_modes": []string{root.Key, side.Key}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, rawSettings, 0o600); err != nil {
		t.Fatal(err)
	}
	origin, _ := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, origin: origin, store: store}
	client := testSockets(t)
	owner, guest := fixture.createPilot(t), fixture.createPilot(t)
	token := owner.session.AccessToken
	ownerInput := map[string]string{"character_id": owner.character}
	var team formations.Preset
	alt, err := store.CreateCharacter(ctx, owner.session.ID, "Bridge partner", "vanguard", json.RawMessage(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	fixture.call(t, http.MethodPost, "/v1/player-save/formations", token,
		map[string]any{"name": "Bridge team", "character_ids": []string{alt.ID}}, &team, http.StatusOK)
	var entry struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, struct{}{}, &entry, http.StatusOK)
	room, worldID := entry.Grant.Room.ID, entry.Grant.Room.WorldID
	base := "/v1/rooms/" + room
	link, conn, welcome := joinCampaignFixture(t, ctx, client, entry.Grant, nil)
	t.Run("RejectedFormationCommitKeepsLiveRoster", func(t *testing.T) {
		if _, err := store.DB().ExecContext(ctx, `CREATE FUNCTION reject_test_formation_commit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				RAISE EXCEPTION 'rejected formation commit';
			END; $$;
			CREATE CONSTRAINT TRIGGER reject_test_formation_commit AFTER UPDATE ON player_saves
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.formation_revision > OLD.formation_revision)
			EXECUTE FUNCTION reject_test_formation_commit()`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := store.DB().ExecContext(ctx, `DROP TRIGGER reject_test_formation_commit ON player_saves;
				DROP FUNCTION reject_test_formation_commit()`); err != nil {
				t.Error(err)
			}
		}()
		fixture.call(t, http.MethodPut, base+"/formation", token,
			map[string]any{"character_id": owner.character, "formation_id": team.ID}, nil, http.StatusInternalServerError)
		sendUDP(t, link, conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
			Epoch: welcome.Baseline.Epoch, Sequence: 1, Position: &wire.SpatialPosition{X: spawn.X, Y: spawn.Y, Z: spawn.Z},
		}}})
		state := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			return packet.GetSnapshot().GetLastMoveSequence() >= 1
		}).GetSnapshot()
		actor := controlledFixtureActor(state)
		active := combat.ReadView(netcode.ActorState{Data: actor.GetData()}).GetCharacterId()
		if active != owner.character || state.GetControlledActorId() != welcome.Baseline.GetControlledActorId() {
			t.Fatalf("rolled back selection changed the live fighter to %q", active)
		}
		var presets []formations.Preset
		fixture.call(t, http.MethodGet, "/v1/player-save/formations", token, nil, &presets, http.StatusOK)
		if !slices.ContainsFunc(presets, func(p formations.Preset) bool {
			return p.Active && slices.Equal(p.Characters, []string{owner.character})
		}) {
			t.Fatalf("rolled back selection changed the saved roster: %+v", presets)
		}
	})
	fixture.call(t, http.MethodPut, base+"/formation", token,
		map[string]any{"character_id": owner.character, "formation_id": team.ID}, &team, http.StatusOK)
	if !team.Active {
		t.Fatal("selecting a saved team did not persist its active status")
	}
	fixture.call(t, http.MethodPut, base+"/formation", token, map[string]any{
		"character_id": owner.character, "formation_id": team.ID, "character_ids": []string{owner.character, alt.ID},
	}, &team, http.StatusOK)
	var saves []formations.Preset
	fixture.call(t, http.MethodGet, "/v1/player-save/formations", token, nil, &saves, http.StatusOK)
	if !slices.ContainsFunc(saves, func(f formations.Preset) bool {
		return f.Active && f.ID == team.ID && slices.Equal(f.Characters, []string{owner.character, alt.ID})
	}) {
		t.Fatalf("room roster edit was not persisted: %+v", saves)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	book := assets.ItemStack{Key: "character-exp-large", Quantity: 1}
	if err := bag.CreditReward(ctx, owner.character, "test", "live-growth", assets.WalletAmounts{assets.GoldCurrency: 10}, book); err != nil {
		t.Fatal(err)
	}
	change := map[string]any{"character": alt.ID, "operation": "experience", "materials": []assets.ItemStack{book}}
	growth := map[string]any{"seat_character_id": owner.character, "change": change}
	fixture.call(t, http.MethodPost, "/v1/characters/"+alt.ID+"/growth/experience", token,
		map[string]any{"materials": []assets.ItemStack{book}}, nil, http.StatusConflict, "offline-path")
	for range 2 {
		fixture.call(t, http.MethodPost, base+"/character-growth", token, growth, nil, http.StatusOK, "live-level")
	}
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		actor := controlledFixtureActor(packet.GetSnapshot())
		if actor == nil {
			return false
		}
		fighter := combat.ReadView(netcode.ActorState{Data: actor.Data})
		return fighter.CharacterId == alt.ID && fighter.Health == 205 && fighter.MaxHealth == 205
	})
	moveDungeonSpatial(t, ctx, link, conn, welcome, 2, spatial.Point{X: portal.X})
	fixture.call(t, http.MethodPost, base+"/portals/sanctum", token, ownerInput, nil, http.StatusConflict, "wrong-height")
	moveDungeonSpatial(t, ctx, link, conn, welcome, 3, spawn)
	moveDungeonSpatial(t, ctx, link, conn, welcome, 4, mechanism)

	world := "/v1/personal-worlds/" + worldID
	giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], owner.session.ID, guest.session.ID)
	var guestEntry gameEntry
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", guest.session.AccessToken, struct{}{}, &guestEntry, http.StatusOK)
	joinCampaignFixture(t, ctx, client, guestEntry.Grant, nil)
	waitForEnteredVisitSeat(t, ctx, store.DB(), guest.character, guestEntry.Grant.Room.ID)
	fixture.call(t, http.MethodPut, world+"/visit-policy", token, map[string]string{"policy": "anyone_request"}, nil, http.StatusOK)
	fixture.call(t, http.MethodPost, "/v1/player-save/world-visits/"+owner.session.ID, guest.session.AccessToken, struct{}{}, nil, http.StatusNoContent)
	fixture.call(t, http.MethodPut, world+"/visit-requests/"+guest.session.ID, token, map[string]bool{"allow": true}, nil, http.StatusNoContent)
	var visit admission.Grant
	awaitRecovery(t, ctx, func() bool {
		status, err := fixture.request(http.MethodGet, "/v1/player-save/world-visits/current", guest.session.AccessToken, nil, &visit)
		return err == nil && status == http.StatusOK
	})
	guestLink, guestConn, guestWelcome := joinCampaignFixture(t, ctx, client, visit, nil)
	moveDungeonSpatial(t, ctx, guestLink, guestConn, guestWelcome, 1, mechanism)
	sendUDP(t, guestLink, guestConn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
		Epoch: guestWelcome.Baseline.Epoch, Sequence: 2, Position: &wire.SpatialPosition{X: portal.X, Y: portal.Y},
	}}})
	blocked := waitForUDP(t, ctx, guestLink, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return packet.GetSnapshot().GetLastMoveSequence() >= 2
	}).GetSnapshot()
	if actor := controlledFixtureActor(blocked); actor == nil || actor.X != mechanism.X || actor.Y != mechanism.Y {
		t.Fatal("the guest moved through the closed shared mechanism")
	}
	var opened exploration.MechanismReceipt
	fixture.call(t, http.MethodPost, base+"/world-objects/bridge-gate", token, ownerInput, &opened, http.StatusOK, "open-bridge")
	if !opened.Active || opened.WorldID != worldID || opened.Revision < 2 {
		t.Fatalf("wrong shared mechanism receipt: %+v", opened)
	}
	moveDungeonSpatial(t, ctx, guestLink, guestConn, guestWelcome, 3, portal)
	moveDungeonSpatial(t, ctx, link, conn, welcome, 5, portal)
	firing := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return packet.GetSnapshot().GetLastMoveSequence() >= 5
	}).GetSnapshot()
	shoot := binary.LittleEndian.AppendUint32(nil, 1000)
	shoot = binary.LittleEndian.AppendUint64(shoot, 0)
	sendUDP(t, link, conn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: firing.Epoch, IssuedTick: firing.Tick, Sequence: 1, Kind: exploration.OrdinaryArrowAction, Payload: shoot,
		ControlledActorId: firing.ControlledActorId,
	}}})
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return packet.GetResult().GetSequence() == 1 && packet.GetResult().GetCode() == wire.ResultCode_RESULT_CODE_APPLIED
	})
	sendUDP(t, link, conn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: firing.Epoch, IssuedTick: firing.Tick, Sequence: 2, Kind: 1, Payload: []byte{1, combat.ChargePress},
		ControlledActorId: firing.ControlledActorId,
	}}})
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		actor := controlledFixtureActor(packet.GetSnapshot())
		return actor != nil && len(combat.ReadView(netcode.ActorState{Data: actor.GetData()}).Charges) == 1
	})
	var entered, retried admission.Grant
	fixture.call(t, http.MethodPost, base+"/portals/sanctum", token, ownerInput, &entered, http.StatusOK, "visit-sanctum")
	fixture.call(t, http.MethodPost, base+"/portals/sanctum", token, ownerInput, &retried, http.StatusOK, "visit-sanctum")
	if entered.Room.WorldID != worldID || entered.Room.Node.ID != entry.Grant.Room.Node.ID || retried.Ticket != entered.Ticket {
		t.Fatal("the linked map did not preserve the saved world, host and passage receipt")
	}
	_, _, sanctum := joinCampaignFixture(t, ctx, client, entered, nil)
	if actor := controlledFixtureActor(sanctum.Baseline); actor == nil || actor.X != beacon.X || actor.Y != beacon.Y ||
		len(combat.ReadView(netcode.ActorState{Data: actor.GetData()}).Charges) != 0 {
		t.Fatal("portal admission lost the authored altitude or inherited the source hold")
	}
	originalGuard := uint32(spatialGuardBase + 4)
	waitForUDP(t, ctx, guestLink, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return slices.ContainsFunc(packet.GetEvents().GetItems(), func(event *wire.WorldEvent) bool {
			data := event.GetPayload()
			return event.GetKind() == spatial.ProjectileImpactEvent && len(data) == 30 && event.GetValue() == 25 &&
				binary.LittleEndian.Uint32(data[20:]) == firing.ControlledActorId &&
				binary.LittleEndian.Uint32(data[24:]) == originalGuard && data[28] == 2
		})
	})
	awaitRecovery(t, ctx, func() bool {
		var save game.PlayerSave
		fixture.call(t, http.MethodGet, "/v1/player-save", token, nil, &save, http.StatusOK)
		return save.RevivalPoint == "sky-beacon" && save.RevivalMap == side.Key && save.SafeMap == side.Key && spatial.Point(save.SafePosition) == beacon
	})
	var returned admission.Grant
	fixture.call(t, http.MethodPost, "/v1/rooms/"+entered.Room.ID+"/portals/back", token, ownerInput, &returned, http.StatusOK, "return-main-map")
	link, conn, welcome = joinCampaignFixture(t, ctx, client, returned, nil)
	moveDungeonSpatial(t, ctx, link, conn, welcome, 1, spatial.Point{X: -400, Y: 4000})
	view := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return controlledFixtureActor(packet.GetSnapshot()) != nil
	}).GetSnapshot()
	sendUDP(t, link, conn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: view.Epoch, IssuedTick: view.Tick, Sequence: 1, Kind: exploration.OrdinaryArrowAction, Payload: shoot,
		ControlledActorId: view.ControlledActorId,
	}}})
	result := waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return packet.GetResult().GetSequence() == 1
	}).GetResult()
	if result.Code != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("production GNS refused the 3D projectile: %v", result)
	}
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		return slices.ContainsFunc(packet.GetSnapshot().GetActors(), func(actor *wire.Actor) bool {
			guard := combat.ReadView(netcode.ActorState{Data: actor.Data})
			return actor.Id == uint32(spatialGuardBase+1) && guard.MaxHealth == 59 && guard.Health == guard.MaxHealth-25
		})
	})
	moveDungeonSpatial(t, ctx, link, conn, welcome, 2, spatial.Point{X: 800, Y: 4000})
	var growthFailure struct{ Code string }
	status, err := fixture.request(http.MethodPost, base+"/character-growth", token, growth, nil, "in-combat")
	if status != http.StatusConflict || err == nil || json.Unmarshal([]byte(err.Error()), &growthFailure) != nil ||
		growthFailure.Code != "character_growth_in_combat" {
		t.Fatalf("growth in combat was not stopped by the room: %d %v", status, err)
	}
	fixture.call(t, http.MethodPut, base+"/formation", token, map[string]any{
		"character_id": owner.character, "formation_id": team.ID, "character_ids": []string{owner.character},
	}, nil, http.StatusConflict)
	waitForUDP(t, ctx, link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		actor := controlledFixtureActor(packet.GetSnapshot())
		return actor != nil && combat.ReadView(netcode.ActorState{Data: actor.Data}).Health == 0 &&
			combat.ReadView(netcode.ActorState{Data: actor.Data}).CharacterId == owner.character
	})
	var revived struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPut, base+"/revive", token, ownerInput, &revived, http.StatusOK, "spatial-revive")
	_, _, resumed := joinCampaignFixture(t, ctx, client, revived.Grant, nil)
	actor := controlledFixtureActor(resumed.Baseline)
	if actor == nil || actor.Y != beacon.Y || combat.ReadView(netcode.ActorState{Data: actor.Data}).Health == 0 {
		t.Fatal("revival did not land a living team at the saved beacon in the other map")
	}
}
