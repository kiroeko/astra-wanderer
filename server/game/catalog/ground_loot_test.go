//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestCatalogRestrictsGroundLootToPermanentMainMaps(t *testing.T) {
	for _, scenario := range []struct {
		name, mapKey string
		permanent    bool
		rankedDirect bool
		wantError    bool
	}{
		{name: "main_map", mapKey: "expedition"},
		{name: "linked_map", mapKey: "forest-chamber", wantError: true},
		{name: "linked_direct_reward", mapKey: "forest-chamber", rankedDirect: true},
		{name: "home", mapKey: "forest-home", wantError: true},
		{name: "temporary_spatial_map", mapKey: "skyway", wantError: true},
		{name: "permanent_spatial_map", mapKey: "skyway", permanent: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			layouts, err := exploration.Load("")
			if err != nil {
				t.Fatal(err)
			}
			for i := range layouts {
				layout := &layouts[i]
				if layout.Key != scenario.mapKey {
					continue
				}
				if scenario.rankedDirect {
					layout.WorldLoot = make(exploration.WorldLootTable)
					for rank := uint32(1); rank <= exploration.MaxWorldLevel; rank++ {
						layout.WorldLoot[rank] = []exploration.LootEntry{
							{Item: "keepsake", Probability: exploration.DropProbabilityScale, MinQuantity: 1, MaxQuantity: 1, Direct: true},
						}
					}
				} else {
					layout.Drop = &exploration.Drop{Item: "material", Quantity: 1}
				}
			}
			raw, err := json.Marshal(map[string]any{"format_version": 1, "maps": layouts})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "maps.json")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			settings := Settings{Activities: map[string]game.ActivityRule{}}
			if scenario.permanent {
				settings.Worlds = map[string]game.WorldPolicy{scenario.mapKey: {Lifetime: game.WorldPermanent}}
			}
			_, err = Load(settings, path, RoomSettings(netcode.DefaultRoomConfig()), nil, nil, nil, nil, nil)
			if scenario.wantError {
				if err == nil || !strings.Contains(err.Error(), "to configure ground loot") {
					t.Fatalf("expected an authored ground loot error for %s, got %v", scenario.mapKey, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
