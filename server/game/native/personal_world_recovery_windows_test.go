//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"database/sql"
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
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresPersonalWorldRalliesEightPlayersAcrossSignedProductionHosts(t *testing.T) {
	testPostgresPersonalWorldRally(t, 0, false)
}

func TestPostgresPersonalWorldRalliesConfiguredTwelvePlayers(t *testing.T) {
	testPostgresPersonalWorldRally(t, 12, false)
}

func TestPostgresPersonalExpeditionResumesEightOriginalSeatsAcrossSignedHosts(t *testing.T) {
	testPostgresPersonalWorldRally(t, 0, true)
}

func testPostgresPersonalWorldRally(t *testing.T, configuredCapacity int, resumeAuthority bool) {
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
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, configuredCapacity, resumeAuthority)
	sourceID, survivorID := rand.Text(), rand.Text()
	origin, source := startProductionRecoveryHost(t, ctx, binary, config, work, sourceID)
	front, pointAt := personalRecoveryProxy(t, origin)
	players := make([]personalRecoveryPlayer, capacity)
	for i := range players {
		players[i] = createPersonalRecoveryPlayer(t, ctx, store, origin)
	}
	fixture := struct {
		Origin, Source, Survivor string
		Players                  []personalRecoveryPlayer
		Outsider                 personalRecoveryPlayer
		ResumeAuthority          bool
	}{front, sourceID, survivorID, players, createPersonalRecoveryPlayer(t, ctx, store, origin), resumeAuthority}
	client := startProductionManagedClient(t, ctx, managed, "personal-world-recovery", fixture)
	fields := 3
	if resumeAuthority {
		fields++
	}
	before := client.readFields("PERSONAL_WORLD_BEFORE_CRASH", fields)
	assertPersonalRecoveryCommit(t, ctx, store, before[0], before[1], capacity)

	replacementHTTP, _ := startProductionRecoveryHost(t, ctx, binary, config, work, survivorID)
	if resumeAuthority {
		waitForPersonalCheckpoint(t, ctx, store, before[1], before[3])
	}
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
	if before[0] != after[0] || before[1] != after[1] || before[2] != after[3] ||
		(before[1] == after[2]) != resumeAuthority || (before[2] == after[4]) != resumeAuthority {
		t.Fatalf("unexpected world or authority after recovery: %v -> %v", before, after)
	}
	assertPersonalRecoveryCommit(t, ctx, store, before[0], before[1], capacity)
	if resumeAuthority {
		var ordinaryDrops int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM exploration_drops
			WHERE room_id = $1 AND world_id = $2 AND character_id = $3 AND expires_at IS NOT NULL`,
			before[1], before[0], players[0].Character).Scan(&ordinaryDrops); err != nil || ordinaryDrops != 1 {
			t.Fatalf("the continued ordinary fight did not produce one timed drop: drops=%d %v", ordinaryDrops, err)
		}
	}
	var settledNewSeats int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(DISTINCT s.character_id) FROM hosted_seats s
		JOIN hosted_rooms r ON r.id = s.room_id WHERE r.id = $1 AND r.host_id = $2`, after[2], survivorID).Scan(&settledNewSeats); err != nil ||
		settledNewSeats != capacity-1 {
		t.Fatalf("expected one replacement seat per remaining member after explicit leave, got %d: %v", settledNewSeats, err)
	}
	t.Logf("%d managed GNS players recovered in %s, original room and epoch preserved: %v", capacity, rallied.Round(time.Millisecond), resumeAuthority)
}

func TestPostgresGodotAutomaticallyReentersPersonalWorldAfterHostExit(t *testing.T) {
	testPostgresGodotPersonalWorldAfterHostExit(t, false)
}

func TestPostgresGodotAutomaticallyResumesOriginalExpeditionAfterHostExit(t *testing.T) {
	testPostgresGodotPersonalWorldAfterHostExit(t, true)
}

