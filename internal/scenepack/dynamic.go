package scenepack

import "raytracer/internal/scene"

// gpuIndexMap maps scene primitive indices to packed GPU primitive indices.
// Used for instanced scenes where dynamic NPC geometry is appended after the
// static prefix (templates use separate BLAS entries).
type gpuIndexMap struct {
	sphere        map[int]int
	box           map[int]int
	cylinder      map[int]int
	torus         map[int]int
	lens          map[int]int
	primToBlocker map[int]int // prim GPU index -> blocker GPU index
}

func dynamicIndexSets(s *scene.Scene) (spheres, boxes, cylinders, tori, lenses map[int]struct{}) {
	spheres, boxes, cylinders, tori, lenses = map[int]struct{}{}, map[int]struct{}{}, map[int]struct{}{}, map[int]struct{}{}, map[int]struct{}{}
	if s == nil {
		return
	}
	for _, db := range s.DynamicBodies {
		for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
			spheres[i] = struct{}{}
		}
		for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
			boxes[i] = struct{}{}
		}
		for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
			cylinders[i] = struct{}{}
		}
		for i := db.Tori[0]; i < db.Tori[1]; i++ {
			tori[i] = struct{}{}
		}
		for i := db.Lenses[0]; i < db.Lenses[1]; i++ {
			lenses[i] = struct{}{}
		}
	}
	return
}

func appendDynamicBodyPrimitives(s *scene.Scene, prims []GPUPrimitive) ([]GPUPrimitive, gpuIndexMap) {
	sphSet, boxSet, cylSet, torSet, lensSet := dynamicIndexSets(s)
	m := gpuIndexMap{
		sphere:   map[int]int{},
		box:      map[int]int{},
		cylinder: map[int]int{},
		torus:    map[int]int{},
		lens:     map[int]int{},
	}
	if s == nil {
		return prims, m
	}
	for i := range s.Spheres {
		if _, ok := sphSet[i]; !ok {
			continue
		}
		sp := &s.Spheres[i]
		m.sphere[i] = len(prims)
		prims = append(prims, spherePrim(sp))
	}
	holes := boxHolePrefix(nil, s)
	for i := range s.Boxes {
		if _, ok := boxSet[i]; !ok {
			continue
		}
		m.box[i] = len(prims)
		prims = append(prims, boxPrim(&s.Boxes[i], holes[i]))
	}
	for i := range s.Cylinders {
		if _, ok := cylSet[i]; !ok {
			continue
		}
		m.cylinder[i] = len(prims)
		prims = append(prims, cylinderPrim(&s.Cylinders[i]))
	}
	for i := range s.Tori {
		if _, ok := torSet[i]; !ok {
			continue
		}
		m.torus[i] = len(prims)
		prims = append(prims, torusPrim(&s.Tori[i]))
	}
	for i := range s.Lenses {
		if _, ok := lensSet[i]; !ok {
			continue
		}
		m.lens[i] = len(prims)
		prims = append(prims, lensPrim(&s.Lenses[i]))
	}
	if len(prims) > maxPrims {
		prims = prims[:maxPrims]
	}
	return prims, m
}

func appendDynamicBodyBlockers(s *scene.Scene, blockers []GPUPrimitive) ([]GPUPrimitive, gpuIndexMap) {
	sphSet, boxSet, cylSet, _, _ := dynamicIndexSets(s)
	m := gpuIndexMap{
		sphere:   map[int]int{},
		box:      map[int]int{},
		cylinder: map[int]int{},
		torus:    map[int]int{},
		lens:     map[int]int{},
	}
	if s == nil {
		return blockers, m
	}
	for i := range s.Spheres {
		if _, ok := sphSet[i]; !ok {
			continue
		}
		sp := &s.Spheres[i]
		if sp.Mat == scene.MatEmit || !sp.CastsShadow() {
			continue
		}
		m.sphere[i] = len(blockers)
		blockers = append(blockers, spherePrim(sp))
	}
	holes := boxHolePrefix(nil, s)
	for i := range s.Boxes {
		if _, ok := boxSet[i]; !ok {
			continue
		}
		bx := &s.Boxes[i]
		if !bx.CastsShadow() {
			continue
		}
		m.box[i] = len(blockers)
		blockers = append(blockers, boxPrim(bx, holes[i]))
	}
	for i := range s.Cylinders {
		if _, ok := cylSet[i]; !ok {
			continue
		}
		cy := &s.Cylinders[i]
		if !cy.CastsShadow() {
			continue
		}
		m.cylinder[i] = len(blockers)
		blockers = append(blockers, cylinderPrim(cy))
	}
	return blockers, m
}

