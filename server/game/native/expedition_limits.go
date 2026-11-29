//go:build amd64 && (windows || (linux && cgo))

package native

// ExpeditionEventBudget covers simultaneous melee hits, defeats and arrows
// for the largest active group allowed by this room's map and actor budget.
func ExpeditionEventBudget(seats, maxActors, authoredGuards int) int {
	activeActors := min(maxActors, seats+authoredGuards)
	return 2*activeActors + 4*expeditionBowRoomLimit
}
