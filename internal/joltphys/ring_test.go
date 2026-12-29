package joltphys

import (
	"math"
	"testing"

	"raytracer/internal/scene"
)

// The colliders of a solid ring stay inside it and miss at most a sliver of it.
func TestRingSegments(t *testing.T) {
	if n := len(ringSegments(&scene.Ring{Radius: 3, Height: 0.1})); n != 0 {
		t.Fatalf("a hoop without a wall got %d colliders", n)
	}
	r := &scene.Ring{CX: 5, CY: 1, CZ: -2, Radius: 13.5, Height: 0.9, Thickness: 2}
	reach, near := 0.0, math.Inf(1)
	for _, b := range ringSegments(r) {
		for _, p := range boxCornerPoints(b, float32(r.HalfHeight()), b.Min.Add(b.Max).Scale(0.5)) {
			d := math.Hypot(p.X-r.CX, p.Z-r.CZ)
			reach, near = math.Max(reach, d), math.Min(near, d)
		}
	}
	if math.Abs(reach-14.5) > 0.03 || near < 12.5-1e-6 || near > 12.55 {
		t.Fatalf("colliders span %.3f to %.3f, want 12.5 to 14.5", near, reach)
	}
}
