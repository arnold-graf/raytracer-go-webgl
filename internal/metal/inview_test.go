package metal

import (
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/scenepack"
	"raytracer/internal/vec"
)

// The moving bodies' denoiser may only rest while nothing that moves shows.
func TestInView(t *testing.T) {
	cam := camera.New()
	cam.Pos, cam.Yaw, cam.Pitch = vec.New(0, 0, 0), 0, 0
	fwd, right, _ := cam.Basis()
	at := func(p vec.V, r float32) scenepack.AccelLeaf {
		x, y, z := float32(p.X), float32(p.Y), float32(p.Z)
		return scenepack.AccelLeaf{Min: [3]float32{x - r, y - r, z - r}, Max: [3]float32{x + r, y + r, z + r}}
	}
	const aspect = 1.6
	edge := aspect * camera.FOVScale
	for _, c := range []struct {
		name string
		p    vec.V
		r    float32
		want bool
	}{
		{"ahead", fwd.Scale(5), 0.2, true},
		{"behind", fwd.Scale(-5), 0.2, false},
		{"around the camera", vec.V{}, 0.5, true},
		{"just outside, reaching in", fwd.Scale(5).Add(right.Scale(5*edge + 0.1)), 0.2, true},
		{"far to the side", fwd.Scale(5).Add(right.Scale(5*edge + 3)), 0.2, false},
	} {
		if got := inView(cam, aspect, at(c.p, c.r)); got != c.want {
			t.Errorf("%s: inView = %v, want %v", c.name, got, c.want)
		}
	}
}
