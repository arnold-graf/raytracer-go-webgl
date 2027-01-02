package scene

import (
	"fmt"
	"math"

	"raytracer/internal/vec"
)

// Arch curves the top of a box region: above the springing line, Rise below
// the region's top, its sides bend inward along two circle arcs that meet at
// the crown. The region runs straight through along its axis, Z or X. The zero
// value is a plain box.
//
// Each arc's centre lies on the perpendicular bisector of the chord from the
// springing point to the crown; K says how far along. The left arc's centre,
// from the middle of the springing line, is (-hw/2 + K*Rise, Rise/2 - K*hw)
// for a half width hw, and the right arc mirrors it. A K that puts both
// centres on the axis is one circle, a round arch; a larger one is pointed.
// The region is convex in every case (NewArch sees to that), so a ray crosses
// it in one span. Mirrored by arch_span and arch_face in internal/metal/msl.
type Arch struct {
	Rise   float64
	K      float64
	AlongX bool
}

// archPointedMin is how much sharper than a round arch a low pointed one is:
// below about this factor the tip no longer reads as one.
const archPointedMin = 1.5

// NewArch builds the profile for a region of the given half width. shape is
// "round", "pointed", or "" for round where the rise allows it (up to the half
// width) and pointed above that.
func NewArch(halfWidth, rise float64, shape string, alongX bool) (Arch, error) {
	if rise <= 0 || halfWidth <= 0 {
		return Arch{}, fmt.Errorf("arch must be positive")
	}
	round := rise <= halfWidth*(1+1e-6)
	kRound := halfWidth / (2 * rise)
	kPointed := math.Max(rise/(2*halfWidth), archPointedMin*kRound)
	a := Arch{Rise: rise, AlongX: alongX}
	switch shape {
	case "round":
		if !round {
			return Arch{}, fmt.Errorf("a round arch cannot rise more than half its width (%.3g > %.3g); use arch_shape = \"pointed\"", rise, halfWidth)
		}
		a.K = kRound
	case "pointed":
		a.K = kPointed
	case "":
		if a.K = kPointed; round {
			a.K = kRound
		}
	default:
		return Arch{}, fmt.Errorf("unknown arch_shape %q (round, pointed)", shape)
	}
	return a, nil
}

// NewArchRadius builds the profile from its arcs' radius instead: the larger,
// the straighter the sides and the sharper the tip. It must be one that leaves
// the region convex, with arcs that neither bulge out past the sides nor dip
// before they meet.
func NewArchRadius(halfWidth, rise, radius float64, alongX bool) (Arch, error) {
	if rise <= 0 || halfWidth <= 0 {
		return Arch{}, fmt.Errorf("arch must be positive")
	}
	l2 := halfWidth*halfWidth + rise*rise
	k := math.Sqrt(math.Max(radius*radius/l2-0.25, 0))
	least := math.Max(halfWidth/(2*rise), rise/(2*halfWidth))
	if k < least*(1-1e-4) {
		return Arch{}, fmt.Errorf("arch_radius %.4g is too small for this arch (at least %.4g)", radius, math.Sqrt(l2*(least*least+0.25)))
	}
	return Arch{Rise: rise, K: math.Max(k, least), AlongX: alongX}, nil
}

// archFrame is an arched region resolved to numbers: across is the coordinate
// over the opening, relative to its middle c.
type archFrame struct {
	c, hw, spring float64
	cx, cy, r     float64 // left arc's centre and both arcs' radius
}

func (a AABB) archFrame() archFrame {
	lo, hi := a.Min.X, a.Max.X
	if a.Arch.AlongX {
		lo, hi = a.Min.Z, a.Max.Z
	}
	f := archFrame{c: (lo + hi) / 2, hw: (hi - lo) / 2, spring: a.Max.Y - a.Arch.Rise}
	f.cx = -f.hw/2 + a.Arch.K*a.Arch.Rise
	dy := a.Arch.Rise/2 - a.Arch.K*f.hw
	f.cy = f.spring + dy
	f.r = math.Hypot(f.cx+f.hw, dy)
	return f
}

// topAt is the height of the region's top over the across coordinate u.
func (a AABB) topAt(u float64) float64 {
	if a.Arch.Rise <= 0 {
		return a.Max.Y
	}
	f := a.archFrame()
	d := math.Min(math.Abs(u-f.c), f.hw) + f.cx
	return f.cy + math.Sqrt(math.Max(f.r*f.r-d*d, 0))
}

