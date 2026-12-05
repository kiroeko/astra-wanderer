//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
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
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

type dungeonRewardFixture struct {
	ctx    context.Context
	origin string
	work   string
	store  *backend.Store
	binary string
	config string
	host   *exec.Cmd
}

type dungeonRewardSetup struct {
	schedule   *dungeons.Schedule
	splitHosts bool
}

func startDungeonRewardFixture(t *testing.T, ctx context.Context, dsn, dll string, options ...dungeonRewardSetup) dungeonRewardFixture {
	t.Helper()
	var setup dungeonRewardSetup
	if len(options) != 0 {
		setup = options[0]
	}
	store, work, bin, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, false)
	mapFile := filepath.Join(work, "dungeon-reward-maps.json")
	if err := os.WriteFile(mapFile, []byte(dungeonRewardFixtureMaps), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := exploration.Load(mapFile); err != nil {
		t.Fatal(err)
	}
	free := &dungeons.Reward{
		Delivery: dungeons.RewardStation,
		Point:    &dungeons.RewardPoint{Position: spatial.Point{X: -1_600}, Radius: 1_500},
		Grant:    dungeons.Assets{Item: assets.ItemStack{Key: "free-trophy", Quantity: 2}},
	}
	station := &dungeons.Reward{
		Delivery: dungeons.RewardStation,
		Point:    &dungeons.RewardPoint{Position: spatial.Point{X: 1_800}, Radius: 850},
		Grant:    dungeons.Assets{Item: assets.ItemStack{Key: "chosen-trophy", Quantity: 2}, Currencies: assets.WalletAmounts{"gold": 3}},
		Cost:     &dungeons.Assets{Item: assets.ItemStack{Key: "trial-token", Quantity: 1}},
	}
	entrances := []dungeons.Entrance{{Key: "camp", Map: "expedition", Radius: 1_000}}
	schedule := setup.schedule
	if schedule != nil {
		schedule.OpensAt = time.Now().Add(-time.Minute)
		schedule.EndsAt = time.Now().Add(8 * time.Second)
		schedule.GraceSeconds = 5
	}
	settings, err := json.Marshal(map[string]any{"format_version": 1, "database": map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true, "dll": dll,
			"cluster_key": rand.Text() + rand.Text(), "exploration_config": mapFile, "effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{
			"enabled_modes": []string{"expedition", "trial-free", "trial-station", "trial-combat", "trial-story"},
			"character_templates": []map[string]any{{"key": "vanguard", "name": "Dungeon test",
				"initial": map[string]any{"level": 1, "attributes": map[string]int{"max_health": 10_000,
					"move_units_per_tick": 125, "attack_damage": 250, "attack_range": 1_600}}}},
			"activities": map[string]game.ActivityRule{
				"trial-free": {Solo: true, Multiplayer: true, Players: 2, Dungeon: &dungeons.Rule{
					Entrances: entrances, Guards: []string{"warden"}, Reward: free, Schedule: schedule}},
				"trial-station": {Solo: true, Multiplayer: true, Players: 2, Dungeon: &dungeons.Rule{Entrances: entrances, Guards: []string{"warden"}, Reward: station, Quota: &dungeons.Quota{Count: 1}}},
				"trial-combat":  {Solo: true, Multiplayer: true, Players: 2, Dungeon: &dungeons.Rule{Entrances: entrances, Reward: station}},
				"trial-story": {Solo: true, Dungeon: &dungeons.Rule{
					Interactions: []exploration.DungeonInteraction{
						{Key: "inscription", Radius: 1_000}, {Key: "seal", Position: spatial.Point{X: 500}, Radius: 1_000},
					},
					Reward: &dungeons.Reward{Delivery: dungeons.RewardStation, Point: &dungeons.RewardPoint{Radius: 1_000},
						Grant: dungeons.Assets{Item: assets.ItemStack{Key: "story-medal", Quantity: 1}}},
					Unlock: &dungeons.Unlock{Cost: &dungeons.Assets{Item: assets.ItemStack{Key: "story-key", Quantity: 1}}},
					Quota:  &dungeons.Quota{Count: 1, Reset: "daily"},
					Lineup: &dungeons.Lineup{Slots: 1, LockedSlots: []string{"scribe"}, Trials: []dungeons.Trial{
						{Key: "scribe", Template: "vanguard", Profile: json.RawMessage(`{"attributes":{"max_health":300}}`)},
					}},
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
	var flags []string
	if setup.splitHosts {
		startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text(), "-role", "room")
		flags = []string{"-role", "matchmaker"}
	}
	origin, host := startProductionRecoveryHost(t, ctx, bin, config, work, rand.Text(), flags...)
	return dungeonRewardFixture{ctx: ctx, origin: origin, work: work, store: store, binary: bin, config: config, host: host}
}

func (f dungeonRewardFixture) request(method, path, token string, input, output any, requestKey ...string) (int, error) {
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
	if len(requestKey) != 0 {
		req.Header.Set("Idempotency-Key", requestKey[0])
	}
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

func (f dungeonRewardFixture) call(t *testing.T, method, path, token string, input, output any, status int, requestKey ...string) {
	t.Helper()
	got, err := f.request(method, path, token, input, output, requestKey...)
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

func (f dungeonRewardFixture) readyMatch(t *testing.T, pilots ...dungeonRewardPilot) {
	t.Helper()
	for _, pilot := range pilots {
		var match matchmaking.Status
		awaitRecovery(t, f.ctx, func() bool {
			f.call(t, http.MethodGet, "/v1/matchmaking/current", pilot.session.AccessToken, nil, &match, http.StatusOK)
			return match.State == "confirming" && match.Confirmation != nil
		})
		f.call(t, http.MethodPost, "/v1/matchmaking/tickets/"+match.ID+"/confirmations/"+match.Confirmation.ID,
			pilot.session.AccessToken, map[string]bool{"accept": true}, nil, http.StatusOK)
	}
}

func TestPostgresDungeonActivityCutoffKeepsIssuedEntry(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var schedule dungeons.Schedule
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll, dungeonRewardSetup{schedule: &schedule})
	pilot, queued, paused := fixture.createPilot(t), fixture.createPilot(t), fixture.createPilot(t)
	entry := "/v1/activities/trial-free/enter"
	var opening struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, entry, pilot.session.AccessToken, map[string]string{"play": "solo"}, &opening, http.StatusOK)
	var pausedOpening struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, entry, paused.session.AccessToken, map[string]string{"play": "solo"}, &pausedOpening, http.StatusOK)
	sockets := testSockets(t)
	pausedLink, _, _ := joinCampaignFixture(t, ctx, sockets, pausedOpening.Grant, nil)
	defer pausedLink.Close()
	fixture.call(t, http.MethodPost, entry, queued.session.AccessToken, map[string]string{"play": "multiplayer"}, nil, http.StatusOK)
	select {
	case <-time.After(time.Until(schedule.EndsAt) + 50*time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	fixture.call(t, http.MethodPost, entry, queued.session.AccessToken, map[string]string{"play": "solo"}, nil, http.StatusConflict)
	link, _, _ := joinCampaignFixture(t, ctx, sockets, opening.Grant, nil)
	waitForUDP(t, ctx, link, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		for _, notice := range packet.GetEvents().GetItems() {
			if notice.Kind == combat.DungeonReturningEvent {
				return true
			}
		}
		return false
	})
	var match matchmaking.Status
	awaitRecovery(t, ctx, func() bool {
		fixture.call(t, http.MethodGet, "/v1/matchmaking/current", queued.session.AccessToken, nil, &match, http.StatusOK)
		return match.State == "failed"
	})
	awaitRecovery(t, ctx, func() bool {
		var exists bool
		err := fixture.store.DB().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM hosted_rooms WHERE id IN ($1,$2))",
			opening.Grant.Room.ID, pausedOpening.Grant.Room.ID).Scan(&exists)
		return err == nil && !exists
	})
	var returned admission.Grant
	fixture.call(t, http.MethodPut, "/v1/rooms/"+opening.Grant.Room.ID+"/activity-exit", pilot.session.AccessToken,
		map[string]string{"character_id": pilot.character}, &returned, http.StatusOK)
	if !returned.Room.Personal || returned.Room.Owner != pilot.session.ID {
		t.Fatalf("the expired activity did not return its player to their world: %+v", returned.Room)
	}
	var durable gameEntry
	fixture.call(t, http.MethodPost, "/v1/player-save/continue", paused.session.AccessToken, struct{}{}, &durable, http.StatusOK)
	if !durable.Grant.Room.Personal || durable.Grant.Room.Owner != paused.session.ID {
		t.Fatalf("continued play lost the durable return when the client stopped reading UDP: %+v", durable.Grant.Room)
	}
	joinCampaignFixture(t, ctx, sockets, durable.Grant, nil)
}

func TestPostgresDungeonStoryUnlockTrialAndQuota(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	pilot := fixture.createPilot(t)
	token := pilot.session.AccessToken
	entry := "/v1/activities/trial-story/enter"
	unlock := "/v1/activities/trial-story/unlock"
	input := map[string]string{"play": "solo"}
	fixture.call(t, http.MethodPost, entry, token, input, nil, http.StatusForbidden)
	fixture.call(t, http.MethodPut, unlock, token, struct{}{}, nil, http.StatusConflict)
	bag, err := assets.NewRepository(fixture.store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, pilot.character, "fixture", rand.Text(), nil, assets.ItemStack{Key: "story-key", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		fixture.call(t, http.MethodPut, unlock, token, struct{}{}, nil, http.StatusOK)
	}
	fixture.call(t, http.MethodPost, entry, token, map[string]any{"play": "solo",
		"lineup": game.DungeonSelection{Slots: []game.DungeonSlot{{Character: pilot.character}}}}, nil, http.StatusConflict)
	var opened struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, entry, token, input, &opened, http.StatusOK)
	_, _, welcome := joinCampaignFixture(t, ctx, testSockets(t), opened.Grant, nil)
	fighter := combat.ReadView(netcode.ActorState{Data: controlledFixtureActor(welcome.Baseline).GetData()})
	if fighter.GetCharacterId() != "trial.scribe" || fighter.GetMaxHealth() != 300 {
		t.Fatalf("incorrect trial character or attributes: %v", fighter)
	}
	base := "/v1/rooms/" + opened.Grant.Room.ID
	statusPath := base + "/exploration?character_id=" + pilot.character
	awaitRecovery(t, ctx, func() bool {
		var status game.ExplorationStatus
		fixture.call(t, http.MethodGet, statusPath, token, nil, &status, http.StatusOK)
		return status.DungeonRun != nil && status.DungeonRun.Phase == combat.DungeonFighting
	})
	interact := func(objective string, want int) {
		t.Helper()
		fixture.call(t, http.MethodPut, base+"/dungeon-objective", token,
			map[string]string{"character_id": pilot.character, "objective": objective}, nil, want)
	}
	interact("seal", http.StatusConflict)
	interact("inscription", http.StatusOK)
	interact("seal", http.StatusOK)
	awaitRecovery(t, ctx, func() bool {
		var status game.ExplorationStatus
		fixture.call(t, http.MethodGet, statusPath, token, nil, &status, http.StatusOK)
		return status.Dungeon != nil && status.Dungeon.Reward != nil
	})
	character := map[string]string{"character_id": pilot.character}
	fixture.call(t, http.MethodPut, base+"/dungeon-reward", token, character, nil, http.StatusOK)
	fixture.call(t, http.MethodPut, base+"/activity-exit", token, character, nil, http.StatusOK)
	fixture.call(t, http.MethodPost, entry, token, input, nil, http.StatusConflict)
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
	for _, mode := range []string{"trial-free", "trial-station"} {
		t.Run(mode, func(t *testing.T) {
			one, two := fixture.createPilot(t), fixture.createPilot(t)
			for _, pilot := range []dungeonRewardPilot{one, two} {
				fixture.call(t, http.MethodPost, "/v1/activities/"+mode+"/enter", pilot.session.AccessToken,
					map[string]string{"play": "multiplayer"}, nil, http.StatusOK)
			}
			fixture.readyMatch(t, one, two)
			findGrant := func(pilot dungeonRewardPilot) admission.Grant {
				t.Helper()
				var match matchmaking.Status
				awaitRecovery(t, ctx, func() bool {
					fixture.call(t, http.MethodGet, "/v1/matchmaking/current", pilot.session.AccessToken, nil, &match, http.StatusOK)
					if match.State == "failed" {
						t.Fatalf("confirmed %s could not allocate a run: %s", mode, match.Failure)
					}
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
				return cleared.Dungeon != nil && cleared.Dungeon.Reward != nil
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
			if mode == "trial-free" {
				if cleared.Dungeon.Reward.Receipt != nil || guest.Dungeon.Reward == nil || guest.Dungeon.Reward.Receipt != nil {
					t.Fatal("initial clear should give both players an unclaimed station reward")
				}
				firstBag, err := fixture.store.Inventory(ctx, one.session.ID, one.character)
				if err != nil || itemQuantity(firstBag.Items, "free-trophy") != 0 {
					t.Fatalf("the free reward was delivered before interaction: %+v (%v)", firstBag, err)
				}
				claim(one, nil, http.StatusOK)
				claim(two, nil, http.StatusOK)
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
			if err := bag.CreditReward(ctx, one.character, "fixture", rand.Text(), nil,
				assets.ItemStack{Key: "trial-token", Quantity: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := postgres.InTx(ctx, fixture.store.DB(), func(tx *sql.Tx) (assets.Delivery, error) {
				writer, err := assets.LockOwnedActiveCharacterTx(ctx, tx, one.session.ID, one.character)
				if err != nil {
					return assets.Delivery{}, err
				}
				return writer.Deliver(ctx, assets.GoldCurrency, "fixture", rand.Text(), assets.RewardBundle{Currencies: assets.WalletBalances{"gold": math.MaxUint64}})
			}); err != nil {
				t.Fatal(err)
			}
			type result struct {
				receipt dungeons.RewardReceipt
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
				first.receipt.ID == "" || !reflect.DeepEqual(first.receipt, second.receipt) || len(first.receipt.Delivery.Items) != 0 ||
				len(first.receipt.Delivery.Mail) != 2 || len(first.receipt.Delivery.Mail[0].Attachments) != 1 ||
				first.receipt.Delivery.Mail[0].Attachments[0].Key != "chosen-trophy" ||
				len(first.receipt.Delivery.Mail[1].Attachments) != 1 || first.receipt.Delivery.Mail[1].Attachments[0].Quantity != 3 {
				t.Fatalf("concurrent station claims did not return the same receipt: %+v / %+v", first, second)
			}
			finalBag, err := fixture.store.Inventory(ctx, one.session.ID, one.character)
			if err != nil || itemQuantity(finalBag.Items, "trial-token") != 0 || itemQuantity(finalBag.Items, "chosen-trophy") != 0 ||
				finalBag.Currencies["gold"] != math.MaxUint64 {
				t.Fatalf("the claimant was debited or credited more than once: %+v (%v)", finalBag, err)
			}
			if err := bag.CreditReward(ctx, two.character, "fixture", rand.Text(), nil, assets.ItemStack{Key: "trial-token", Quantity: 1}); err != nil {
				t.Fatal(err)
			}
			moveToDungeonReward(t, ctx, guestLink, guestConnection)
			var personal dungeons.RewardReceipt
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
 {"key":"trial-free","name":"Free Trial","capacity":2,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
  "camp":{"x":-1600,"z":0},"guards":[{"x":-900,"z":0},{"x":4300,"z":0}],"guard_spawn_keys":["warden","patrol"],"detection_range":600},
 {"key":"trial-station","name":"Exchange Trial","capacity":2,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
  "camp":{"x":-1600,"z":0},"guards":[{"x":-900,"z":0},{"x":4300,"z":0}],"guard_spawn_keys":["warden","patrol"],"detection_range":600},
 {"key":"trial-combat","name":"Combat Trial","capacity":4,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
  "camp":{"x":0,"z":0},"guards":[{"x":500,"z":0}],"detection_range":2400},
 {"key":"trial-story","name":"Story Trial","capacity":1,"bounds":{"min":{"x":-5000,"z":-3000},"max":{"x":5000,"z":3000}},
  "camp":{"x":0,"z":0},"guards":[],"detection_range":1000}]}`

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
