//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	roundRevisionBytes   = 4                      // One little-endian uint32.
	expeditionMeleeBytes = roundRevisionBytes + 4 // Round revision and target actor ID.
	attackBufferTime     = 150 * time.Millisecond
)

// ArenaActions declares the byte shapes admitted before the simulation
// checks round revision, combat eligibility and whether a restart can run.
func ArenaActions() []netcode.ActionRegistration {
	return []netcode.ActionRegistration{
		{Kind: ArenaMelee, Name: "melee", PayloadBytes: []int{0, roundRevisionBytes}, BufferTime: attackBufferTime},
		{Kind: ArenaAttackBuff, Name: "attack-buff", PayloadBytes: []int{0, roundRevisionBytes}},
		{Kind: ArenaRestart, Name: "restart-round", PayloadBytes: []int{roundRevisionBytes}},
	}
}

// ExpeditionActions uses the same command kinds, with the target actor
// appended to melee commands and restart interpreted as a local respawn.
func ExpeditionActions(skills exploration.RangedSkills) []netcode.ActionRegistration {
	actions := []netcode.ActionRegistration{
		{Kind: ArenaMelee, Name: "melee", PayloadBytes: []int{expeditionMeleeBytes}, BufferTime: attackBufferTime},
		{Kind: ArenaAttackBuff, Name: "attack-buff", PayloadBytes: []int{roundRevisionBytes}},
		{Kind: ArenaRestart, Name: "respawn", PayloadBytes: []int{roundRevisionBytes}},
	}
	for _, action := range slices.Sorted(maps.Keys(skills)) {
		actions = append(actions, netcode.ActionRegistration{Kind: action, Name: skills[action].Key,
			PayloadBytes: actionPayloads(projectileCastBytes, skills[action].Hold), BufferTime: attackBufferTime})
	}
	return actions
}

func deferCombatCommand(deferred *[]netcode.Tick, count, index int, ready netcode.Tick) {
	if len(*deferred) == 0 {
		*deferred = make([]netcode.Tick, count)
	}
	(*deferred)[index] = ready
}
