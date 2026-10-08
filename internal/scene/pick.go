package scene

import (
	"math"

	"raytracer/internal/vec"
)

// PrimitiveHit names the nearest primitive along a ray: its kind ("box",
// "sphere", ..., or "terrain"), index into that slice, and source id.
type PrimitiveHit struct {
	Kind  string
	Index int
	Src   int32
	Point vec.V
	Dist  float64
}

// PickPrimitive returns the nearest primitive of any kind along ray within
// maxDist. Unlike CastRay it covers every primitive slice, and reports which
// one it hit rather than a walkable surface. Terrain occludes but has no Src.
func (s *Scene) PickPrimitive(ray vec.Ray, maxDist float64) (PrimitiveHit, bool) {
	if s == nil || ray.Dir.LenSq() < 1e-18 {
		return PrimitiveHit{}, false
	}
	ray.Dir = ray.Dir.Normalize()
	best := PrimitiveHit{Dist: maxDist}
	found := false
	// try converts the local hit back to world space and measures the distance
	// there, so scaled instance transforms compare fairly.
	try := func(kind string, i int, sf *Surface, lr vec.Ray, t float64) {
		if math.IsInf(t, 1) || math.IsNaN(t) || t < eps {
			return
		}
		p := lr.At(t)
		if sf != nil && sf.Xform != nil {
			p = sf.Xform.ToWorld(p)
		}
		d := p.Sub(ray.Origin).Len()
		if d >= best.Dist {
			return
		}
		best = PrimitiveHit{Kind: kind, Index: i, Point: p, Dist: d}
		if sf != nil {
			best.Src = sf.Src
		}
		found = true
	}
	local := func(sf *Surface) vec.Ray {
		if sf.Xform != nil {
			return sf.Xform.LocalRay(ray)
		}
		return ray
	}

	for i := range s.Terrains {
		try("terrain", i, nil, ray, s.Terrains[i].IntersectWithin(ray, maxDist))
	}
	for i := range s.Planes {
		// Planes carry their placement baked into N/D (see sceneio.mergeScene).
		try("plane", i, &Surface{Src: s.Planes[i].Src}, ray, s.Planes[i].Intersect(ray))
	}
	for i := range s.Spheres {
		o := &s.Spheres[i]
		lr := local(&o.Surface)
		try("sphere", i, &o.Surface, lr, o.Intersect(lr))
	}
	for i := range s.Boxes {
		o := &s.Boxes[i]
		lr := local(&o.Surface)
		try("box", i, &o.Surface, lr, o.Intersect(lr))
	}
	for i := range s.Cylinders {
		o := &s.Cylinders[i]
		lr := local(&o.Surface)
		try("cylinder", i, &o.Surface, lr, o.Intersect(lr))
	}
	for i := range s.Cones {
		o := &s.Cones[i]
		lr := local(&o.Surface)
		try("cone", i, &o.Surface, lr, o.Intersect(lr))
	}
	for i := range s.Tori {
		o := &s.Tori[i]
		lr := local(&o.Surface)
		try("torus", i, &o.Surface, lr, o.Intersect(lr))
	}
	for i := range s.Rings {
		o := &s.Rings[i]
		lr := local(&o.Surface)
		try("ring", i, &o.Surface, lr, o.Intersect(lr))
	}
	for i := range s.Lenses {
		o := &s.Lenses[i]
		lr := local(&o.Surface)
		try("lens", i, &o.Surface, lr, o.Intersect(lr))
	}
	return best, found
}
