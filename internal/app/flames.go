package app

import (
	"math"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// Flames sways the small flames near the player: candles and the like, every
// part with scene.Surface.Flame. They only ever move in place, so the renderer
// updates them without a rebuild; further off they stand still, where the
// movement would be less than a pixel.
type Flames struct {
	sc                 *scene.Scene
	gen                uint64
	spheres, cylinders int
	parts              []flamePart
	clock              float64
}

const (
	flameNear = 5.0 // full movement up to here
	flameFar  = 9.0 // none from here on
)

type flamePart struct {
	index    int
	cylinder bool
	// The part as authored, and where its flame stands in the world.
	sphere scene.Sphere
	cyl    scene.Cylinder
	foot   vec.V
	// What was last written, to notice when somebody else has written since: a
	// candle that is blown out or lit is copied over in place.
	wrote  *scene.Transform
	radius float64
	moved  bool
}

func (p *flamePart) surface(sc *scene.Scene) (*scene.Surface, float64) {
	if p.cylinder {
		c := &sc.Cylinders[p.index]
		return &c.Surface, c.Radius
	}
	s := &sc.Spheres[p.index]
	return &s.Surface, s.Radius
}

// adopt takes the part as it is in the scene now for its authored pose.
func (p *flamePart) adopt(sc *scene.Scene) {
	var low vec.V
	if p.cylinder {
		p.cyl = sc.Cylinders[p.index]
		low = vec.New(p.cyl.CX, p.cyl.YMin, p.cyl.CZ)
	} else {
		p.sphere = sc.Spheres[p.index]
		low = p.sphere.Center.Sub(vec.New(0, p.sphere.Radius, 0))
	}
	s, r := p.surface(sc)
	p.foot = s.Xform.ToWorld(low.Sub(vec.New(0, s.FlameFoot, 0)))
	p.wrote, p.radius, p.moved = s.Xform, r, false
}

// Update poses the flames for this tick.
func (f *Flames) Update(sc *scene.Scene, cam *camera.Camera, dt float64) {
	if sc == nil || cam == nil {
		return
	}
	f.clock += dt
	if f.sc != sc || f.gen != sc.Generation() || f.spheres != len(sc.Spheres) || f.cylinders != len(sc.Cylinders) {
		f.find(sc)
	}
	changed := false
	for i := range f.parts {
		p := &f.parts[i]
		if s, r := p.surface(sc); s.Xform != p.wrote || r != p.radius {
			p.adopt(sc)
		}
		if p.radius < 1e-3 { // blown out
			continue
		}
		d := math.Sqrt(p.foot.Sub(cam.Pos).LenSq())
		amount := 1 - phase(d, flameNear, flameFar)
		if amount == 0 && !p.moved {
			continue
		}
		p.pose(sc, f.clock, amount)
		changed = true
	}
	if changed {
		sc.TouchTransforms()
	}
}

func (f *Flames) find(sc *scene.Scene) {
	// Parts that are swayed right now go back first: their pose in the scene is
	// not the authored one.
	rest := map[*scene.Transform]flamePart{}
	if f.sc == sc {
		for _, p := range f.parts {
			if p.moved {
				rest[p.wrote] = p
			}
		}
	}
	f.sc, f.gen, f.spheres, f.cylinders = sc, sc.Generation(), len(sc.Spheres), len(sc.Cylinders)
	f.parts = f.parts[:0]
	add := func(p flamePart) {
		if s, r := p.surface(sc); s.Xform != nil {
			if old, ok := rest[s.Xform]; ok && old.cylinder == p.cylinder && old.radius == r {
				old.index = p.index
				f.parts = append(f.parts, old)
				return
			}
		}
		p.adopt(sc)
		f.parts = append(f.parts, p)
	}
	found := sc.Flames()
	for _, i := range found.Spheres {
		add(flamePart{index: i})
	}
	for _, i := range found.Cylinders {
		add(flamePart{index: i, cylinder: true})
	}
}

// pose leans and stretches the part with the rest of its flame. All parts of
// one have the same foot, which also sets it apart from its neighbours.
func (p *flamePart) pose(sc *scene.Scene, clock, amount float64) {
	c := clock + 3.7*p.foot.X + 5.3*p.foot.Z + 1.9*p.foot.Y
	lean, tall := flameSway(c)
	lean, tall = lean.Scale(amount), 1+(tall-1)*amount
	s, _ := p.surface(sc)
	x := s.FlameFoot
	if p.cylinder {
		y := p.cyl
		foot := y.YMin - x
		y.YMin, y.YMax = foot+(y.YMin-foot)*tall, foot+(y.YMax-foot)*tall
		y.Xform = p.leaning(lean, y.Xform, amount)
		sc.Cylinders[p.index] = y
		p.wrote = y.Xform
	} else {
		b := p.sphere
		b.Center.Y += (b.Radius + x) * (tall - 1)
		b.Xform = p.leaning(lean, b.Xform, amount)
		sc.Spheres[p.index] = b
		p.wrote = b.Xform
	}
	p.moved = amount > 0
}

func (p *flamePart) leaning(lean vec.V, rest *scene.Transform, amount float64) *scene.Transform {
	n := lean.Len()
	if amount == 0 || n < 1e-6 {
		return rest
	}
	axis := vec.New(lean.Z/n, 0, -lean.X/n) // up x lean
	return scene.RotationAbout(axis, math.Atan(n)*180/math.Pi, p.foot).Compose(rest)
}

// flameSway is how a flame in still air moves at time c: which way it leans,
// as the tangent of the angle, and how tall it is against its rest.
func flameSway(c float64) (lean vec.V, tall float64) {
	return vec.New(
			0.05*math.Sin(3.1*c)+0.03*math.Sin(7.7*c), 0,
			0.05*math.Sin(2.6*c+1)+0.03*math.Sin(8.9*c)),
		1 + 0.07*math.Sin(5.3*c) + 0.05*math.Sin(13*c+2)
}
