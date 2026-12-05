//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestCatalogHomeRequiresExplicitEnablement(t *testing.T) {
	const home = "forest-home"
	load := func(enabled []string) *Catalog {
		t.Helper()
		catalog, err := Load(Settings{EnabledModes: enabled, Activities: map[string]game.ActivityRule{}}, "",
			RoomSettings(netcode.DefaultRoomConfig()), nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return catalog
	}
	locate := func(mode backend.Mode) bool { return mode.Key == home }
	if slices.ContainsFunc(load(nil).Definitions(), locate) {
		t.Fatal("the default release enabled Home")
	}
	definitions := load([]string{"expedition", "forest-chamber", home}).Definitions()
	index := slices.IndexFunc(definitions, locate)
	if index < 0 || definitions[index].Parent != "" || !definitions[index].IndependentVisitPolicy ||
		!definitions[index].ProvisionedPersonalWorld || definitions[index].RequireOnlineOwnerForVisitors {
		t.Fatalf("Home did not mount as an independent visitable world: %+v", definitions)
	}
}
