package metal

import (
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/sceneio"
)

// A thin pane shifts a slanted view by a few millimetres at most: a ray leaves it
// in the direction it came. A glowing bar close behind the pane, looked at from
// the side, must stay where it is without the pane.
func TestThinGlassDoesNotBendTheView(t *testing.T) {
	if !Supported() {
		t.Skip("no ray-tracing capable Metal device")
	}
	const w, h = 128, 80
	centre := func(pane string) float64 {
		toml := `
[[box]]
material = "emit"
albedo = [2, 2, 2]
pos = [0, 0, -2]
anchor = [0.5, 0.5, 0.5]
size = [0.2, 8, 0.2]
` + pane
		path := filepath.Join(t.TempDir(), "pane.toml")
		if err := os.WriteFile(path, []byte(toml), 0o644); err != nil {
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
		// 45 degrees to the pane, the bar straight ahead.
		cam.Pos.X, cam.Pos.Y, cam.Pos.Z = -3, 0, 1
		cam.Yaw, cam.Pitch = -0.7853981633974483, 0
		view := &render.View{Scene: sc, Mirror: true, ColorQuant: 3, MaxBounceDepth: 4}
		buf := make([]byte, w*h*4)
		for range 3 {
			r.Render(buf, cam, view, 1)
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		sum, at := 0.0, 0.0
		for x := range w {
			v := float64(buf[(h/2*w+x)*4])
			if v > 100 {
				sum += v
				at += v * float64(x)
			}
		}
		if sum == 0 {
			t.Fatal("the bar is not in view")
		}
		return at / sum
	}
	open := centre("")
	glazed := centre(`
[[box]]
material = "glass"
thin = true
albedo = [1, 1, 1]
transmit = 0.95
ior = 1.5
pos = [0, 0, -1.5]
anchor = [0.5, 0.5, 0.5]
size = [12, 8, 0.01]
`)
	t.Logf("bar at column %.2f, through the pane %.2f", open, glazed)
	if d := glazed - open; d < -1 || d > 1 {
		t.Errorf("the pane moves the view: column %.2f, without it %.2f", glazed, open)
	}
}
