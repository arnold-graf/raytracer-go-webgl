package scenepack

import (
	"math"
	"math/rand"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// The lens box is cut to its aperture: every point a ray can hit lies inside
// it, and it is no wider than the glass.
func TestLensBoundsAreTight(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, l := range []scene.Lens{
		{Aperture: 0.01, RFront: 0.03, RBack: 0.03, Thickness: 0.002},
		{Aperture: 0.01, RFront: 0.007, RBack: 0.007, Thickness: 0.0045},
		{Aperture: 0.5, RFront: 8, RBack: 0.6, Thickness: 0.1},
	} {
		p := lensPrim(&l)
		lo, hi, _ := localBounds(&p)
		if w := hi.X - lo.X; w > 2.01*l.Aperture {
			t.Errorf("lens of aperture %g has a box %g wide", l.Aperture, w)
		}
		r := 3 * math.Max(l.Aperture, l.Thickness)
		pt := func(s float64) vec.V {
			return vec.V{X: (rng.Float64()*2 - 1) * s, Y: (rng.Float64()*2 - 1) * s, Z: (rng.Float64()*2 - 1) * s}
		}
		hits := 0
		for i := 0; i < 20000; i++ {
			o := pt(r)
			d := pt(l.Aperture).Sub(o).Normalize()
			th := l.Intersect(vec.Ray{Origin: o, Dir: d})
			if th >= scene.Inf {
				continue
			}
			hits++
			q := o.Add(d.Scale(th))
			if q.X < lo.X || q.Y < lo.Y || q.Z < lo.Z || q.X > hi.X || q.Y > hi.Y || q.Z > hi.Z {
				t.Fatalf("hit %v outside box %v..%v", q, lo, hi)
			}
		}
		if hits < 100 {
			t.Fatalf("only %d hits", hits)
		}
	}
}
