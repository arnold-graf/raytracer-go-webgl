package texture

import (
	"math"
	"math/rand"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"

	"raytracer/internal/vec"
)

// Floral wallpaper: vines, leaves, buds and peonies that fill the wall without
// overlapping. The method is Lingdong Huang's "Filling Arbitrary Shapes with
// Non-Overlapping Procedural Floral Patterns" (MIT Media Lab, 2026):
//
//  1. Scatter evenly spaced sites (Mitchell's best candidate); a few heavy ones
//     claim more room and become the flowers.
//  2. Their Voronoi cells are the room each leaf or flower has. Vines run along
//     the cell borders, so they never cross one.
//  3. Even out the borders' corners by relaxing the corners' own Voronoi cells.
//  4. Grow vines from corner to corner, always taking the gentlest turn, and
//     draw each as a cubic spline.
//  5. Give every cell its element: a flower or bud where a vine ends, else a
//     leaf from the vine on its border to its farthest corner.
//
// Here the plane is a torus, so the tile repeats without a seam. It depends on
// all of its neighbours at once, so unlike the other textures it is drawn once
// (Floral) and sampled.

const (
	// FloralSize is the tile's edge in texels.
	FloralSize = 1024
	// FloralTile is the tile's edge in world units.
	FloralTile = 2.4

	floralCells = 118
	floralHeavy = 13
	floralSeed  = 7
)

type floralPalette struct{ bg, vine, leaf, petal vec.V }

// Mirrors tex_floral in internal/metal/msl/texture.h.
var floralPalettes = map[int]floralPalette{
	FloralNavy:  {vec.New(0.050, 0.071, 0.142), vec.New(0.47, 0.37, 0.18), vec.New(0.20, 0.30, 0.25), vec.New(0.45, 0.21, 0.17)},
	FloralGreen: {vec.New(0.048, 0.095, 0.072), vec.New(0.47, 0.39, 0.20), vec.New(0.24, 0.36, 0.20), vec.New(0.62, 0.50, 0.34)},
	FloralRose:  {vec.New(0.145, 0.052, 0.068), vec.New(0.50, 0.37, 0.19), vec.New(0.30, 0.31, 0.19), vec.New(0.62, 0.38, 0.34)},
}

var floralWanted atomic.Bool

// FloralWanted reports whether a scene has named a floral texture, so the
// renderer draws and uploads the tile only then.
func FloralWanted() bool { return floralWanted.Load() }

// Floral returns the tile, FloralSize squared RGBA8: coverage of vine, leaf and
// petal, and in A how light the leaf or petal is there.
var Floral = sync.OnceValue(func() []byte { return newFloral(FloralSize, floralSeed).pack() })

// FloralMips returns the tile followed by its half-size averages, down to one
// texel.
func FloralMips() [][]byte {
	mips := [][]byte{Floral()}
	for n := FloralSize / 2; n > 0; n /= 2 {
		up, m := mips[len(mips)-1], make([]byte, 4*n*n)
		for i := range m {
			x, y, k := i/4%n, i/4/n, i%4
			j := 4*(2*y*2*n+2*x) + k
			m[i] = byte((int(up[j]) + int(up[j+4]) + int(up[j+8*n]) + int(up[j+8*n+4]) + 2) / 4)
		}
		mips = append(mips, m)
	}
	return mips
}

func floral(p, tint vec.V, id int) vec.V {
	img, pal := Floral(), floralPalettes[id]
	at := func(x float64) int { return int(frac(x/FloralTile)*FloralSize) % FloralSize }
	i := 4 * (at(-p.Y)*FloralSize + at(p.X+p.Z))
	c := func(k int) float64 { return float64(img[i+k]) / 255 }
	tone := 0.55 + 0.45*c(3)
	col := pal.bg.Scale(1 - c(0) - c(1) - c(2)).Add(pal.vine.Scale(c(0)))
	return col.Add(pal.leaf.Scale(c(1) * tone)).Add(pal.petal.Scale(c(2) * tone)).Mul(tint)
}

