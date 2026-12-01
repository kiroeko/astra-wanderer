//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

type dungeonRewardFixture struct {
	ctx            context.Context
	origin         string
	work           string
	store          *backend.Store
	host           *exec.Cmd
	binary, config string
}

func startDungeonRewardFixture(t *testing.T, ctx context.Context, dsn, dll string) dungeonRewardFixture {
	t.Helper()
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	mapFile := filepath.Join(work, "dungeon-reward-maps.json")
	if err := os.WriteFile(mapFile, []byte(dungeonRewardFixtureMaps), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := exploration.Load(mapFile); err != nil {
		t.Fatal(err)
	}
	direct := &game.DungeonReward{
		Delivery: game.DungeonRewardDirect,
		Grant:    game.DungeonAssets{Item: assets.ItemStack{Key: "direct-trophy", Quantity: 2}},
	}
	station := &game.DungeonReward{
		Delivery: game.DungeonRewardStation,
		Point:    &game.DungeonRewardPoint{Position: exploration.Point{X: 1_800}, Radius: 850},
		Grant:    game.DungeonAssets{Item: assets.ItemStack{Key: "chosen-trophy", Quantity: 2}, Currencies: assets.WalletAmounts{"gold": 3}},
		Cost:     &game.DungeonAssets{Item: assets.ItemStack{Key: "trial-token", Quantity: 1}},
	}
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": mapFile, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{
			"enabled_modes": []string{"expedition", "trial-direct", "trial-station", "trial-retry"},
			"character_templates": []map[string]any{{"key": "vanguard", "name": "Dungeon test",
				"initial": map[string]any{"level": 1, "attributes": map[string]int{"max_health": 10_000,
					"move_units_per_tick": 125, "attack_damage": 250, "attack_range": 1_600}}}},
			"activities": map[string]game.ActivityRule{
				"trial-direct":  {Solo: true, Multiplayer: true, Players: 2, Dungeon: &game.DungeonRule{Guards: []string{"warden"}, Reward: direct}},
				"trial-station": {Solo: true, Multiplayer: true, Players: 2, Dungeon: &game.DungeonRule{Guards: []string{"warden"}, Reward: station}},
				"trial-retry": {Solo: true, Multiplayer: true, Players: 2, Dungeon: &game.DungeonRule{
					Retry: &game.DungeonRetry{Cost: assets.ItemStack{Key: "retry-stone", Quantity: 1}, Attempts: 1},
				}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	origin, host := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text())
	return dungeonRewardFixture{ctx: ctx, origin: origin, work: work, store: store, host: host, binary: bin, config: config}
}

func (f dungeonRewardFixture) request(method, path, token string, input, output any) (int, error) {
	var payload []byte
	var err error
	if input != nil {
		payload, err = json.Marshal(input)
		if err != nil {
			return 0, err
		}
	}
	req, err := http.NewRequestWithContext(f.ctx, method, f.origin+path, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, fmt.Errorf("%s", body)
	}
	if output != nil {
		err = json.NewDecoder(res.Body).Decode(output)
	}
	return res.StatusCode, err
}

func (f dungeonRewardFixture) call(t *testing.T, method, path, token string, input, output any, status int) {
	t.Helper()
	got, err := f.request(method, path, token, input, output)
	if got != status || err != nil && status < 300 {
		t.Fatalf("%s %s got HTTP %d, want %d (%v)", method, path, got, status, err)
	}
}

type dungeonRewardPilot struct {
	session   backend.Session
	character string
	username  string
	password  string
}

func (f dungeonRewardFixture) createPilot(t *testing.T) dungeonRewardPilot {
	t.Helper()
	username, password := strings.ToLower(rand.Text()), rand.Text()
	character := registerFixtureCampaignPlayer(t, f.ctx, f.store, f.origin, username, password, "Trial pilot", nil)
	var user backend.Session
	f.call(t, http.MethodPost, "/v1/sessions", "", map[string]string{"username": username, "password": password},
		&user, http.StatusCreated)
	return dungeonRewardPilot{session: user, character: character.ID, username: username, password: password}
}

func TestPostgresDungeonRewardsUseCompletionRoster(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	client := testSockets(t)
	bag, err := assets.NewRepository(fixture.store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"trial-direct", "trial-station"} {
		t.Run(mode, func(t *testing.T) {
			one, two := fixture.createPilot(t), fixture.createPilot(t)
			for _, pilot := range []dungeonRewardPilot{one, two} {
				fixture.call(t, http.MethodPost, "/v1/activities/"+mode+"/enter", pilot.session.AccessToken,
					map[string]string{"play": "multiplayer"}, nil, http.StatusOK)
			}
			findGrant := func(pilot dungeonRewardPilot) admission.Grant {
				t.Helper()
				var match matchmaking.Status
				awaitRecovery(t, ctx, func() bool {
					fixture.call(t, http.MethodGet, "/v1/matchmaking/current", pilot.session.AccessToken, nil, &match, http.StatusOK)
					return match.Grant != nil
				})
				return *match.Grant
			}
			a, b := findGrant(one), findGrant(two)
			if a.Room.ID != b.Room.ID {
				t.Fatal("production matchmaking did not allocate a shared dungeon")
			}
			link, connection, _ := joinCampaignFixture(t, ctx, client, a, nil)
			peer, _, original := joinCampaignFixture(t, ctx, client, b, nil)
			base := "/v1/rooms/" + a.Room.ID
			observe := func(pilot dungeonRewardPilot) string { return base + "/exploration?character_id=" + pilot.character }
			claim := func(pilot dungeonRewardPilot, output any, status int) {
				t.Helper()
				fixture.call(t, http.MethodPut, base+"/dungeon-reward", pilot.session.AccessToken,
					map[string]string{"character_id": pilot.character}, output, status)
			}
			claim(one, nil, http.StatusConflict)
			awaitRecovery(t, ctx, func() bool {
				var status game.ExplorationStatus
				fixture.call(t, http.MethodGet, observe(one), one.session.AccessToken, nil, &status, http.StatusOK)
				return status.DungeonRun != nil && status.DungeonRun.Phase == combat.DungeonFighting
			})
			peer.Close()
			awaitRecovery(t, ctx, func() bool {
				status, _ := fixture.request(http.MethodGet, observe(two), two.session.AccessToken, nil, nil)
				return status == http.StatusForbidden
			})
			defeatDungeonWarden(t, ctx, link, connection)
			var cleared game.ExplorationStatus
			awaitRecovery(t, ctx, func() bool {
				fixture.call(t, http.MethodGet, observe(one), one.session.AccessToken, nil, &cleared, http.StatusOK)
				return cleared.Dungeon != nil && cleared.Dungeon.Reward != nil &&
					(mode == "trial-station" || cleared.Dungeon.Reward.Receipt != nil)
			})
			guestLink, guestConnection, resumed := joinCampaignFixture(t, ctx, client, b, original.ResumeToken)
			if resumed.ActorId != original.ActorId || resumed.Baseline.Epoch != original.Baseline.Epoch {
				t.Fatal("the player must resume the original dungeon before using a reward point")
			}
			var guest game.ExplorationStatus
			fixture.call(t, http.MethodGet, observe(two), two.session.AccessToken, nil, &guest, http.StatusOK)
			if guest.Dungeon == nil {
				t.Fatal("resumed player did not see the completed instance")
			}
			if mode == "trial-direct" {
				firstBag, err := fixture.store.Inventory(ctx, one.session.ID, one.character)
				secondBag, secondErr := fixture.store.Inventory(ctx, two.session.ID, two.character)
				if cleared.Dungeon.Reward.Receipt == nil || guest.Dungeon.Reward != nil || err != nil || secondErr != nil ||
					itemQuantity(firstBag.Items, "direct-trophy") != 2 || itemQuantity(secondBag.Items, "direct-trophy") != 0 {
					t.Fatalf("unexpected direct reward membership: %v %v, %v %v", firstBag.Items, secondBag.Items, err, secondErr)
				}
				claim(two, nil, http.StatusForbidden)
				return
			}
			if guest.Dungeon.Reward == nil || guest.Dungeon.Reward.Receipt != nil {
				t.Fatal("a held reconnecting seat did not retain its personal station entitlement")
			}
			claim(one, nil, http.StatusConflict)
			moveToDungeonReward(t, ctx, link, connection)
			status, err := fixture.request(http.MethodPut, base+"/dungeon-reward", one.session.AccessToken,
				map[string]string{"character_id": one.character}, nil)
			if status != http.StatusConflict || err == nil || !strings.Contains(err.Error(), "dungeon_reward_cost_missing") {
				t.Fatalf("expected the request to require confirmed resources, got %d (%v)", status, err)
			}
			if err := bag.CreditReward(ctx, one.character, "fixture", rand.Text(), assets.WalletAmounts{"gold": assets.MaxWalletBalance},
				assets.ItemStack{Key: "trial-token", Quantity: 1}); err != nil {
				t.Fatal(err)
			}
			status, err = fixture.request(http.MethodPut, base+"/dungeon-reward", one.session.AccessToken,
				map[string]string{"character_id": one.character}, nil)
			if status != http.StatusConflict || err == nil || !strings.Contains(err.Error(), "dungeon_reward_capacity") {
				t.Fatalf("the reward should fail at a full wallet: HTTP %d (%v)", status, err)
			}
			var afterFailure game.ExplorationStatus
			fixture.call(t, http.MethodGet, observe(one), one.session.AccessToken, nil, &afterFailure, http.StatusOK)
			failedBag, err := fixture.store.Inventory(ctx, one.session.ID, one.character)
			if err != nil || itemQuantity(failedBag.Items, "trial-token") != 1 || itemQuantity(failedBag.Items, "chosen-trophy") != 0 ||
				afterFailure.Dungeon.Reward.Receipt != nil {
				t.Fatalf("a failed credit used a cost or completed a receipt: %+v (%v)", failedBag, err)
			}
			if spent, err := bag.Spend(ctx, one.character, "fixture", rand.Text(), assets.WalletAmounts{"gold": 10}, assets.ItemStack{}); err != nil || !spent {
				t.Fatalf("free space in the wallet: %t %v", spent, err)
			}
			type result struct {
				receipt game.DungeonRewardReceipt
				status  int
				err     error
			}
			replies := make(chan result, 2)
			for range 2 {
				go func() {
					var value result
					value.status, value.err = fixture.request(http.MethodPut, base+"/dungeon-reward", one.session.AccessToken,
						map[string]string{"character_id": one.character}, &value.receipt)
					replies <- value
				}()
			}
			first, second := <-replies, <-replies
			if first.status != http.StatusOK || second.status != http.StatusOK || first.err != nil || second.err != nil ||
				first.receipt.ID == "" || !reflect.DeepEqual(first.receipt, second.receipt) {
				t.Fatalf("concurrent station claims did not return the same receipt: %+v / %+v", first, second)
			}
			finalBag, err := fixture.store.Inventory(ctx, one.session.ID, one.character)
			if err != nil || itemQuantity(finalBag.Items, "trial-token") != 0 || itemQuantity(finalBag.Items, "chosen-trophy") != 2 ||
				finalBag.Currencies["gold"] != assets.MaxWalletBalance-7 {
				t.Fatalf("the claimant was debited or credited more than once: %+v (%v)", finalBag, err)
			}
			if err := bag.CreditReward(ctx, two.character, "fixture", rand.Text(), nil, assets.ItemStack{Key: "trial-token", Quantity: 1}); err != nil {
				t.Fatal(err)
			}
			moveToDungeonReward(t, ctx, guestLink, guestConnection)
			var personal game.DungeonRewardReceipt
			claim(two, &personal, http.StatusOK)
			if personal.ID == first.receipt.ID {
				t.Fatal("the resumed player's reward used another player's receipt")
			}
		})
	}
}

func defeatDungeonWarden(t *testing.T, ctx context.Context, endpoint *gns.Endpoint, connection netcode.Connection) {
	t.Helper()
	ready := waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(p *wire.Packet) bool {
			for _, actor := range p.GetSnapshot().GetActors() {
				if actor.Id == uint32(ArenaNPC) {
					return true
				}
			}
			return false
		}).GetSnapshot()
	actor := controlledFixtureActor(ready)
	if actor == nil {
		t.Fatal("dungeon fighter missing from its own snapshot")
	}
	payload := binary.LittleEndian.AppendUint32(nil, actor.MotionRevision)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
	sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: ready.Epoch, Sequence: 1, IssuedTick: ready.Tick, Kind: combat.MeleeAction, ControlledActorId: actor.Id, Payload: payload,
		View: &wire.RenderView{FromTick: ready.Tick, ToTick: ready.Tick},
	}}})
	result := waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool { return packet.GetResult().GetSequence() == 1 }).GetResult()
	if result.Code != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("the dungeon attack was rejected: %v", result)
	}
}

