package scene

import (
	"math"
	"slices"

	"raytracer/internal/vec"
)

// Broken tears the top off a box: a grid of cells, each with a height of its
// own, in place of the flat top. NU cells run along the box's longer horizontal
// side and NV across it. Its faces other than the box's own six, the break and
// the insides of its holes, show Tex and Albedo, what the wall is made of.
// Mirrored by broken_walk and broken_face in internal/metal/msl.
type Broken struct {
	NU, NV int
	AlongZ bool      // the longer side is Z
	Top    []float64 // NU*NV heights of the tops, the NU of the first row first
	Tex    int
	Albedo vec.V
}

const (
	brokenCell   = 0.25  // about a brick's length
	brokenCourse = 0.075 // a brick's height: breaks follow the courses
	brokenMaxU   = 96
)

// NewBroken breaks the box min..max down to depth below its top. lean, -1 to 1,
// turns a ragged top into a slope: at 1 the end at the larger coordinate is torn
// off down to depth and the other stands.
func NewBroken(min, max vec.V, depth, lean float64, seed int) *Broken {
	d := max.Sub(min)
	b := &Broken{AlongZ: d.Z > d.X}
	lu, lv := d.X, d.Z
	if b.AlongZ {
		lu, lv = lv, lu
	}
	b.NU = Clampi(int(math.Round(lu/brokenCell)), 1, brokenMaxU)
	b.NV = Clampi(int(math.Round(lv/brokenCell)), 1, 4)
	noise := func(x float64, k int) float64 { // value noise, 0..1
		i := math.Floor(x)
		f := x - i
		f = f * f * (3 - 2*f)
		return rand01(seed, k, int(i))*(1-f) + rand01(seed, k, int(i)+1)*f
	}
	al := math.Abs(lean)
	for v := 0; v < b.NV; v++ {
		for u := 0; u < b.NU; u++ {
			s := (float64(u) + 0.5) / float64(b.NU)
			x := s * lu
			rag := 0.55*noise(x/2.3, 1) + 0.25*noise(x/0.8, 2) + 0.2*rand01(seed, 3, u)
			to := s
			if lean < 0 {
				to = 1 - s
			}
			drop := depth * ((1-al)*rag + al*(to*0.9+0.5*(rag-0.5)))
			if b.NV > 1 { // the leaves of the wall come off separately
				drop += 0.9 * noise(x/0.7, 10+v) * rand01(seed, 20+v, u/2)
			}
			h := max.Y - math.Round(math.Max(drop, 0)/brokenCourse)*brokenCourse
			b.Top = append(b.Top, math.Max(h, min.Y))
		}
	}
	return b
}

// Clampi limits x to lo..hi.
func Clampi(x, lo, hi int) int { return max(lo, min(x, hi)) }

func rand01(a, b, c int) float64 {
	h := chipHash(uint32(a)*73856093 ^ uint32(b)*19349663 ^ uint32(c)*83492791)
	return float64(h>>8) / (1 << 24)
}

func (b *Broken) same(o *Broken) bool {
	if b == nil || o == nil {
		return b == o
	}
	return b.NU == o.NU && b.NV == o.NV && b.AlongZ == o.AlongZ && b.Tex == o.Tex && b.Albedo == o.Albedo && slices.Equal(b.Top, o.Top)
}

// cells returns the box's columns, run cells of a row joined into one at their
// mean height.
func (b *Box) cells(run int, oneRow bool) []AABB {
	k := b.Broken
	var out []AABB
	rows, per := k.NV, 1
	if oneRow {
		rows, per = 1, k.NV
	}
	at := func(i, n int, lo, hi float64) float64 { return lo + (hi-lo)*float64(i)/float64(n) }
	for r := 0; r < rows; r++ {
		for u := 0; u < k.NU; u += run {
			e := min(u+run, k.NU)
			h := 0.0
			for v := r * per; v < (r+1)*per; v++ {
				for i := u; i < e; i++ {
					h += k.Top[v*k.NU+i]
				}
			}
			c := AABB{Min: b.Min, Max: b.Max}
			c.Max.Y = h / float64((e-u)*per)
			if k.AlongZ {
				c.Min.Z, c.Max.Z = at(u, k.NU, b.Min.Z, b.Max.Z), at(e, k.NU, b.Min.Z, b.Max.Z)
				c.Min.X, c.Max.X = at(r, rows, b.Min.X, b.Max.X), at(r+1, rows, b.Min.X, b.Max.X)
			} else {
				c.Min.X, c.Max.X = at(u, k.NU, b.Min.X, b.Max.X), at(e, k.NU, b.Min.X, b.Max.X)
				c.Min.Z, c.Max.Z = at(r, rows, b.Min.Z, b.Max.Z), at(r+1, rows, b.Min.Z, b.Max.Z)
			}
			if c.Max.Y > c.Min.Y {
				out = append(out, c)
			}
		}
	}
	return out
}

// intersectBroken is Intersect for a broken box: the nearest of its columns.
func (b *Box) intersectBroken(r vec.Ray) float64 {
	t0, t1, ok := slabInterval(b.Min, b.Max, r)
	if !ok || t1 < eps {
		return Inf
	}
	best := Inf
	if t0 < eps && b.insideBroken(r.Origin) { // leaves through the first open side
		for t := t0; t < t1; t += 0.01 {
			if t > eps && !b.insideBroken(r.At(t)) {
				return t
			}
		}
		return t1
	}
	for _, c := range b.cells(1, false) {
		col := Box{Min: c.Min, Max: c.Max, Holes: b.Holes}
		best = math.Min(best, col.Intersect(r))
	}
	return best
}

