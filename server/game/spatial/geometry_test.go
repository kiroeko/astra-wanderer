package spatial

import (
	"math"
	"testing"
)

func TestSweptBoxContactsCylinderBetweenPoses(t *testing.T) {
	box := Box{Min: Point{}, Max: Point{X: 10, Y: 10, Z: 10}}
	body := Cylinder{Radius: 5, Height: 10}
	entry, exit, hit := box.SweepCylinder(Point{X: 100}, Point{X: 50, Z: 5}, body)
	if !hit || math.Abs(entry-0.35) > 1e-9 || math.Abs(exit-0.55) > 1e-9 {
		t.Fatalf("crossing interval = %f to %f, hit = %t", entry, exit, hit)
	}
	if _, _, hit := box.SweepCylinder(Point{X: 2}, Point{X: 16, Z: 14}, body); hit {
		t.Fatal("the box passed outside the cylinder's round corner")
	}
	if _, _, hit := box.SweepCylinder(Point{X: 100}, Point{X: 50, Y: 11, Z: 5}, body); hit {
		t.Fatal("the box passed under the cylinder")
	}
	entry, exit, hit = box.SweepCylinder(Point{Y: 100}, Point{X: 5, Y: 50, Z: 5}, body)
	if !hit || math.Abs(entry-0.4) > 1e-9 || math.Abs(exit-0.6) > 1e-9 {
		t.Fatalf("vertical crossing interval = %f to %f, hit = %t", entry, exit, hit)
	}
}
