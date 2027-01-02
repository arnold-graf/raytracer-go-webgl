package scenepack

import (
	"slices"

	"raytracer/internal/scene"
)

// gpuIndexMap maps scene primitive indices to packed GPU primitive indices, for
// the primitives that change without a rebuild: they are packed after the static
// ones (instancing templates, with BLAS entries of their own, come after both).
type gpuIndexMap struct {
	sphere        map[int]int
	box           map[int]int
	cylinder      map[int]int
	cone          map[int]int
	torus         map[int]int
	lens          map[int]int
	primToBlocker map[int]int // prim GPU index -> blocker GPU index
}

func newGPUIndexMap() gpuIndexMap {
	return gpuIndexMap{
		sphere: map[int]int{}, box: map[int]int{}, cylinder: map[int]int{},
		cone: map[int]int{}, torus: map[int]int{}, lens: map[int]int{},
	}
}

// dynSet holds scene indices of one kind. The value is true for a primitive an
// object's states switch (scene.SwitchedPrims), false for a dynamic body's.
type dynSet map[int]bool

func (d dynSet) has(i int) bool { _, ok := d[i]; return ok }

// dynSets are the primitives that change without a rebuild, by kind.
type dynSets struct {
	sphere, box, cylinder, cone, torus, lens dynSet
}

func dynamicIndexSets(s *scene.Scene) dynSets {
	d := dynSets{dynSet{}, dynSet{}, dynSet{}, dynSet{}, dynSet{}, dynSet{}}
	if s == nil {
		return d
	}
	body := func(set dynSet, span [2]int) {
		for i := span[0]; i < span[1]; i++ {
			set[i] = false
		}
	}
	for i := range s.DynamicBodies {
		db := &s.DynamicBodies[i]
		body(d.sphere, db.Spheres)
		body(d.box, db.Boxes)
		body(d.cylinder, db.Cylinders)
		body(d.torus, db.Tori)
		body(d.lens, db.Lenses)
	}
	switched := func(set dynSet, idx []int) {
		for _, i := range idx {
			set[i] = true
		}
	}
	sw := s.SwitchedPrims()
	switched(d.sphere, sw.Spheres)
	switched(d.box, sw.Boxes)
	switched(d.cylinder, sw.Cylinders)
	switched(d.cone, sw.Cones)
	switched(d.torus, sw.Tori)
	switched(d.lens, sw.Lenses)
	return d
}

func appendDynamicBodyPrimitives(s *scene.Scene, prims []GPUPrimitive) ([]GPUPrimitive, gpuIndexMap) {
	d, m := dynamicIndexSets(s), newGPUIndexMap()
	if s == nil {
		return prims, m
	}
	for i := range s.Spheres {
		if d.sphere.has(i) {
			m.sphere[i] = len(prims)
			prims = append(prims, spherePrim(&s.Spheres[i]))
		}
	}
	holes := boxHolePrefix(nil, s)
	for i := range s.Boxes {
		if d.box.has(i) {
			m.box[i] = len(prims)
			prims = append(prims, boxPrim(&s.Boxes[i], holes[i]))
		}
	}
	for i := range s.Cylinders {
		if d.cylinder.has(i) {
			m.cylinder[i] = len(prims)
			prims = append(prims, cylinderPrim(&s.Cylinders[i]))
		}
	}
	for i := range s.Cones {
		if d.cone.has(i) {
			m.cone[i] = len(prims)
			prims = append(prims, conePrim(&s.Cones[i]))
		}
	}
	for i := range s.Tori {
		if d.torus.has(i) {
			m.torus[i] = len(prims)
			prims = append(prims, torusPrim(&s.Tori[i]))
		}
	}
	for i := range s.Lenses {
		if d.lens.has(i) {
			m.lens[i] = len(prims)
			prims = append(prims, lensPrim(&s.Lenses[i]))
		}
	}
	if len(prims) > maxPrims {
		prims = prims[:maxPrims]
	}
	return prims, m
}

// The blocker functions pack a primitive's shadow copy: the primitive itself,
// or a hidden one while it casts no shadow. ok is whether it casts one.

func sphereBlocker(sp *scene.Sphere) (p GPUPrimitive, ok bool) {
	if sp.Mat != scene.MatEmit && sp.CastsShadow() {
		return spherePrim(sp), true
	}
	h := sp.Hidden()
	return spherePrim(&h), false
}

func boxBlocker(bx *scene.Box, holes uint32) (p GPUPrimitive, ok bool) {
	if bx.CastsShadow() {
		return boxPrim(bx, holes), true
	}
	h := bx.Hidden()
	return boxPrim(&h, holes), false
}

func cylinderBlocker(cy *scene.Cylinder) (p GPUPrimitive, ok bool) {
	if cy.CastsShadow() {
		return cylinderPrim(cy), true
	}
	h := cy.Hidden()
	return cylinderPrim(&h), false
}

