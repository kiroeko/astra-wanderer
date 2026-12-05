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

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresSpatialFoodRevivalSurvivesPassageAndLogin(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and production GNS")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	store, work, executable, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	root, side := spatialCampaignLayout(t), spatialCampaignLayout(t)
	root.SpatialCampaign, side.SpatialCampaign = false, false
	side.Key, side.Name, side.Parent = "food-side", "Food battle annex", root.Key
	battle := spatial.Point{X: 800, Y: 4000}
	arrival := spatial.Point{X: -400, Y: battle.Y}
	root.Portals = []exploration.Portal{{Key: "annex", Name: "Annex", Destination: side.Key,
		Position: exploration.Point{X: battle.X}, Height: battle.Y, Radius: 500,
		Arrival: exploration.Point{X: arrival.X}, ArrivalHeight: arrival.Y}}
	side.Portals = []exploration.Portal{{Key: "back", Name: "Back", Destination: root.Key,
		Position: exploration.Point{X: arrival.X}, Height: arrival.Y, Radius: 500,
		Arrival: exploration.Point{X: arrival.X}, ArrivalHeight: arrival.Y}}
	for _, layout := range []exploration.Layout{root, side} {
		guard := &layout.Spatial.Simulation.Regions[1].Guards[0]
		guard.Strike = &spatial.GuardStrike{Damage: 250, Range: 900, CooldownMS: 3000}
		guard.Aggro = &spatial.GuardAggro{Mode: spatial.AggroProximity, Radius: 850, LeashRadius: 1300}
	}
	write := func(path string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	maps := filepath.Join(work, "food-maps.json")
	write(maps, map[string]any{"format_version": 1, "maps": []exploration.Layout{root, side}})
	write(config, map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": maps, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"starting_world": root.Key, "enabled_modes": []string{root.Key, side.Key}}})
	origin, _ := startProductionRecoveryHost(t, ctx, executable, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, origin: origin, store: store}
	pilot := fixture.createPilot(t)
	ally, err := store.CreateCharacter(ctx, pilot.session.ID, "Battle partner", "vanguard", json.RawMessage(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	token := pilot.session.AccessToken
	var team formations.Preset
	fixture.call(t, http.MethodPost, "/v1/player-save/formations", token,
		map[string]any{"name": "Expedition", "character_ids": []string{pilot.character, ally.ID}}, &team, http.StatusOK)
	fixture.call(t, http.MethodPut, "/v1/player-save/formations/"+team.ID+"/active", token, nil, nil, http.StatusOK)
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, pilot.character, "test", "food-stock", nil, assets.ItemStack{Key: "sun-egg", Quantity: 2}); err != nil {
		t.Fatal(err)
	}
	var entry gameEntry
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", token, nil, &entry, http.StatusOK)
	client := testSockets(t)
	link, connection, welcome := joinCampaignFixture(t, ctx, client, entry.Grant, nil)
	base := "/v1/rooms/" + entry.Grant.Room.ID
	input := map[string]string{"seat_character_id": pilot.character, "character_id": ally.ID, "item": "sun-egg"}
	waitFighter := func(character string, health int32) *wire.Snapshot {
		t.Helper()
		return waitForUDP(t, ctx, link, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			snapshot := packet.GetSnapshot()
			actor := controlledFixtureActor(snapshot)
			if actor == nil {
				return false
			}
			fighter := combat.ReadView(netcode.ActorState{Data: actor.Data})
			return fighter.GetCharacterId() == character && (health < 0 && fighter.GetHealth() > 0 || fighter.GetHealth() == health)
		}).GetSnapshot()
	}
	switchFighter := func(snapshot *wire.Snapshot) {
		t.Helper()
		sendUDP(t, link, connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: snapshot.Epoch, IssuedTick: snapshot.Tick, Sequence: 1, Kind: combat.SwitchFighterAction,
			Payload: []byte{1}, ControlledActorId: snapshot.ControlledActorId,
		}}})
	}
	switchFighter(waitFighter(pilot.character, -1))
	waitFighter(ally.ID, -1)
	moveDungeonSpatial(t, ctx, link, connection, welcome, 1, battle)
	waitFighter(pilot.character, -1)
	var receipt struct {
		Health int32
		Buff   combat.TimedBuff
	}
	fixture.call(t, http.MethodPost, base+"/food/use", token, input, &receipt, http.StatusOK, "food-revival")
	if receipt.Health != 100 || receipt.Buff.Character != ally.ID || receipt.Buff.Key != "food-revival" {
		t.Fatalf("wrong combat food receipt: %+v", receipt)
	}
	var transferred admission.Grant
	fixture.call(t, http.MethodPost, base+"/portals/annex", token, map[string]string{"character_id": pilot.character},
		&transferred, http.StatusOK, "food-passage")
	link, connection, welcome = joinCampaignFixture(t, ctx, client, transferred, nil)
	base = "/v1/rooms/" + transferred.Room.ID
	switchFighter(waitFighter(pilot.character, -1))
	waitFighter(ally.ID, 100)
	moveDungeonSpatial(t, ctx, link, connection, welcome, 1, battle)
	waitFighter(pilot.character, -1)
	status, err := fixture.request(http.MethodPost, base+"/food/use", token, input, nil, "food-too-soon")
	var failure struct{ Code string }
	if status != http.StatusConflict || err == nil || json.Unmarshal([]byte(err.Error()), &failure) != nil || failure.Code != "character_buff_active" {
		t.Fatalf("crossing to another map bypassed the restriction: %d %v", status, err)
	}
	fixture.call(t, http.MethodDelete, "/v1/sessions/current", token, nil, nil, http.StatusNoContent)
	fixture.call(t, http.MethodPost, "/v1/sessions", "", map[string]string{"username": pilot.username, "password": pilot.password},
		&pilot.session, http.StatusCreated)
	var buffs []combat.TimedBuff
	fixture.call(t, http.MethodGet, "/v1/player-save/character-buffs", pilot.session.AccessToken, nil, &buffs, http.StatusOK)
	if len(buffs) != 1 || !buffs[0].ExpiresAt.Equal(receipt.Buff.ExpiresAt) {
		t.Fatalf("logging back in did not restore the original expiry: %+v", buffs)
	}
	if amount, err := assets.ReadItemQuantity(ctx, store.DB(), pilot.character, "sun-egg"); err != nil || amount != 1 {
		t.Fatalf("one successful revival and one refusal left %d eggs (%v)", amount, err)
	}
}
