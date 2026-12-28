package scene

import (
	"math"
	"math/rand"
	"testing"

	"raytracer/internal/vec"
)

// inRegion is the definition of an arched region: inside the box, and either
// below the springing line or inside both arcs.
func inRegion(a AABB, p vec.V) bool {
	if p.X < a.Min.X || p.X > a.Max.X || p.Y < a.Min.Y || p.Y > a.Max.Y || p.Z < a.Min.Z || p.Z > a.Max.Z {
		return false
	}
	f := a.archFrame()
	u := p.X - f.c
	if a.Arch.AlongX {
		u = p.Z - f.c
	}
	return p.Y <= f.spring || (math.Hypot(u-f.cx, p.Y-f.cy) <= f.r && math.Hypot(u+f.cx, p.Y-f.cy) <= f.r)
}

func archCases(t *testing.T) map[string]AABB {
	t.Helper()
	out := map[string]AABB{}
	add := func(name string, hw, rise float64, shape string, alongX bool) {
		a, err := NewArch(hw, rise, shape, alongX)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r := AABB{Min: vec.New(2-hw, 0, -1), Max: vec.New(2+hw, 3, 1), Arch: a}
		if alongX {
			r.Min, r.Max = vec.New(-1, 0, 2-hw), vec.New(1, 3, 2+hw)
		}
		out[name] = r
	}
	add("semicircle", 1, 1, "", false)
	add("segmental", 1.5, 0.3, "", false)
	add("low pointed", 1.5, 1, "pointed", false)
	add("equilateral", 1, math.Sqrt(3), "", false)
	add("lancet, along x", 0.6, 2.4, "", true)
	add("whole height", 1, 3, "", false)
	return out
}

func randVec(rng *rand.Rand, s float64) vec.V {
	return vec.New(rng.Float64()*2-1, rng.Float64()*2-1, rng.Float64()*2-1).Scale(s)
}

// A ray's span is exactly the part of it inside the region, and the normal at
// both its ends faces out.
func TestArchSpanMatchesRegion(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for name, a := range archCases(t) {
		c := a.Min.Add(a.Max).Scale(0.5)
		hits := 0
		for i := 0; i < 20000; i++ {
			o := c.Add(randVec(rng, 5))
			r := vec.Ray{Origin: o, Dir: c.Add(randVec(rng, 1.5)).Sub(o).Normalize()}
			t0, t1, ok := a.span(r)
			if ok {
				hits++
				if m := r.At((t0 + t1) / 2); t1-t0 > 1e-6 && !inRegion(a, m) {
					t.Fatalf("%s: middle of the span %v is outside", name, m)
				}
				if t1-t0 > 1e-2 {
					for _, e := range [2]struct{ t, s float64 }{{t0, -1}, {t1, 1}} {
						p := r.At(e.t)
						if inRegion(a, r.At(e.t+e.s*1e-3)) {
							t.Fatalf("%s: span ends short at %v", name, p)
						}
						n, d := a.face(p)
						if d > 1e-6 || n.Dot(r.Dir)*e.s < -1e-3 || math.Abs(n.Len()-1) > 1e-9 {
							t.Fatalf("%s: normal %v (distance %g) at %v for a ray along %v", name, n, d, p, r.Dir)
						}
					}
				}
			}
			for k := 0; k < 8; k++ {
				at := rng.Float64() * 10
				if in := inRegion(a, r.At(at)); in && !(ok && at >= t0-1e-6 && at <= t1+1e-6) {
					t.Fatalf("%s: %v is inside but not in the span", name, r.At(at))
				}
			}
		}
		if hits < 1000 {
			t.Fatalf("%s: only %d rays hit", name, hits)
		}
	}
}

func TestNewArchShapes(t *testing.T) {
	if _, err := NewArch(1, 1.2, "round", false); err == nil {
		t.Error("a round arch taller than half its width was accepted")
	}
	if _, err := NewArch(1, 1, "ogee", false); err == nil {
		t.Error("unknown shape accepted")
	}
	for _, rise := range []float64{0.2, 1, 2} {
		a, _ := NewArch(1, rise, "pointed", false)
		if f := (AABB{Min: vec.New(-1, 0, 0), Max: vec.New(1, 3, 1), Arch: a}).archFrame(); f.cx <= 0.01 || f.cy > f.spring+1e-9 {
			t.Errorf("rise %v: left centre (%v, %v) makes no tip or bulges", rise, f.cx, f.cy-f.spring)
		}
	}
}

// The collision pieces follow the curve: an archivolt leaves its opening free
// and nothing sticks out above its back.
func TestArchFragments(t *testing.T) {
	in, _ := NewArch(1, 1, "", false)
	out, _ := NewArch(1.4, 1.4, "", false)
	b := Box{Min: vec.New(-1.4, 0, 0), Max: vec.New(1.4, 3.4, 0.5), Arch: out,
		Holes: []AABB{{Min: vec.New(-1, -1, -1), Max: vec.New(1, 3, 1), Arch: in}}}
	solid := func(x, y float64) bool {
		p := vec.New(x, y, 0.25)
		return b.OverlapsSolid(p, p, 0)
	}
	for _, c := range []struct {
		x, y float64
		want bool
	}{{0, 1, false}, {0, 2.9, false}, {0.6, 2.7, false}, {0, 3.2, true}, {0.85, 2.85, true}, {1.2, 1, true}, {1.3, 3.3, false}} {
		if got := solid(c.x, c.y); got != c.want {
			t.Errorf("solid at %v, %v = %v, want %v", c.x, c.y, got, c.want)
		}
	}
}

// Through a partial ring: hit where the arc is, by its flat end where it stops,
// missed where it is cut away; the bounds enclose it tightly.
func TestTorusArc(t *testing.T) {
	tr := Torus{R: 2, Rm: 0.25, ArcFrom: 0, ArcSweep: 90} // +X round to -Z
	down := func(x, z float64) float64 {
		return tr.Intersect(vec.Ray{Origin: vec.New(x, 5, z), Dir: vec.New(0, -1, 0)})
	}
	if d := down(math.Sqrt2, -math.Sqrt2); math.Abs(d-4.75) > 1e-3 {
		t.Errorf("middle of the arc: t = %v, want 4.75", d)
	}
	if d := down(-math.Sqrt2, math.Sqrt2); d != Inf {
		t.Errorf("cut away part hit at %v", d)
	}
	r := vec.Ray{Origin: vec.New(2.1, 0.1, 3), Dir: vec.New(0, 0, -1)}
	d := tr.Intersect(r)
	if n := tr.Normal(r.At(d)); math.Abs(d-3) > 1e-6 || n.Sub(vec.New(0, 0, 1)).Len() > 1e-6 {
		t.Errorf("end face: t = %v normal %v", d, n)
	}
	lo, hi := tr.LocalBounds()
	if lo.Sub(vec.New(-0.25, -0.25, -2.25)).Len() > 1e-9 || hi.Sub(vec.New(2.25, 0.25, 0.25)).Len() > 1e-9 {
		t.Errorf("bounds %v .. %v", lo, hi)
	}
}
