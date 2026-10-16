package sceneio

import (
	"testing"

	"raytracer/internal/vec"
)

// Every primitive kind takes on_use and can then be aimed at and used.
func TestOnUseOnEveryPrimitive(t *testing.T) {
	dir := t.TempDir()
	path := writeTemp(t, dir, "scene.toml", `
[[cylinder]]
material = "diffuse"
pos = [0, 0, 0]
anchor = [0.5, 0, 0.5]
width = 0.2
height = 1
on_use = "toggle(a)"
hint = "cylinder"

[[cone]]
material = "diffuse"
pos = [2, 0, 0]
anchor = [0.5, 0, 0.5]
width = 0.4
height = 1
on_use = "toggle(a)"
hint = "cone"

[[torus]]
material = "diffuse"
center = [4, 0.5, 0]
major = 0.3
minor = 0.05
rotate_x = 90
on_use = "toggle(a)"
hint = "torus"

[[ring]]
material = "diffuse"
cx = 6
cy = 0.5
cz = 0
radius = 0.3
height = 0.1
on_use = "toggle(a)"
hint = "ring"

[[lens]]
material = "glass"
cx = 8
cy = 0.5
cz = 0
aperture = 0.2
r_front = 0.5
r_back = 0.5
thickness = 0.05
on_use = "toggle(a)"
hint = "lens"

[[plane]]
normal = [0, 0, 1]
d = 20
material = "diffuse"
on_use = "toggle(a)"
hint = "plane"
use_range = 30
`)
	sc, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		hint string
		x    float64
	}{{"cylinder", 0}, {"cone", 2}, {"torus", 4}, {"ring", 6}, {"lens", 8}} {
		ray := vec.Ray{Origin: vec.New(tc.x+0.01, 0.5, 1.5), Dir: vec.New(0.0001, 0.0001, -1).Normalize()}
		ia := sc.PickInteractable(ray)
		if ia == nil || ia.Hint != tc.hint {
			t.Fatalf("aiming at the %s picked %+v", tc.hint, ia)
		}
		if ia.StateAction == "" {
			t.Fatalf("%s: interactable has no state action", tc.hint)
		}
	}
	// Nothing in the way and the plane 20 m off, inside its own use_range.
	ray := vec.Ray{Origin: vec.New(20, 0.5, 0), Dir: vec.New(0.0001, 0.0001, -1).Normalize()}
	if ia := sc.PickInteractable(ray); ia == nil || ia.Hint != "plane" {
		t.Fatalf("aiming at the plane picked %+v", ia)
	}
	// Over everything and along the plane, which is otherwise hit from anywhere.
	miss := vec.Ray{Origin: vec.New(-1, 3, 0), Dir: vec.New(1, 0, 0)}
	if ia := sc.PickInteractable(miss); ia != nil {
		t.Fatalf("aiming over everything picked %q", ia.Hint)
	}
}
