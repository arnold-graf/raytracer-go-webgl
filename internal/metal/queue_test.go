package metal

import (
	"math"
	"path/filepath"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
)

// A frame queued behind the one the GPU is rendering must come out as if it had
// waited: nothing it writes may reach the earlier frame, moving bodies, refits,
// rebuilds and scene changes included.
func TestQueuedFramesMatchWaitingOnes(t *testing.T) {
	if !Supported() {
		t.Skip("no ray-tracing capable Metal device")
	}
	t.Setenv("RAYTRACER_NO_SHADER_SPECIALIZE", "1")
	const w, h, frames = 192, 120, 110 // past accelRebuildEvery
	run := func(queue string) (out [][]byte, queued int) {
		t.Setenv("RT_QUEUE", queue)
		sc, err := sceneio.Load(filepath.Join("..", "..", "scenes", "default.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if len(sc.Spheres) < 2 {
			t.Skip("no spheres to move")
		}
		sc.DynamicBodies = append(sc.DynamicBodies, scene.DynamicBody{Name: "moving", Spheres: [2]int{0, 2}})
		sc.Touch()
		r, err := New(w, h)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Release()
		r.SetPipelined(true)
		cam := camera.New()
		cam.Pos, cam.Yaw, cam.Pitch = sc.Start.Pos, sc.Start.Yaw, sc.Start.Pitch
		view := &render.View{Scene: sc, Shadow: true, Mirror: true, BounceRays: 1, BounceTemporal: true,
			BounceAtrous: 3, ColorQuant: 3, MaxBounceDepth: 4, MetalFXAA: true}
		rest := sc.Spheres[0].Center
		buf := make([]byte, w*h*4)
		for i := 0; i < frames; i++ {
			view.Time = float64(i) / 60
			cam.Yaw += 0.01
			sc.Spheres[0].Center.Y = rest.Y + 0.3*math.Sin(float64(i)*0.2)
			sc.TouchTransforms()
			if i == 50 {
				sc.Touch()
			}
			r.Render(buf, cam, view, 1)
			if err := r.Err(); err != nil {
				t.Fatalf("frame %d: %v", i, err)
			}
			out = append(out, append([]byte(nil), buf...))
		}
		return out, r.queued
	}
	want, _ := run("0")
	got, queued := run("1")
	if queued < frames/2 {
		t.Errorf("only %d of %d frames were queued", queued, frames)
	}
	diff := func(a, b []byte) (n int) {
		for i := range a {
			if d := int(a[i]) - int(b[i]); d > 8 || d < -8 {
				n++
			}
		}
		return
	}
	for i := range want {
		if d := diff(want[i], got[i]); d > w*h/100 {
			t.Fatalf("frame %d: %d values differ from the waiting frame", i, d)
		}
	}
}
