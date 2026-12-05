//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// ExpeditionEventBudget covers simultaneous melee hits, defeats and projectiles
// for the largest active group allowed by this room's map and actor budget.
func ExpeditionEventBudget(seats, maxActors int, layout *exploration.Layout) (int, error) {
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		return 0, err
	}
	skills := layout.ProjectileSkills()
	if err := catalog.CheckProjectileCapacity(*layout, seats); err != nil {
		return 0, err
	}
	flights := layout.ProjectileCapacity(seats)
	activeActors := min(maxActors, seats+len(layout.Guards))
	// Each existing flight can resolve two combat events, one owner result
	// and one area effect. Each charged skill can also cancel on every seat.
	charged := 0
	for _, skill := range skills {
		if skill.Hold != nil {
			charged++
		}
	}
	immediate := 2*activeActors + 3*flights + charged*seats
	if layout.Dungeon != nil {
		immediate++ // the dungeon's one clear notification
	}
	if len(layout.BossRewards) != 0 {
		immediate++
	}
	defeatPayload := 0
	if layout.Drop != nil {
		defeatPayload = 8 * (activeActors - seats)
	}
	if err := netcode.CheckReliableEventBudget(immediate, 13*flights+defeatPayload, flights, 25*flights); err != nil {
		return 0, fmt.Errorf("combat for %d seats with up to %d live projectiles: %w", seats, flights, err)
	}
	// Active players may reach a beacon together. Visits are private.
	private := 0
	if len(layout.RevivalPoints) != 0 {
		private = seats
	}
	return immediate + flights + private, nil
}
