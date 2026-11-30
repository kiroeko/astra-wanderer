//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestNativeAdmissionUsesEffectiveFighterAttributes(t *testing.T) {
	raw, _, err := decodePlayerProfile([]byte(`{"attributes":{"attack_damage":0}}`))
	defaults := (combat.FighterAttributes{}).Effective()
	const allAttributeFields = 1<<1 | 1<<2 | 1<<3 | 1<<4
	if err != nil || raw.fields != allAttributeFields ||
		raw.maxHealth != *defaults.MaxHealth || raw.speed != *defaults.MoveSpeed || raw.reach != *defaults.Range || raw.damage != 0 {
		t.Fatalf("native admission did not receive the explicit game attributes: %+v, %v", raw, err)
	}
}

func TestNativeArenaAttributeViewReadsSelectedEffectiveValues(t *testing.T) {
	lib := expeditionLibrary(t)
	initial, err := ArenaInitial([]string{"attack_damage", "future_optional_stat", "max_health"})
	if err != nil {
		t.Fatal(err)
	}
	world, err := lib.NewArena(initial)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = world.Close() })
	const player netcode.ActorID = 7
	input := netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{{Actor: player, Join: true}},
		Players: []netcode.PlayerInput{{Actor: player}}}
	assert := func(expectDamage string) {
		t.Helper()
		frame, err := world.Step(input, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(frame.Records) != 3 {
			t.Fatalf("want one root and two selected attributes: %+v", frame.Records)
		}
		damage, health := "", ""
		for _, record := range frame.Records {
			if record.Owner != player || record.Collection != CombatAttributesCollection {
				t.Fatalf("attribute view was not owner-scoped: %+v", record)
			}
			if strings.HasSuffix(record.ID, ".attack_damage") {
				damage = string(record.Data)
			} else if strings.HasSuffix(record.ID, ".max_health") {
				health = string(record.Data)
			}
		}
		if damage != expectDamage || health != `["int64",200]` {
			t.Fatalf("got damage=%s, health=%s", damage, health)
		}
	}
	assert(`["int64",10]`)
	input.Tick++
	input.Seats = nil
	input.Commands = []netcode.Command{{Actor: player, Kind: ArenaAttackBuff}}
	assert(`["int64",15]`)
}
