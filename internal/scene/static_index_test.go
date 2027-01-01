package scene

import (
	"math"
	"math/rand"
	"testing"

	"raytracer/internal/vec"
)

// The index must answer exactly as a scan over every static primitive does.
func TestStaticIndexMatchesFullScan(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	u := func(lo, hi float64) float64 { return lo + (hi-lo)*rng.Float64() }
	s := &Scene{Boxes: []Box{{Min: vec.New(-400, -1, -400), Max: vec.New(400, 0, 400)}}}
	for i := 0; i < 400; i++ {
		at := vec.New(u(-30, 30), u(0, 3), u(-30, 30))
		xf := NewRigidTransform(u(-40, 40), u(0, 360), u(-40, 40), at)
		half := vec.New(u(0.1, 2), u(0.05, 1), u(0.1, 2))
		s.Boxes = append(s.Boxes, Box{Min: half.Neg(), Max: half, Surface: Surface{Xform: xf}})
		s.Cylinders = append(s.Cylinders, Cylinder{Radius: u(0.1, 1), YMin: -1, YMax: u(0, 1), Surface: Surface{Xform: xf}})
		s.Spheres = append(s.Spheres, Sphere{Center: vec.New(u(-30, 30), u(0, 3), u(-30, 30)), Radius: u(0.1, 1)})
	}
	s.DynamicBodies = []DynamicBody{{Boxes: [2]int{50, 90}, Cylinders: [2]int{10, 60}, Spheres: [2]int{0, 30}}}
	full := s.allStatics()
	for i := 0; i < 2000; i++ {
		x, z, head := u(-35, 35), u(-35, 35), u(1, 6)
		if got, want := s.GroundHeightStatic(x, z, head), s.groundHeight(x, z, head, math.Inf(1), full); got != want {
			t.Fatalf("ground at (%v, %v): %v, want %v", x, z, got, want)
		}
		feet := u(0, 3)
		if got, want := s.BlockedStatic(x, z, feet, feet+1.8, 0.35, 0.3), s.blocked(x, z, feet, feet+1.8, 0.35, 0.3, full); got != want {
			t.Fatalf("blocked at (%v, %v): %v, want %v", x, z, got, want)
		}
		ray := vec.Ray{Origin: vec.New(x, head, z), Dir: vec.New(u(-1, 1), u(-0.4, 0.4), u(-1, 1)).Normalize()}
		if got, want := s.CastRayStatic(ray, 12), s.castRay(ray, 12, full); got != want {
			t.Fatalf("ray %v: %+v, want %+v", ray, got, want)
		}
	}
}

func TestStaticIndexLeavesMovingPartsOut(t *testing.T) {
	s := &Scene{
		Boxes:     []Box{{Min: vec.New(-5, -1, -5), Max: vec.New(5, 0, 5)}},
		Cylinders: []Cylinder{{Radius: 0.3, YMin: 0, YMax: 2}},
	}
	if !s.BlockedStatic(0, 0, 0, 1.8, 0.3, 0.3) {
		t.Fatal("a column should block")
	}
	s.DynamicBodies = []DynamicBody{{Cylinders: [2]int{0, 1}}}
	if s.BlockedStatic(0, 0, 0, 1.8, 0.3, 0.3) {
		t.Fatal("somebody's leg blocks the path")
	}
}
