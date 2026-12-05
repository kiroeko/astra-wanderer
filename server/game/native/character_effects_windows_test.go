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
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresCharacterEffectsUseAuthorityAndSharedBuffRules(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and production GNS")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	maps := filepath.Join(work, "effect-maps.json")
	const layout = `{"format_version":1,"maps":[{"key":"expedition","name":"Effect test","capacity":2,
		"bounds":{"min":{"x":-4500,"z":-4500},"max":{"x":4500,"z":4500}},
		"camp":{"x":0,"z":0},"guards":[{"x":4000,"z":4200}],"detection_range":100,
		"skill_effects":{"8":"healing"}}]}`
	if err := os.WriteFile(maps, []byte(layout), 0o600); err != nil {
		t.Fatal(err)
	}
	const rules = `{
		"items":[
			{"item":"sun-egg","effect":"egg","scenes":["world"],"target":"downed","allow_in_combat":true},
			{"item":"test-soup","effect":"healing","scenes":["world"],"target":"active"},
			{"item":"test-stew","effect":"armor","scenes":["world"],"target":"living"},
			{"item":"test-dungeon-food","effect":"healing","scenes":["dungeon"],"target":"active"}
		],
		"effects":[
			{"key":"egg","revive":true,"health":100,"buff":{"key":"food-revival","duration_seconds":180,"block_reapply":true}},
			{"key":"healing","health":20,"buff":{"key":"soup","duration_seconds":30,"attack":7,"exclusive_group":"food-test","max_stacks":2}},
			{"key":"armor","buff":{"key":"stew","duration_seconds":3,"defense":12,"exclusive_group":"food-test","priority":3}}
		]
	}`
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": maps, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition"}, "food": json.RawMessage(rules)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	origin, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	fixture := dungeonRewardFixture{ctx: ctx, origin: origin, store: store}
	sockets := testSockets(t)
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	type player struct {
		dungeonRewardPilot
		ally, room string
		link       *gns.Endpoint
		conn       netcode.Connection
		welcome    *wire.Welcome
	}
	start := func(t *testing.T, expireBeforeJoin bool) player {
		t.Helper()
		pilot := fixture.createPilot(t)
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			for _, item := range []string{"test-soup", "test-stew", "test-dungeon-food"} {
				quantity, err := assets.ReadItemQuantity(cleanup, store.DB(), pilot.character, item)
				if err != nil {
					t.Error(err)
					continue
				}
				if quantity > 0 {
					if removed, err := bag.Spend(cleanup, pilot.character, "fixture-cleanup", item, nil,
						assets.ItemStack{Key: item, Quantity: quantity}); err != nil || !removed {
						t.Errorf("clear fixture food %s: %t (%v)", item, removed, err)
					}
				}
			}
		})
		var saved game.PlayerSave
		fixture.call(t, http.MethodGet, "/v1/player-save", pilot.session.AccessToken, nil, &saved, http.StatusOK)
		ally, err := store.CreateCharacter(ctx, pilot.session.ID, "Partner", "vanguard", json.RawMessage(`{"level":1}`))
		if err != nil {
			t.Fatal(err)
		}
		var team formations.Preset
		fixture.call(t, http.MethodPost, "/v1/player-save/formations", pilot.session.AccessToken,
			map[string]any{"name": "Duo", "character_ids": []string{pilot.character, ally.ID}}, &team, http.StatusOK)
		fixture.call(t, http.MethodPut, "/v1/player-save/formations/"+team.ID+"/active", pilot.session.AccessToken, nil, nil, http.StatusOK)
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			if err := combat.WriteHealthTx(ctx, tx, pilot.session.ID, pilot.character, 40); err != nil {
				return struct{}{}, err
			}
			if err := combat.WriteHealthTx(ctx, tx, pilot.session.ID, ally.ID, 0); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, worlds.WritePersonalPosition(ctx, tx, saved.WorldID, pilot.character, saved.ResumeMap, worlds.PersonalPosition{X: 950})
		}); err != nil {
			t.Fatal(err)
		}
		for _, item := range []assets.ItemStack{{Key: "sun-egg", Quantity: 1}, {Key: "test-soup", Quantity: 3},
			{Key: "test-stew", Quantity: 1}, {Key: "test-dungeon-food", Quantity: 1}} {
			if err := bag.CreditReward(ctx, pilot.character, "fixture", "food/"+item.Key, nil, item); err != nil {
				t.Fatal(err)
			}
		}
		var expires time.Time
		if expireBeforeJoin {
			buff, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (combat.TimedBuff, error) {
				return combat.ApplyTimedBuffTx(ctx, tx, pilot.character, combat.TimedBuffRule{
					Key: "expires-in-transit", DurationSeconds: 3, CombatModifiers: combat.CombatModifiers{Attack: 100},
				})
			})
			if err != nil {
				t.Fatal(err)
			}
			expires = buff.ExpiresAt
		}
		var entry gameEntry
		fixture.call(t, http.MethodPost, "/v1/player-save/continue", pilot.session.AccessToken, struct{}{}, &entry, http.StatusOK)
		if expireBeforeJoin {
			remaining := time.Until(expires)
			if remaining <= 0 {
				t.Fatal("buff must still be active when the grant is issued")
			}
			timer := time.NewTimer(remaining + 10*time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		link, conn, welcome := joinCampaignFixture(t, ctx, sockets, entry.Grant, nil)
		if actor := controlledFixtureActor(welcome.Baseline); actor.GetX() != 950 {
			t.Fatalf("fixture did not start outside beacon recovery: %v", actor)
		}
		return player{dungeonRewardPilot: pilot, ally: ally.ID, room: entry.Grant.Room.ID, link: link, conn: conn, welcome: welcome}
	}
	type receipt struct {
		Health int32
		Buff   *combat.TimedBuff
	}
	moveIntoBeacon := func(t *testing.T, p player) *wire.Snapshot {
		t.Helper()
		epoch := p.welcome.Baseline.Epoch
		sendUDP(t, p.link, p.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: epoch, Sequence: 1, X: -1}}})
		reached := waitForUDP(t, ctx, p.link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
			a := controlledFixtureActor(packet.GetSnapshot())
			return a != nil && a.X >= -140 && a.X <= 140
		}).GetSnapshot()
		sendUDP(t, p.link, p.conn, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: epoch, Sequence: 2}}})
		return reached
	}
	foodPath := func(p player) string { return "/v1/rooms/" + p.room + "/food/use" }
	body := func(p player, target, item string) map[string]string {
		return map[string]string{"seat_character_id": p.character, "character_id": target, "item": item}
	}
	checkStock := func(t *testing.T, p player, item string, want int64) {
		t.Helper()
		n, err := assets.ReadItemQuantity(ctx, store.DB(), p.character, item)
		if err != nil || n != want {
			t.Fatalf("%s stock %d, want %d (%v)", item, n, want, err)
		}
	}
	t.Run("beacon_first", func(t *testing.T) {
		p := start(t, false)
		moveIntoBeacon(t, p)
		fixture.call(t, http.MethodPost, foodPath(p), p.session.AccessToken, body(p, p.ally, "sun-egg"), nil, http.StatusConflict, "beacon-won")
		checkStock(t, p, "sun-egg", 1)
		buffs, err := combat.ReadTimedBuffs(ctx, store.DB(), p.session.ID)
		if err != nil || len(buffs) != 0 {
			t.Fatalf("beacon left a food restriction: %+v (%v)", buffs, err)
		}
	})
	t.Run("food_first", func(t *testing.T) {
		p := start(t, false)
		block, err := store.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer block.Rollback()
		if _, err := block.ExecContext(ctx, "LOCK TABLE player_food_actions IN SHARE MODE"); err != nil {
			t.Fatal(err)
		}
		type response struct {
			status int
			err    error
		}
		finished := make(chan response, 1)
		var applied receipt
		go func() {
			status, err := fixture.request(http.MethodPost, foodPath(p), p.session.AccessToken, body(p, p.ally, "sun-egg"), &applied, "food-won")
			finished <- response{status, err}
		}()
		wait, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		awaitRecovery(t, wait, func() bool {
			var awaiting bool
			err := store.DB().QueryRowContext(wait, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='player_food_actions'::regclass AND NOT granted)").Scan(&awaiting)
			return err == nil && awaiting
		})
		snap := moveIntoBeacon(t, p)
		sendUDP(t, p.link, p.conn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: snap.Epoch, IssuedTick: snap.Tick, Sequence: 1, Kind: combat.SwitchFighterAction, ControlledActorId: snap.ControlledActorId, Payload: []byte{1},
		}}})
		rejected := waitForUDP(t, ctx, p.link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message },
			func(packet *wire.Packet) bool { return packet.GetResult().GetSequence() == 1 }).GetResult()
		if rejected.Code != wire.ResultCode_RESULT_CODE_REJECTED {
			t.Fatal("beacon changed the reserved target before the food transaction completed")
		}
		if err := block.Commit(); err != nil {
			t.Fatal(err)
		}
		select {
		case result := <-finished:
			if result.err != nil || result.status != http.StatusOK || applied.Health != 100 || applied.Buff == nil {
				t.Fatalf("authorized food did not apply: %+v (%+v)", applied, result)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		var replay receipt
		fixture.call(t, http.MethodPost, foodPath(p), p.session.AccessToken, body(p, p.ally, "sun-egg"), &replay, http.StatusOK, "food-won")
		if replay.Buff == nil || replay.Buff.Layer != applied.Buff.Layer || !replay.Buff.ExpiresAt.Equal(applied.Buff.ExpiresAt) {
			t.Fatalf("retry changed the restriction: %+v / %+v", applied, replay)
		}
		checkStock(t, p, "sun-egg", 0)
	})
	t.Run("food_and_skill", func(t *testing.T) {
		p := start(t, false)
		actor := func(health, attack int32) *wire.Snapshot {
			t.Helper()
			return waitForUDP(t, ctx, p.link, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
				a := controlledFixtureActor(packet.GetSnapshot())
				view := combat.ReadView(netcode.ActorState{Data: a.GetData()})
				return a != nil && view.Health == health && view.AttackDamage == attack
			}).GetSnapshot()
		}
		base := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(p.welcome.Baseline).GetData()}).GetAttackDamage()
		use := func(item, key string, want int) receipt {
			t.Helper()
			var result receipt
			fixture.call(t, http.MethodPost, foodPath(p), p.session.AccessToken, body(p, p.character, item), &result, want, key)
			return result
		}
		use("test-dungeon-food", "wrong-scene", http.StatusConflict)
		checkStock(t, p, "test-dungeon-food", 1)
		fixture.call(t, http.MethodPost, foodPath(p), p.session.AccessToken, body(p, p.ally, "test-soup"), nil, http.StatusConflict, "wrong-target")
		first := use("test-soup", "soup-1", http.StatusOK)
		if first.Health != 60 || first.Buff == nil {
			t.Fatalf("wrong heal receipt: %+v", first)
		}
		actor(60, base+7)
		use("test-soup", "soup-2", http.StatusOK)
		actor(80, base+7)
		refresh := use("test-soup", "soup-3", http.StatusOK)
		if refresh.Health != 100 || refresh.Buff == nil || refresh.Buff.Layer != first.Buff.Layer ||
			!refresh.Buff.ExpiresAt.After(first.Buff.ExpiresAt) {
			t.Fatalf("did not refresh the oldest layer: %+v", refresh)
		}
		actor(100, base+7)
		use("test-stew", "stew", http.StatusOK)
		actor(100, base)
		snap := actor(100, base+7)
		a := controlledFixtureActor(snap)
		sendUDP(t, p.link, p.conn, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: snap.Epoch, IssuedTick: snap.Tick, Sequence: 1, Kind: ExpeditionBow, ControlledActorId: a.Id,
			Payload: expeditionArrowPayload(a.MotionRevision, projectile.Point{X: 1}),
		}}})
		actor(120, base+7)
	})
	t.Run("expires_while_joining", func(t *testing.T) {
		attack := func(p player) int32 {
			return combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(p.welcome.Baseline).GetData()}).GetAttackDamage()
		}
		want := attack(start(t, false))
		if got := attack(start(t, true)); got != want {
			t.Fatalf("the entry ticket extended a stored buff: attack = %d, want %d", got, want)
		}
	})
}
