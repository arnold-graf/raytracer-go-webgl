package scene

import (
	"math"
	"math/rand"
	"testing"

	"raytracer/internal/vec"
)

// A stone lies inside its box, and a ray's span is exactly the part of it that
// no cut takes away.
func TestChipSpanMatchesCuts(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for seed := uint32(0); seed < 8; seed++ {
		a := AABB{Min: vec.New(1, 2, 3), Max: vec.New(2, 2.5, 3.8), Chip: Chip{Depth: 0.5, Seed: seed}}
		c, h := a.chipFrame()
		inside := func(p vec.V) bool {
			q := p.Sub(c)
			if math.Abs(q.X) > h.X || math.Abs(q.Y) > h.Y || math.Abs(q.Z) > h.Z {
				return false
			}
			for i := 0; i < chipPlanes; i++ {
				if w, lim := a.Chip.plane(i); w[0]*q.X/h.X+w[1]*q.Y/h.Y+w[2]*q.Z/h.Z > lim {
					return false
				}
			}
			return true
		}
		if !inside(c) {
			t.Fatalf("seed %d: the middle is cut away", seed)
		}
		for i := 0; i < 4000; i++ {
			o := c.Add(randVec(rng, 3))
			r := vec.Ray{Origin: o, Dir: c.Add(randVec(rng, 0.5)).Sub(o).Normalize()}
			t0, t1, ok := a.span(r)
			if !ok || t1-t0 < 1e-2 {
				continue
			}
			if !inside(r.At((t0+t1)/2)) || inside(r.At(t0-1e-3)) || inside(r.At(t1+1e-3)) {
				t.Fatalf("seed %d: span %g..%g is not the stone", seed, t0, t1)
			}
			if n, d := a.face(r.At(t0)); d > 1e-6 || n.Dot(r.Dir) > 1e-3 {
				t.Fatalf("seed %d: normal %v at distance %g", seed, n, d)
			}
		}
	}
}

// A break stays within its depth, a leaning one falls towards its end, and the
// same seed breaks the same way.
func TestBrokenProfile(t *testing.T) {
	lo, hi := vec.New(0, 0, 0), vec.New(8, 6, 0.5)
	b := NewBroken(lo, hi, 3, 1, 7)
	if b.NV != 2 || len(b.Top) != b.NU*b.NV {
		t.Fatalf("grid %dx%d with %d heights", b.NU, b.NV, len(b.Top))
	}
	if first, last := b.Top[0], b.Top[b.NU-1]; last > first-1.5 {
		t.Errorf("leaning break goes from %.2f to %.2f", first, last)
	}
	for _, h := range b.Top {
		if h < 0 || h > 6 {
			t.Fatalf("height %g outside the box", h)
		}
	}
	if !b.same(NewBroken(lo, hi, 3, 1, 7)) || b.same(NewBroken(lo, hi, 3, 1, 8)) {
		t.Error("the seed does not decide the break")
	}
}