// --- plane geometry on the unit torus ---------------------------------------

type fpt struct{ x, y float64 }

func (a fpt) add(b fpt) fpt             { return fpt{a.x + b.x, a.y + b.y} }
func (a fpt) sub(b fpt) fpt             { return fpt{a.x - b.x, a.y - b.y} }
func (a fpt) mul(s float64) fpt         { return fpt{a.x * s, a.y * s} }
func (a fpt) dot(b fpt) float64         { return a.x*b.x + a.y*b.y }
func (a fpt) cross(b fpt) float64       { return a.x*b.y - a.y*b.x }
func (a fpt) len() float64              { return math.Hypot(a.x, a.y) }
func (a fpt) perp() fpt                 { return fpt{-a.y, a.x} }
func (a fpt) lerp(b fpt, t float64) fpt { return a.add(b.sub(a).mul(t)) }
func (a fpt) unit() fpt {
	if l := a.len(); l > 0 {
		return a.mul(1 / l)
	}
	return fpt{0, 1}
}
func (a fpt) rot(t float64) fpt {
	s, c := math.Sincos(t)
	return fpt{a.x*c - a.y*s, a.x*s + a.y*c}
}

// near is the shortest way from a to b on the torus.
func near(a, b fpt) fpt {
	d := b.sub(a)
	return fpt{d.x - math.Round(d.x), d.y - math.Round(d.y)}
}

// turn is the angle between two directions, 0..pi.
func turn(a, b fpt) float64 { return math.Abs(math.Atan2(a.cross(b), a.dot(b))) }

// torusCell is site i's Voronoi cell, relative to the site.
func torusCell(sites []fpt, i int) []fpt {
	poly := []fpt{{-.5, -.5}, {.5, -.5}, {.5, .5}, {-.5, .5}}
	for j, s := range sites {
		if j == i {
			continue
		}
		d := near(sites[i], s)
		for oy := -1.0; oy <= 1; oy++ {
			for ox := -1.0; ox <= 1; ox++ {
				// Farther images cannot reach a cell this small.
				if n := d.add(fpt{ox, oy}); n.dot(n) < 0.36 {
					poly = clipHalf(poly, n)
				}
			}
		}
	}
	return poly
}

// clipHalf keeps the part of poly nearer the origin than n.
func clipHalf(poly []fpt, n fpt) []fpt {
	h := n.dot(n) / 2
	var out []fpt
	for i, a := range poly {
		b := poly[(i+1)%len(poly)]
		da, db := a.dot(n)-h, b.dot(n)-h
		if da <= 0 {
			out = append(out, a)
		}
		if (da < 0 && db > 0) || (da > 0 && db < 0) {
			out = append(out, a.lerp(b, da/(da-db)))
		}
	}
	return out
}

func polyArea(p []fpt) (area float64, centroid fpt) {
	for i, a := range p {
		b := p[(i+1)%len(p)]
		w := a.cross(b)
		area += w / 2
		centroid = centroid.add(a.add(b).mul(w / 6))
	}
	return area, centroid.mul(1 / area)
}

// polyInside is the distance from q to p's border, negative outside.
func polyInside(p []fpt, q fpt) float64 {
	best, in := math.Inf(1), false
	for i, a := range p {
		b := p[(i+1)%len(p)]
		ab := b.sub(a)
		t := math.Max(0, math.Min(1, q.sub(a).dot(ab)/ab.dot(ab)))
		best = math.Min(best, q.sub(a.lerp(b, t)).len())
		if (a.y > q.y) != (b.y > q.y) && q.x < a.x+(q.y-a.y)*ab.x/ab.y {
			in = !in
		}
	}
	if in {
		return best
	}
	return -best
}

