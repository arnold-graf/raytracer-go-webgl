package scene

import (
	"math"
	"math/rand"
	"testing"

	"raytracer/internal/vec"
)

func TestRingIntersect(t *testing.T) {
	rg := Ring{CX: 0, CY: -2, CZ: 0, Radius: 0.5, Height: 0.03}
	ray := vec.Ray{Origin: vec.New(0.55, -2, 0), Dir: vec.New(-1, 0, 0)}
	tHit := rg.Intersect(ray)
	if math.IsInf(tHit, 0) || tHit < 0.04 || tHit > 0.06 {
		t.Fatalf("side hit t=%v, want ~0.05", tHit)
	}
	hp := ray.Origin.Add(ray.Dir.Scale(tHit))
	n := rg.Normal(hp)
	if math.Abs(n.Y) > 1e-3 || n.Len() < 0.99 {
		t.Fatalf("normal = %+v, want horizontal unit", n)
	}
	miss := vec.Ray{Origin: vec.New(0, 0, 0), Dir: vec.New(1, -1, 0).Normalize()}
	if !math.IsInf(rg.Intersect(miss), 1) {
		t.Fatal("off-ring ray should miss")
	}
}

// A ring with a thickness is a solid washer: the first hit is where a ray first
// changes between inside and outside, and the normal there faces the ray from
// outside.
func TestSolidRing(t *testing.T) {
	for _, arc := range [][2]float64{{0, 0}, {20, 70}, {-60, 250}} {
		testSolidRing(t, Ring{CX: 1, CY: 2, CZ: -1, Radius: 3, Height: 0.8, Thickness: 1.4, ArcFrom: arc[0], ArcSweep: arc[1]})
	}
}

func testSolidRing(t *testing.T, rg Ring) {
	inside := func(p vec.V) bool {
		if rg.ArcSweep > 0 {
			a := math.Atan2(-(p.Z-rg.CZ), p.X-rg.CX)*180/math.Pi - rg.ArcFrom
			if a -= 360 * math.Floor(a/360); a > rg.ArcSweep {
				return false
			}
		}
		return math.Abs(p.Y-rg.CY) < 0.4 && math.Abs(math.Hypot(p.X-rg.CX, p.Z-rg.CZ)-rg.Radius) < 0.7
	}
	lo, hi := rg.LocalBounds()
	x0, x1, z0, z1 := Inf, -Inf, Inf, -Inf
	for a := 0.0; a < 2*math.Pi; a += 0.0005 {
		for _, d := range []float64{2.3001, 3.6999} {
			if p := vec.New(1+d*math.Cos(a), 2, -1+d*math.Sin(a)); inside(p) {
				x0, x1, z0, z1 = math.Min(x0, p.X), math.Max(x1, p.X), math.Min(z0, p.Z), math.Max(z1, p.Z)
			}
		}
	}
	if lo.Sub(vec.New(x0, 1.6, z0)).Len() > 0.01 || hi.Sub(vec.New(x1, 2.4, z1)).Len() > 0.01 {
		t.Fatalf("arc %v+%v: bounds %v %v, want x %v..%v z %v..%v", rg.ArcFrom, rg.ArcSweep, lo, hi, x0, x1, z0, z1)
	}
	rng := rand.New(rand.NewSource(1))
	r3 := func(s float64) vec.V {
		return vec.New((rng.Float64()-0.5)*s, (rng.Float64()-0.5)*s, (rng.Float64()-0.5)*s)
	}
	const step = 0.002
	hits := 0
	for i := 0; i < 1500; i++ {
		ray := vec.Ray{Origin: vec.New(1, 2, -1).Add(r3(9)), Dir: r3(1).Normalize()}
		in := inside(ray.Origin)
		want := Inf
		for d := step; d < 14; d += step {
			if inside(ray.Origin.Add(ray.Dir.Scale(d))) != in {
				want = d
				break
			}
		}
		got := rg.Intersect(ray)
		if want < Inf && got > want+step {
			t.Fatalf("ray %+v: hit %v, want %v", ray, got, want)
		}
		if got < want-2*step && got < 14 {
			// A sliver thinner than the march's step: the hit must be on the surface.
			p := ray.Origin.Add(ray.Dir.Scale(got))
			if !inside(p.Add(rg.Normal(p).Scale(-1e-6))) || inside(p.Add(rg.Normal(p).Scale(1e-6))) {
				t.Fatalf("ray %+v: hit %v off the surface, want %v", ray, got, want)
			}
		}
		if got < 14 {
			hits++
			p := ray.Origin.Add(ray.Dir.Scale(got))
			if facing := rg.Normal(p).Dot(ray.Dir) < 0; facing == in {
				t.Fatalf("ray %+v: normal %v faces the wrong way", ray, rg.Normal(p))
			}
		}
	}
	if hits < 60 {
		t.Fatalf("only %d hits", hits)
	}
}
