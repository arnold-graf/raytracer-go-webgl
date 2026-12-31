package metal

import (
	"path/filepath"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/sceneio"
)

// View.NoFog takes the haze out of a running renderer and puts it back.
func TestNoFogTogglesTheHaze(t *testing.T) {
	if !Supported() {
		t.Skip("no ray-tracing capable Metal device")
	}
	sc, err := sceneio.Load(filepath.Join("..", "..", "scenes", "test", "fog-shafts.toml"))
	if err != nil {
		t.Fatal(err)
	}
	const w, h = 128, 80
	r, err := New(w, h)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Release()
	cam := camera.New()
	cam.Pos, cam.Yaw, cam.Pitch = sc.Start.Pos, sc.Start.Yaw, sc.Start.Pitch
	// The mean once the haze and the bounce light's history have settled, which
	// takes over 100 frames after a switch.
	mean := func(off bool) float64 {
		view := &render.View{Scene: sc, Shadow: true, Mirror: true, NoFog: off, BounceRays: 1, BounceTemporal: true,
			BounceAtrous: 2, ColorQuant: 3, MaxBounceDepth: 4}
		buf := make([]byte, w*h*4)
		for range 200 {
			r.Render(buf, cam, view, 1)
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		if r.fog.on == off {
			t.Errorf("NoFog %v: haze passes on = %v", off, r.fog.on)
		}
		sum := 0
		for i, v := range buf {
			if i%4 != 3 {
				sum += int(v)
			}
		}
		return float64(sum) / (w * h * 3)
	}
	on, off, again := mean(false), mean(true), mean(false)
	t.Logf("mean level: on %.2f, off %.2f, on again %.2f", on, off, again)
	if d := on - off; d*d < 1 {
		t.Errorf("fog off looks the same as on: %.2f and %.2f", off, on)
	}
	if d := again - on; d*d > 0.25 {
		t.Errorf("fog did not come back as it was: %.2f, then %.2f", on, again)
	}
}
