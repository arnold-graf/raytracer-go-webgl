package scene

import (
	"math"
	"math/rand"
	"testing"

	"raytracer/internal/vec"
)

// roundDist is the signed distance to the hull of two balls, by search along
// the axis: nothing in common with the code under test.
func roundDist(p, a, b vec.V, ra, rb float64) float64 {
	best := math.Inf(1)
	at := func(h float64) float64 {
		return p.Sub(a.Add(b.Sub(a).Scale(h))).Len() - (ra + (rb-ra)*h)
	}
	k := 0.0
	for i := 0; i <= 200; i++ {
		if d := at(float64(i) / 200); d < best {
			best, k = d, float64(i)/200
		}
	}
	for st := 1.0 / 200; st > 1e-10; st /= 2 {
		for _, h := range [2]float64{k - st, k + st} {
			if h = math.Min(1, math.Max(0, h)); at(h) < best {
				best, k = at(h), h
			}
		}
	}
	return best
}

func TestRoundedConeHits(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	v := func(s float64) vec.V {
		return vec.V{X: (rng.Float64() - .5) * s, Y: (rng.Float64() - .5) * s, Z: (rng.Float64() - .5) * s}
	}
	hits := 0
	for shape := 0; shape < 60; shape++ {
		a, b := v(2), v(2)
		l := b.Sub(a).Len()
		ra := .05 + .4*rng.Float64()
		rb := math.Max(.02, ra+(rng.Float64()*2-1)*.95*l)
		c, err := NewRoundedCone(a, b, ra, rb)
		if err != nil {
			continue
		}
		bmin, bmax := c.WorldBounds()
		for ray := 0; ray < 60; ray++ {
			o := v(8)
			aim := a.Add(b.Sub(a).Scale(rng.Float64())).Add(v(2 * (ra + rb)))
			d := aim.Sub(o).Normalize()
			lr := c.Xform.LocalRay(vec.Ray{Origin: o, Dir: d})
			got := c.Intersect(lr)
			// March the distance field to the first surface.
			inside := roundDist(o, a, b, ra, rb) < 0
			want, x := Inf, 0.0
			for i := 0; i < 400 && x < 20; i++ {
				g := math.Abs(roundDist(o.Add(d.Scale(x)), a, b, ra, rb))
				if g < 1e-7 {
					want = x
					break
				}
				x += g
			}
			if math.IsInf(want, 1) != math.IsInf(got, 1) {
				// Grazing rays may fall either way.
				near := Inf
				for x := 0.0; x < 16; x += .002 {
					near = math.Min(near, math.Abs(roundDist(o.Add(d.Scale(x)), a, b, ra, rb)))
				}
				if near > 2e-3 {
					t.Fatalf("shape %d ray %d: hit %v, want %v (inside %v)", shape, ray, got, want, inside)
				}
				continue
			}
			if math.IsInf(got, 1) {
				continue
			}
			hits++
			if math.Abs(got-want) > 1e-3 {
				t.Fatalf("shape %d ray %d: t = %v, want %v", shape, ray, got, want)
			}
			p := o.Add(d.Scale(got))
			n := c.Xform.WorldNormal(c.Normal(c.Xform.ToLocal(p), lr, got))
			const h = 1e-4
			if g := roundDist(p.Add(n.Scale(h)), a, b, ra, rb) - roundDist(p.Sub(n.Scale(h)), a, b, ra, rb); math.Abs(g-2*h) > 2e-3*h {
				t.Fatalf("shape %d ray %d: normal %v climbs %v, want %v", shape, ray, n, g, 2*h)
			}
			if p.X < bmin.X-1e-6 || p.Y < bmin.Y-1e-6 || p.Z < bmin.Z-1e-6 || p.X > bmax.X+1e-6 || p.Y > bmax.Y+1e-6 || p.Z > bmax.Z+1e-6 {
				t.Fatalf("shape %d ray %d: hit outside the bounds", shape, ray)
			}
		}
	}
	if hits < 1000 {
		t.Fatalf("only %d hits", hits)
	}
	if _, err := NewRoundedCone(vec.V{}, vec.V{Y: .1}, .5, .2); err == nil {
		t.Fatal("a ball inside the other passed")
	}
}

func TestOpenCylinderEndKeepsItsSideNormal(t *testing.T) {
	c := Cylinder{Radius: 1, YMax: 2, OpenMin: true, OpenMax: true}
	for _, y := range []float64{.0004, 1.9996} {
		r := vec.Ray{Origin: vec.V{X: 5, Y: y}, Dir: vec.V{X: -1}}
		d := c.Intersect(r)
		if n := c.Normal(r.Origin.Add(r.Dir.Scale(d)), r, d); n.X < .99 {
			t.Fatalf("normal at y %v is %v, want +X", y, n)
		}
	}
}
