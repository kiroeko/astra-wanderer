//go:build windows && amd64

package native

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/progression"
)

func TestPostgresPersonalWorldSharedDoorAndResourceRefresh(t *testing.T) {
	dsn, dll, managed := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dsn == "" || dll == "" || managed == "" {
		t.Skip("run the disposable PostgreSQL fixture with --client and the GNS/C++ bridge")
	}
	ctx, stop := context.WithTimeout(t.Context(), 55*time.Second)
	defer stop()
	store, work, binary, config := preparePersonalRecoveryHost(t, ctx, dsn, dll, 2, false)
	if err := os.WriteFile(filepath.Join(work, "expedition.json"), []byte(puzzleMap), 0600); err != nil {
		t.Fatal(err)
	}
	origin, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	owner := personalRecoveryPlayer{Username: strings.ToLower(rand.Text()), Password: rand.Text()}
	character := registerFixtureCampaignPlayer(t, ctx, store, origin, owner.Username, owner.Password, "World owner",
		[]byte(`{"level":1,"positions":{"expedition":{"x":0,"z":0}},"attributes":{"max_health":5000,"move_units_per_tick":24,"attack_damage":1000,"attack_range":1400}}`))
	owner.Character = character.ID
	guest := createPersonalRecoveryPlayer(t, ctx, store, origin)
	var guestAccount string
	if err := store.DB().QueryRowContext(ctx, "SELECT account_id FROM characters WHERE id=$1", guest.Character).Scan(&guestAccount); err != nil {
		t.Fatal(err)
	}
	giveFixtureVisitAccess(t, ctx, store, progression.DefaultRules().ExperienceThresholds[4], character.AccountID, guestAccount)
	fixture := struct {
		Origin       string
		Owner, Guest personalRecoveryPlayer
	}{origin, owner, guest}
	client := startProductionManagedClient(t, ctx, managed, "personal-puzzle", fixture)
	client.readFields("PERSONAL_PUZZLE_PASS", 0)
	client.finish()
}

const puzzleMap = `{
  "format_version": 1,
  "maps": [{
    "key": "expedition", "name": "Puzzle", "capacity": 2,
    "record_grid": {"cell_size": 1000, "radius": 1},
    "bounds": {"min": {"x": -2000, "z": -2000}, "max": {"x": 8000, "z": 2000}},
    "camp": {"x": 0, "z": 0},
    "guards": [{"x": 2150, "z": 0}], "guard_spawn_keys": ["scout"], "ordinary_guard_respawn_seconds": 6, "detection_range": 100,
    "blockers": [{"min": {"x": 1150, "z": -260}, "max": {"x": 1390, "z": -220}}],
    "world_objects": [{"key": "gate-switch", "name": "Gate switch", "position": {"x": 1100, "z": 0}, "radius": 450, "reset_group":"gate",
      "opens_door": {"min": {"x": 1300, "z": -300}, "max": {"x": 1320, "z": 1100}}}],
    "collection_nodes": [
      {"key": "gate-chest", "name": "Gate chest", "position": {"x": 1750, "z": 450}, "kind": "chest",
        "radius": 700, "requires_mechanism": "gate-switch", "reward": {"item": "puzzle-token", "quantity": 1}},
      {"key": "wall-chest", "name": "Wall chest", "position": {"x": 1250, "z": -400}, "kind": "chest",
        "radius": 500, "reward": {"item": "wall-token", "quantity": 1}},
      {"key": "mint", "name": "Mint", "position": {"x": 1750, "z": 500}, "kind": "gather",
        "radius": 700, "respawn_seconds": 60, "reward": {"item": "mint", "quantity": 1}}
    ]
  }]
}`