// polyRay is how far a ray from inside p runs before leaving it.
func polyRay(p []fpt, o, d fpt) float64 {
	best := math.Inf(1)
	for i, a := range p {
		e := p[(i+1)%len(p)].sub(a)
		den := d.cross(e)
		if den == 0 {
			continue
		}
		t, u := a.sub(o).cross(e)/den, a.sub(o).cross(d)/den
		if t > 0 && u >= 0 && u <= 1 {
			best = math.Min(best, t)
		}
	}
	if math.IsInf(best, 1) {
		return 0
	}
	return best
}

// --- the pattern -------------------------------------------------------------

type floralCell struct {
	at      fpt // the site; poly is relative to it
	corners []int
	poly    []fpt
	heavy   bool
	used    bool
}

type floralVine struct {
	pts  []fpt // unwrapped, starting at the first node
	root bool  // starts on its own rather than off another vine
	kids bool
}

type floralGen struct {
	*rand.Rand
	size    int
	px      []float64 // vine, leaf, petal, tone per texel
	cells   []floralCell
	corner  []fpt
	next    [][]int // corners joined by a border
	of      [][]int // cells around a corner
	tangent []fpt   // the vine's direction through a corner
	vines   []floralVine
	onVine  map[[2]int]int // border -> vine running along it
	strokes []floralStroke // in painting order
}

func newFloral(size int, seed int64) *floralGen {
	g := &floralGen{Rand: rand.New(rand.NewSource(seed)), size: size,
		px: make([]float64, 4*size*size), onVine: map[[2]int]int{}}
	g.scatter()
	g.relax()
	ends := g.grow()
	for i, v := range g.vines {
		g.paintVine(v, i)
	}
	g.decorate(ends)
	g.paint()
	return g
}

// scatter places the sites, joins up their cells' corners into a graph.
func (g *floralGen) scatter() {
	const room = 0.040 // extra distance a heavy site keeps
	var sites []fpt
	for i := 0; i < floralCells; i++ {
		var best fpt
		far := math.Inf(-1)
		for k := 0; k < 30*(i+1); k++ {
			c := fpt{g.Float64(), g.Float64()}
			d := math.Inf(1)
			for j, s := range sites {
				e := near(c, s).len()
				if j < floralHeavy {
					e -= room
				}
				d = math.Min(d, e)
			}
			if d > far {
				far, best = d, c
			}
		}
		sites = append(sites, best)
	}
	for i, s := range sites {
		c := floralCell{at: s, heavy: i < floralHeavy}
		for _, v := range torusCell(sites, i) {
			at, id := s.add(v), -1
			for k, o := range g.corner {
				if near(at, o).len() < 1e-7 {
					id = k
					break
				}
			}
			if id < 0 {
				id = len(g.corner)
				g.corner = append(g.corner, at)
			}
			c.corners = append(c.corners, id)
		}
		g.cells = append(g.cells, c)
	}
	g.next = make([][]int, len(g.corner))
	g.of = make([][]int, len(g.corner))
	for i, c := range g.cells {
		for k, a := range c.corners {
			b := c.corners[(k+1)%len(c.corners)]
			// Its neighbour adds the other direction.
			g.next[a] = append(g.next[a], b)
			g.of[a] = append(g.of[a], i)
		}
	}
}

func (g *floralGen) relax() {
	const heavyR = 0.080
	for it := 0; it < 14; it++ {
		move := make([]fpt, len(g.corner))
		for i := range g.corner {
			_, c := polyArea(torusCell(g.corner, i))
			move[i] = c.mul(0.45)
			for _, j := range g.of[i] {
				if !g.cells[j].heavy {
					continue
				}
				d := near(g.cells[j].at, g.corner[i])
				if l := d.len(); l < heavyR {
					move[i] = move[i].add(d.unit().mul(0.6 * (heavyR - l)))
				}
			}
		}
		for i := range g.corner {
			g.corner[i] = g.corner[i].add(move[i])
		}
	}
	for i := range g.cells {
		c := &g.cells[i]
		for _, k := range c.corners {
			c.poly = append(c.poly, near(c.at, g.corner[k]))
		}
		_, m := polyArea(c.poly)
		c.at = c.at.add(m)
		for k := range c.poly {
			c.poly[k] = c.poly[k].sub(m)
		}
	}
}

