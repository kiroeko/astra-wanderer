//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func stageDungeonRetryPilot(t *testing.T, fixture dungeonRewardFixture) dungeonRewardPilot {
	t.Helper()
	pilot := fixture.createPilot(t)
	ctx := fixture.ctx
	characters, err := fixture.store.Characters(ctx, pilot.session.ID)
	if err != nil || len(characters) != 1 {
		t.Fatalf("read retry pilot: %+v (%v)", characters, err)
	}
	if err := fixture.store.SaveCharacter(ctx, pilot.session.ID, pilot.character, characters[0].Revision,
		[]byte(`{"level":1,"attributes":{"max_health":1,"attack_damage":250,"attack_range":1600}}`)); err != nil {
		t.Fatal(err)
	}
	bag, err := assets.NewRepository(fixture.store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, pilot.character, "fixture", rand.Text(), nil, assets.ItemStack{Key: "retry-stone", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	return pilot
}

func TestPostgresDungeonRetryUsesSameRoomAndOnePayment(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	a, b := stageDungeonRetryPilot(t, fixture), stageDungeonRetryPilot(t, fixture)
	first, second := matchDungeonRetryPilots(t, fixture, a, b)
	client := testSockets(t)
	transport, connection, welcome := joinCampaignFixture(t, ctx, client, first, nil)
	guestTransport, guestConnection, guest := joinCampaignFixture(t, ctx, client, second, nil)
	if first.Room.ID != second.Room.ID || welcome.GetBaseline().GetEpoch() != guest.GetBaseline().GetEpoch() {
		t.Fatal("players did not enter the same challenge instance")
	}

	base := "/v1/rooms/" + first.Room.ID
	for _, pilot := range []dungeonRewardPilot{a, b} {
		waitForDungeonRetryOffer(t, fixture, base, pilot)
	}
	type outcome struct {
		pilot   dungeonRewardPilot
		code    int
		result  game.DungeonRetryReceipt
		failure error
	}
	results := make(chan outcome, 2)
	for _, pilot := range []dungeonRewardPilot{a, b} {
		go func() {
			result := outcome{pilot: pilot}
			result.code, result.failure = fixture.request(http.MethodPut, base+"/dungeon-retry", pilot.session.AccessToken,
				map[string]any{"character_id": pilot.character, "attempt": 1}, &result.result)
			results <- result
		}()
	}
	winner, loser := <-results, <-results
	if winner.code != http.StatusOK {
		winner, loser = loser, winner
	}
	if winner.code != http.StatusOK || winner.result.State != "pending" || loser.code != http.StatusConflict ||
		loser.failure == nil || !strings.Contains(loser.failure.Error(), "dungeon_retry_taken") {
		t.Fatalf("exactly one real confirmation should prepare the room: %+v / %+v", winner.result, loser.failure)
	}
	var repeated game.DungeonRetryReceipt
	fixture.call(t, http.MethodPut, base+"/dungeon-retry", winner.pilot.session.AccessToken,
		map[string]any{"character_id": winner.pilot.character, "attempt": 1}, &repeated, http.StatusOK)
	if repeated != winner.result {
		t.Fatalf("same player retry did not return the original decision: %+v", repeated)
	}
	for _, link := range []struct {
		base       *wire.Welcome
		endpoint   *gns.Endpoint
		connection netcode.Connection
	}{
		{welcome, transport, connection},
		{guest, guestTransport, guestConnection},
	} {
		frame := waitForDungeonReset(t, ctx, link.endpoint, link.base)
		reportObservedSnapshot(t, link.endpoint, link.connection, frame)
	}
	awaitRecovery(t, ctx, func() bool {
		fixture.call(t, http.MethodPut, base+"/dungeon-retry", winner.pilot.session.AccessToken,
			map[string]any{"character_id": winner.pilot.character, "attempt": 1}, &repeated, http.StatusOK)
		return repeated.State == "applied"
	})
	if repeated.ID != winner.result.ID || repeated.Cost != winner.result.Cost || repeated.Attempt != winner.result.Attempt {
		t.Fatalf("observing the restart settled a different decision: %+v", repeated)
	}
	for _, pilot := range []dungeonRewardPilot{a, b} {
		var status game.ExplorationStatus
		fixture.call(t, http.MethodGet, base+"/exploration?character_id="+pilot.character, pilot.session.AccessToken, nil, &status, http.StatusOK)
		if status.DungeonRun == nil || status.DungeonRun.Attempt != 2 || status.Dungeon != nil || status.DungeonRun.Retry != nil {
			t.Fatalf("restarted room exposes a wrong attempt or reward: %+v", status)
		}
	}
	for _, result := range []outcome{winner, loser} {
		bag, err := fixture.store.Inventory(ctx, result.pilot.session.ID, result.pilot.character)
		var expected int64
		if result.code != http.StatusOK {
			expected = 1
		}
		if err != nil || itemQuantity(bag.Items, "retry-stone") != expected {
			t.Fatalf("paid retry inventory disagrees with its receipt: %+v (%v)", bag.Items, err)
		}
	}
}

func TestPostgresDungeonWaitsForAllocatedTeammate(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	early, late := stageDungeonRetryPilot(t, fixture), fixture.createPilot(t)
	first, second := matchDungeonRetryPilots(t, fixture, early, late)
	if first.Room.ID != second.Room.ID || first.Room.Capacity != 2 {
		t.Fatalf("expected two assigned places in one challenge: %+v, %+v", first.Room, second.Room)
	}
	client := testSockets(t)
	transport, _, welcome := joinCampaignFixture(t, ctx, client, first, nil)
	until := welcome.Baseline.Tick + uint64(4*welcome.GetTicksPerSecond())
	waitForUDP(t, ctx, transport, func(e netcode.TransportEvent) bool { return e.Kind == netcode.Message }, func(packet *wire.Packet) bool {
		frame := packet.GetSnapshot()
		if frame == nil {
			return false
		}
		actor := controlledFixtureActor(frame)
		if actor == nil || combat.ReadView(netcode.ActorState{Data: actor.Data}).GetHealth() != 1 || actor.MoveUnitsPerTick != 0 {
			t.Fatal("the early player was exposed to combat while their teammate was loading")
		}
		for _, actor := range frame.Actors {
			if actor.Id >= uint32(ArenaNPC) {
				t.Fatal("the dungeon spawned an enemy before the matched group was ready")
			}
		}
		return frame.Tick >= until
	})
	guest, connection, _ := joinCampaignFixture(t, ctx, client, second, nil)
	defeatDungeonWarden(t, ctx, guest, connection)
}

func TestPostgresDungeonRetryRefundsAfterHostDiesBeforeObservation(t *testing.T) {
	dsn, dll := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL")
	if dsn == "" || dll == "" {
		t.Skip("requires PostgreSQL and the combined C++ and GNS bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	pilot := stageDungeonRetryPilot(t, fixture)
	var entry struct{ Grant admission.Grant }
	fixture.call(t, http.MethodPost, "/v1/activities/trial-retry/enter", pilot.session.AccessToken,
		map[string]string{"play": "solo"}, &entry, http.StatusOK)
	grant := entry.Grant
	if grant.Room.Capacity != 1 {
		t.Fatalf("solo run did not use its selected roster: %+v", grant.Room)
	}
	transport, _, welcome := joinCampaignFixture(t, ctx, testSockets(t), grant, nil)
	base := "/v1/rooms/" + grant.Room.ID
	waitForDungeonRetryOffer(t, fixture, base, pilot)
	var receipt game.DungeonRetryReceipt
	fixture.call(t, http.MethodPut, base+"/dungeon-retry", pilot.session.AccessToken,
		map[string]any{"character_id": pilot.character, "attempt": 1}, &receipt, http.StatusOK)
	waitForDungeonReset(t, ctx, transport, welcome)
	var state string
	readState := func() {
		t.Helper()
		if err := fixture.store.DB().QueryRowContext(ctx, `SELECT state FROM dungeon_retries WHERE decision_id=$1`, receipt.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
	}
	readState()
	bag, err := fixture.store.Inventory(ctx, pilot.session.ID, pilot.character)
	if receipt.State != "pending" || state != "pending" || err != nil || itemQuantity(bag.Items, "retry-stone") != 0 {
		t.Fatalf("expected a committed charge awaiting observation, got %s, %s, %+v (%v)", receipt.State, state, bag.Items, err)
	}
	if err := fixture.host.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = fixture.host.Wait()
	startProductionRecoveryHost(t, ctx, fixture.binary, fixture.config, fixture.work, rand.Text())
	awaitRecovery(t, ctx, func() bool {
		readState()
		return state == "refunded"
	})
	bag, err = fixture.store.Inventory(ctx, pilot.session.ID, pilot.character)
	if err != nil || itemQuantity(bag.Items, "retry-stone") != 1 {
		t.Fatalf("replacement host did not restore the paid item exactly once: %+v (%v)", bag.Items, err)
	}
}

func matchDungeonRetryPilots(t *testing.T, fixture dungeonRewardFixture, first, second dungeonRewardPilot) (admission.Grant, admission.Grant) {
	t.Helper()
	for _, pilot := range []dungeonRewardPilot{first, second} {
		fixture.call(t, http.MethodPost, "/v1/activities/trial-retry/enter", pilot.session.AccessToken,
			map[string]string{"play": "multiplayer"}, nil, http.StatusOK)
	}
	ticket := func(pilot dungeonRewardPilot) admission.Grant {
		t.Helper()
		var match matchmaking.Status
		awaitRecovery(t, fixture.ctx, func() bool {
			fixture.call(t, http.MethodGet, "/v1/matchmaking/current", pilot.session.AccessToken, nil, &match, http.StatusOK)
			return match.Grant != nil
		})
		return *match.Grant
	}
	return ticket(first), ticket(second)
}

func waitForDungeonRetryOffer(t *testing.T, fixture dungeonRewardFixture, base string, pilot dungeonRewardPilot) {
	t.Helper()
	awaitRecovery(t, fixture.ctx, func() bool {
		var status game.ExplorationStatus
		fixture.call(t, http.MethodGet, base+"/exploration?character_id="+pilot.character, pilot.session.AccessToken, nil, &status, http.StatusOK)
		return status.DungeonRun != nil && status.DungeonRun.Phase == combat.DungeonFailed && status.DungeonRun.Retry != nil
	})
}

func waitForDungeonReset(t *testing.T, ctx context.Context, endpoint *gns.Endpoint, welcome *wire.Welcome) *wire.Snapshot {
	t.Helper()
	before := controlledFixtureActor(welcome.Baseline)
	if before == nil {
		t.Fatal("missing initial fighter in production baseline")
	}
	return waitForUDP(t, ctx, endpoint, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool {
			frame := packet.GetSnapshot()
			after := controlledFixtureActor(frame)
			return after != nil && frame.Epoch == welcome.Baseline.Epoch &&
				after.Id != before.Id && after.X == before.X && after.Z == before.Z
		}).GetSnapshot()
}

func TestPostgresGodotConfirmsDungeonRetry(t *testing.T) {
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("requires PostgreSQL, GNS and the Godot .NET executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	fixture := startDungeonRewardFixture(t, ctx, dsn, dll)
	pilot := stageDungeonRetryPilot(t, fixture)
	fixture.call(t, http.MethodDelete, "/v1/sessions/current", pilot.session.AccessToken, nil, nil, http.StatusNoContent)
	if output, err := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, fixture.work).CombinedOutput(); err != nil {
		t.Fatalf("prepare the Godot dungeon retry: %v\n%s", err, output)
	}
	script, err := filepath.Abs("testdata/godot-dungeon-retry.gd")
	if err != nil {
		t.Fatal(err)
	}
	run := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(fixture.work, "scene"), "--max-fps", "90", "--script", script)
	run.Env = append(os.Environ(), "ASTRA_RETRY_ORIGIN="+fixture.origin, "ASTRA_RETRY_USERNAME="+pilot.username, "ASTRA_RETRY_PASSWORD="+pilot.password)
	output, err := run.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "DUNGEON_RETRY_GODOT_PASS") {
		t.Fatalf("Godot did not present and confirm a single item spend: %v\n%s", err, output)
	}
	bag, err := fixture.store.Inventory(ctx, pilot.session.ID, pilot.character)
	if err != nil || itemQuantity(bag.Items, "retry-stone") != 0 {
		t.Fatalf("expected exactly one consumed retry stone: %+v (%v)", bag.Items, err)
	}
}
