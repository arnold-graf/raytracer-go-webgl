package sceneio

import (
	"strings"
	"testing"

	"raytracer/internal/vec"
)

const pickupBottle = `
[[box]]
material = "diffuse"
pos_x = 0
pos_y = 0
pos_z = 0
width = 0.5
height = 0.5
depth = 0.5

[[cylinder]]
material = "diffuse"
pos_x = 0.1
pos_y = 0.1
pos_z = 0.1
width = 0.1
height = 0.3
`

func TestPickupIncludeRegistersInteractable(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "bottle.toml", pickupBottle)
	writeTemp(t, dir, "shelf.toml", `
[[include]]
file = "bottle.toml"
at = [0, 0, 0]
interact = "pickup"
hint = "bottle"
[include.physics]
mode = "compound"
`)
	// The bottle lands after other primitives, two include levels down, so
	// its body span has to be shifted on the way up.
	path := writeTemp(t, dir, "scene.toml", `
[[box]]
material = "diffuse"
pos_x = 5
pos_y = 0
pos_z = 0
width = 1
height = 1
depth = 1

[[include]]
file = "shelf.toml"
at = [2, 0, 0]
`)
	sc, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, ia := range sc.Interactables {
		if ia.Handler != "pickup" {
			continue
		}
		found = true
		if ia.Hint != "bottle" {
			t.Fatalf("hint = %q, want bottle", ia.Hint)
		}
		if len(sc.PhysicsGroups) != 1 {
			t.Fatalf("physics groups = %d, want 1", len(sc.PhysicsGroups))
		}
		g := sc.PhysicsGroups[0].Body
		if ia.Pickup.Boxes != g.Boxes || ia.Pickup.Cylinders != g.Cylinders {
			t.Fatalf("pickup span boxes %v cylinders %v, physics body boxes %v cylinders %v",
				ia.Pickup.Boxes, ia.Pickup.Cylinders, g.Boxes, g.Cylinders)
		}
		if ia.Pickup.Boxes != [2]int{1, 2} {
			t.Fatalf("pickup boxes = %v, want [1 2]", ia.Pickup.Boxes)
		}
	}
	if !found {
		t.Fatal("no pickup interactable")
	}
	// Aim from in front of the bottle's box (centre at x = 2). The rays are
	// slightly off axis so none starts exactly on a slab plane.
	ray := vec.Ray{Origin: vec.New(2.03, 0.01, 2), Dir: vec.New(0.001, 0.001, -1).Normalize()}
	if ia := sc.PickInteractable(ray); ia == nil || ia.Handler != "pickup" {
		t.Fatalf("pick = %+v, want the pickup", ia)
	}
	miss := vec.Ray{Origin: vec.New(2.03, 2, 2), Dir: vec.New(0.001, 0.001, -1).Normalize()}
	if ia := sc.PickInteractable(miss); ia != nil {
		t.Fatalf("pick above the bottle = %q, want nothing", ia.Hint)
	}
}

func TestPickupIncludeFromFilePhysics(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "bottle.toml", pickupBottle+"\n[physics]\nmode = \"dynamic\"\n")
	path := writeTemp(t, dir, "scene.toml", `
[[include]]
file = "bottle.toml"
at = [0, 0, 0]
instance = true
interact = "pickup"
`)
	sc, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Interactables) != 1 || sc.Interactables[0].Hint != "pick up" {
		t.Fatalf("interactables = %+v, want one with the default hint", sc.Interactables)
	}
}

func TestPickupIncludeErrors(t *testing.T) {
	for _, tc := range []struct {
		name, include, want string
	}{
		{"no physics", `interact = "pickup"`, "needs physics mode"},
		{"pieces", "interact = \"pickup\"\n[include.physics]\nmode = \"pieces\"", "needs physics mode"},
		{"unknown", "interact = \"poke\"\n[include.physics]\nmode = \"compound\"", "unknown interact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTemp(t, dir, "bottle.toml", pickupBottle)
			path := writeTemp(t, dir, "scene.toml", "[[include]]\nfile = \"bottle.toml\"\nat = [0, 0, 0]\n"+tc.include+"\n")
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// A torus in a pickup rides its body: the pickup and the physics group carry
// the same torus span, shifted past the tori placed before it.
func TestPickupIncludeWithTorus(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "hoop.toml", `
[[cylinder]]
material = "diffuse"
pos = [0, 0, 0]
anchor = [0.5, 0, 0.5]
width = 0.05
height = 0.5

[[torus]]
material = "diffuse"
center = [0, 0.25, 0]
major = 0.2
minor = 0.02
`)
	path := writeTemp(t, dir, "scene.toml", `
[[torus]]
material = "diffuse"
center = [5, 1, 0]
major = 0.5
minor = 0.1

[[include]]
file = "hoop.toml"
at = [2, 0, 0]
interact = "pickup"
[include.physics]
mode = "compound"
`)
	sc, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.PhysicsGroups) != 1 {
		t.Fatalf("physics groups = %d, want 1", len(sc.PhysicsGroups))
	}
	g := sc.PhysicsGroups[0].Body
	if g.Tori != [2]int{1, 2} {
		t.Fatalf("body tori = %v, want [1 2]", g.Tori)
	}
	for _, ia := range sc.Interactables {
		if ia.Handler == "pickup" {
			if ia.Pickup.Tori != g.Tori || ia.Pickup.Cylinders != g.Cylinders {
				t.Fatalf("pickup tori %v cylinders %v, body tori %v cylinders %v",
					ia.Pickup.Tori, ia.Pickup.Cylinders, g.Tori, g.Cylinders)
			}
			return
		}
	}
	t.Fatal("no pickup interactable")
}
