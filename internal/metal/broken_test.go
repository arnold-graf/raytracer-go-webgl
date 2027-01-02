package metal

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
)

// Broken walls and chipped stones are walked by the shader and, for collision
// and picking, by Go. Both must see the same outline.
func TestBrokenAndChippedOutlinesMatchGo(t *testing.T) {
	if !Supported() {
		t.Skip("no ray-tracing capable Metal device")
	}
	const w, h = 200, 126
	const mat = "material = \"diffuse\"\nalbedo = [0.9, 0.9, 0.9]\n"
	const env = "[environment]\nsky = \"clear\"\nambient_sky = [3, 3, 3]\nambient_ground = [3, 3, 3]\n"
	shot := func(parts string, yaw float64) ([]byte, *scene.Scene, *camera.Camera) {
		path := filepath.Join(t.TempDir(), "s.toml")
		if err := os.WriteFile(path, []byte(env+parts), 0o644); err != nil {
			t.Fatal(err)
		}
		sc, err := sceneio.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		r, err := New(w, h)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Release()
		cam := camera.New()
		cam.Pos = vec.V{X: 9 * math.Sin(yaw), Y: 0.5, Z: 9 * math.Cos(yaw)}
		cam.Yaw, cam.Pitch = yaw, 0
		buf := make([]byte, w*h*4)
		for range 3 {
			r.Render(buf, cam, &render.View{Scene: sc, Mirror: true, ColorQuant: 3, MaxBounceDepth: 2}, 1)
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		return buf, sc, cam
	}
	for name, parts := range map[string]string{
		"wall":  "[[box]]\npos = [-3, -2, -0.3]\nsize = [6, 5, 0.6]\nbroken = 3.5\nbroken_lean = 0.4\nbroken_seed = 5\n" + mat + "[[box.hole]]\npos = [-0.5, -1, -2]\nsize = [1, 1.5, 4]\n",
		"stone": "[[box]]\npos = [-2, -1.5, -1.5]\nsize = [4, 3, 3]\nchip = 0.5\nchip_seed = 9\n" + mat,
	} {
		for _, yaw := range []float64{0, 0.7} {
			got, sc, cam := shot(parts, yaw)
			none, _, _ := shot("", yaw)
			fwd, right, up := cam.Basis()
			drawn, off := 0, 0
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					u, v := (2*(float64(x)+0.5)/w - 1), (1 - 2*(float64(y)+0.5)/h)
					ray := cam.Ray(fwd, right, up, u, v, float64(w)/h, camera.FOVScale)
					d := sc.Boxes[0].Intersect(ray)
					want := d > 0 && !math.IsInf(d, 1)
					i := 4 * (y*w + x)
					have := false
					for c := range 3 {
						if e := int(got[i+c]) - int(none[i+c]); e > 24 || e < -24 {
							have = true
						}
					}
					if want {
						drawn++
					}
					if want != have {
						off++
					}
				}
			}
			t.Logf("%s %v: %d pixels, %d differ", name, yaw, drawn, off)
			if drawn < 1000 || off > drawn/40 {
				t.Errorf("%s from %v: %d of %d pixels differ from Go's outline", name, yaw, off, drawn)
			}
		}
	}
}
