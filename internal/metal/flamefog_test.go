package metal

import (
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// Haze dims a flame by the air in front of it only: one held up close is as
// bright against an open, hazy sky as against a wall just behind it.
func TestHazeBehindAFlameDoesNotHideIt(t *testing.T) {
	if !Supported() {
		t.Skip("no ray-tracing capable Metal device")
	}
	const w, h = 128, 80
	r, err := New(w, h)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Release()
	cam := camera.New()
	cam.Pos = vec.New(0, 1.5, 0)
	fwd, _, _ := cam.Basis()
	at := cam.Pos.Add(fwd.Scale(1)).Sub(vec.New(0, 0.15, 0))
	frame := func(wall, flame, aa bool) []byte {
		sc := &scene.Scene{Fog: &scene.Fog{Density: 0.05, Albedo: vec.New(1, 1, 1)}}
		if wall {
			c := cam.Pos.Add(fwd.Scale(3))
			sc.Boxes = []scene.Box{{Min: c.Sub(vec.New(3, 3, 0.1)), Max: c.Add(vec.New(3, 3, 0.1)),
				Surface: scene.Surface{Albedo: vec.New(0.01, 0.01, 0.01)}}}
		}
		sc.Campfires = []scene.Campfire{{Center: at, Color: vec.New(1, 1, 1), Brightness: 0.001, Range: 1,
			Lights: 1, Flame: true, FlameScale: 0.3, Off: !flame}}
		buf := make([]byte, w*h*4)
		for range 12 {
			r.Render(buf, cam, &render.View{Scene: sc, Time: 1, Shadow: true, ColorQuant: 3, MaxBounceDepth: 4, MetalFXAA: aa}, 1)
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		if !r.fog.on {
			t.Fatal("no haze")
		}
		return buf
	}
	// What the flame adds to the red channel, where it is brightest.
	adds := func(wall, aa bool) int {
		with, without := frame(wall, true, aa), frame(wall, false, aa)
		most := 0
		for i := 0; i < len(with); i += 4 {
			most = max(most, int(with[i])-int(without[i]))
		}
		return most
	}
	for _, aa := range []bool{false, true} {
		sky, wall := adds(false, aa), adds(true, aa)
		t.Logf("MetalFX AA %v: the flame adds %d over the sky, %d over a wall", aa, sky, wall)
		if wall < 40 {
			t.Fatalf("the flame is not in the picture")
		}
		if float64(sky) < 0.8*float64(wall) {
			t.Errorf("MetalFX AA %v: the haze behind the flame hides it", aa)
		}
	}
}