func moveToDungeonReward(t *testing.T, ctx context.Context, endpoint *gns.Endpoint, connection netcode.Connection) {
	t.Helper()
	var sequence uint64
	waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool {
			snapshot := packet.GetSnapshot()
			if snapshot == nil {
				return false
			}
			actor := controlledFixtureActor(snapshot)
			if actor == nil {
				return false
			}
			var x, z int32
			if actor.X < 1_350 {
				x = 1
			}
			if actor.Z > 150 {
				z = -1
			} else if actor.Z < -150 {
				z = 1
			}
			sequence++
			sendUDP(t, endpoint, connection, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
				Epoch: snapshot.Epoch, Sequence: sequence, X: x, Z: z,
			}}})
			return x == 0 && z == 0
		})
}

func itemQuantity(items []assets.ItemStack, key string) int64 {
	for _, entry := range items {
		if entry.Key == key {
			return entry.Quantity
		}
	}
	return 0
}

const dungeonRewardFixtureMaps = `{"format_version":1,"maps":[
 {"key":"expedition","name":"Forest","capacity":4,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
  "camp":{"x":0,"z":0},"guards":[{"x":4200,"z":0}],"detection_range":600},
 {"key":"trial-direct","name":"Immediate Trial","capacity":2,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
  "camp":{"x":-1600,"z":0},"guards":[{"x":-900,"z":0},{"x":4300,"z":0}],"guard_spawn_keys":["warden","patrol"],"detection_range":600},
 {"key":"trial-station","name":"Exchange Trial","capacity":2,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
  "camp":{"x":-1600,"z":0},"guards":[{"x":-900,"z":0},{"x":4300,"z":0}],"guard_spawn_keys":["warden","patrol"],"detection_range":600},
 {"key":"trial-retry","name":"Retry Trial","capacity":4,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
  "camp":{"x":0,"z":0},"guards":[{"x":500,"z":0}],"detection_range":2400}]}`

