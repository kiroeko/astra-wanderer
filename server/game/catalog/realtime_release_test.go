//go:build amd64 && (windows || (linux && cgo))

package catalog

import (
	"maps"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestRealtimeFingerprintCoversLinkedMapsIndependently(t *testing.T) {
	room := func(key, parent string) backend.Mode {
		return backend.Mode{Key: key, Parent: parent, Options: netcode.RoomOptions{Config: netcode.DefaultRoomConfig()}}
	}
	c := &Catalog{
		modes:   []backend.Mode{room("field", ""), room("cave", "field"), room("arena", "")},
		Layouts: map[string]*exploration.Layout{"cave": {Key: "cave", Parent: "field", Camp: exploration.Point{X: 70}}},
	}
	read := func(release string) map[string]string {
		t.Helper()
		result, err := c.RealtimeFingerprints(release)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := read("release-a")
	slices.Reverse(c.modes)
	if reordered := read("release-a"); !maps.Equal(first, reordered) {
		t.Fatal("equivalent mode order changed the fingerprint")
	}
	c.Layouts["cave"].Camp.X++
	second := read("release-a")
	if second["field"] == first["field"] || second["arena"] != first["arena"] || len(second) != 2 {
		t.Fatalf("child map changes must affect only the field family: %v, %v", first, second)
	}
	next := read("release-b")
	if next["field"] == second["field"] || next["arena"] == second["arena"] {
		t.Fatal("a declared simulation release must change each room family fingerprint")
	}
}
