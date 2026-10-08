package sceneio

import (
	"strings"
	"testing"
)

// The vector spelling (pos / center / anchor / size) must place a primitive
// exactly where the equivalent per-axis scalar fields do.
func TestVectorPlacementMatchesScalars(t *testing.T) {
	cases := []struct{ name, scalar, vector string }{
		{"pos corner", `
pos_x = -1.5
pos_y = 0.25
pos_z = 2.0
width = 0.6
height = 1.2
depth = 0.3`, `
pos = [-1.5, 0.25, 2.0]
size = [0.6, 1.2, 0.3]`},
		{"center", `
center_x = 0.1
center_y = 1.0
center_z = -0.7
width = 0.6
height = 1.2
depth = 0.3`, `
center = [0.1, 1.0, -0.7]
size = [0.6, 1.2, 0.3]`},
		{"mixed axes via anchor", `
center_x = 0.1
pos_y = 0.4
center_z = -0.7
width = 0.6
height = 1.2
depth = 0.3`, `
pos = [0.1, 0.4, -0.7]
anchor = [0.5, 0, 0.5]
size = [0.6, 1.2, 0.3]`},
	}
	for _, c := range cases {
		load := func(fields string) *[2][3]float64 {
			src := "[[box]]\nmaterial = \"diffuse\"" + fields + `
[[box.hole]]` + strings.ReplaceAll(fields, "0.6", "0.2") + "\n"
			s, err := Decode([]byte(src))
			if err != nil {
				t.Fatalf("%s: %v\n%s", c.name, err, src)
			}
			b := s.Boxes[0]
			h := b.Holes[0]
			return &[2][3]float64{
				{b.Min.X, b.Min.Y, b.Min.Z},
				{h.Min.X, h.Max.Y, h.Max.Z},
			}
		}
		if a, b := load(c.scalar), load(c.vector); *a != *b {
			t.Errorf("%s: scalar %v, vector %v", c.name, *a, *b)
		}
	}
}

func TestVectorPlacementOnCylinderAndCone(t *testing.T) {
	s, err := Decode([]byte(`
[[cylinder]]
pos = [0.0, 1.0, 0.0]
anchor = [0.5, 0, 0.5]
width = 0.4
height = 2.0
material = "diffuse"

[[cone]]
center = [3.0, 1.0, 0.0]
width = 1.0
height = 2.0
material = "diffuse"
`))
	if err != nil {
		t.Fatal(err)
	}
	c := s.Cylinders[0]
	if c.CX != 0 || c.CZ != 0 || c.YMin != 1 || c.YMax != 3 {
		t.Fatalf("cylinder = %+v", c)
	}
	k := s.Cones[0]
	if k.CX != 3 || k.YBase != 0 || k.YTip != 2 {
		t.Fatalf("cone = %+v", k)
	}
}

func TestVectorPlacementRejectsMixedSpellings(t *testing.T) {
	bad := map[string]string{
		"pos and center":      "pos = [0, 0, 0]\ncenter = [0, 0, 0]\nsize = [1, 1, 1]",
		"pos and pos_x":       "pos = [0, 0, 0]\npos_x = 1\nsize = [1, 1, 1]",
		"anchor without pos":  "center = [0, 0, 0]\nanchor = [0.5, 0, 0.5]\nsize = [1, 1, 1]",
		"size and width":      "pos = [0, 0, 0]\nsize = [1, 1, 1]\nwidth = 1",
		"center and center_y": "center = [0, 0, 0]\ncenter_y = 1\nsize = [1, 1, 1]",
	}
	for name, fields := range bad {
		if _, err := Decode([]byte("[[box]]\nmaterial = \"diffuse\"\n" + fields + "\n")); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