func coneBlocker(co *scene.Cone) (p GPUPrimitive, ok bool) {
	if co.CastsShadow() {
		return conePrim(co), true
	}
	h := co.Hidden()
	return conePrim(&h), false
}

func lensBlocker(ln *scene.Lens) (p GPUPrimitive, ok bool) {
	if ln.CastsShadow() {
		return lensPrim(ln), true
	}
	h := ln.Hidden()
	return lensPrim(&h), false
}

// appendDynamicBodyBlockers packs the shadow copies. A switched primitive gets
// one even while it casts no shadow, since another state may, unless it is set
// never to: a candle's flame would only add a box to the tree. Tori never do.
func appendDynamicBodyBlockers(s *scene.Scene, blockers []GPUPrimitive) ([]GPUPrimitive, gpuIndexMap) {
	d, m := dynamicIndexSets(s), newGPUIndexMap()
	if s == nil {
		return blockers, m
	}
	add := func(at map[int]int, i int, switched bool, mode scene.ShadowMode, p GPUPrimitive, casts bool) {
		if casts || switched && mode != scene.ShadowOff {
			at[i] = len(blockers)
			blockers = append(blockers, p)
		}
	}
	for i := range s.Spheres {
		if sw, ok := d.sphere[i]; ok {
			p, casts := sphereBlocker(&s.Spheres[i])
			add(m.sphere, i, sw, s.Spheres[i].Shadow, p, casts)
		}
	}
	holes := boxHolePrefix(nil, s)
	for i := range s.Boxes {
		if sw, ok := d.box[i]; ok {
			p, casts := boxBlocker(&s.Boxes[i], holes[i])
			add(m.box, i, sw, s.Boxes[i].Shadow, p, casts)
		}
	}
	for i := range s.Cylinders {
		if sw, ok := d.cylinder[i]; ok {
			p, casts := cylinderBlocker(&s.Cylinders[i])
			add(m.cylinder, i, sw, s.Cylinders[i].Shadow, p, casts)
		}
	}
	for i := range s.Cones {
		if sw, ok := d.cone[i]; ok {
			p, casts := coneBlocker(&s.Cones[i])
			add(m.cone, i, sw, s.Cones[i].Shadow, p, casts)
		}
	}
	for i := range s.Lenses {
		if sw, ok := d.lens[i]; ok {
			p, casts := lensBlocker(&s.Lenses[i])
			add(m.lens, i, sw, s.Lenses[i].Shadow, p, casts)
		}
	}
	return blockers, m
}

// dynPrim is one primitive that changes without a rebuild: its kind, and its
// index in the scene, in prims[] and in blockers[] (-1 when it has no copy).
type dynPrim struct {
	kind         uint32
	scene        int
	gpu, blocker int
}

// dynamicPrims lists them in GPU order, from a layout packed for s.
func dynamicPrims(l *primLayout) []dynPrim {
	var out []dynPrim
	add := func(kind uint32, m map[int]int) {
		for i, gi := range m {
			bi, ok := l.gpu.primToBlocker[gi]
			if !ok {
				bi = -1
			}
			out = append(out, dynPrim{kind, i, gi, bi})
		}
	}
	add(primSphere, l.gpu.sphere)
	add(primBox, l.gpu.box)
	add(primCylinder, l.gpu.cylinder)
	add(primCone, l.gpu.cone)
	add(primTorus, l.gpu.torus)
	add(primLens, l.gpu.lens)
	slices.SortFunc(out, func(a, b dynPrim) int { return a.gpu - b.gpu })
	return out
}

// pack packs d's primitive and its shadow copy as the scene has them now.
func (d *dynPrim) pack(s *scene.Scene, holeStart []uint32) (p, blocker GPUPrimitive) {
	switch d.kind {
	case primSphere:
		o := &s.Spheres[d.scene]
		p = spherePrim(o)
		blocker, _ = sphereBlocker(o)
	case primBox:
		o, h := &s.Boxes[d.scene], holeStart[d.scene]
		p = boxPrim(o, h)
		blocker, _ = boxBlocker(o, h)
	case primCylinder:
		o := &s.Cylinders[d.scene]
		p = cylinderPrim(o)
		blocker, _ = cylinderBlocker(o)
	case primCone:
		o := &s.Cones[d.scene]
		p = conePrim(o)
		blocker, _ = coneBlocker(o)
	case primTorus:
		p = torusPrim(&s.Tori[d.scene])
	case primLens:
		o := &s.Lenses[d.scene]
		p = lensPrim(o)
		blocker, _ = lensBlocker(o)
	}
	return p, blocker
}

func linkPrimToBlocker(prim, blocker gpuIndexMap) map[int]int {
	out := map[int]int{}
	link := func(prim, blocker map[int]int) {
		for i, gi := range prim {
			if bi, ok := blocker[i]; ok {
				out[gi] = bi
			}
		}
	}
	link(prim.sphere, blocker.sphere)
	link(prim.box, blocker.box)
	link(prim.cylinder, blocker.cylinder)
	link(prim.cone, blocker.cone)
	link(prim.lens, blocker.lens)
	return out
}

