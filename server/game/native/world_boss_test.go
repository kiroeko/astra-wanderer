//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestPlanarBossTargetingKeepsEncounterWithoutAwardingKillCredit(t *testing.T) {
	const fighter, seat = 101, 1
	arena := expedition{
		layout:  &exploration.Layout{DetectionRange: 1200, BossRewards: []exploration.BossRewardRule{{Guard: 1}}},
		players: []netcode.ActorID{fighter}, fighters: []fighterView{{x: 500, health: 100}}, profiles: []nativePlayerProfile{{}},
		rewardSeats:  map[netcode.ActorID]netcode.ActorID{fighter: seat},
		guardEngaged: make(map[netcode.ActorID]map[netcode.ActorID]struct{}),
	}
	online := []netcode.PlayerInput{{Actor: fighter, Observing: true}}
	inRange := exploration.Point{}
	contributed := map[netcode.ActorID]struct{}{}
	if arena.hasPlanarBossParticipant(contributed, nil, inRange, online) {
		t.Fatal("a nearby player with no engagement kept the encounter")
	}
	arena.recordGuardEngagement(expeditionNPC{code: 1, fighter: fighterView{focusTargetPlusOne: 1}})
	engaged := arena.guardEngaged[ArenaNPC]
	if !arena.hasPlanarBossParticipant(contributed, engaged, inRange, online) || len(arena.hits) != 0 {
		t.Fatal("an attack target did not retain the encounter independently of kill credit")
	}
	online[0].Observing = false
	if arena.hasPlanarBossParticipant(contributed, engaged, inRange, online) {
		t.Fatal("a disconnected target kept the encounter")
	}
	online[0].Observing = true
	if arena.hasPlanarBossParticipant(contributed, engaged, exploration.Point{X: -2000}, online) {
		t.Fatal("a target outside the encounter range kept the encounter")
	}
	arena.fighters[0].health = 0
	if arena.hasPlanarBossParticipant(contributed, engaged, inRange, online) {
		t.Fatal("a downed target kept the encounter")
	}
	arena.fighters[0].health = 100
	contributed[seat] = struct{}{}
	if !arena.hasPlanarBossParticipant(contributed, nil, inRange, online) {
		t.Fatal("a living contributor in range did not retain the encounter")
	}
}
