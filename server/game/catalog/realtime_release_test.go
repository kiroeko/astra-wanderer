//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game"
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
		layouts: map[string]*exploration.Layout{"cave": {Key: "cave", Parent: "field", Camp: exploration.Point{X: 70}}},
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
	c.layouts["cave"].Camp.X++
	second := read("release-a")
	if second["field"] == first["field"] || second["arena"] != first["arena"] || len(second) != 2 {
		t.Fatalf("child map changes must affect only the field family: %v, %v", first, second)
	}
	next := read("release-b")
	if next["field"] == second["field"] || next["arena"] == second["arena"] {
		t.Fatal("a declared simulation release must change each room family fingerprint")
	}
}

func TestCatalogOwnsItsReleaseDefinitions(t *testing.T) {
	growth := game.DefaultGrowthRules()
	gap := 4
	numeric := map[string][]string{"expedition": {"rating"}}
	text := map[string]map[string][]string{"expedition": {"region": {"west", "east"}}}
	waits := map[string][]backend.MatchWaitStage{"expedition": {{MaxLevelGap: &gap}}}
	c, err := Load(Settings{ExpeditionRecovery: true, Growth: &growth}, "", RoomSettings(netcode.DefaultRoomConfig()),
		nil, numeric, text, nil, waits)
	if err != nil {
		t.Fatal(err)
	}
	fingerprints := func() map[string]string {
		t.Helper()
		result, err := c.RealtimeFingerprints("frozen-test")
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := fingerprints()
	changed := func(modes []backend.Mode) {
		t.Helper()
		index := slices.IndexFunc(modes, func(m backend.Mode) bool { return m.Key == "expedition" })
		if index < 0 {
			t.Fatal("missing expedition")
		}
		m := &modes[index]
		m.Labels[0], m.NumericProperties[0], m.StringProperties["region"][0] = "changed", "changed", "changed"
		*m.Matchmaking.WaitStages[0].MaxLevelGap = 42
		m.Options.Initial[0], m.PublicMap[0] = '!', '!'
		m.Options.Actions[0].PayloadBytes[0] = 9000
		*m.Options.StateGraphs[0] = netcode.StateGraph{}
		m.Options.StateGraphs[0] = nil
		m.Options.Recovery.RetrySignals = true
	}
	changed(c.Definitions())
	changed(c.Modes(nil, nil, nil))
	delete(c.RoomConfigs(), "expedition")
	numeric["expedition"][0] = "changed-in"
	text["expedition"]["region"][1] = "changed-in"
	gap = 6
	growth.Equipment[0].Bonus.Health++
	if after := fingerprints(); !maps.Equal(after, before) {
		t.Fatalf("caller changed the published catalog: %v, want %v", after, before)
	}
	for _, mode := range c.Definitions() {
		if mode.Key == "expedition" && (*mode.Matchmaking.WaitStages[0].MaxLevelGap != 4 || mode.Options.Recovery.RetrySignals) {
			t.Fatalf("caller changed the live matchmaking or recovery declaration: %+v", mode)
		}
	}
}

func TestRealtimeFingerprintCoversTemplateInitialData(t *testing.T) {
	load := func(initial string) *Catalog {
		t.Helper()
		settings := Settings{StartingCharacter: "explorer", CharacterTemplates: []CharacterTemplate{{Key: "explorer", Name: "Explorer", Initial: json.RawMessage(initial)}}}
		catalog, err := Load(settings, "", RoomSettings(netcode.DefaultRoomConfig()), nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return catalog
	}
	c := load(`{"health":100,"memo":{"x":1,"y":2}}`)
	publicBefore, err := json.Marshal(c.templates.Public()[0])
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.RealtimeFingerprints("same-release")
	if err != nil {
		t.Fatal(err)
	}
	reordered := load(`{"memo":{"y":2,"x":1},"health":100}`)
	same, err := reordered.RealtimeFingerprints("same-release")
	if err != nil || !maps.Equal(first, same) {
		t.Fatalf("equivalent template object order changed the fingerprint: %v, %v", same, err)
	}
	changed := load(`{"health":101,"memo":{"x":1,"y":2}}`)
	next, err := changed.RealtimeFingerprints("same-release")
	if err != nil {
		t.Fatal(err)
	}
	for mode, original := range first {
		if original == next[mode] {
			t.Errorf("%s ignored a change to the starting character attributes", mode)
		}
	}
	publicAfter, err := json.Marshal(changed.templates.Public()[0])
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

func TestRealtimeFingerprintCoversTypedProjectionAndEffectiveSignals(t *testing.T) {
	schema := func(interpolate bool) *netcode.StateSchema {
		t.Helper()
		flag := ""
		if interpolate {
			flag = `,"interpolate":true`
		}
		parsed, err := netcode.ParseStateSchema([]byte(`{"version":1,"collection":"doors","fields":[{"name":"angle","type":"float64"` + flag + `}]}`))
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	c := &Catalog{
		modes: []backend.Mode{{Key: "arena"}, {Key: "field", PersonalWorld: true, Options: netcode.RoomOptions{
			StateSchemas: []*netcode.StateSchema{schema(false)},
		}}},
		declarations: map[string]modeDeclaration{"field": {personalSignals: []string{"reset-encounter"}}},
	}
	read := func() map[string]string {
		t.Helper()
		value, err := c.RealtimeFingerprints("same-release")
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	first := read()
	c.modes[1].Options.StateSchemas[0] = schema(true)
	second := read()
	if first["field"] == second["field"] || first["arena"] != second["arena"] {
		t.Fatal("changing typed projection must invalidate exactly its mode family")
	}
	c.declarations["field"] = modeDeclaration{personalSignals: []string{"reset-puzzle"}}
	third := read()
	if second["field"] == third["field"] || second["arena"] != third["arena"] {
		t.Fatal("changing the registered personal-world signal must invalidate exactly its mode family")
	}
}
