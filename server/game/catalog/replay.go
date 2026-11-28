//go:build amd64 && (windows || (linux && cgo))

package catalog

import (
	"sync"

	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/game/native"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// ReplayRulesets loads the native DLL only when a recording uses a native simulation.
func ReplayRulesets(dll string) netcode.ReplayRulesets {
	load := sync.OnceValues(func() (*native.Library, error) { return native.Load(dll) })
	nativeWorld := func(create func(*native.Library, []byte) (netcode.World, error)) netcode.WorldFactory {
		return func(initial []byte) (netcode.World, error) {
			lib, err := load()
			if err != nil {
				return nil, err
			}
			return create(lib, initial)
		}
	}
	return netcode.ReplayRulesets{
		native.ArenaRuleset:      nativeWorld((*native.Library).NewArena),
		native.ExpeditionRuleset: nativeWorld((*native.Library).NewExpedition),
		farm.ReplayRuleset:       farm.NewWorld,
	}
}
