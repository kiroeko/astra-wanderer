//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package catalog

import (
	"sync"

	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// ReplayRulesets loads the native DLL only when a recording uses a native simulation.
func ReplayRulesets(dll string) netcode.ReplayRulesets {
	load := sync.OnceValues(func() (*native.Library, error) { return native.Load(dll) })
	registered := make(netcode.ReplayRulesets, len(rulesets))
	for _, rule := range rulesets {
		registered[rule.id] = func(initial []byte) (netcode.World, error) {
			var lib *native.Library
			if rule.native {
				var err error
				lib, err = load()
				if err != nil {
					return nil, err
				}
			}
			return rule.newWorld(lib, nil, initial)
		}
	}
	return registered
}
