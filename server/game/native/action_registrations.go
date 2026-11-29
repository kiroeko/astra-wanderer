//go:build amd64 && (windows || (linux && cgo))

package native

import "github.com/kiroeko/astra-wanderer/server/platform/core/netcode"

const (
	roundRevisionBytes   = 4                      // One little-endian uint32.
	expeditionMeleeBytes = roundRevisionBytes + 4 // Round revision and target actor ID.
)

// ArenaActions declares the byte shapes admitted before the simulation
// checks round revision, combat eligibility and whether a restart can run.
func ArenaActions() []netcode.ActionRegistration {
	return []netcode.ActionRegistration{
		{Kind: ArenaMelee, Name: "melee", PayloadBytes: []int{0, roundRevisionBytes}},
		{Kind: ArenaAttackBuff, Name: "attack-buff", PayloadBytes: []int{0, roundRevisionBytes}},
		{Kind: ArenaRestart, Name: "restart-round", PayloadBytes: []int{roundRevisionBytes}},
	}
}

// ExpeditionActions uses the same command kinds, with the target actor
// appended to melee commands and restart interpreted as a local respawn.
func ExpeditionActions() []netcode.ActionRegistration {
	return []netcode.ActionRegistration{
		{Kind: ArenaMelee, Name: "melee", PayloadBytes: []int{expeditionMeleeBytes}},
		{Kind: ArenaAttackBuff, Name: "attack-buff", PayloadBytes: []int{roundRevisionBytes}},
		{Kind: ArenaRestart, Name: "respawn", PayloadBytes: []int{roundRevisionBytes}},
		{Kind: ExpeditionBow, Name: "ordinary-bow", PayloadBytes: []int{expeditionBowBytes}},
		{Kind: ExpeditionChargedBow, Name: "charged-bow", PayloadBytes: []int{expeditionBowBytes}},
	}
}