type floralEnd struct {
	corner int
	dir    fpt
}

// grow covers the corners with vines and returns where they end.
func (g *floralGen) grow() []floralEnd {
	const sharp = 1.75
	seen := make([]bool, len(g.corner))
	g.tangent = make([]fpt, len(g.corner))
	heavyAt := func(k int) int {
		for _, i := range g.of[k] {
			if g.cells[i].heavy && !g.cells[i].used {
				return i
			}
		}
		return -1
	}
	var ends []floralEnd
	run := func(from, to int, branch bool) {
		nodes, pts := []int{from, to}, []fpt{g.corner[from]}
		seen[from], seen[to] = true, true
		for {
			a, b := nodes[len(nodes)-2], nodes[len(nodes)-1]
			d := near(g.corner[a], g.corner[b])
			pts = append(pts, pts[len(pts)-1].add(d))
			if h := heavyAt(b); h >= 0 && len(nodes) > 3 && turn(d, near(g.corner[b], g.cells[h].at)) < 1.2 {
				break
			}
			best, at := sharp, -1
			for _, n := range g.next[b] {
				if t := turn(d, near(g.corner[b], g.corner[n])); !seen[n] && t < best {
					best, at = t, n
				}
			}
			if at < 0 {
				break
			}
			seen[at] = true
			nodes = append(nodes, at)
		}
		var start *fpt
		if branch {
			// Leave the parent along its own direction, then bend away.
			t := g.tangent[from].unit().lerp(pts[1].sub(pts[0]).unit(), 0.45).unit()
			start = &t
		}
		curve, tan := cubicSpline(pts, start)
		for i, n := range nodes {
			if i > 0 || !branch {
				g.tangent[n] = tan[i]
			}
			if i > 0 {
				a, b := nodes[i-1], n
				g.onVine[[2]int{a, b}], g.onVine[[2]int{b, a}] = len(g.vines), len(g.vines)
			}
		}
		g.vines = append(g.vines, floralVine{pts: curve, root: !branch})
		last := len(nodes) - 1
		e := []floralEnd{{nodes[last], tan[last]}}
		if !branch {
			e = append(e, floralEnd{from, tan[0].mul(-1)})
		}
		for _, x := range e {
			if h := heavyAt(x.corner); h >= 0 && turn(x.dir, near(g.corner[x.corner], g.cells[h].at)) < 1.4 {
				g.cells[h].used = true
				g.flower(&g.cells[h], x)
			} else {
				ends = append(ends, x)
			}
		}
	}
	for {
		// The gentlest branch off what has grown, else a vine of its own.
		best, a, b := sharp, -1, -1
		for i := range g.corner {
			if !seen[i] {
				continue
			}
			for _, n := range g.next[i] {
				if t := turn(g.tangent[i], near(g.corner[i], g.corner[n])); !seen[n] && t < best {
					best, a, b = t, i, n
				}
			}
		}
		if a >= 0 {
			run(a, b, true)
			continue
		}
		for i := range g.corner {
			for _, n := range g.next[i] {
				if !seen[i] && !seen[n] && (a < 0 || (heavyAt(i) >= 0 && heavyAt(a) < 0)) {
					a, b = i, n
				}
			}
		}
		if a < 0 {
			break
		}
		run(a, b, false)
	}
	return ends
}

