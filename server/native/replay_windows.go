//go:build windows && amd64

package native

import "github.com/kiroeko/astra-wanderer/server/netcode"

const (
	ArenaRuleset      = "arena/public-status/v1"
	ExpeditionRuleset = "expedition/public-status/v1"
)

// These two factories reproduce the output hashed by the first combat recorders.
// Live hosts register NewArena and NewExpedition under the current ruleset names.
func (lib *Library) ReplayArenaV1(initial []byte) (netcode.World, error) {
	return lib.newArena(initial, true)
}

func (lib *Library) ReplayExpeditionV1(initial []byte) (netcode.World, error) {
	return lib.newExpedition(initial, true)
}

func projectCombatReplayV1(frame *netcode.Frame) {
	for i := range frame.Actors {
		frame.Actors[i].Statuses = nil
	}
	for i := range frame.Events {
		event := &frame.Events[i]
		if event.Kind == ArenaDefeatedEvent && len(event.ServerData) != 0 {
			// V1 encoded x, z, then sorted contributor IDs in a single byte field.
			event.Payload = append(event.Payload, event.ServerData...)
			event.ServerData = nil
		}
	}
}
