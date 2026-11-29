package exploration

import (
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestCollisionDemandTiersHaveIndependentSourcesAndGrace(t *testing.T) {
	var demands CollisionDemandSet
	tile := CollisionTile{Layer: 2}
	actor := CollisionDemandSource{Kind: PlayerDemand, ID: 17}
	projectile := CollisionDemandSource{Kind: ProjectileDemand, ID: 17}
	transition := CollisionDemandSource{Kind: TransitionDemand, ID: 17}
	grace := CollisionDemandGrace{Collision: 3, Simulation: 2}

	demands.Replace(actor, []CollisionTileRequest{{tile, ActiveSimulation}})
	arrow := []CollisionTileRequest{{tile, CollisionOnly}}
	demands.Replace(projectile, arrow)
	arrow[0].Residency = ResultOnly
	demands.Replace(transition, []CollisionTileRequest{{tile, ResultOnly}})

	check := func(tick netcode.Tick, want CollisionResidency, expected ...CollisionDemandChange) {
		t.Helper()
		if got := demands.Update(tick, grace); !slices.Equal(got, expected) || demands.Tier(tile) != want {
			t.Fatalf("tick %d: changes %+v, wanted %+v, tier %v, wanted %v", tick, got, expected, demands.Tier(tile), want)
		}
	}
	check(10, ActiveSimulation, CollisionDemandChange{tile, 0, ActiveSimulation})
	demands.Release(actor)
	check(11, ActiveSimulation)
	check(12, ActiveSimulation)
	check(13, CollisionOnly, CollisionDemandChange{tile, ActiveSimulation, CollisionOnly})
	demands.Release(projectile)
	check(14, CollisionOnly)
	check(16, CollisionOnly)
	check(17, ResultOnly, CollisionDemandChange{tile, CollisionOnly, ResultOnly})
	demands.Release(transition)
	check(18, 0, CollisionDemandChange{tile, ResultOnly, 0})
}

func TestCollisionDemandSyncReleasesOmittedSourcesInStableTileOrder(t *testing.T) {
	var demands CollisionDemandSet
	west := CollisionTile{Cell: netcode.ChunkID{X: -1}}
	east := CollisionTile{Cell: netcode.ChunkID{X: 2}}
	player := CollisionDemandSource{Kind: PlayerDemand, ID: 17}
	transition := CollisionDemandSource{Kind: TransitionDemand, ID: 17}
	input := []CollisionDemand{
		{Source: transition, Requests: []CollisionTileRequest{{east, CollisionOnly}}},
		{Source: player, Requests: []CollisionTileRequest{{east, ResultOnly}}},
		{Source: player, Requests: []CollisionTileRequest{{west, ActiveSimulation}, {east, ActiveSimulation}}},
	}
	grace := CollisionDemandGrace{Collision: 1}
	initial := []CollisionDemandChange{{west, 0, ActiveSimulation}, {east, 0, ActiveSimulation}}
	if got := demands.Sync(100, input, grace); !slices.Equal(got, initial) {
		t.Fatalf("focus order changed acquisition: %+v != %+v", got, initial)
	}
	cool := []CollisionDemandChange{{west, ActiveSimulation, CollisionOnly}, {east, ActiveSimulation, CollisionOnly}}
	if got := demands.Sync(101, input[:1], grace); !slices.Equal(got, cool) {
		t.Fatalf("omitted player did not cool independently: %+v != %+v", got, cool)
	}
	if got := demands.Sync(102, input[:1], grace); !slices.Equal(got, []CollisionDemandChange{{west, CollisionOnly, 0}}) ||
		demands.Tier(east) != CollisionOnly {
		t.Fatalf("an unrelated same-ID transition did not keep its own tile: %+v", got)
	}
	demands.Sync(103, nil, grace)
	if got := demands.Sync(104, nil, grace); !slices.Equal(got, []CollisionDemandChange{{east, CollisionOnly, 0}}) ||
		demands.Tier(east) != 0 {
		t.Fatalf("empty focus set retained a stale destination tile: %+v", got)
	}
}
