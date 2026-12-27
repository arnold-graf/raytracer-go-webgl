package sceneio

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"raytracer/internal/vec"
)

// A [[fog_box]] goes where its file is included, turned with it.
func TestFogBoxFollowsInclude(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	room := "[[fog_box]]\npos = [1, 0, 2]\nsize = [4, 2, 6]\ndensity = 0.1\n"
	write("room.toml", room)
	root := write("root.toml", "[[include]]\nfile = \"room.toml\"\nat = [100, 5, 0]\nrotate_y = 180\ntransform_origin = [0, 0, 0]\n")
	s, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.FogBoxes) != 1 {
		t.Fatalf("%d boxes", len(s.FogBoxes))
	}
	b := s.FogBoxes[0]
	if d := b.Center.Sub(vec.New(97, 6, -5)).Len(); d > 1e-9 {
		t.Errorf("center %v", b.Center)
	}
	if d := b.HX.Add(vec.New(2, 0, 0)).Len(); d > 1e-9 || b.Density != 0.1 || b.AttenuateLights {
		t.Errorf("box %+v", b)
	}
	if _, err := Load(write("many.toml", strings.Repeat(room, 9))); err == nil {
		t.Error("nine boxes load")
	}
}
