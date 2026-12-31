package door

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
)

// Two copies of a chest whose lid hinges on a horizontal axis, one of them
// turned by 90 degrees: both lids open upwards about their own back edge, and
// the copies do not share an id.
func TestLidHingeTurnsWithItsObject(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("lid.toml", "[[box]]\nmaterial = \"diffuse\"\nalbedo = [0.5, 0.5, 0.5]\npos = [0, 1, 0]\nanchor = [0.5, 0, 0.5]\nsize = [2, 0.1, 1]\n")
	write("chest.toml", "[[door]]\nid = \"lid\"\nhinge = [0, 1, -0.5]\naxis = \"x\"\nopen_sign = -1\npanel_file = \"lid.toml\"\n")
	sc, err := sceneio.Load(write("scene.toml", `
[[include]]
file = "chest.toml"
transform_origin = [0, 0, 0]
at = [0, 0, 0]
[[include]]
file = "chest.toml"
transform_origin = [0, 0, 0]
at = [10, 0, 0]
rotate_y = 90
`))
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager()
	if err := m.Instantiate(sc); err != nil {
		t.Fatal(err)
	}
	if a, b := sc.DoorSpecs[0].ID, sc.DoorSpecs[1].ID; a == b {
		t.Errorf("both copies have id %q", a)
	}
	far := vec.New(0, -1e6, 0)
	for i := range m.agents {
		m.agentToggle(&m.agents[i], far)
	}
	for i := 0; i < 180; i++ {
		m.Update(sc, far, far.Y, far.Y, 1.0/60)
	}
	for i := range m.agents {
		p := m.agents[i].Panels[0]
		mn, mx := sc.Boxes[p.Geom.PrimaryBox()].WorldBounds()
		if math.Abs(mn.Y-1) > 1e-6 || math.Abs(mx.Y-2) > 1e-6 {
			t.Errorf("copy %d: open lid spans y %.3f..%.3f, want 1..2", i, mn.Y, mx.Y)
		}
	}
}
