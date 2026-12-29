package joltphys

import (
	"math"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// ringSegments is a solid ring as boxes laid round it, one per chord, for the
// static world. None for a hoop without a wall. The boxes reach the outer edge
// at their corners and the inner edge at their middle, so the chords' error,
// at most 2 cm, is a sliver missing from the rim.
func ringSegments(r *scene.Ring) []scene.Box {
	if r.Thickness <= 0 || !r.Collides() {
		return nil
	}
	in, out := r.Radius-r.Thickness/2, r.Radius+r.Thickness/2
	from, sweep := r.ArcFrom, r.ArcSweep
	if sweep <= 0 || sweep >= 360 {
		from, sweep = 0, 360
	}
	whole := math.Min(math.Max(math.Pi/math.Acos(1-math.Min(0.02/out, 1)), 8), 96)
	n := int(math.Ceil(whole * sweep / 360))
	half := sweep / float64(n) * math.Pi / 360
	hx, hy := out*math.Sin(half), r.HalfHeight()
	boxes := make([]scene.Box, 0, n)
	for k := 0; k < n; k++ {
		c := vec.New(r.CX, r.CY, r.CZ)
		b := scene.Box{
			Min:     c.Add(vec.New(-hx, -hy, in)),
			Max:     c.Add(vec.New(hx, hy, out*math.Cos(half))),
			Surface: r.Surface,
		}
		b.Xform = scene.NewRigidTransform(0, 90+from+(float64(k)+0.5)*sweep/float64(n), 0, c).
			Compose(scene.NewRigidTransform(0, 0, 0, vec.New(-c.X, -c.Y, -c.Z)))
		if r.Xform != nil {
			b.Xform = r.Xform.Compose(b.Xform)
		}
		boxes = append(boxes, b)
	}
	return boxes
}
