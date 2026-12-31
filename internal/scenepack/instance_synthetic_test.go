package scenepack

import (
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/texture"
)

// movingInstancedScene has a fixed box, a body that moves (sphere, box and
// cylinder), a second fixed box behind it in the box list, and one template
// placed twice. Each primitive's red albedo names it.
func movingInstancedScene(t *testing.T) *scene.Scene {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"post.toml": `
[[box]]
pos = [0, 0, 0]
size = [1, 1, 1]
material = "diffuse"
albedo = [0.6, 0, 0]
texture_front = "capture_up"

[[cone]]
pos = [0, 1, 0]
width = 2
height = 2
material = "diffuse"
albedo = [0.7, 0, 0]
`,
		"scene.toml": `
[[sphere]]
center = [0, 2, 0]
radius = 0.2
material = "diffuse"
albedo = [0.3, 0, 0]

[[box]]
pos = [0, 0, 0]
size = [1, 1, 1]
material = "diffuse"
albedo = [0.1, 0, 0]
texture_front = "capture_forward"

[[box]]
pos = [2, 0, 0]
size = [1, 1, 1]
material = "diffuse"
albedo = [0.4, 0, 0]
texture_front = "capture_left"

[[box]]
pos = [4, 0, 0]
size = [1, 1, 1]
material = "diffuse"
albedo = [0.2, 0, 0]
texture_front = "capture_right"

[[cylinder]]
pos = [0, 0, 3]
width = 0.4
height = 1
material = "diffuse"
albedo = [0.5, 0, 0]

[[include]]
file = "post.toml"
at = [0, 0, -10]
instance = true

[[include]]
file = "post.toml"
at = [0, 0, -20]
instance = true
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := sceneio.Load(filepath.Join(dir, "scene.toml"))
	if err != nil {
		t.Fatal(err)
	}
	s.DynamicBodies = append(s.DynamicBodies, scene.DynamicBody{
		Name: "mover", Spheres: [2]int{0, 1}, Boxes: [2]int{1, 2}, Cylinders: [2]int{0, 1},
	})
	return s
}

func TestInstancedPackHoldsEachPrimitiveOnce(t *testing.T) {
	s := movingInstancedScene(t)
	prims, _, _, bvhN, blkN, isp, dyn, ok := packInstancedScene(s)
	if !ok {
		t.Fatal("packInstancedScene failed")
	}
	count := map[float32]int{}
	for _, p := range prims {
		count[p.Albedo[0]]++
	}
	for _, id := range []float32{0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7} {
		if count[id] != 1 {
			t.Errorf("primitive %v is packed %d times, want once", id, count[id])
		}
	}
	if len(prims) != 7 {
		t.Errorf("prims = %d, want 7", len(prims))
	}
	for _, m := range []struct {
		name string
		idx  map[int]int
		at   int
		id   float32
	}{{"sphere", dyn.sphere, 0, 0.3}, {"box", dyn.box, 1, 0.4}, {"cylinder", dyn.cylinder, 0, 0.5}} {
		gi, ok := m.idx[m.at]
		if len(m.idx) != 1 || !ok || prims[gi].Albedo[0] != m.id {
			t.Errorf("moving %s map = %v, want one entry pointing at %v", m.name, m.idx, m.id)
		}
	}
	if len(isp.templates) != 1 || len(isp.instances) != 2 {
		t.Fatalf("templates, instances = %d, %d, want 1, 2", len(isp.templates), len(isp.instances))
	}
	if first := prims[isp.templates[0].PrimBase]; first.Albedo[0] != 0.6 {
		t.Errorf("template starts at primitive %v, want its box", first.Albedo[0])
	}
	if bvhN == 0 || blkN == 0 || isp.instNodeCount == 0 {
		t.Errorf("tree sizes = %d, %d, %d, want none empty", bvhN, blkN, isp.instNodeCount)
	}
}

func TestFaceTexturesFollowTheirBoxes(t *testing.T) {
	s := movingInstancedScene(t)
	prims, ok := PackInstancedScene(s)
	if !ok {
		t.Fatal("PackInstancedScene failed")
	}
	faces := PackSceneFaceTextures(s, prims)
	if len(faces) != len(prims)*BoxFacesPerPrim {
		t.Fatalf("face slots = %d, want %d", len(faces), len(prims)*BoxFacesPerPrim)
	}
	want := map[float32]uint32{
		0.1: texture.CaptureForward, 0.4: texture.CaptureLeft,
		0.2: texture.CaptureRight, 0.6: texture.CaptureUp,
	}
	for i, p := range prims {
		var got uint32
		for _, f := range faces[i*BoxFacesPerPrim : (i+1)*BoxFacesPerPrim] {
			if texture.IsCapture(int(f)) {
				got = f
			}
		}
		if got != want[p.Albedo[0]] {
			t.Errorf("primitive %v shows texture %d, want %d", p.Albedo[0], got, want[p.Albedo[0]])
		}
	}
}