func TestPostgresGodotConfirmsDungeonExchange(t *testing.T) {
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("requires PostgreSQL, GNS and the Godot .NET executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 85*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	pilot := fixture.createPilot(t)
	fixture.call(t, http.MethodDelete, "/v1/sessions/current", pilot.session.AccessToken, nil, nil, http.StatusNoContent)
	backpack, err := assets.NewRepository(fixture.store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := backpack.CreditReward(ctx, pilot.character, "fixture", rand.Text(), nil, assets.ItemStack{Key: "trial-token", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, fixture.work).CombinedOutput(); err != nil {
		t.Fatalf("prepare the Godot dungeon test: %v\n%s", err, output)
	}
	script, err := filepath.Abs("testdata/godot-dungeon-reward.gd")
	if err != nil {
		t.Fatal(err)
	}
	run := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(fixture.work, "scene"), "--max-fps", "90", "--script", script)
	run.Env = append(os.Environ(), "ASTRA_REWARD_ORIGIN="+fixture.origin, "ASTRA_REWARD_USERNAME="+pilot.username, "ASTRA_REWARD_PASSWORD="+pilot.password)
	output, err := run.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "DUNGEON_REWARD_GODOT_PASS") {
		t.Fatalf("Godot did not confirm and show the dungeon reward: %v\n%s", err, output)
	}
	inventory, err := fixture.store.Inventory(ctx, pilot.session.ID, pilot.character)
	if err != nil || itemQuantity(inventory.Items, "trial-token") != 0 || itemQuantity(inventory.Items, "chosen-trophy") != 2 ||
		inventory.Currencies["gold"] != 3 {
		t.Fatalf("unexpected Godot exchange assets: %+v (%v)", inventory, err)
	}
}