// cubicSpline runs a C2 cubic through pts, optionally leaving in direction
// start, and returns it as a polyline with the tangent at each point.
func cubicSpline(pts []fpt, start *fpt) (line, tan []fpt) {
	const steps = 12
	n := len(pts)
	h := make([]float64, n)
	for i := 0; i+1 < n; i++ {
		h[i] = math.Max(pts[i+1].sub(pts[i]).len(), 1e-9)
	}
	// Solve for the tangents (per unit chord length).
	a, b, c, d := make([]float64, n), make([]float64, n), make([]float64, n), make([]fpt, n)
	slope := func(i int) fpt { return pts[i+1].sub(pts[i]).mul(1 / h[i]) }
	if start != nil {
		b[0], d[0] = 1, *start
	} else {
		b[0], c[0], d[0] = 2, 1, slope(0).mul(3)
	}
	for i := 1; i+1 < n; i++ {
		a[i], b[i], c[i] = h[i], 2*(h[i-1]+h[i]), h[i-1]
		d[i] = slope(i - 1).mul(3 * h[i]).add(slope(i).mul(3 * h[i-1]))
	}
	a[n-1], b[n-1], d[n-1] = 1, 2, slope(n-2).mul(3)
	for i := 1; i < n; i++ {
		w := a[i] / b[i-1]
		b[i] -= w * c[i-1]
		d[i] = d[i].sub(d[i-1].mul(w))
	}
	tan = make([]fpt, n)
	tan[n-1] = d[n-1].mul(1 / b[n-1])
	for i := n - 2; i >= 0; i-- {
		tan[i] = d[i].sub(tan[i+1].mul(c[i])).mul(1 / b[i])
	}
	for i := 0; i+1 < n; i++ {
		for k := 0; k < steps; k++ {
			line = append(line, hermite(pts[i], pts[i+1], tan[i].mul(h[i]), tan[i+1].mul(h[i]), float64(k)/steps))
		}
	}
	return append(line, pts[n-1]), tan
}

func hermite(p, q, u, v fpt, t float64) fpt {
	s := 1 - t
	return p.mul((1 + 2*t) * s * s).add(u.mul(t * s * s)).add(q.mul(t * t * (3 - 2*t))).add(v.mul(-t * t * s))
}

func curve(p, q, u, v fpt, n int) []fpt {
	out := make([]fpt, n+1)
	for i := range out {
		out[i] = hermite(p, q, u, v, float64(i)/float64(n))
	}
	return out
}

// --- the elements --------------------------------------------------------------

const (
	floralVineW = 0.0046 // half-widths, in tiles
	floralTipW  = 0.0028
	floralGap   = 0.0085 // room between an element and its cell's border
	floralLine  = 0.0019 // the dark lines inside elements
)

// decorate fills every cell the flowers at the vines' ends have not.
func (g *floralGen) decorate(ends []floralEnd) {
	for i := range g.cells {
		c := &g.cells[i]
		if !c.heavy || c.used {
			continue
		}
		// No vine ended here: branch one off the corner that bends least.
		best, at := math.Inf(1), floralEnd{}
		for _, k := range c.corners {
			d := near(g.corner[k], c.at)
			for _, t := range []fpt{g.tangent[k], g.tangent[k].mul(-1)} {
				if a := turn(t, d); t.len() > 0 && a < best {
					best, at = a, floralEnd{k, t}
				}
			}
		}
		c.used = true
		g.flower(c, at)
	}
	for _, e := range ends {
		best, at := 0.0, -1
		for _, i := range g.of[e.corner] {
			c := g.cells[i]
			a, _ := polyArea(c.poly)
			if s := a * (1.9 - turn(e.dir, near(g.corner[e.corner], c.at))); !c.used && s > best {
				best, at = s, i
			}
		}
		if at >= 0 {
			g.cells[at].used = true
			g.bud(&g.cells[at], e)
		} else {
			// No room left: a berry.
			s := []fpt{{}, e.dir.unit().mul(0.004)}
			g.stroke(g.corner[e.corner], s, constant(2, 0.0078), 2, nil, nil)
		}
	}
	for i := range g.cells {
		if c := &g.cells[i]; !c.used {
			g.leaf(c)
		}
	}
}

