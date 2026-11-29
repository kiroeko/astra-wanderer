package projectile

import (
	"math"
	"slices"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestArrowTraversesColdCellsAndStopsBeforeTheFarObserver(t *testing.T) {
	const space = 3
	grid := netcode.RecordGrid{CellSize: 10}
	bounds := Rect{Min: Point{-20, 0}, Max: Point{90, 15}}
	launch := Flight{ID: 1, Owner: 9, Space: space, Position: Point{-15, 5}, Velocity: Point{80, 0}, ExpiresAt: 10}
	observer := netcode.ActorState{Space: space, X: 42, Z: 5}
	target := Collider{Bounds: Rect{Min: Point{63, 4}, Max: Point{64, 6}}, Target: 40}
	wall := Collider{Bounds: Rect{Min: Point{25, 4}, Max: Point{25, 6}}}

	for _, scenario := range []struct {
		name         string
		addWall      bool
		wantStop     StopReason
		wantTarget   netcode.ActorID
		wantEnd      Point
		wantFarSight bool
	}{
		{"open corridor", false, Hit, 40, Point{63, 5}, true},
		{"thin wall in cold cell", true, Blocked, 0, Point{25, 5}, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			flight := launch
			var cells []int64
			result := flight.Advance(2, bounds, func(path Segment, add func(Collider)) {
				VisitCells(grid, space, path, func(cell netcode.ChunkID) bool {
					cells = append(cells, cell.X)
					switch {
					case cell.X == 6:
						add(target)
					case cell.X == 2 && scenario.addWall:
						add(wall)
					}
					return true
				})
			})
			if want := []int64{-2, -1, 0, 1, 2, 3, 4, 5, 6}; !slices.Equal(cells, want) {
				t.Fatalf("collision cell enumeration = %v, want %v", cells, want)
			}
			if result.Stop != scenario.wantStop || result.Target != scenario.wantTarget ||
				result.Path != (Segment{From: launch.Position, To: scenario.wantEnd}) || flight.Position != scenario.wantEnd {
				t.Fatalf("unexpected hit result: %+v at %+v", result, flight.Position)
			}
			if got := IntersectsView(grid, observer, space, result.Path); got != scenario.wantFarSight {
				t.Fatalf("far observer saw %v for path %+v", got, result.Path)
			}
			if IntersectsView(grid, observer, space+1, result.Path) {
				t.Fatal("observer saw a projectile across space isolation")
			}
		})
	}
}

func TestSweepTieOrderAndFinalTickAreDeterministic(t *testing.T) {
	bounds := Rect{Min: Point{-10, -10}, Max: Point{100, 100}}
	launch := Flight{Position: Point{10, 10}, Velocity: Point{40, 15}, ExpiresAt: 10}
	equalDistance := Rect{Min: Point{20, 12}, Max: Point{25, 18}}
	wallFarther := Rect{Min: Point{23, 12}, Max: Point{25, 18}}
	targets := []Collider{{Bounds: equalDistance, Target: 80}, {Bounds: equalDistance, Target: 30},
		{Bounds: equalDistance, Target: 80}, {Bounds: wallFarther}}
	backward := slices.Clone(targets)
	slices.Reverse(backward)
	for _, order := range [][]Collider{targets, backward} {
		flight := launch
		got := flight.Advance(10, bounds, func(_ Segment, add func(Collider)) {
			for _, candidate := range order {
				add(candidate)
			}
		})
		if got.Stop != Hit || got.Target != 30 || got.Path.To != (Point{20, 13}) {
			t.Fatalf("unexpected final-tick result: %+v", got)
		}
	}
	flight := launch
	got := flight.Advance(10, bounds, func(_ Segment, add func(Collider)) {
		add(Collider{Bounds: equalDistance, Target: 30})
		add(Collider{Bounds: equalDistance})
	})
	if got.Stop != Blocked || got.Target != 0 {
		t.Fatalf("a valid blocker did not win an equal-distance tie: %+v", got)
	}
	flight = launch
	if got := flight.Advance(10, bounds, nil); got.Stop != Expired || got.Path.To != (Point{50, 25}) {
		t.Fatalf("a miss on the final tick should end at the traveled position: %+v", got)
	}
	if got := flight.Advance(11, bounds, nil); got.Stop != Expired || got.Path.From != got.Path.To {
		t.Fatalf("expired arrow stepped beyond its final tick: %+v", got)
	}
}

func TestSweptGridCornerAndEarlyStop(t *testing.T) {
	grid := netcode.RecordGrid{CellSize: 10}
	path := Segment{From: Point{5, 5}, To: Point{-13, -13}}
	var cells []netcode.ChunkID
	VisitCells(grid, 7, path, func(cell netcode.ChunkID) bool {
		cells = append(cells, cell)
		return true
	})
	want := []netcode.ChunkID{
		{Space: 7, X: 0, Z: 0}, {Space: 7, X: -1, Z: 0}, {Space: 7, X: 0, Z: -1},
		{Space: 7, X: -1, Z: -1}, {Space: 7, X: -2, Z: -1}, {Space: 7, X: -1, Z: -2},
		{Space: 7, X: -2, Z: -2},
	}
	if !slices.Equal(cells, want) {
		t.Fatalf("corner sweep = %v, want %v", cells, want)
	}
	cells = nil
	VisitCells(grid, 7, path, func(cell netcode.ChunkID) bool {
		cells = append(cells, cell)
		return len(cells) < 3
	})
	if !slices.Equal(cells, want[:3]) {
		t.Fatalf("enumeration did not stop when requested: %v", cells)
	}
}

func TestMapBoundaryAndWideFraction(t *testing.T) {
	bounds := Rect{Min: Point{-50, -30}, Max: Point{50, 15}}
	flight := Flight{Position: Point{-45, 5}, Velocity: Point{-20, 7}, ExpiresAt: 10}
	if got := flight.Advance(3, bounds, nil); got.Stop != Blocked || got.Path.To != (Point{-50, 6}) {
		t.Fatalf("the shot left the map: %+v", got)
	}
	flight = Flight{Position: Point{1, 0}, Velocity: Point{-3, -1}, ExpiresAt: 10}
	result := flight.Advance(3, bounds, func(_ Segment, add func(Collider)) {
		add(Collider{Bounds: Rect{Min: Point{0, -4}, Max: Point{0, 4}}})
	})
	if result.Stop != Blocked || result.Path.To != (Point{0, -1}) {
		t.Fatalf("fractional impact fell in the wrong signed cell: %+v", result)
	}
	path := Segment{From: Point{math.MinInt32, math.MinInt32}, To: Point{math.MaxInt32, math.MaxInt32}}
	top := Rect{Min: Point{math.MaxInt32 - 3, math.MaxInt32 - 2}, Max: Point{math.MaxInt32, math.MaxInt32}}
	entry, _, hit := top.interval(path)
	if !hit || path.at(entry) != (Point{math.MaxInt32 - 2, math.MaxInt32 - 2}) {
		t.Fatalf("wide integer collision is inaccurate: %v %+v", hit, path.at(entry))
	}
}