func (b *Box) insideBroken(p vec.V) bool {
	in := func(a AABB) bool {
		return p.X > a.Min.X && p.X < a.Max.X && p.Y > a.Min.Y && p.Y < a.Max.Y && p.Z > a.Min.Z && p.Z < a.Max.Z
	}
	return slices.ContainsFunc(b.cells(1, false), in) && !slices.ContainsFunc(b.Holes, in)
}

// brokenFace is the face of the torn top nearest to p, as AABB.face.
func (b *Box) brokenFace(p vec.V) (vec.V, float64) {
	n, d := vec.V{}, Inf
	try := func(m vec.V, e float64) {
		if e < d {
			n, d = m, e
		}
	}
	for _, c := range b.cells(1, false) {
		if p.X < c.Min.X-1e-5 || p.X > c.Max.X+1e-5 || p.Z < c.Min.Z-1e-5 || p.Z > c.Max.Z+1e-5 || p.Y > c.Max.Y+1e-5 {
			continue
		}
		m, e := faceAxis(c.Min, c.Max, p)
		if q := p.Add(m.Scale(1e-4)); e < 1e-4 && m.Y == 0 && b.insideBroken(q) {
			continue // the join with the next column
		}
		try(m, e)
	}
	return n, d
}

// Chip knocks the corners off a box and tilts its faces, all of it inside the
// box: a broken stone. Depth is how much, 0 to 1; Seed picks the stone. Mirrored
// by chip_plane in internal/metal/msl, in the same integer arithmetic.
type Chip struct {
	Depth float64
	Seed  uint32
}

const chipPlanes = 14

func chipHash(v uint32) uint32 {
	s := v*747796405 + 2891336453
	w := ((s >> ((s >> 28) + 4)) ^ s) * 277803737
	return (w >> 22) ^ w
}

// plane is one cut: the stone keeps what has w.q <= lim, where q is a point
// relative to the box's middle in units of its half extents.
func (c Chip) plane(i int) (w [3]float64, lim float64) {
	h := chipHash(c.Seed*97 + uint32(i))
	r := [4]float64{float64(h & 255), float64(h >> 8 & 255), float64(h >> 16 & 255), float64(h >> 24)}
	for k := range r {
		r[k] /= 255
	}
	if i < 8 {
		sum := 0.0
		for a := range w {
			w[a] = 0.35 + 0.65*r[a]
			sum += w[a]
		}
		for a := range w {
			if w[a] /= sum; i>>a&1 == 0 {
				w[a] = -w[a]
			}
		}
		return w, 1 - c.Depth*(0.35+0.65*r[3])
	}
	a := (i - 8) / 2
	w[a] = float64(i&1)*2 - 1
	w[(a+1)%3] = c.Depth * (r[0] - 0.5) * 1.2
	w[(a+2)%3] = c.Depth * (r[1] - 0.5) * 1.2
	return w, 1 - c.Depth*0.5*r[2]
}

func (a AABB) chipFrame() (mid, half vec.V) {
	return a.Min.Add(a.Max).Scale(0.5), a.Max.Sub(a.Min).Scale(0.5)
}

func (a AABB) chipSpan(t0, t1 float64, r vec.Ray) (float64, float64, bool) {
	c, h := a.chipFrame()
	o := r.Origin.Sub(c)
	for i := 0; i < chipPlanes; i++ {
		w, lim := a.Chip.plane(i)
		n := vec.V{X: w[0] / h.X, Y: w[1] / h.Y, Z: w[2] / h.Z}
		num, den := lim-n.Dot(o), n.Dot(r.Dir)
		switch {
		case den > 0:
			t1 = math.Min(t1, num/den)
		case den < 0:
			t0 = math.Max(t0, num/den)
		case num < 0:
			return 0, 0, false
		}
	}
	return t0, t1, t1 > t0
}

func (a AABB) chipFace(p vec.V) (vec.V, float64) {
	best, d := faceAxis(a.Min, a.Max, p)
	c, h := a.chipFrame()
	o := p.Sub(c)
	for i := 0; i < chipPlanes; i++ {
		w, lim := a.Chip.plane(i)
		n := vec.V{X: w[0] / h.X, Y: w[1] / h.Y, Z: w[2] / h.Z}
		l := n.Len()
		if e := math.Abs(lim-n.Dot(o)) / l; e < d {
			best, d = n.Scale(1/l), e
		}
	}
	return best, d
}

// ChipPoints are points spread over a chipped box's surface, for a hull round
// it, relative to its middle.
func (b *Box) ChipPoints() []vec.V {
	a := b.outline()
	c, h := a.chipFrame()
	var out []vec.V
	for x := -1.0; x <= 1; x++ {
		for y := -1.0; y <= 1; y++ {
			for z := -1.0; z <= 1; z++ {
				if x == 0 && y == 0 && z == 0 {
					continue
				}
				d := vec.V{X: x * h.X, Y: y * h.Y, Z: z * h.Z}
				if _, t, ok := a.span(vec.Ray{Origin: c, Dir: d}); ok {
					out = append(out, d.Scale(t))
				}
			}
		}
	}
	return out
}