func packPrimitivesWithoutDynamic(s *scene.Scene) []GPUPrimitive {
	return packPrimitivesOmitDynamic(s, s)
}

func packPrimitivesOmitDynamic(s *scene.Scene, skipFrom *scene.Scene) []GPUPrimitive {
	if s == nil {
		return nil
	}
	d := dynamicIndexSets(skipFrom)
	out := make([]GPUPrimitive, 0, len(s.Spheres)+len(s.Planes)+len(s.Boxes))
	for i := range s.Spheres {
		if d.sphere.has(i) {
			continue
		}
		sp := &s.Spheres[i]
		out = append(out, spherePrim(sp))
	}
	for i := range s.Planes {
		pl := &s.Planes[i]
		out = append(out, GPUPrimitive{
			GeoA:    [4]float32{f(pl.N.X), f(pl.N.Y), f(pl.N.Z), f(pl.D)},
			Albedo:  albedo(pl.Albedo),
			Albedo2: albedo(pl.Albedo2),
			Params:  surfaceParams(pl.Surface),
			Params2: surfaceParams2(pl.Surface),
			Meta:    [4]uint32{primPlane, uint32(pl.Mat), uint32(pl.Tex), surfaceFlags(pl.Surface)},
		})
	}
	holeStart := uint32(0)
	for i := range s.Boxes {
		if d.box.has(i) {
			holeStart += boxHoleRecords(&s.Boxes[i])
			continue
		}
		out = append(out, boxPrim(&s.Boxes[i], holeStart))
		holeStart += boxHoleRecords(&s.Boxes[i])
	}
	for i := range s.Cylinders {
		if d.cylinder.has(i) {
			continue
		}
		out = append(out, cylinderPrim(&s.Cylinders[i]))
	}
	for i := range s.Cones {
		if d.cone.has(i) {
			continue
		}
		out = append(out, conePrim(&s.Cones[i]))
	}
	for i := range s.Tori {
		if d.torus.has(i) {
			continue
		}
		out = append(out, torusPrim(&s.Tori[i]))
	}
	for i := range s.Rings {
		out = append(out, ringPrim(&s.Rings[i]))
	}
	for i := range s.Lenses {
		if d.lens.has(i) {
			continue
		}
		out = append(out, lensPrim(&s.Lenses[i]))
	}
	return out
}

func packBlockersWithoutDynamic(s *scene.Scene) []GPUPrimitive {
	return packBlockersOmitDynamic(s, s)
}

func packBlockersOmitDynamic(s *scene.Scene, skipFrom *scene.Scene) []GPUPrimitive {
	if s == nil {
		return nil
	}
	d := dynamicIndexSets(skipFrom)
	out := make([]GPUPrimitive, 0, len(s.Spheres)+len(s.Planes)+len(s.Boxes))
	for i := range s.Spheres {
		if d.sphere.has(i) {
			continue
		}
		sp := &s.Spheres[i]
		if sp.Mat == scene.MatEmit || !sp.CastsShadow() {
			continue
		}
		out = append(out, spherePrim(sp))
	}
	for i := range s.Planes {
		pl := &s.Planes[i]
		out = append(out, GPUPrimitive{
			GeoA:    [4]float32{f(pl.N.X), f(pl.N.Y), f(pl.N.Z), f(pl.D)},
			Albedo:  albedo(pl.Albedo),
			Albedo2: albedo(pl.Albedo2),
			Params:  surfaceParams(pl.Surface),
			Params2: surfaceParams2(pl.Surface),
			Meta:    [4]uint32{primPlane, uint32(pl.Mat), uint32(pl.Tex), surfaceFlags(pl.Surface)},
		})
	}
	holeStart := uint32(0)
	for i := range s.Boxes {
		if d.box.has(i) {
			holeStart += boxHoleRecords(&s.Boxes[i])
			continue
		}
		bx := &s.Boxes[i]
		if bx.CastsShadow() {
			out = append(out, boxPrim(bx, holeStart))
		}
		holeStart += boxHoleRecords(bx)
	}
	for i := range s.Cylinders {
		if d.cylinder.has(i) {
			continue
		}
		cy := &s.Cylinders[i]
		if !cy.CastsShadow() {
			continue
		}
		out = append(out, cylinderPrim(cy))
	}
	for i := range s.Cones {
		if d.cone.has(i) {
			continue
		}
		co := &s.Cones[i]
		if !co.CastsShadow() {
			continue
		}
		out = append(out, conePrim(co))
	}
	for i := range s.Rings {
		if rg := &s.Rings[i]; rg.CastsShadow() {
			out = append(out, ringPrim(rg))
		}
	}
	for i := range s.Lenses {
		if d.lens.has(i) {
			continue
		}
		ln := &s.Lenses[i]
		if !ln.CastsShadow() {
			continue
		}
		out = append(out, lensPrim(ln))
	}
	return out
}
