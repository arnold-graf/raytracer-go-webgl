package sceneio

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// chainString renders a source chain as "file:line kind <- file:line kind".
func chainString(id int32) string {
	var parts []string
	for _, r := range scene.SourceChain(id) {
		parts = append(parts, fmt.Sprintf("%s:%d %s", filepath.Base(r.File), r.Line, r.Kind))
	}
	return strings.Join(parts, " <- ")
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSourceLinesThroughExpansionAndIncludes checks that each primitive names
// its authored line even after [props] stripping and loop unrolling, and that
// includes, instanced includes and door panels hang under the placing line.
func TestSourceLinesThroughExpansionAndIncludes(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		// Line numbers matter: the leading newline makes [props] line 2.
		"leaf.toml": `
[props]
n = 2

# for i in range(n)
[[box]]
material = "diffuse"
pos_x = 'i * 2'
pos_y = 0.0
pos_z = 0.0
width = 1.0
height = 1.0
depth = 1.0
# endfor

[[sphere]]
material = "diffuse"
center = [0.0, 3.0, 0.0]
radius = 0.5
`,
		"mid.toml": `
[[cylinder]]
material = "diffuse"
pos_x = 0.0
pos_y = 0.0
pos_z = 0.0
width = 0.2
height = 1.0

[[include]]
file = "leaf.toml"
at = [5.0, 0.0, 0.0]
`,
		"tree.toml": `
[[cone]]
material = "diffuse"
pos_x = 0.0
pos_y = 0.0
pos_z = 0.0
width = 1.0
height = 2.0
`,
		"panel.toml": `
[[box]]
material = "diffuse"
pos_x = 0.0
pos_y = 0.0
pos_z = 0.0
width = 1.0
height = 2.0
depth = 0.08
`,
		"scene.toml": `
[[include]]
file = "mid.toml"
at = [0.0, 0.0, 10.0]

[[include]]
file = "tree.toml"
at = [20.0, 0.0, 0.0]
instance = true

[[door]]
id = "d1"
panel_file = "panel.toml"
hinge = [0.0, 0.0, 0.0]
`,
	})
	s, err := Load(filepath.Join(dir, "scene.toml"))
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, b := range s.Boxes {
		got = append(got, chainString(b.Src))
	}
	want := []string{
		"panel.toml:2 box <- scene.toml:11 door",
		"leaf.toml:6 box <- mid.toml:10 include <- scene.toml:2 include",
		"leaf.toml:6 box <- mid.toml:10 include <- scene.toml:2 include",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("box chains:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	checks := []struct {
		name string
		src  int32
		want string
	}{
		{"sphere", s.Spheres[0].Src, "leaf.toml:16 sphere <- mid.toml:10 include <- scene.toml:2 include"},
		{"cylinder", s.Cylinders[0].Src, "mid.toml:2 cylinder <- scene.toml:2 include"},
		{"instanced cone", s.Cones[0].Src, "tree.toml:2 cone <- scene.toml:6 include"},
	}
	for _, c := range checks {
		if got := chainString(c.src); got != c.want {
			t.Errorf("%s chain = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestPickPrimitiveReportsSource casts a ray at a loaded box and expects its
// source back.
func TestPickPrimitiveReportsSource(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"scene.toml": `
[[box]]
material = "diffuse"
pos_x = 0.0
pos_y = 0.0
pos_z = 5.0
width = 1.0
height = 1.0
depth = 1.0

[[sphere]]
material = "diffuse"
center = [0.5, 0.5, 9.0]
radius = 0.5
`})
	s, err := Load(filepath.Join(dir, "scene.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// x/y inside the box whether pos_* is its corner or its center.
	ray := vec.Ray{Origin: vec.New(0.25, 0.25, 0), Dir: vec.New(0, 0, 1)}
	hit, ok := s.PickPrimitive(ray, 100)
	if !ok || hit.Kind != "box" {
		t.Fatalf("hit = %+v, ok = %v; want the box", hit, ok)
	}
	if got := chainString(hit.Src); got != "scene.toml:2 box" {
		t.Errorf("chain = %q", got)
	}
}
