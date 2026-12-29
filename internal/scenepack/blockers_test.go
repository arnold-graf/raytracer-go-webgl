package scenepack

import (
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// The packer for scenes with moving bodies keeps the same static shadow casters
// as the plain one: it once left the rings out.
func TestStaticBlockersAgree(t *testing.T) {
	s := &scene.Scene{
		Spheres:   []scene.Sphere{{Radius: 1}},
		Boxes:     []scene.Box{{Max: vec.New(1, 1, 1)}},
		Cylinders: []scene.Cylinder{{Radius: 1, YMax: 1}},
		Cones:     []scene.Cone{{}},
		Rings:     []scene.Ring{{Radius: 2, Thickness: 1}, {Radius: 2}},
		Lenses:    []scene.Lens{{Aperture: 1}},
	}
	a, b := PackBlockers(s), packBlockersWithoutDynamic(s)
	if len(a) != len(b) {
		t.Fatalf("%d blockers without moving bodies, %d with", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("blocker %d: kind %d, want %d", i, b[i].Meta[0], a[i].Meta[0])
		}
	}
}
