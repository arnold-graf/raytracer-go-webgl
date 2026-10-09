package sceneio_test

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"raytracer/internal/sceneio"
)

// A pickup inside an instanced template cannot live in the template's shared
// geometry: each placement has to get a chair of its own, with a physics body
// behind its pickup, where the template would have put it.

const pickupChair = `[[box]]
material = "diffuse"
pos = [0, 0, 0]
size = [0.4, 0.4, 0.4]
`

// pickupCell has direct geometry, so instancing it makes it a template.
const pickupCell = `[[box]]
material = "diffuse"
pos = [0, 0, 0]
size = [2, 1, 0.1]

[[include]]
file = "chair.toml"
transform_origin = [0, 0, 0]
at = [1, 0, 0]
interact = "pickup"
[include.physics]
mode = "compound"
`

func writePickupScene(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "top.toml")
}

// pickupXs loads top and returns the min-x of every pickup's box, sorted,
// after checking each pickup has a physics body over the same primitives.
func pickupXs(t *testing.T, top string) []float64 {
	t.Helper()
	sc, err := sceneio.Load(top)
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[[2]int]bool{}
	for _, b := range sc.DynamicBodies {
		bodies[b.Boxes] = true
	}
	var xs []float64
	for _, ia := range sc.Interactables {
		if ia.Handler != "pickup" {
			continue
		}
		r := ia.Pickup.Boxes
		if !bodies[r] {
			t.Fatalf("pickup over boxes %v has no physics body", r)
		}
		if r[1]-r[0] != 1 {
			t.Fatalf("pickup over boxes %v, want one box", r)
		}
		lo, _ := sc.Boxes[r[0]].WorldBounds()
		xs = append(xs, lo.X)
	}
	sort.Float64s(xs)
	return xs
}

func wantXs(t *testing.T, got, want []float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("pickups at x %v, want %v", got, want)
	}
	for i := range want {
		if math.Abs(got[i]-want[i]) > 1e-6 {
			t.Fatalf("pickups at x %v, want %v", got, want)
		}
	}
}

func TestInstancedTemplatePickupPerPlacement(t *testing.T) {
	top := writePickupScene(t, map[string]string{
		"chair.toml": pickupChair,
		"cell.toml":  pickupCell,
		"top.toml": `[[include]]
file = "cell.toml"
transform_origin = [0, 0, 0]
instance = true
at = [0, 0, 0]

[[include]]
file = "cell.toml"
transform_origin = [0, 0, 0]
instance = true
at = [10, 0, 0]
`,
	})
	wantXs(t, pickupXs(t, top), []float64{1, 11})
}

// The chair two includes down: the cluster is the template, the cell an
// ordinary include inside it.
func TestInstancedTemplateNestedPickup(t *testing.T) {
	top := writePickupScene(t, map[string]string{
		"chair.toml": pickupChair,
		"cell.toml":  pickupCell,
		"cluster.toml": `[[box]]
material = "diffuse"
pos = [0, 0, 0]
size = [8, 0.01, 3]

[[include]]
file = "cell.toml"
transform_origin = [0, 0, 0]
at = [0, 0, 0]

[[include]]
file = "cell.toml"
transform_origin = [0, 0, 0]
at = [5, 0, 0]
`,
		"top.toml": `[[include]]
file = "cluster.toml"
transform_origin = [0, 0, 0]
instance = true
at = [0, 0, 0]

[[include]]
file = "cluster.toml"
transform_origin = [0, 0, 0]
instance = true
at = [100, 0, 0]
`,
	})
	wantXs(t, pickupXs(t, top), []float64{1, 6, 101, 106})
}

// A layout (includes only) is expanded rather than templated: its own pickup
// child is placed directly, and its cell child's pickup through the cell's
// template.
func TestInstancedLayoutPickup(t *testing.T) {
	top := writePickupScene(t, map[string]string{
		"chair.toml": pickupChair,
		"cell.toml":  pickupCell,
		"layout.toml": `[[include]]
file = "cell.toml"
transform_origin = [0, 0, 0]
at = [0, 0, 0]

[[include]]
file = "chair.toml"
transform_origin = [0, 0, 0]
at = [3, 0, 0]
interact = "pickup"
[include.physics]
mode = "compound"
`,
		"top.toml": `[[include]]
file = "layout.toml"
transform_origin = [0, 0, 0]
instance = true
at = [0, 0, 0]

[[include]]
file = "layout.toml"
transform_origin = [0, 0, 0]
instance = true
at = [50, 0, 0]
`,
	})
	wantXs(t, pickupXs(t, top), []float64{1, 3, 51, 53})
}