// span returns the ray's parametric interval inside the region.
func (a AABB) span(r vec.Ray) (t0, t1 float64, ok bool) {
	b0, b1, ok := slabInterval(a.Min, a.Max, r)
	if ok && a.Chip.Depth > 0 {
		return a.chipSpan(b0, b1, r)
	}
	if !ok || a.Arch.Rise <= 0 {
		return b0, b1, ok
	}
	f := a.archFrame()
	u, du := r.Origin.X-f.c, r.Dir.X
	if a.Arch.AlongX {
		u, du = r.Origin.Z-f.c, r.Dir.Z
	}
	// Below the springing line: the box alone.
	l0, l1 := b0, b1
	if h := f.spring - r.Origin.Y; r.Dir.Y > 0 {
		l1 = math.Min(l1, h/r.Dir.Y)
	} else if r.Dir.Y < 0 {
		l0 = math.Max(l0, h/r.Dir.Y)
	} else if h < 0 {
		l1 = math.Inf(-1)
	}
	// Under both arcs. The two parts touch and their union is convex, so the
	// span covers from the first entry to the last exit.
	a0, a1 := b0, b1
	qa := du*du + r.Dir.Y*r.Dir.Y
	for _, cx := range [2]float64{f.cx, -f.cx} {
		ox, oy := u-cx, r.Origin.Y-f.cy
		qc := ox*ox + oy*oy - f.r*f.r
		if qa < 1e-14 {
			if qc > 0 {
				a1 = math.Inf(-1)
			}
			continue
		}
		qb := ox*du + oy*r.Dir.Y
		disc := qb*qb - qa*qc
		if disc <= 0 {
			a1 = math.Inf(-1)
			continue
		}
		sq := math.Sqrt(disc)
		a0, a1 = math.Max(a0, (-qb-sq)/qa), math.Min(a1, (-qb+sq)/qa)
	}
	switch {
	case l1 <= l0 && a1 <= a0:
		return 0, 0, false
	case l1 <= l0:
		return a0, a1, true
	case a1 <= a0:
		return l0, l1, true
	}
	return math.Min(l0, a0), math.Max(l1, a1), true
}

// face returns the outward normal of the region's surface nearest to p, plus
// the distance to it.
func (a AABB) face(p vec.V) (vec.V, float64) {
	if a.Chip.Depth > 0 {
		return a.chipFace(p)
	}
	if a.Arch.Rise <= 0 {
		return faceAxis(a.Min, a.Max, p)
	}
	f := a.archFrame()
	if p.Y <= f.spring {
		return faceAxis(a.Min, a.Max, p)
	}
	u := p.X - f.c
	if a.Arch.AlongX {
		u = p.Z - f.c
	}
	cx := f.cx
	if u > 0 {
		cx = -cx
	}
	du, dy := u-cx, p.Y-f.cy
	l := math.Max(math.Hypot(du, dy), 1e-9)
	n, d := vec.V{X: du / l, Y: dy / l}, math.Abs(l-f.r)
	e0, e1 := math.Abs(p.Z-a.Min.Z), math.Abs(p.Z-a.Max.Z)
	end := vec.V{Z: 1}
	if a.Arch.AlongX {
		n = vec.V{Y: dy / l, Z: du / l}
		e0, e1, end = math.Abs(p.X-a.Min.X), math.Abs(p.X-a.Max.X), vec.V{X: 1}
	}
	if b := math.Abs(p.Y - a.Min.Y); b < d { // the arc may start at the very bottom
		n, d = vec.V{Y: -1}, b
	}
	if e0 < d {
		n, d = end.Neg(), e0
	}
	if e1 < d {
		n, d = end, e1
	}
	return n, d
}

// archColliderStep is the widest slice an arch is cut into for collision.
const archColliderStep = 0.2

// slices approximates an arched region with upright boxes, for collision: what
// lies below the springing line in one piece, the curve above it in slices.
func (a AABB) slices() []AABB {
	if a.Chip.Depth > 0 { // what is left of a stone, roughly
		c, h := a.chipFrame()
		h = h.Scale(1 - 0.4*a.Chip.Depth)
		return []AABB{{Min: c.Sub(h), Max: c.Add(h)}}
	}
	if a.Arch.Rise <= 0 {
		return []AABB{a}
	}
	f := a.archFrame()
	out := make([]AABB, 0, 24)
	if f.spring > a.Min.Y {
		b := a
		b.Arch, b.Max.Y = Arch{}, f.spring
		out = append(out, b)
	}
	n := min(max(int(math.Ceil(2*f.hw/archColliderStep)), 8), 48)
	for i := 0; i < n; i++ {
		// Cosine spacing: the curve is steepest at the springing.
		u0 := f.c - f.hw*math.Cos(math.Pi*float64(i)/float64(n))
		u1 := f.c - f.hw*math.Cos(math.Pi*float64(i+1)/float64(n))
		b := a
		b.Arch = Arch{}
		b.Min.Y, b.Max.Y = math.Max(f.spring, a.Min.Y), a.topAt((u0+u1)/2)
		if a.Arch.AlongX {
			b.Min.Z, b.Max.Z = u0, u1
		} else {
			b.Min.X, b.Max.X = u0, u1
		}
		if b.Max.Y > b.Min.Y {
			out = append(out, b)
		}
	}
	return out
}

// Plain reports a box that fills its bounds: no holes, and nothing curved,
// broken or chipped.
func (b *Box) Plain() bool {
	return len(b.Holes) == 0 && b.Arch.Rise <= 0 && b.Broken == nil && b.Chip.Depth <= 0
}

// outline is the box's own shape, before its holes are cut.
func (b *Box) outline() AABB { return AABB{Min: b.Min, Max: b.Max, Arch: b.Arch, Chip: b.Chip} }