func testPostgresGodotPersonalWorldAfterHostExit(t *testing.T, resumeAuthority bool) {
	t.Helper()
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("run with disposable PostgreSQL, GNS/C++ and ASTRA_TEST_GODOT_EXE")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 105*time.Second)
	defer cancel()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 0, resumeAuthority)
	origin, source := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	front, pointAt := personalRecoveryProxy(t, origin)
	player := personalRecoveryPlayer{Username: strings.ToLower(rand.Text()), Password: rand.Text()}
	var account backend.Account
	status, err := nativeRecoveryHTTP(ctx, origin+"/v1/accounts", "", map[string]string{
		"username": player.Username, "password": player.Password, "display_name": "Rally Explorer",
	}, &account)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("register recovery player: HTTP %d, %v", status, err)
	}
	roster, err := store.Characters(ctx, account.ID)
	if err != nil || len(roster) != 1 {
		t.Fatalf("load recovery protagonist: %+v, %v", roster, err)
	}
	player.Character = roster[0].ID
	if err := store.SaveCharacter(ctx, account.ID, player.Character, roster[0].Revision, []byte(personalRecoveryCharacterSave)); err != nil {
		t.Fatal(err)
	}
	finishNativeFixtureTutorial(t, ctx, store, account.ID)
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
	client.Env = append(os.Environ(), "ASTRA_RALLY_ORIGIN="+front, "ASTRA_RALLY_USERNAME="+player.Username,
		"ASTRA_RALLY_PASSWORD="+player.Password, "ASTRA_RALLY_READY="+ready)
	if resumeAuthority {
		client.Env = append(client.Env, "ASTRA_RALLY_SAME_ROOM=1")
	}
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
	var originalRoom string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM hosted_rooms WHERE world_id = $1 AND parent_room_id IS NULL`, world).Scan(&originalRoom); err != nil {
		t.Fatal(err)
	}
	survivorID := rand.Text()
	replacementHTTP, _ := startProductionRecoveryHost(t, ctx, binary, config, work, survivorID)
	if resumeAuthority {
		waitForPersonalCheckpoint(t, ctx, store, originalRoom, "0")
	}
	crashed := time.Now()
	if err := source.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = source.Wait()
	pointAt(replacementHTTP)
	if err := client.Wait(); err != nil {
		t.Fatalf("Godot did not return to the personal world: %v", err)
	}
	var currentRoom string
	err = store.DB().QueryRowContext(ctx, `SELECT r.id FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id
		WHERE s.character_id = $1 AND r.world_id = $2 AND r.host_id = $3`, player.Character, world, survivorID).Scan(&currentRoom)
	if err != nil || (currentRoom == originalRoom) != resumeAuthority {
		t.Fatalf("the recovered scene used an unexpected room on the survivor: room=%q %v", currentRoom, err)
	}
	t.Logf("Godot displayed the recovered world without manual input in %s", time.Since(crashed).Round(time.Millisecond))
}

func waitForPersonalCheckpoint(t *testing.T, ctx context.Context, store *backend.Store, room, throughTick string) {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for wait.Err() == nil {
		var ready bool
		err := store.DB().QueryRowContext(wait, `SELECT EXISTS (
			SELECT 1 FROM hosted_room_checkpoints cp JOIN hosted_rooms r ON r.id = cp.room_id
			JOIN world_states w ON w.id = r.world_id WHERE r.id = $1 AND cp.tick >= $2::numeric
			AND cp.tick >= r.checkpoint_min_tick AND cp.world_revision = w.revision
			AND cp.recover_until > clock_timestamp())`, room, throughTick).Scan(&ready)
		if err != nil && wait.Err() == nil {
			t.Fatal(err)
		}
		if ready {
			return
		}
		select {
		case <-wait.Done():
		case <-time.After(40 * time.Millisecond):
		}
	}
	t.Fatalf("no recoverable checkpoint for room %s at or beyond tick %s", room, throughTick)
}

func preparePersonalRecoveryHost(t *testing.T, ctx context.Context, dsn, dll string, configuredCapacity int, resumeAuthority bool) (*backend.Store, string, string, string) {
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
		"gameplay": map[string]any{"enabled_modes": []string{"expedition"}, "expedition_recovery": resumeAuthority},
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

type personalRecoveryPlayer struct{ Username, Password, Character string }

const personalRecoveryCharacterSave = `{"level":1,"positions":{"expedition":{"x":0,"z":0}},"attributes":{"max_health":5000,"move_units_per_tick":24,"attack_damage":10,"attack_range":1400}}`

func createPersonalRecoveryPlayer(t *testing.T, ctx context.Context, store *backend.Store, origin string) personalRecoveryPlayer {
	t.Helper()
	player := personalRecoveryPlayer{Username: strings.ToLower(rand.Text()), Password: rand.Text()}
	character := registerFixtureCampaignPlayer(t, ctx, store, origin, player.Username, player.Password, "Rally Explorer", []byte(personalRecoveryCharacterSave))
	player.Character = character.ID
	return player
}

func registerFixtureCampaignPlayer(t *testing.T, ctx context.Context, store *backend.Store, origin, username, password, name string,
	save json.RawMessage) backend.Character {
	t.Helper()
	var account backend.Account
	status, err := nativeRecoveryHTTP(ctx, origin+"/v1/accounts", "", map[string]string{
		"username": username, "password": password, "display_name": name,
	}, &account)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("register fixture player: HTTP %d, %v", status, err)
	}
	roster, err := store.Characters(ctx, account.ID)
	if err != nil || len(roster) != 1 {
		t.Fatalf("find fixture protagonist: %+v, %v", roster, err)
	}
	character := roster[0]
	if len(save) != 0 {
		if err := store.SaveCharacter(ctx, account.ID, character.ID, character.Revision, save); err != nil {
			t.Fatal(err)
		}
		character.Save.Data = save
		character.Revision++
	}
	finishNativeFixtureTutorial(t, ctx, store, account.ID)
	return character
}

func finishNativeFixtureTutorial(t *testing.T, ctx context.Context, store *backend.Store, account string) {
	t.Helper()
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(ctx, `UPDATE player_quests SET step_key='waypoint',completed=TRUE,entered=FALSE,playing=FALSE
			WHERE account_id=$1 AND quest_key='first-steps'`, account); err != nil {
			return struct{}{}, err
		}
		var world string
		if err := tx.QueryRowContext(ctx, `UPDATE player_main_quest_runs SET ended_at=GREATEST(started_at,$2)
			WHERE account_id=$1 AND quest_key='first-steps' AND ended_at IS NULL RETURNING world_id`, account, time.Now().UTC()).Scan(&world); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, admission.SetVisitsSuspendedTx(ctx, tx, world, account, false)
	}); err != nil {
		t.Fatal(err)
	}
}

func giveFixtureVisitAccess(t *testing.T, ctx context.Context, store *backend.Store, experience int64, accounts ...string) {
	t.Helper()
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET player_experience=GREATEST(player_experience,$1)
			WHERE account_id=ANY($2::varchar[])`, experience, accounts); err != nil {
			return struct{}{}, err
		}
		for _, account := range accounts {
			if err := worlds.UnlockOwnerVisitsTx(ctx, tx, account); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func fixtureCampaignCredentials(t *testing.T, ctx context.Context, store *backend.Store, origin string, names ...string) []byte {
	t.Helper()
	players := make([]map[string]string, 0, len(names))
	for _, name := range names {
		username, password := strings.ToLower(rand.Text()), rand.Text()
		character := registerFixtureCampaignPlayer(t, ctx, store, origin, username, password, name, nil)
		players = append(players, map[string]string{"username": username, "password": password, "character": character.ID, "name": name})
	}
	encoded, err := json.Marshal(players)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func assertPersonalRecoveryCommit(t *testing.T, ctx context.Context, store *backend.Store, world, room string, wantAwards int) {
	t.Helper()
	var receipts, activations, drops, awards, ledger int
	err := store.DB().QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM exploration_encounter_completions WHERE world_id = $1 AND source_room_id = $2 AND encounter_key = 'rally-warden'),
		(SELECT count(*) FROM expedition_object_actions WHERE world_id = $1 AND object_key = 'survey-beacon'),
		(SELECT count(*) FROM exploration_drops WHERE world_id=$1 AND room_id=$2 AND guard_actor=2147483648),
		(SELECT count(*) FROM exploration_encounter_awards WHERE world_id=$1 AND encounter_key='rally-warden'),
		(SELECT count(*) FROM exploration_encounter_awards r JOIN asset_ledger l ON l.receipt_id=r.id AND l.character_id=r.character_id
			AND l.source='encounter' AND l.item_delta=(r.delivery#>>'{items,0,quantity}')::bigint
			WHERE r.world_id=$1 AND r.encounter_key='rally-warden')`, world, room).
		Scan(&receipts, &activations, &drops, &awards, &ledger)
	if err != nil || receipts != 1 || activations != 1 || drops != 0 || awards != wantAwards || ledger != wantAwards {
		t.Fatalf("unexpected committed world results: encounters=%d activations=%d drops=%d awards=%d ledger=%d: %v",
			receipts, activations, drops, awards, ledger, err)
	}
}

const personalRecoveryMap = `{
  "format_version": 1,
  "maps": [{
    "key":"expedition", "name":"Rally camp", "capacity":8,
    "bounds":{"min":{"x":-8000,"z":-8000},"max":{"x":8000,"z":8000}},
    "camp":{"x":0,"z":0}, "guards":[{"x":500,"z":0},{"x":1050,"z":0}], "detection_range":100,
    "world_objects":[{"key":"survey-beacon","name":"Survey beacon","position":{"x":0,"z":0},"radius":3000}],
    "collection_nodes":[{"key":"rally-supply","name":"Rally supplies","kind":"chest","position":{"x":0,"z":-2000},"radius":500,
      "reward":{"item":"rally-supply","quantity":1}}],
    "critical_encounters":[{"key":"rally-warden","guard":1}],
    "drop":{"item":"rally-mark","quantity":1}
  }]
}`
