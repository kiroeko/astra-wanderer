//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresPersonalWorldRalliesEightPlayersAcrossSignedProductionHosts(t *testing.T) {
	testPostgresPersonalWorldRally(t, 0)
}

func TestPostgresPersonalWorldRalliesConfiguredTwelvePlayers(t *testing.T) {
	testPostgresPersonalWorldRally(t, 12)
}

func testPostgresPersonalWorldRally(t *testing.T, configuredCapacity int) {
	t.Helper()
	dsn, dll, managed := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dsn == "" || dll == "" || managed == "" {
		t.Skip("run the disposable PostgreSQL fixture with --client and the GNS/C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	capacity := configuredCapacity
	if capacity == 0 {
		capacity = 8
	}
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, configuredCapacity)
	sourceID, survivorID := rand.Text(), rand.Text()
	origin, source := startProductionRecoveryHost(t, ctx, binary, config, work, sourceID)
	front, pointAt := personalRecoveryProxy(t, origin)
	players := make([]personalRecoveryPlayer, capacity)
	for i := range players {
		players[i] = createPersonalRecoveryPlayer(t, ctx, store)
	}
	fixture := struct {
		Origin, Source, Survivor string
		Players                  []personalRecoveryPlayer
		Outsider                 personalRecoveryPlayer
	}{front, sourceID, survivorID, players, createPersonalRecoveryPlayer(t, ctx, store)}
	client := startProductionManagedClient(t, ctx, managed, "personal-world-recovery", fixture)
	before := client.readFields("PERSONAL_WORLD_BEFORE_CRASH", 3)
	assertPersonalRecoveryCommit(t, ctx, store, before[0], before[1], capacity, 1)

	replacementHTTP, _ := startProductionRecoveryHost(t, ctx, binary, config, work, survivorID)
	crashed := time.Now()
	if err := source.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = source.Wait()
	pointAt(replacementHTTP)
	client.write("RECOVER")
	client.readFields("PERSONAL_WORLD_RALLIED", 0)
	rallied := time.Since(crashed)
	after := client.readFields("PERSONAL_WORLD_PASS", 5)
	client.finish()
	if before[0] != after[0] || before[1] != after[1] || before[2] != after[3] || before[1] == after[2] || before[2] == after[4] {
		t.Fatalf("unexpected world or authority after recovery: %v -> %v", before, after)
	}
	assertPersonalRecoveryCommit(t, ctx, store, before[0], before[1], capacity, capacity)
	var settledNewSeats int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(DISTINCT character_id) FROM hosted_seats WHERE room_id = $1`, after[2]).Scan(&settledNewSeats); err != nil ||
		settledNewSeats != capacity-1 {
		t.Fatalf("expected one replacement seat per remaining member after explicit leave, got %d: %v", settledNewSeats, err)
	}
	t.Logf("%d managed GNS players recovered one persistent world with a new room and epoch in %s", capacity, rallied.Round(time.Millisecond))
}

func TestPostgresGodotAutomaticallyReentersPersonalWorldAfterHostExit(t *testing.T) {
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("run with disposable PostgreSQL, GNS/C++ and ASTRA_TEST_GODOT_EXE")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 105*time.Second)
	defer cancel()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0)
	origin, source := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	front, pointAt := personalRecoveryProxy(t, origin)
	player := createPersonalRecoveryPlayer(t, ctx, store)
	if output, err := exec.CommandContext(ctx, "python", "-B", "../../scripts/prepare_godot_fixture.py", godot, work).CombinedOutput(); err != nil {
		t.Fatalf("prepare Godot exploration scene: %v\n%s", err, output)
	}

	logPath, ready := filepath.Join(work, "godot.log"), filepath.Join(work, "world-ready")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("testdata/godot-personal-recovery.gd")
	if err != nil {
		log.Close()
		t.Fatal(err)
	}
	client := exec.CommandContext(ctx, godot, "--headless", "--path", filepath.Join(work, "scene"), "--script", script)
	client.Env = append(os.Environ(), "ASTRA_RALLY_ORIGIN="+front, "ASTRA_RALLY_EMAIL="+player.Email,
		"ASTRA_RALLY_PASSWORD="+player.Password, "ASTRA_RALLY_READY="+ready)
	client.Stdout, client.Stderr = log, log
	err = client.Start()
	_ = log.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if client.ProcessState == nil {
			_ = client.Process.Kill()
			_ = client.Wait()
		}
		if t.Failed() {
			output, _ := os.ReadFile(logPath)
			t.Logf("Godot personal world: %s", output)
		}
	})
	readyCtx, readyDone := context.WithTimeout(ctx, 16*time.Second)
	defer readyDone()
	awaitRecovery(t, readyCtx, func() bool {
		_, err := os.Stat(ready)
		return err == nil
	})
	var world string
	if err := store.DB().QueryRowContext(ctx, `SELECT world_id FROM expedition_object_actions WHERE character_id = $1`, player.Character).Scan(&world); err != nil {
		t.Fatal(err)
	}
	survivorID := rand.Text()
	replacementHTTP, _ := startProductionRecoveryHost(t, ctx, binary, config, work, survivorID)
	crashed := time.Now()
	if err := source.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = source.Wait()
	pointAt(replacementHTTP)
	if err := client.Wait(); err != nil {
		t.Fatalf("Godot did not return to the personal world: %v", err)
	}
	var seats int
	err = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id
		WHERE s.character_id = $1 AND r.world_id = $2 AND r.host_id = $3`, player.Character, world, survivorID).Scan(&seats)
	if err != nil || seats != 1 {
		t.Fatalf("the recovered scene did not admit the same world and character on the survivor: seats=%d %v", seats, err)
	}
	t.Logf("Godot displayed the recovered world without manual input in %s", time.Since(crashed).Round(time.Millisecond))
}