func (g *floralGen) paintVine(v floralVine, i int) {
	n := len(v.pts)
	hw := make([]float64, n)
	for k := range hw {
		hw[k] = floralVineW + (floralTipW-floralVineW)*float64(k)/float64(max(n-1, 40))
	}
	g.stroke(fpt{}, v.pts, hw, 0, nil, nil)
}

// blade is a leaf- or petal-shaped outline along spine: w at its widest, which
// is at t = peak.
func blade(spine []fpt, w, peak float64) []float64 {
	hw := make([]float64, len(spine))
	k := math.Log(0.5) / math.Log(peak)
	for i := range hw {
		t := float64(i) / float64(len(spine)-1)
		hw[i] = w * math.Pow(math.Sin(math.Pi*math.Pow(t, k)), 0.85)
	}
	return hw
}

// leaf grows from the vine on the cell's border towards its farthest corner.
func (g *floralGen) leaf(c *floralCell) {
	best, base, tip, side := 0.0, fpt{}, fpt{}, fpt{}
	for k, a := range c.corners {
		b := (k + 1) % len(c.corners)
		vi, ok := g.onVine[[2]int{a, c.corners[b]}]
		if !ok {
			continue
		}
		mid := c.poly[k].lerp(c.poly[b], 0.5)
		// The spline cuts the corner: start on it, not on the border.
		on, far := mid, math.Inf(1)
		for _, p := range g.vines[vi].pts {
			if d := near(c.at.add(mid), p); d.len() < far {
				far, on = d.len(), mid.add(d)
			}
		}
		for _, v := range c.poly {
			if d := v.sub(mid).len(); d > best {
				best, base, tip, side = d, on, v, c.poly[b].sub(c.poly[k]).unit()
			}
		}
	}
	if best == 0 {
		// No vine beside it: a fallen petal.
		a := fpt{0, 1}.rot(g.Float64() * 2 * math.Pi)
		r := 0.55 * polyInside(c.poly, fpt{})
		s := curve(a.mul(-r), a.mul(r), a.rot(0.6).mul(2*r), a.rot(-0.6).mul(2*r), 16)
		g.stroke(c.at, s, blade(s, 0.5*r, 0.6), 2, nil, nil)
		return
	}
	axis := tip.sub(base)
	tip = base.add(axis.mul(1 - 1.6*floralGap/axis.len()))
	axis = tip.sub(base)
	if side.dot(axis) < 0 {
		side = side.mul(-1)
	}
	// Leave along the vine, then swing to the tip.
	s := curve(base, tip, side.lerp(axis.unit(), 0.6).mul(axis.len()), axis, 28)
	body := s[4:]
	hw := blade(body, 1, 0.42)
	w := 0.40 * axis.len()
	for i := 1; i+1 < len(body); i++ {
		n := body[i+1].sub(body[i-1]).unit().perp()
		if hw[i] > 0.3 {
			room := math.Min(polyRay(c.poly, body[i], n), polyRay(c.poly, body[i], n.mul(-1))) - floralGap
			w = math.Min(w, math.Max(room, 0.014)/hw[i])
		}
	}
	for i := range hw {
		hw[i] *= w
	}
	g.stroke(c.at, s[:6], constant(6, floralTipW), 0, nil, nil)
	lit := func(t, off float64) float64 {
		if off > 0 {
			return 1
		}
		return 0.45
	}
	g.stroke(c.at, body, hw, 1, lit, c.poly)
	g.stroke(c.at, body[:len(body)*5/6], constant(len(body)*5/6, floralLine), -1, nil, nil)
}

