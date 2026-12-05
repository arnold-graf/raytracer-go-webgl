package sceneio_test

import (
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/sceneio"
)

// A door with open_when is driven by state: it carries the key and offers no
// use prompt.
func TestDoorOpenWhenHasNoInteract(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "panel.toml"), []byte(`
[[box]]
pos = [0, 0, 0]
size = [1, 0.05, 1]
material = "diffuse"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "main.toml")
	if err := os.WriteFile(path, []byte(`
[[door]]
id = "trap"
panel_file = "panel.toml"
hinge = [0, 0, 0]
axis = "x"
open_when = "lever_pulled"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	sc, err := sceneio.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.DoorSpecs) != 1 {
		t.Fatalf("doors = %d", len(sc.DoorSpecs))
	}
	d := sc.DoorSpecs[0]
	if d.OpenWhen != "lever_pulled" || d.Interact != nil {
		t.Fatalf("open_when = %q, interact = %v; want the key and no interact", d.OpenWhen, d.Interact)
	}
}
