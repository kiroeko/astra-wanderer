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
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresExpeditionStreamsDenseMapAcrossHosts(t *testing.T) {
	dsn, dll, managed := os.Getenv("ASTRA_TEST_POSTGRES_DSN"), os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dsn == "" || dll == "" || managed == "" {
		t.Skip("run the disposable PostgreSQL fixture with --client and the GNS/C++ bridge")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	work := t.TempDir()
	maps, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	forest := &maps[0]
	for i := range 1500 {
		x, z := int32(18300+i%50*8), int32(13600+i/50*8)
		forest.Blockers = append(forest.Blockers, exploration.Rect{
			Min: exploration.Point{X: x, Z: z}, Max: exploration.Point{X: x + 2, Z: z + 2}})
	}
	mapFile, err := json.Marshal(struct {
		Version int                  `json:"format_version"`
		Maps    []exploration.Layout `json:"maps"`
	}{1, maps})
	if err != nil || len(mapFile) <= 64<<10 {
		t.Fatalf("expected dense map larger than 64 KiB, got %d bytes: %v", len(mapFile), err)
	}
	layout := filepath.Join(work, "dense-map.json")
	if err := os.WriteFile(layout, mapFile, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"format_version": 1,
		"database":       map[string]string{"dsn": dsn},
		"host": map[string]any{"http": "127.0.0.1:0", "udp": "127.0.0.1:0", "cluster": true,
			"cluster_key": rand.Text() + rand.Text(), "dll": dll, "exploration_config": layout,
			"effect_journal_directory": filepath.Join(work, "effects")},
		"gameplay": map[string]any{"special_room_modes": []string{"expedition"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(work, "settings.json")
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	binary := buildProductionRecoveryHost(t, ctx, work)
	if output, err := exec.CommandContext(ctx, binary, "migrate", "-config", config).CombinedOutput(); err != nil {
		t.Fatalf("temporary database migration: %v\n%s", err, output)
	}
	entry, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	worker, _ := startProductionRecoveryHost(t, ctx, binary, config, work, rand.Text())
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	command := exec.CommandContext(ctx, "dotnet", managed, "exploration", entry, worker, "dense-map")
	command.Stdin = bytes.NewReader(fixtureCampaignCredentials(t, ctx, store, entry, "探险者甲", "探险者乙", "探险者丙"))
	output, err := command.CombinedOutput()
	t.Logf("%s", output)
	if err != nil {
		t.Fatalf("dense cross-host exploration: %v", err)
	}
}