func constant(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// bud closes off a vine's end.
func (g *floralGen) bud(c *floralCell, e floralEnd) {
	from := near(c.at, g.corner[e.corner])
	d := from.mul(-1).unit()
	room := polyRay(c.poly, fpt{}, d) + from.len()
	neck := from.add(d.mul(0.42 * room))
	stem := curve(from, neck, e.dir.unit().mul(0.5*room), d.mul(0.4*room), 14)
	g.stroke(c.at, stem, constant(len(stem), floralTipW), 0, nil, nil)
	l := math.Min(0.46*room, 0.048)
	s := []fpt{}
	for i := 0; i <= 14; i++ {
		s = append(s, neck.add(d.mul(l*float64(i)/14)))
	}
	w := math.Min(0.40*l, polyInside(c.poly, neck.add(d.mul(l/2)))-0.6*floralGap)
	g.stroke(c.at, s, blade(s, math.Max(w, 0.009), 0.40), 2, func(t, off float64) float64 { return 0.9 - 0.5*t }, c.poly)
	// The green cup it opens from.
	for _, a := range []float64{-0.55, 0.55} {
		q := neck.add(d.rot(a).mul(0.62 * l))
		p := curve(neck, q, d.rot(2*a).mul(0.6*l), d.rot(-a).mul(0.5*l), 10)
		g.petal(c, p, 0.13*l, 0.45, 1, 0.8)
	}
}

// petal paints a blade with a dark line around it, over what is there.
func (g *floralGen) petal(c *floralCell, s []fpt, w, peak float64, layer int, tone float64) {
	hw := blade(s, w, peak)
	edge := make([]float64, len(hw))
	for i := range hw {
		edge[i] = hw[i] + 1.5*floralLine
	}
	g.stroke(c.at, s, edge, -1, nil, c.poly)
	g.stroke(c.at, s, hw, layer, func(t, off float64) float64 { return tone * (0.45 + 0.55*t) }, c.poly)
}

// flower is a peony seen from the side: petals fan out from the stem as far as
// the cell lets each of them.
func (g *floralGen) flower(c *floralCell, e floralEnd) {
	from := near(c.at, g.corner[e.corner])
	d := from.mul(-1).unit()
	base := from.mul(0.42)
	stem := curve(from, base, e.dir.unit().mul(0.9*from.len()), d.mul(0.6*from.len()), 14)
	g.stroke(c.at, stem, constant(len(stem), floralVineW), 0, nil, nil)

	fan := func(n int, spread, reach, width, tone float64) {
		type leaf struct{ a, l float64 }
		var ps []leaf
		for i := 0; i < n; i++ {
			a := spread * (2*(float64(i)+0.5)/float64(n) - 1)
			a += (g.Float64() - 0.5) * 0.25 * spread / float64(n)
			// The room its whole width has, not only its middle.
			l := math.Inf(1)
			for _, o := range []float64{-0.16, 0, 0.16} {
				l = math.Min(l, polyRay(c.poly, base, d.rot(a+o)))
			}
			ps = append(ps, leaf{a, math.Min(l-floralGap, 0.135) * reach})
		}
		// Outer petals first, the middle ones over them.
		sort.Slice(ps, func(i, j int) bool { return math.Abs(ps[i].a) > math.Abs(ps[j].a) })
		for _, p := range ps {
			out := d.rot(p.a)
			q := base.add(out.mul(p.l))
			s := curve(base, q, d.rot(0.55*p.a).mul(p.l), out.rot(0.35*p.a).mul(p.l), 20)
			g.petal(c, s, width*p.l, 0.66, 2, tone*(0.85+0.15*g.Float64()))
		}
	}
	fan(8, 1.95, 1.0, 0.25, 0.80)
	fan(5, 0.95, 0.78, 0.23, 1.0)
	fan(3, 0.45, 0.50, 0.26, 0.75)
	for _, a := range []float64{-1.25, 1.25, -0.45, 0.45} {
		l := 0.030
		q := base.add(d.rot(a).mul(l))
		g.petal(c, curve(base, q, d.rot(1.4*a).mul(l), d.rot(0.5*a).mul(l), 10), 0.0062, 0.45, 1, 0.8)
	}
}

// --- drawing ---------------------------------------------------------------------

// stroke paints the band around line (relative to at) that is hw wide at each
// point. layer picks vine, leaf or petal; -1 clears back to the ground. tone
// gets the place along the line, 0..1, and the side of it; clip keeps the paint
// inside a cell.
func (g *floralGen) stroke(at fpt, line []fpt, hw []float64, layer int, tone func(t, off float64) float64, clip []fpt) {
	g.strokes = append(g.strokes, floralStroke{at, line, hw, layer, tone, clip})
}

type floralStroke struct {
	at    fpt
	line  []fpt
	hw    []float64
	layer int
	tone  func(t, off float64) float64
	clip  []fpt
}

// paint draws the strokes, each worker its own rows of the tile.
func (g *floralGen) paint() {
	const rows = 32
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for y := range next {
				for _, s := range g.strokes {
					g.paintRows(s, y, y+rows)
				}
			}
		}()
	}
	for y := 0; y < g.size; y += rows {
		next <- y
	}
	close(next)
	wg.Wait()
}

