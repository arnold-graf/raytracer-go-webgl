package sceneio

import (
	"math"
	"path/filepath"
	"testing"
)

// Two clusters of three trees share one template, however deep the instancing
// is nested, and every tree still exists as real geometry for the CPU side.
func TestNestedInstancesShareOneTemplate(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"tree.toml": `
[[cone]]
pos = [0, 0, 0]
width = 2
height = 2
material = "diffuse"
albedo = [0, 1, 0]
`,
		"cluster.toml": `
[[include]]
file = "tree.toml"
at = [-3, 0, 0]
instance = true

[[include]]
file = "tree.toml"
at = [0, 0, 0]
instance = true

[[include]]
file = "tree.toml"
at = [3, 0, 0]
instance = true
`,
		"scene.toml": `
[[include]]
file = "cluster.toml"
at = [0, 0, -10]
instance = true

[[include]]
file = "cluster.toml"
at = [0, 0, 10]
rotate_y = 40
instance = true
`,
	})
	s, err := Load(filepath.Join(dir, "scene.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !s.HasInstancing() {
		t.Fatal("no instancing catalog")
	}
	cat := s.Instancing()
	if len(cat.Templates) != 1 || len(cat.Placements) != 6 {
		t.Fatalf("templates, placements = %d, %d, want 1, 6", len(cat.Templates), len(cat.Placements))
	}
	if len(s.Cones) != 6 {
		t.Fatalf("materialized cones = %d, want 6", len(s.Cones))
	}
}

func TestRotatedIncludeTurnsItsTerrainPad(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"site.toml": `
[[terrain]]
[[terrain.pad]]
center = [0, 0]
half = [5, 3]
level = 0
absolute = true
margin = 2
`,
		"scene.toml": `
[[terrain]]
origin = [-20, 0, -20]
size = [40, 40]
base = 0
detail = 0

[[include]]
file = "site.toml"
transform_origin = [0, 0, 0]
at = [4, 0, -6]
rotate_y = -45
`,
	})
	s, err := Load(filepath.Join(dir, "scene.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Terrains) != 1 || len(s.Terrains[0].Pads) != 1 {
		t.Fatalf("terrains = %+v, want one with one pad", s.Terrains)
	}
	p := s.Terrains[0].Pads[0]
	if math.Abs(p.Angle+math.Pi/4) > 1e-6 {
		t.Fatalf("pad angle = %v, want -45 degrees", p.Angle)
	}
	if math.Abs(p.CenterX-4) > 1e-6 || math.Abs(p.CenterZ+6) > 1e-6 {
		t.Fatalf("pad centre = %v, %v, want 4, -6", p.CenterX, p.CenterZ)
	}
}