func preparePersonalRecoveryHost(t *testing.T, ctx context.Context, dsn, dll string, configuredCapacity int) (*backend.Store, string, string, string) {
	t.Helper()
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := game.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	mapFile, certFile := filepath.Join(work, "expedition.json"), filepath.Join(work, "ca.pem")
	if err := os.WriteFile(mapFile, []byte(personalRecoveryMap), 0600); err != nil {
		t.Fatal(err)
	}
	if err := backend.GenerateUDPAuthority(certFile); err != nil {
		t.Fatal(err)
	}
	settings := map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "udp_ca": certFile, "exploration_config": mapFile,
			"effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"enabled_modes": []string{"expedition"}},
	}
	if configuredCapacity != 0 {
		settings["modes"] = map[string]any{"expedition": map[string]int{"max_players": configuredCapacity}}
	}
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(work, "settings.json")
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	return store, work, buildProductionRecoveryHost(t, ctx, work), config
}

func personalRecoveryProxy(t *testing.T, origin string) (string, func(string)) {
	t.Helper()
	var upstream atomic.Pointer[httputil.ReverseProxy]
	pointAt := func(origin string) {
		parsed, err := url.Parse(origin)
		if err != nil {
			t.Fatal(err)
		}
		upstream.Store(httputil.NewSingleHostReverseProxy(parsed))
	}
	pointAt(origin)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.Load().ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return front.URL, pointAt
}

type personalRecoveryPlayer struct{ Email, Password, Character string }

func createPersonalRecoveryPlayer(t *testing.T, ctx context.Context, store *backend.Store) personalRecoveryPlayer {
	t.Helper()
	player := personalRecoveryPlayer{Email: strings.ToLower(rand.Text()) + "@example.test", Password: rand.Text()}
	account, err := store.CreateAccount(ctx, player.Email, "Rally Explorer", player.Password, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	data := json.RawMessage(`{"level":1,"positions":{"expedition":{"x":0,"z":0}},"attributes":{"max_health":5000,"move_units_per_tick":24,"attack_damage":4,"attack_range":1400}}`)
	character, err := store.CreateCharacter(ctx, account.ID, "Rally Explorer", "vanguard", data)
	if err != nil {
		t.Fatal(err)
	}
	player.Character = character.ID
	return player
}

func assertPersonalRecoveryCommit(t *testing.T, ctx context.Context, store *backend.Store, world, room string, wantDrops, wantPaid int) {
	t.Helper()
	var receipts, activations, drops, paid, ledger int
	err := store.DB().QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM exploration_encounter_completions WHERE world_id = $1 AND source_room_id = $2 AND encounter_key = 'rally-warden'),
		(SELECT count(*) FROM expedition_object_actions WHERE world_id = $1 AND object_key = 'survey-beacon'),
		count(*), count(*) FILTER (WHERE d.claimed_at IS NOT NULL),
		(SELECT count(*) FROM asset_ledger WHERE character_id IN (SELECT character_id FROM exploration_drops WHERE world_id = $1) AND source = 'loot')
		FROM exploration_drops d WHERE d.world_id = $1 AND d.room_id = $2`, world, room).Scan(&receipts, &activations, &drops, &paid, &ledger)
	if err != nil || receipts != 1 || activations != 1 || drops != wantDrops || paid != wantPaid || ledger != wantPaid {
		t.Fatalf("unexpected committed world results: encounters=%d activations=%d drops=%d paid=%d ledger=%d: %v",
			receipts, activations, drops, paid, ledger, err)
	}
}

const personalRecoveryMap = `{
  "format_version": 1,
  "maps": [{
    "key":"expedition", "name":"Rally camp", "capacity":8,
    "bounds":{"min":{"x":-8000,"z":-8000},"max":{"x":8000,"z":8000}},
    "camp":{"x":0,"z":0}, "guards":[{"x":500,"z":0},{"x":1050,"z":0}], "detection_range":100,
    "world_objects":[{"key":"survey-beacon","name":"Survey beacon","position":{"x":0,"z":0},"radius":3000}],
    "critical_encounters":[{"key":"rally-warden","guard":1}],
    "drop":{"item":"rally-mark","quantity":1,"experience":100}
  }]
}`
