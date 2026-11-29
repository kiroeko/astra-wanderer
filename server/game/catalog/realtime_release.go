//go:build amd64 && (windows || (linux && cgo))

package catalog

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type releaseMode struct {
	Key        string
	Parent     string
	Ruleset    string
	Ranked     bool
	Persistent bool
	Recovery   bool
	Config     netcode.RoomConfig
	Initial    []byte
	Actions    []netcode.RoomActionInfo
	Graphs     []string `json:",omitempty"`
	Layouts    *exploration.Layout
	Properties []string
	Text       map[string][]string
}

type releaseTemplate struct {
	Key               string
	Name              string
	Initial           json.RawMessage
	ProjectileActions []uint32
	UnlockCost        *backend.ItemStack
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
		families[root] = append(families[root], releaseMode{
			Key: mode.Key, Parent: mode.Parent, Ruleset: mode.Options.Ruleset, Ranked: mode.Ranked,
			Persistent: mode.Persistent, Recovery: mode.Options.Recovery != nil, Config: mode.Options.Config,
			Initial: mode.Options.Initial, Actions: actions, Graphs: graphs, Layouts: c.Layouts[mode.Key], Properties: properties, Text: text,
		})
	}

	templates := make([]releaseTemplate, 0, len(c.Templates))
	costs := make(map[string]*backend.ItemStack, len(c.Growth.Acquisitions))
	for _, acquisition := range c.Growth.Acquisitions {
		costs[acquisition.Template.Key] = &acquisition.Cost
	}
	for _, template := range c.Templates {
		templates = append(templates, releaseTemplate{Key: template.Key, Name: template.Name, Initial: template.Initial,
			ProjectileActions: c.ProjectileActions[template.Key], UnlockCost: costs[template.Key]})
	}
	slices.SortFunc(templates, func(a, b releaseTemplate) int { return cmp.Compare(a.Key, b.Key) })
	fingerprints := make(map[string]string, len(families))
	for root, modes := range families {
		slices.SortFunc(modes, func(a, b releaseMode) int { return cmp.Compare(a.Key, b.Key) })
		var payout *backend.Payout
		if root == "arena" {
			payout = c.ArenaVictory
		}
		data, err := json.Marshal(struct {
			Protocol  uint32
			Release   string
			Modes     []releaseMode
			Templates []releaseTemplate
			Payout    *backend.Payout
			Growth    game.GrowthRules
		}{netcode.ProtocolVersion, release, modes, templates, payout, c.Growth})
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		fingerprints[root] = hex.EncodeToString(sum[:])
	}
	return fingerprints, nil
}