func linkPrimToBlocker(prim, blocker gpuIndexMap) map[int]int {
	out := map[int]int{}
	for sceneIdx, primIdx := range prim.sphere {
		if blkIdx, ok := blocker.sphere[sceneIdx]; ok {
			out[primIdx] = blkIdx
		}
	}
	for sceneIdx, primIdx := range prim.box {
		if blkIdx, ok := blocker.box[sceneIdx]; ok {
			out[primIdx] = blkIdx
		}
	}
	for sceneIdx, primIdx := range prim.cylinder {
		if blkIdx, ok := blocker.cylinder[sceneIdx]; ok {
			out[primIdx] = blkIdx
		}
	}
	return out
}

func buildDynamicGPUMaps(s *scene.Scene) gpuIndexMap {
	if s == nil || len(s.DynamicBodies) == 0 {
		return gpuIndexMap{}
	}
	primPrefix := packPrimitivesWithoutDynamic(s)
	blkPrefix := packBlockersWithoutDynamic(s)
	_, primMap := appendDynamicBodyPrimitives(s, primPrefix)
	_, blkMap := appendDynamicBodyBlockers(s, blkPrefix)
	primMap.primToBlocker = linkPrimToBlocker(primMap, blkMap)
	return primMap
}

func packPrimitivesWithoutDynamic(s *scene.Scene) []GPUPrimitive {
	return packPrimitivesOmitDynamic(s, s)
}

func packPrimitivesOmitDynamic(s *scene.Scene, skipFrom *scene.Scene) []GPUPrimitive {
	if s == nil {
		return nil
	}
	sph, box, cyl, tor, lens := dynamicIndexSets(skipFrom)
	out := make([]GPUPrimitive, 0, len(s.Spheres)+len(s.Planes)+len(s.Boxes))
	for i := range s.Spheres {
		if _, skip := sph[i]; skip {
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
		if _, skip := box[i]; skip {
			holeStart += holeRecords(&s.Boxes[i])
			continue
		}
		out = append(out, boxPrim(&s.Boxes[i], holeStart))
		holeStart += holeRecords(&s.Boxes[i])
	}
	for i := range s.Cylinders {
		if _, skip := cyl[i]; skip {
			continue
		}
		out = append(out, cylinderPrim(&s.Cylinders[i]))
	}
	for i := range s.Cones {
		out = append(out, conePrim(&s.Cones[i]))
	}
	for i := range s.Tori {
		if _, skip := tor[i]; skip {
			continue
		}
		out = append(out, torusPrim(&s.Tori[i]))
	}
	for i := range s.Rings {
		out = append(out, ringPrim(&s.Rings[i]))
	}
	for i := range s.Lenses {
		if _, skip := lens[i]; skip {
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
	sph, box, cyl, _, lens := dynamicIndexSets(skipFrom)
	out := make([]GPUPrimitive, 0, len(s.Spheres)+len(s.Planes)+len(s.Boxes))
	for i := range s.Spheres {
		if _, skip := sph[i]; skip {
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
		if _, skip := box[i]; skip {
			holeStart += holeRecords(&s.Boxes[i])
			continue
		}
		bx := &s.Boxes[i]
		if bx.CastsShadow() {
			out = append(out, boxPrim(bx, holeStart))
		}
		holeStart += holeRecords(bx)
	}
	for i := range s.Cylinders {
		if _, skip := cyl[i]; skip {
			continue
		}
		cy := &s.Cylinders[i]
		if !cy.CastsShadow() {
			continue
		}
		out = append(out, cylinderPrim(cy))
	}
	for i := range s.Cones {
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
		if _, skip := lens[i]; skip {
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

func repackSphere(s *scene.Scene, sceneIdx int, dst *GPUPrimitive) {
	if s == nil || dst == nil || sceneIdx < 0 || sceneIdx >= len(s.Spheres) {
		return
	}
	*dst = spherePrim(&s.Spheres[sceneIdx])
}

func repackBox(s *scene.Scene, sceneIdx int, dst *GPUPrimitive) {
	if s == nil || dst == nil || sceneIdx < 0 || sceneIdx >= len(s.Boxes) {
		return
	}
	*dst = boxPrim(&s.Boxes[sceneIdx], boxHoleStart(s, sceneIdx))
}

func repackCylinder(s *scene.Scene, sceneIdx int, dst *GPUPrimitive) {
	if s == nil || dst == nil || sceneIdx < 0 || sceneIdx >= len(s.Cylinders) {
		return
	}
	*dst = cylinderPrim(&s.Cylinders[sceneIdx])
}

func repackTorus(s *scene.Scene, sceneIdx int, dst *GPUPrimitive) {
	if s == nil || dst == nil || sceneIdx < 0 || sceneIdx >= len(s.Tori) {
		return
	}
	*dst = torusPrim(&s.Tori[sceneIdx])
}

func repackLens(s *scene.Scene, sceneIdx int, dst *GPUPrimitive) {
	if s == nil || dst == nil || sceneIdx < 0 || sceneIdx >= len(s.Lenses) {
		return
	}
	*dst = lensPrim(&s.Lenses[sceneIdx])
}
