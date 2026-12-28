package sceneio

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/scene"
)

func loadArch(t *testing.T, toml string) (*scene.Scene, error) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "s.toml")
	if err := os.WriteFile(f, []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(f)
}

func TestArchDefaults(t *testing.T) {
	sc, err := loadArch(t, `
[[box]] # a wall along z
material = "diffuse"
albedo = [1, 1, 1]
pos = [0, 0, 0]
size = [0.5, 4, 6]
[[box.hole]]
pos = [-1, -1, 1]
size = [2, 4, 2]
arch = 1
[[box]] # a pane
material = "diffuse"
albedo = [1, 1, 1]
pos = [0, 0, 0]
size = [1, 3, 0.1]
arch = 0.8
[[torus]]
material = "diffuse"
albedo = [1, 1, 1]
center = [0, 0, 0]
major = 1
minor = 0.1
arc = [90, 180]
`)
	if err != nil {
		t.Fatal(err)
	}
	h := sc.Boxes[0].Holes[0].Arch
	if !h.AlongX || h.Rise != 1 || math.Abs(h.K-0.5) > 1e-9 {
		t.Errorf("hole through a wall along z: %+v, want a semicircle along x", h)
	}
	if a := sc.Boxes[1].Arch; a.AlongX || a.K <= 0.5/(2*0.8) {
		t.Errorf("pane: %+v, want a pointed arch along z", a)
	}
	if tr := sc.Tori[0]; tr.ArcFrom != 90 || tr.ArcSweep != 90 {
		t.Errorf("torus arc from %v through %v", tr.ArcFrom, tr.ArcSweep)
	}
}

func TestArchErrors(t *testing.T) {
	const box = "[[box]]\nmaterial = \"diffuse\"\nalbedo = [1, 1, 1]\npos = [0, 0, 0]\nsize = [2, 3, 0.5]\n"
	if _, err := loadArch(t, box+"arch = 1\n"); err != nil {
		t.Fatal(err)
	}
	for _, extra := range []string{
		"arch = 4",
		"arch = 1.5\narch_shape = \"round\"",
		"arch_shape = \"pointed\"",
		"arch = 1\narch_axis = \"y\"",
		"arch = 1\narch_radius = 0.5",
	} {
		if _, err := loadArch(t, box+extra+"\n"); err == nil {
			t.Errorf("accepted %q", extra)
		}
	}
}
