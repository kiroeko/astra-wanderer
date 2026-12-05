//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type releaseMode struct {
	Key             string
	Name            string
	Parent          string
	Ruleset         string
	Ranked          bool
	Persistent      bool
	PersonalWorld   bool
	Recovery        bool
	PlayerEntry     backend.PlayerRoomEntry
	Activity        *game.ActivityRule `json:",omitempty"`
	Config          netcode.RoomConfig
	Initial         []byte
	Actions         []netcode.RoomActionInfo
	Schemas         []string `json:",omitempty"`
	Graphs          []string `json:",omitempty"`
	Signals         []string `json:",omitempty"`
	PersonalSignals []string `json:",omitempty"`
	Layouts         *exploration.Layout
	PublicMap       json.RawMessage `json:",omitempty"`
	Labels          []string
	Properties      []string
	Text            map[string][]string
	Payout          *backend.Payout `json:",omitempty"`

	RequireOnlineOwnerForVisitors bool
	IndependentVisitPolicy        bool
}

// RealtimeFingerprints identifies the effective startup contract of each room
// family. A linked map is part of the family's contract before any portal opens.
// The release name accounts for implementation changes that cannot be hashed
// from a mode declaration, including the native simulation artifact.
func (c *Catalog) RealtimeFingerprints(release string) (map[string]string, error) {
	families := make(map[string][]releaseMode, len(c.modes))
	for _, mode := range c.modes {
		root := mode.Key
		if mode.Parent != "" {
			root = mode.Parent
		}
		var actions []netcode.RoomActionInfo
		if mode.Options.Actions != nil {
			actions = make([]netcode.RoomActionInfo, 0, len(mode.Options.Actions))
			for _, action := range mode.Options.Actions {
				payloads := slices.Clone(action.PayloadBytes)
				slices.Sort(payloads)
				actions = append(actions, netcode.RoomActionInfo{Kind: action.Kind, Name: action.Name, PayloadBytes: payloads, BufferTime: action.BufferTime})
			}
			slices.SortFunc(actions, func(a, b netcode.RoomActionInfo) int { return cmp.Compare(a.Kind, b.Kind) })
		}
		properties := slices.Clone(mode.NumericProperties)
		slices.Sort(properties)
		labels := slices.Clone(mode.Labels)
		slices.Sort(labels)
		var schemas []string
		for _, schema := range mode.Options.StateSchemas {
			fingerprint := schema.Fingerprint()
			schemas = append(schemas, hex.EncodeToString(fingerprint[:]))
		}
		slices.Sort(schemas)
		var graphs []string
		for _, graph := range mode.Options.StateGraphs {
			fingerprint := graph.Fingerprint()
			graphs = append(graphs, hex.EncodeToString(fingerprint[:]))
		}
		slices.Sort(graphs)
		text := make(map[string][]string, len(mode.StringProperties))
		for key, values := range mode.StringProperties {
			text[key] = slices.Clone(values)
			slices.Sort(text[key])
		}
		declaration := c.declarations[mode.Key]
		var activity *game.ActivityRule
		for _, entry := range c.activities {
			if entry.Key == mode.Key {
				activity = &entry.ActivityRule
				break
			}
		}
		signals := slices.Clone(mode.Options.SignalNames)
		slices.Sort(signals)
		personalSignals := slices.Clone(declaration.personalSignals)
		slices.Sort(personalSignals)
		families[root] = append(families[root], releaseMode{
			Key: mode.Key, Name: mode.Name, Parent: mode.Parent, Ruleset: mode.Options.Ruleset, Ranked: mode.Ranked,
			Persistent: mode.Persistent, PersonalWorld: mode.PersonalWorld, Recovery: mode.Options.Recovery != nil, Config: mode.Options.Config,
			RequireOnlineOwnerForVisitors: mode.RequireOnlineOwnerForVisitors,
			IndependentVisitPolicy:        mode.IndependentVisitPolicy,
			PlayerEntry:                   mode.PlayerEntry, Activity: activity,
			Initial: mode.Options.Initial, Actions: actions, Schemas: schemas, Graphs: graphs, Signals: signals, PersonalSignals: personalSignals,
			PublicMap: mode.PublicMap, Layouts: c.layouts[mode.Key], Labels: labels, Properties: properties, Text: text, Payout: declaration.payout,
		})
	}

	templates := c.templates.Definitions()
	for i := range templates {
		decoder := json.NewDecoder(bytes.NewReader(templates[i].Initial))
		decoder.UseNumber()
		var initial map[string]any
		if err := decoder.Decode(&initial); err != nil {
			return nil, err
		}
		canonical, err := json.Marshal(initial)
		if err != nil {
			return nil, err
		}
		templates[i].Initial = canonical
	}
	slices.SortFunc(templates, func(a, b roles.TemplateSpec) int { return cmp.Compare(a.Key, b.Key) })
	fingerprints := make(map[string]string, len(families))
	for root, modes := range families {
		slices.SortFunc(modes, func(a, b releaseMode) int { return cmp.Compare(a.Key, b.Key) })
		data, err := json.Marshal(struct {
			Protocol    uint32
			Release     string
			Modes       []releaseMode
			Templates   []roles.TemplateSpec
			PlayerStart game.PlayerStartDefinition
			Growth      game.GrowthRules
			Attributes  combat.FighterAttributes
		}{netcode.ProtocolVersion, release, modes, templates, c.start.Definition(), c.growth, (combat.FighterAttributes{}).Effective()})
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		fingerprints[root] = hex.EncodeToString(sum[:])
	}
	return fingerprints, nil
}
