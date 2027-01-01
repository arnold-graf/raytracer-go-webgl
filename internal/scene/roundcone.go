package scene

import (
	"fmt"
	"math"

	"raytracer/internal/vec"
)

// A rounded cone is the hull of two balls: limbs, fingers, noses, locks of
// hair. It is a Cylinder with Round set, so it packs, moves and switches like
// one. hit_round_cone and round_cone_normal (msl) mirror this file.

// NewRoundedCone spans a ball of radius ra at a and one of radius rb at b. It
// fails when one ball holds the other, which leaves a plain sphere.
func NewRoundedCone(a, b vec.V, ra, rb float64) (Cylinder, error) {
	l := b.Sub(a).Len()
	if ra <= 0 || rb <= 0 {
		return Cylinder{}, fmt.Errorf("both radii must be positive")
	}
	if math.Abs(ra-rb) >= l {
		return Cylinder{}, fmt.Errorf("one end lies inside the other (%.4g m apart); use a sphere", l)
	}
	c := Cylinder{Radius: ra, RadiusTop: rb, YMin: -ra, YMax: l + rb, Round: true}
	c.Xform = NewTransformYAxis(a, b)
	return c, nil
}

// roundAxis returns the lower ball's centre height, the distance to the upper
// one, and the sine of the cone's slope.
func (c *Cylinder) roundAxis() (y0, l, s float64) {
	r0, r1 := c.Radius, c.radiusTop()
	y0 = c.YMin + r0
	l = c.YMax - r1 - y0
	if l > 0 {
		s = (r0 - r1) / l
	}
	return y0, l, s
}

func (c *Cylinder) roundRadiusAt(y float64) float64 {
	y0, l, s := c.roundAxis()
	r0, r1 := c.Radius, c.radiusTop()
	y -= y0
	switch {
	case y < r0*s:
		return math.Sqrt(math.Max(0, r0*r0-y*y))
	case y > l+r1*s:
		return math.Sqrt(math.Max(0, r1*r1-(y-l)*(y-l)))
	}
	return (r0 - s*y) / math.Sqrt(1-s*s)
}

func (c *Cylinder) roundIntersect(r vec.Ray) float64 {
	y0, l, s := c.roundAxis()
	if l <= 0 || math.Abs(s) >= 1 {
		return Inf
	}
	r0, r1 := c.Radius, c.radiusTop()
	o, d := r.Origin.Sub(vec.V{X: c.CX, Y: y0, Z: c.CZ}), r.Dir
	best := Inf
	// Each root counts only on its own part; the parts meet tangentially, so
	// the slack can only add points that lie on the surface anyway.
	slack := 1e-4 * math.Max(r0, r1)
	lo, hi := r0*s-slack, l+r1*s+slack
	roots := func(a, b, k float64, on func(y float64) bool) {
		q := b*b - a*k
		if q < 0 || math.Abs(a) < 1e-12 {
			return
		}
		q = math.Sqrt(q)
		for _, t := range [2]float64{(-b - q) / a, (-b + q) / a} {
			if t >= eps && t < best && on(o.Y+d.Y*t) {
				best = t
			}
		}
	}
	dd := d.LenSq()
	roots(dd, o.Dot(d), o.LenSq()-r0*r0, func(y float64) bool { return y <= lo+2*slack })
	e := o.Sub(vec.V{Y: l})
	roots(dd, e.Dot(d), e.LenSq()-r1*r1, func(y float64) bool { return y >= hi-2*slack })
	cs := math.Sqrt(1 - s*s)
	A, B := (r0-s*o.Y)/cs, -s/cs*d.Y
	roots(d.X*d.X+d.Z*d.Z-B*B, o.X*d.X+o.Z*d.Z-A*B, o.X*o.X+o.Z*o.Z-A*A,
		func(y float64) bool { return y >= lo && y <= hi })
	return best
}

func (c *Cylinder) roundNormal(p vec.V) vec.V {
	y0, l, s := c.roundAxis()
	q := p.Sub(vec.V{X: c.CX, Y: y0, Z: c.CZ})
	switch {
	case q.Y <= c.Radius*s:
		return q.Normalize()
	case q.Y >= l+c.radiusTop()*s:
		return q.Sub(vec.V{Y: l}).Normalize()
	}
	k := math.Sqrt(1-s*s) / math.Max(1e-12, math.Hypot(q.X, q.Z))
	return vec.V{X: q.X * k, Y: s, Z: q.Z * k}
}
