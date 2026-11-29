//go:build amd64 && (windows || (linux && cgo))

package catalog

import (
	"encoding/json"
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

func TestRealtimeFingerprintCoversTemplateInitialData(t *testing.T) {
	c := &Catalog{
		modes:     []backend.Mode{{Key: "arena"}, {Key: "field"}},
		Templates: []backend.CharacterTemplate{{Key: "explorer", Name: "Explorer", Initial: json.RawMessage(`{"health":100}`)}},
	}
	publicBefore, err := json.Marshal(c.Templates[0])
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.RealtimeFingerprints("same-release")
	if err != nil {
		t.Fatal(err)
	}
	c.Templates[0].Initial = json.RawMessage(`{"health":101}`)
	next, err := c.RealtimeFingerprints("same-release")
	if err != nil {
		t.Fatal(err)
	}
	for mode, original := range first {
		if original == next[mode] {
			t.Errorf("%s ignored a change to the starting character attributes", mode)
		}
	}
	publicAfter, err := json.Marshal(c.Templates[0])
	if err != nil || string(publicBefore) != string(publicAfter) {
		t.Fatalf("the public template contract changed: %s, %s, %v", publicBefore, publicAfter, err)
	}
}

func TestRealtimeFingerprintCoversTemplateProjectileGrants(t *testing.T) {
	settings := Settings{CharacterTemplates: []CharacterTemplate{{Key: "vanguard", Name: "Vanguard", Initial: json.RawMessage(`{}`)}}}
	load := func() map[string]string {
		t.Helper()
		c, err := Load(settings, "", RoomSettings(netcode.DefaultRoomConfig()), nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		fingerprints, err := c.RealtimeFingerprints("same-release")
		if err != nil {
			t.Fatal(err)
		}
		return fingerprints
	}
	first := load()
	settings.CharacterTemplates[0].ProjectileActions = []uint32{exploration.ChargedArrowAction}
	next := load()
	if first["expedition"] == "" || first["expedition"] == next["expedition"] {
		t.Fatalf("expedition fingerprint ignored a change to projectile_actions: %v, %v", first, next)
	}
}

func TestRealtimeFingerprintCoversStateGraph(t *testing.T) {
	graph := func(scalar string) *netcode.StateGraph {
		t.Helper()
		parsed, err := netcode.ParseStateGraph([]byte(`{"version":1,"collection":"doors","root":"room",` +
			`"types":{"room":[{"name":"angle","type":"` + scalar + `"}]}}`))
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	c := &Catalog{modes: []backend.Mode{{Key: "arena"}, {Key: "field", Options: netcode.RoomOptions{
		StateGraphs: []*netcode.StateGraph{graph("float64")},
	}}}}
	first, err := c.RealtimeFingerprints("same-release")
	if err != nil {
		t.Fatal(err)
	}
	c.modes[1].Options.StateGraphs[0] = graph("int64")
	next, err := c.RealtimeFingerprints("same-release")
	if err != nil {
		t.Fatal(err)
	}
	if next["field"] == first["field"] || next["arena"] != first["arena"] {
		t.Fatal("only the room family using the changed graph must change its fingerprint")
	}
}
