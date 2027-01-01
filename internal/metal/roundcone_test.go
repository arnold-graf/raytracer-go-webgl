package metal

import (
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/sceneio"
)

// A rounded cone must look like the two balls and the open tapered tube it
// stands for, from near and from far off: the same outline, the same shading,
// and no seam where the parts meet.
func TestRoundedConeLooksLikeItsParts(t *testing.T) {
	if !Supported() {
		t.Skip("no ray-tracing capable Metal device")
	}
	const w, h = 160, 100
	const mat = "material = \"diffuse\"\nalbedo = [0.8, 0.5, 0.4]\n"
	const rest = `
[environment]
ambient_sky = [0.2, 0.2, 0.2]
[[light]]
pos = [-4, 4, 4]
color = [1, 1, 1]
brightness = 3
range = 30
`
	shot := func(parts string, dist float64) []byte {
		path := filepath.Join(t.TempDir(), "s.toml")
		if err := os.WriteFile(path, []byte(rest+parts), 0o644); err != nil {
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
		cam.Pos.X, cam.Pos.Y, cam.Pos.Z = 0, 0, dist
		cam.Yaw, cam.Pitch = 0, 0
		buf := make([]byte, w*h*4)
		for range 3 {
			r.Render(buf, cam, &render.View{Scene: sc, Mirror: true, ColorQuant: 3, MaxBounceDepth: 2}, 1)
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		return buf
	}
	// Radii 0.6 and 0.2, centres 1.6 apart: the slope's sine is 0.25, and the
	// tube runs from y = -0.8 + 0.6/4 to y = 0.8 + 0.2/4.
	one := "[[rounded_cone]]\nfrom = [0, -0.8, 0]\nto = [0, 0.8, 0]\nwidth_from = 1.2\nwidth_to = 0.4\n" + mat
	three := "[[sphere]]\ncenter = [0, -0.8, 0]\nradius = 0.6\n" + mat +
		"[[sphere]]\ncenter = [0, 0.8, 0]\nradius = 0.2\n" + mat +
		"[[cylinder]]\npos = [0, -0.65, 0]\nanchor = [0.5, 0, 0.5]\nwidth_bottom = 1.161895\nwidth_top = 0.387298\nheight = 1.5\nopen_min = true\nopen_max = true\n" + mat
	for _, dist := range []float64{3, 40} {
		a, b, none := shot(one, dist), shot(three, dist), shot("", dist)
		off, drawn := 0, 0
		for i := 0; i < len(a); i += 4 {
			d := int(a[i]) - int(b[i])
			if d < -12 || d > 12 {
				off++
			}
			if a[i] != none[i] {
				drawn++
			}
		}
		t.Logf("%v m: %d pixels drawn, %d differ", dist, drawn, off)
		if drawn < 3 {
			t.Errorf("%v m: the rounded cone is not in view", dist)
		}
		if off > drawn/50 {
			t.Errorf("%v m: %d of %d pixels differ from the three parts", dist, off, drawn)
		}
	}
}
