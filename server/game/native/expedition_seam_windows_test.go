//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/equipment"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresExpeditionPursuitAcrossOneRoomSeam(t *testing.T) {
	dsn, dll, managed := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dsn == "" || dll == "" || managed == "" {
		t.Skip("run the disposable PostgreSQL fixture with --client and the GNS/C++ bridge")
	}
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Second)
	defer stop()
	work := t.TempDir()
	store, host, node := startSeamPursuitHost(t, ctx, work, dsn, dll)
	command := exec.CommandContext(ctx, "dotnet", managed, "expedition-seam", host)
	command.Stdin = bytes.NewReader(seamSDKCredentials(t, ctx, store, host))
	output, err := command.CombinedOutput()
	t.Logf("%s", output)
	if err != nil {
		t.Fatalf("native C# seam pursuit: %v", err)
	}
	assertSeamPursuitPersistence(t, ctx, store, node, output)
}

func seamSDKCredentials(t *testing.T, ctx context.Context, store *backend.Store, host string) []byte {
	t.Helper()
	players := make([]map[string]string, 0, 2)
	for i, name := range []string{"Seam explorer 1", "Seam explorer 2"} {
		username, password := strings.ToLower(rand.Text()), rand.Text()
		character := registerFixtureCampaignPlayer(t, ctx, store, host, username, password, name, nil)
		if i == 1 {
			var err error
			character, err = store.CreateCharacter(ctx, character.AccountID, name+" fighter", "seam-bravo", json.RawMessage(`{
				"level":1,"positions":{"expedition":{"x":7350,"z":80}},
				"attributes":{"max_health":5000,"move_units_per_tick":22,"attack_damage":6,"attack_range":1800}}`))
			if err != nil {
				t.Fatal(err)
			}
		}
		players = append(players, map[string]string{"username": username, "password": password, "character": character.ID})
	}
	raw, err := json.Marshal(players)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPostgresGodotExpeditionPursuitAcrossOneRoomSeam(t *testing.T) {
	dsn, dll, godot := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_TEST_GODOT_EXE")
	if dsn == "" || dll == "" || godot == "" {
		t.Skip("run with disposable PostgreSQL, GNS/C++ and ASTRA_TEST_GODOT_EXE")
	}
	ctx, stop := context.WithTimeout(t.Context(), 105*time.Second)
	defer stop()
	work := t.TempDir()
	store, host, node := startSeamPursuitHost(t, ctx, work, dsn, dll)
	players := fixtureCampaignCredentials(t, ctx, store, host, "Godot explorer A", "Godot explorer B")
	hold, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if _, err := hold.ExecContext(ctx, `LOCK TABLE item_stacks IN SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	barrier := make(chan error, 1)
	go func() {
		verification := requireUnconfirmedPickup(ctx, store, work, node)
		release := hold.Rollback()
		if verification != nil {
			barrier <- verification
		} else {
			barrier <- release
		}
	}()
	command := exec.CommandContext(ctx, "python", "-B", "-u", "../../scripts/godot_expedition_seam.py", godot, host, work)
	command.Stdin = bytes.NewReader(players)
	output, err := command.CombinedOutput()
	t.Logf("%s", output)
	if err != nil {
		t.Fatalf("two Godot exploration scenes: %v", err)
	}
	if err := <-barrier; err != nil {
		t.Fatal(err)
	}
	proof := assertSeamPursuitPersistence(t, ctx, store, node, output)
	var equippedPlayer, otherPlayer int64
	err = store.DB().QueryRowContext(ctx, `SELECT
		COALESCE((SELECT quantity FROM item_stacks WHERE character_id = $1 AND item_key = 'seam-mark'), 0),
		COALESCE((SELECT quantity FROM item_stacks WHERE character_id = $2 AND item_key = 'seam-mark'), 0)`,
		proof[1], proof[2]).Scan(&equippedPlayer, &otherPlayer)
	if err != nil || equippedPlayer != 0 || otherPlayer != 1 {
		t.Fatalf("equipment did not consume only the issuing player's confirmed reward: %d %d, %v", equippedPlayer, otherPlayer, err)
	}
}

func requireUnconfirmedPickup(ctx context.Context, store *backend.Store, work, node string) error {
	timer := time.NewTicker(25 * time.Millisecond)
	defer timer.Stop()
	for {
		_, err := os.Stat(filepath.Join(work, "backpack-checked-a"))
		if err == nil {
			var waiting bool
			var available, claimed int
			err = store.DB().QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_locks WHERE relation = 'item_stacks'::regclass
				AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
				AND mode = 'RowExclusiveLock' AND NOT granted),
				count(*) FILTER (WHERE d.claimed_at IS NULL), count(*) FILTER (WHERE d.claimed_at IS NOT NULL)
				FROM exploration_drops d JOIN hosted_rooms r ON d.room_id = r.id WHERE r.host_id = $1`,
				node).Scan(&waiting, &available, &claimed)
			if err != nil {
				return err
			}
			if waiting && available == 2 && claimed == 0 {
				return nil
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func startSeamPursuitHost(t *testing.T, ctx context.Context, work, dsn, dll string) (*backend.Store, string, string) {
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

	layout := filepath.Join(work, "seam-layout.json")
	if err := os.WriteFile(layout, []byte(seamPursuitMap), 0600); err != nil {
		t.Fatal(err)
	}
	emblem := game.DefaultGrowthRules().Equipment[0]
	emblem.Key, emblem.Name = "seam-emblem", "试炼徽章"
	emblem.Cost = backend.ItemStack{Key: "seam-mark", Quantity: 1}
	settings, err := json.Marshal(map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{
			"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "exploration_config": layout,
			"effect_journal_directory": filepath.Join(work, "effects"),
		},
		"gameplay": map[string]any{
			"enabled_modes":       []string{"expedition", "forest-chamber"},
			"special_room_modes":  []string{"expedition"},
			"character_templates": json.RawMessage(seamPursuitTemplates), "starting_character": "seam-alpha",
			"growth": map[string]any{"equipment": []equipment.Spec{emblem}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(work, "config.json")
	if err := os.WriteFile(config, settings, 0600); err != nil {
		t.Fatal(err)
	}
	node := rand.Text()
	host, _ := startProductionRecoveryHost(t, ctx, buildProductionRecoveryHost(t, ctx, work), config, work, node)
	return store, host, node
}

func assertSeamPursuitPersistence(t *testing.T, ctx context.Context, store *backend.Store, node string, output []byte) []string {
	t.Helper()
	var proof []string
	for line := range strings.SplitSeq(string(output), "\n") {
		if fields := strings.Fields(line); len(fields) == 4 && fields[0] == "AOI_SEAM_PASS" {
			if proof != nil {
				t.Fatal("the SDK reported more than one scenario")
			}
			proof = fields[1:]
		}
	}
	if len(proof) != 3 || proof[1] == proof[2] {
		t.Fatal("the SDK did not report one room and two distinct characters")
	}

	var rooms, seats, drops, claimed, ledger int
	err := store.DB().QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM hosted_rooms WHERE host_id = $1),
		(SELECT count(*) FROM hosted_seats WHERE room_id = $2 AND character_id IN ($3, $4)),
		count(*),
		count(DISTINCT d.character_id) FILTER (WHERE d.character_id IN ($3, $4) AND d.claimed_at IS NOT NULL
			AND d.position_x >= 8000 AND d.item_key = 'seam-mark' AND d.quantity = 1),
		(SELECT count(*) FROM asset_ledger l JOIN exploration_drops pickup ON pickup.id=l.receipt_id
			JOIN characters fighter ON fighter.id=pickup.character_id
			JOIN player_saves account ON account.account_id=fighter.account_id AND account.protagonist_id=l.character_id
			WHERE pickup.room_id=$2 AND pickup.character_id IN ($3,$4) AND l.source='loot' AND l.item_key='seam-mark' AND l.item_delta=1)
		FROM exploration_drops d WHERE d.room_id = $2`,
		node, proof[0], proof[1], proof[2]).Scan(&rooms, &seats, &drops, &claimed, &ledger)
	if err != nil || rooms != 1 || seats != 2 || drops != 2 || claimed != 2 || ledger != 2 {
		t.Fatalf("expected one original room, two seats and two settled drops, got rooms=%d seats=%d drops=%d claimed=%d ledger=%d: %v",
			rooms, seats, drops, claimed, ledger, err)
	}
	return proof
}

const seamPursuitMap = `{
  "format_version": 1,
  "maps": [
    {
      "key": "expedition", "name": "Seam forest", "capacity": 2,
      "record_grid": {"cell_size": 8000, "radius": 1, "idle_grace_ticks": 60},
      "bounds": {"min": {"x": -10000, "z": -8000}, "max": {"x": 24000, "z": 8000}},
      "camp": {"x": 7400, "z": 0},
      "blockers": [{"min": {"x": 7150, "z": 240}, "max": {"x": 7580, "z": 310}}],
      "guards": [{"x": 8600, "z": 40}], "detection_range": 1100,
      "ranged_skills": {
        "8": {"key": "ordinary-bow", "speed": 24000, "lifetime_ms": 500, "cooldown_ms": 1000, "damage": 24},
        "9": {"key": "charged-bow", "requires_grant": true, "speed": 24000, "lifetime_ms": 500, "held_flight_ms": 6000, "cooldown_ms": 8000, "damage": 55,
          "hold":{"tiers":[{"hold_ms":1000,"cooldown_ms":8000,"power_percent":150}]}},
        "10": {"key": "burst", "requires_grant": true, "speed": 24000, "lifetime_ms": 500, "cooldown_ms": 12000, "damage": 65},
        "12": {"key": "test-bolt", "speed": 6000, "lifetime_ms": 500, "cooldown_ms": 1000, "damage": 6}
      },
      "portals": [
        {"key": "west-marker", "name": "West marker", "position": {"x": -3000, "z": 0},
         "arrival": {"x": 0, "z": 0}, "radius": 250, "destination": "forest-chamber"},
        {"key": "east-marker", "name": "East marker", "position": {"x": 17000, "z": 0},
         "arrival": {"x": 0, "z": 0}, "radius": 250, "destination": "forest-chamber"}
      ],
      "drop": {"item": "seam-mark", "quantity": 1}
    },
    {
      "key": "forest-chamber", "name": "Marker chamber", "parent": "expedition", "capacity": 2,
      "bounds": {"min": {"x": -2200, "z": -2200}, "max": {"x": 2200, "z": 2200}},
      "camp": {"x": 0, "z": 0},
      "guards": [{"x": 1500, "z": 0}], "detection_range": 600,
      "portals": [
        {"key": "return", "name": "Return", "position": {"x": -800, "z": 0},
         "arrival": {"x": 7400, "z": 0}, "radius": 250, "destination": "expedition"}
      ]
    }
  ]
}`

const seamPursuitTemplates = `[
  {"key": "seam-alpha", "name": "First explorer", "projectile_actions": [9],
   "initial": {"level": 1, "positions": {"expedition": {"x": 7400, "z": 0}},
               "attributes": {"max_health": 5000, "move_units_per_tick": 22, "attack_damage": 6, "attack_range": 1800}}},
  {"key": "seam-bravo", "name": "Second explorer",
   "initial": {"level": 1, "positions": {"expedition": {"x": 7350, "z": 80}},
               "attributes": {"max_health": 5000, "move_units_per_tick": 22, "attack_damage": 6, "attack_range": 1800}}}
]`