// paintRows draws the part of a stroke that falls on the tile's rows r0..r1.
func (g *floralGen) paintRows(s floralStroke, r0, r1 int) {
	at, line, hw, layer, tone, clip := s.at, s.line, s.hw, s.layer, s.tone, s.clip
	n := float64(g.size)
	// In chunks, so a vine across the tile does not visit every texel.
	const chunk = 24
	for lo := 0; lo+1 < len(line); lo += chunk {
		hi := min(lo+chunk+1, len(line))
		x0, y0, x1, y1, wide := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1), 0.0
		for i := lo; i < hi; i++ {
			p := at.add(line[i])
			x0, x1 = math.Min(x0, p.x), math.Max(x1, p.x)
			y0, y1 = math.Min(y0, p.y), math.Max(y1, p.y)
			wide = math.Max(wide, hw[i])
		}
		wide += 1.5 / n
		for y := int(math.Floor((y0 - wide) * n)); y <= int((y1+wide)*n)+1; y++ {
			row := (y%g.size + g.size) % g.size
			if row < r0 || row >= r1 {
				continue
			}
			for x := int(math.Floor((x0 - wide) * n)); x <= int((x1+wide)*n)+1; x++ {
				q := fpt{(float64(x) + 0.5) / n, (float64(y) + 0.5) / n}.sub(at)
				in, along, off := math.Inf(-1), 0.0, 0.0
				for i := lo; i+1 < hi; i++ {
					a, ab := line[i], line[i+1].sub(line[i])
					t := math.Max(0, math.Min(1, q.sub(a).dot(ab)/math.Max(ab.dot(ab), 1e-18)))
					e := q.sub(a.add(ab.mul(t)))
					if e.dot(e) > wide*wide {
						continue
					}
					if d := hw[i] + (hw[i+1]-hw[i])*t - e.len(); d > in {
						in, along, off = d, (float64(i)+t)/float64(len(line)-1), ab.cross(e)
					}
				}
				if clip != nil && in*n > -0.5 {
					in = math.Min(in, polyInside(clip, q)-0.6*floralGap)
				}
				cov := math.Max(0, math.Min(1, 0.5+in*n))
				if cov == 0 {
					continue
				}
				px := g.px[4*(row*g.size+((x%g.size)+g.size)%g.size):][:4]
				for k := 0; k < 3; k++ {
					px[k] *= 1 - cov
				}
				if layer >= 0 {
					px[layer] += cov
				}
				if tone != nil {
					px[3] += (tone(along, off) - px[3]) * cov
				}
			}
		}
	}
}

func (g *floralGen) pack() []byte {
	out := make([]byte, len(g.px))
	for i, v := range g.px {
		out[i] = byte(math.Max(0, math.Min(1, v))*255 + 0.5)
	}
	return out
}
