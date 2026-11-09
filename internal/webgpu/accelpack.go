package webgpu

import (
	"math"

	"raytracer/internal/scene"
)

// Deriving Metal acceleration structures from the BVH this package already builds.
//
// The Metal backend does not build its own tree -- Apple's builder does -- but
// it needs the same *geometry*, cut the same way: which primitives exist, what
// their bounds are, and which of them belong to an instanced template rather
// than the static scene. All of that is already encoded in the packed BVH, so
// this walks it rather than recomputing bounds from primitives, which would be
// a second implementation of something subtle (transformed prims, CSG holes)
// and a source of silent divergence.
//
// The shape it produces:
//
//	Geom[0]      static geometry, leaves carrying absolute prims[] indices
//	Geom[1+t]    template t's geometry, leaves carrying absolute prims[] indices
//	Blockers[..] the same split over the blocker set
//	Instances[0] identity, referencing Geom[0]/Blockers[0]
//	Instances[k] placement k-1's transform, referencing its template
//
// Leaf.Prim is absolute on purpose. Metal reports primitive_id local to its
// geometry and a bounding box intersection function cannot read instance_id, so
// the harness writes these indices into the structure as per-primitive data and
// the intersection function reads them back. See tools/metal-rt/mslpatch.

// AccelLeaf is one primitive: its absolute index and the bounds the BVH gave it.
type AccelLeaf struct {
	Prim     uint32
	Min, Max [3]float32
	// WorldRay: the leaf lives in a rotation group's structure (GroupRotations),
	// bounded in that group's frame, and its primitive is tested against the
	// world-space ray -- its own Xf already undoes the rotation.
	WorldRay bool
}

// AccelBLAS is one bottom-level structure's worth of primitives.
type AccelBLAS struct{ Leaves []AccelLeaf }

// AccelInstance is one top-level placement. Xf is object->world, 3 rows of 4,
// which is the layout MTLAccelerationStructureInstanceDescriptor wants and the
// inverse of the world->local transform the WGSL stores.
type AccelInstance struct {
	Xf   [12]float32
	BLAS uint32
}

// AccelPack is everything the Metal harness needs to build its structures.
// With Dynamic set (AccelPackSplit), the last Geom and Blockers entries hold
// the dynamic bodies' primitives, under the last instance at identity.
type AccelPack struct {
	Geom      []AccelBLAS
	Blockers  []AccelBLAS
	Instances []AccelInstance
	Dynamic   bool
}

// collectLeaves walks one tree and returns its geometry leaves. TLAS nodes are
// descended but never collected: the primitives under them belong to a
// template's own structure, and Metal reaches them through an instance.
//
// childOff exists because the static blocker tree is numbered differently from
// everything else. PackBVH numbers a section's children from zero and
// instance.go appends the blocker tree verbatim, so its *internal* nodes hold
// section-relative child indices while its leaves hold absolute primitive
// indices -- which is exactly what blocker_bvh_any_hit does when it pushes
// `blocker_off + n.info.x` but reads leaf slots untouched. Template subtrees
// are absolute throughout (see bvh_nearest_subtree), so they pass 0.
//
// Getting this wrong does not crash: the walk lands in the main tree and
// returns *geometry* leaves for the blocker structure, so shadow rays test the
// wrong primitive set and the image is subtly and everywhere wrong.
func collectLeaves(nodes []GPUBVHNode, root, childOff uint32) []AccelLeaf {
	if int(root) >= len(nodes) {
		return nil
	}
	var out []AccelLeaf
	stack := []uint32{root}
	for len(stack) > 0 {
		i := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if int(i) >= len(nodes) {
			continue
		}
		n := nodes[i]
		count := n.Info[3]
		if n.Info[2] == bvhTagTLAS {
			if count == 0 {
				stack = append(stack, childOff+n.Info[0], childOff+n.Info[1])
			}
			continue // an instance leaf: its geometry lives in a template
		}
		if count == 0 {
			stack = append(stack, childOff+n.Info[0], childOff+n.Info[1])
			continue
		}
		for k := uint32(0); k < count; k++ {
			idx := n.Info[0]
			if k == 1 {
				idx = n.Info[1]
			}
			out = append(out, AccelLeaf{
				Prim: idx,
				Min:  [3]float32{n.Min[0], n.Min[1], n.Min[2]},
				Max:  [3]float32{n.Max[0], n.Max[1], n.Max[2]},
			})
		}
	}
	return out
}

// invertXf turns the WGSL's world->local transform into the object->world one
// Metal wants. The WGSL stores local = M*(world - t) with M's rows in xf0..xf2
// and t in their w components, so object->world is M^-1 with translation t.
func invertXf(r GPUInstanceRecord) ([12]float32, bool) {
	m := [3][3]float64{
		{float64(r.Xf0[0]), float64(r.Xf0[1]), float64(r.Xf0[2])},
		{float64(r.Xf1[0]), float64(r.Xf1[1]), float64(r.Xf1[2])},
		{float64(r.Xf2[0]), float64(r.Xf2[1]), float64(r.Xf2[2])},
	}
	det := m[0][0]*(m[1][1]*m[2][2]-m[1][2]*m[2][1]) -
		m[0][1]*(m[1][0]*m[2][2]-m[1][2]*m[2][0]) +
		m[0][2]*(m[1][0]*m[2][1]-m[1][1]*m[2][0])
	if det == 0 {
		return [12]float32{}, false
	}
	id := 1.0 / det
	var inv [3][3]float64
	inv[0][0] = (m[1][1]*m[2][2] - m[1][2]*m[2][1]) * id
	inv[0][1] = (m[0][2]*m[2][1] - m[0][1]*m[2][2]) * id
	inv[0][2] = (m[0][1]*m[1][2] - m[0][2]*m[1][1]) * id
	inv[1][0] = (m[1][2]*m[2][0] - m[1][0]*m[2][2]) * id
	inv[1][1] = (m[0][0]*m[2][2] - m[0][2]*m[2][0]) * id
	inv[1][2] = (m[0][2]*m[1][0] - m[0][0]*m[1][2]) * id
	inv[2][0] = (m[1][0]*m[2][1] - m[1][1]*m[2][0]) * id
	inv[2][1] = (m[0][1]*m[2][0] - m[0][0]*m[2][1]) * id
	inv[2][2] = (m[0][0]*m[1][1] - m[0][1]*m[1][0]) * id

	// Rows of 4: [ inv | t ].
	t := [3]float64{float64(r.Xf0[3]), float64(r.Xf1[3]), float64(r.Xf2[3])}
	var xf [12]float32
	for row := 0; row < 3; row++ {
		xf[row*4+0] = float32(inv[row][0])
		xf[row*4+1] = float32(inv[row][1])
		xf[row*4+2] = float32(inv[row][2])
		xf[row*4+3] = float32(t[row])
	}
	return xf, true
}

// AccelPackFrom builds the pack from an already-packed scene, which is how both
// the harness and the tests reach it without re-running the scene loader.
func AccelPackFrom(nodes []GPUBVHNode, templates []GPUTemplateRecord, instances []GPUInstanceRecord, blockerSectionStart uint32) *AccelPack {
	p := &AccelPack{}
	p.Geom = append(p.Geom, AccelBLAS{Leaves: collectLeaves(nodes, 0, 0)})
	p.Blockers = append(p.Blockers, AccelBLAS{Leaves: collectLeaves(nodes, blockerSectionStart, blockerSectionStart)})
	for _, t := range templates {
		p.Geom = append(p.Geom, AccelBLAS{Leaves: collectLeaves(nodes, t.BlasRoot, 0)})
		p.Blockers = append(p.Blockers, AccelBLAS{Leaves: collectLeaves(nodes, t.BlockerBlasRoot, 0)})
	}
	// Instance 0 is the static set at identity; mslpatch's generated code maps
	// instance_id 0 to HIT_NO_INSTANCE and k to the WGSL's instance k-1.
	p.Instances = append(p.Instances, AccelInstance{
		Xf:   [12]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0},
		BLAS: 0,
	})
	for _, r := range instances {
		xf, ok := invertXf(r)
		if !ok {
			continue // a singular placement transform cannot be inverted
		}
		p.Instances = append(p.Instances, AccelInstance{Xf: xf, BLAS: r.TemplateID + 1})
	}
	return p
}

// AccelPackForScene builds the Metal structures for a scene, using the same
// packing the WGSL backend uses so the two cannot disagree about geometry.
// ok is false for a scene without instancing, which the harness handles with a
// single static structure and no placements.
func AccelPackForScene(s *scene.Scene) (*AccelPack, []GPUPrimitive, []GPUPrimitive, bool) {
	prims, blockers, nodes, _, _, isp, _, ok := packInstancedScene(s)
	if !ok {
		return nil, nil, nil, false
	}
	return AccelPackFrom(nodes, isp.templates, isp.instances, isp.blockerSectionStart), prims, blockers, true
}

// AccelDebug exposes the packed pieces for tools that need to reason about the
// node numbering, which differs between the main tree and the blocker section.
func AccelDebug(s *scene.Scene) ([]GPUBVHNode, []GPUTemplateRecord, []GPUInstanceRecord, uint32, int, int, bool) {
	prims, blockers, nodes, _, _, isp, _, ok := packInstancedScene(s)
	if !ok {
		return nil, nil, nil, 0, 0, 0, false
	}
	return nodes, isp.templates, isp.instances, isp.blockerSectionStart, len(prims), len(blockers), true
}

// AccelPackSplit is AccelPackFrom with the dynamic bodies' primitives moved out
// of the static structure into one of their own, appended last (Geom, Blockers,
// and an identity instance after every placement). A moving body then refits a
// structure the size of the body, and the static one never changes after it is
// built. Leaves a dynamic primitive shared with a static one keep their
// build-time bounds, which still contain the static primitive.
//
// The shader must map that last instance to "no template": it is the one
// instance_id past inst_count (bvh.h, rt_nearest).
func AccelPackSplit(nodes []GPUBVHNode, templates []GPUTemplateRecord, instances []GPUInstanceRecord, blockerSectionStart uint32,
	prims, blockers []GPUPrimitive, dynPrims, dynBlockers []uint32) *AccelPack {
	p := AccelPackFrom(nodes, templates, instances, blockerSectionStart)
	if len(dynPrims) == 0 && len(dynBlockers) == 0 {
		return p
	}
	p.Geom[0].Leaves = withoutPrims(p.Geom[0].Leaves, dynPrims)
	p.Blockers[0].Leaves = withoutPrims(p.Blockers[0].Leaves, dynBlockers)
	p.Geom = append(p.Geom, AccelBLAS{Leaves: AccelDynamicLeaves(prims, dynPrims)})
	p.Blockers = append(p.Blockers, AccelBLAS{Leaves: AccelDynamicLeaves(blockers, dynBlockers)})
	p.Instances = append(p.Instances, AccelInstance{
		Xf:   [12]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0},
		BLAS: uint32(len(p.Geom) - 1),
	})
	p.Dynamic = true
	return p
}

// AccelDynamicLeaves bounds each listed primitive from its current packed
// data, the same bounds the BVH builder gives a leaf (primBounds). This is the
// per-frame half of AccelPackSplit: it reads the moved primitives directly
// instead of a CPU refit of the whole tree.
func AccelDynamicLeaves(prims []GPUPrimitive, idx []uint32) []AccelLeaf {
	out := make([]AccelLeaf, 0, len(idx))
	for _, i := range idx {
		if int(i) >= len(prims) {
			continue
		}
		ref, ok := primBounds(i, &prims[i])
		if !ok {
			continue
		}
		out = append(out, AccelLeaf{
			Prim: i,
			Min:  [3]float32{float32(ref.min.X), float32(ref.min.Y), float32(ref.min.Z)},
			Max:  [3]float32{float32(ref.max.X), float32(ref.max.Y), float32(ref.max.Z)},
		})
	}
	return out
}

// AccelLeafFor is AccelDynamicLeaves for the single primitive i: its leaf, or
// false when it has no bounds and so no leaf.
func AccelLeafFor(prims []GPUPrimitive, i uint32) (AccelLeaf, bool) {
	if int(i) >= len(prims) {
		return AccelLeaf{}, false
	}
	ref, ok := primBounds(i, &prims[i])
	if !ok {
		return AccelLeaf{}, false
	}
	return AccelLeaf{
		Prim: i,
		Min:  [3]float32{float32(ref.min.X), float32(ref.min.Y), float32(ref.min.Z)},
		Max:  [3]float32{float32(ref.max.X), float32(ref.max.Y), float32(ref.max.Z)},
	}, true
}

// withoutPrims drops the leaves whose primitive is listed.
func withoutPrims(leaves []AccelLeaf, drop []uint32) []AccelLeaf {
	if len(drop) == 0 {
		return leaves
	}
	set := make(map[uint32]struct{}, len(drop))
	for _, d := range drop {
		set[d] = struct{}{}
	}
	out := leaves[:0:0]
	for _, l := range leaves {
		if _, ok := set[l.Prim]; !ok {
			out = append(out, l)
		}
	}
	return out
}

// RotGroupMinSavedSA is the default for GroupRotations' minSavedSA, in square
// metres of leaf surface area. A group's structure is walked by every ray that
// enters its extent, on top of the static one, so it has to take a lot of
// empty box off its leaves to pay for that. Measured 2026-11-09:
//
//   - The night villa's house removes ~36,000 m2: 22.31 -> 20.27 ms.
//   - Its second building removes ~4,300 and adds nothing measurable.
//   - Office-sunset's furniture orientations remove under 3,000 each. Grouping
//     all of them made its frames 1.4-1.9 ms slower; the one above 2,000 cost
//     0.3 ms on one view. At 5,000 none qualifies and its structures are
//     exactly the ungrouped ones.
const RotGroupMinSavedSA = 5000

// GroupRotations moves the static primitives that share a rotation out of the
// static structures (Geom[0], Blockers[0]) into structures of their own, built
// in that rotation's frame and placed by an instance carrying the rotation.
//
// Why: Apple's builder bounds every leaf with a world-axis-aligned box. A
// rotated include is flattened into world space, so a thin wall turned 45
// degrees gets a box spanning a room's diagonal, and nearly every ray in the
// room enters it. In the include's own frame the same wall is axis-aligned and
// its box is the wall. On the night villa (rotate_y -45) building the house
// unrotated took trace_main from 13.8 to 10.2 ms.
//
// The rotation is pure (orthonormal, no translation), so a ray's parameter t is
// the same in the group's frame as in the world, and the leaves are marked
// WorldRay so the intersection functions test the world-space ray, exactly as
// before. A primitive with local = R(world - t) sits in the frame of R at
// local + R t, so its bounds there are its local box shifted by R t: as tight
// as the primitive's own box.
//
// Groups go after the placements and before the dynamic bodies' slot, which
// stays last (refitDynamic and the instance mask rely on that); their
// instance_ids are past inst_count, so hits in them read as static geometry.
func (p *AccelPack) GroupRotations(prims, blockers []GPUPrimitive, minSavedSA float64) {
	type group struct {
		r         [3][3]float32
		geom, blk []AccelLeaf
	}
	var groups []*group
	rotOf := func(q *GPUPrimitive) [3][3]float32 {
		return [3][3]float32{
			{q.Xf0[0], q.Xf0[1], q.Xf0[2]},
			{q.Xf1[0], q.Xf1[1], q.Xf1[2]},
			{q.Xf2[0], q.Xf2[1], q.Xf2[2]},
		}
	}
	identity := [3][3]float32{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}
	// split returns the leaves that stay and files the rest under their group.
	split := func(leaves []AccelLeaf, src []GPUPrimitive, blk bool) []AccelLeaf {
		keep := leaves[:0:0]
		for _, l := range leaves {
			if int(l.Prim) >= len(src) || src[l.Prim].Meta[3]&primFlagTransformed == 0 {
				keep = append(keep, l)
				continue
			}
			q := &src[l.Prim]
			mn, mx, ok := localBounds(q)
			r := rotOf(q)
			if _, axisAligned := signedPerm(identity, r); !ok || axisAligned {
				// Turned by multiples of 90 degrees: its world box is
				// already tight.
				keep = append(keep, l)
				continue
			}
			// A group whose frame this rotation is a quarter-turn away from
			// holds it axis-aligned too: one structure per frame, not per
			// rotation, so a ray walks one structure for the whole house
			// rather than one per furniture orientation.
			var g *group
			var perm [3][3]float32
			for _, c := range groups {
				if pm, ok := signedPerm(c.r, r); ok {
					g, perm = c, pm
					break
				}
			}
			if g == nil {
				g = &group{r: r}
				groups = append(groups, g)
				perm = identity
			}
			// Frame point o = G w = G R^T l + G t, and G R^T = perm.
			t := [3]float64{float64(q.Xf0[3]), float64(q.Xf1[3]), float64(q.Xf2[3])}
			var off [3]float64
			for i := 0; i < 3; i++ {
				off[i] = float64(g.r[i][0])*t[0] + float64(g.r[i][1])*t[1] + float64(g.r[i][2])*t[2]
			}
			lo := [3]float64{mn.X, mn.Y, mn.Z}
			hi := [3]float64{mx.X, mx.Y, mx.Z}
			var gl AccelLeaf
			gl.Prim, gl.WorldRay = l.Prim, true
			for i := 0; i < 3; i++ {
				a, b := off[i], off[i]
				for j := 0; j < 3; j++ {
					pij := float64(perm[i][j])
					x, y := pij*lo[j], pij*hi[j]
					a += math.Min(x, y)
					b += math.Max(x, y)
				}
				gl.Min[i], gl.Max[i] = float32(a), float32(b)
			}
			if blk {
				g.blk = append(g.blk, gl)
			} else {
				g.geom = append(g.geom, gl)
			}
		}
		return keep
	}
	geomKeep := split(p.Geom[0].Leaves, prims, false)
	blkKeep := split(p.Blockers[0].Leaves, blockers, true)

	// savedSA is how much leaf surface area moving g into its frame removes.
	savedSA := func(g *group) float64 {
		var saved float64
		for si, set := range [][]AccelLeaf{g.geom, g.blk} {
			src := prims
			if si == 1 {
				src = blockers
			}
			for _, l := range set {
				if w, ok := AccelLeafFor(src, l.Prim); ok {
					saved += leafSA(w.Min, w.Max) - leafSA(l.Min, l.Max)
				}
			}
		}
		return saved
	}
	var big []*group
	for _, g := range groups {
		if savedSA(g) >= minSavedSA {
			big = append(big, g)
			continue
		}
		// Too small: back into the static structures with world bounds.
		for _, l := range g.geom {
			if wl, ok := AccelLeafFor(prims, l.Prim); ok {
				geomKeep = append(geomKeep, wl)
			}
		}
		for _, l := range g.blk {
			if wl, ok := AccelLeafFor(blockers, l.Prim); ok {
				blkKeep = append(blkKeep, wl)
			}
		}
	}
	if len(big) == 0 {
		return
	}
	p.Geom[0].Leaves, p.Blockers[0].Leaves = geomKeep, blkKeep

	var dynGeom, dynBlk AccelBLAS
	var dynInst AccelInstance
	if p.Dynamic {
		n := len(p.Geom) - 1
		dynGeom, dynBlk, dynInst = p.Geom[n], p.Blockers[n], p.Instances[len(p.Instances)-1]
		p.Geom, p.Blockers, p.Instances = p.Geom[:n], p.Blockers[:n], p.Instances[:len(p.Instances)-1]
	}
	for _, g := range big {
		p.Geom = append(p.Geom, AccelBLAS{Leaves: g.geom})
		p.Blockers = append(p.Blockers, AccelBLAS{Leaves: g.blk})
		// object -> world is R^T, rows of four with no translation.
		var xf [12]float32
		for row := 0; row < 3; row++ {
			for c := 0; c < 3; c++ {
				xf[row*4+c] = g.r[c][row]
			}
		}
		p.Instances = append(p.Instances, AccelInstance{Xf: xf, BLAS: uint32(len(p.Geom) - 1)})
	}
	if p.Dynamic {
		p.Geom = append(p.Geom, dynGeom)
		p.Blockers = append(p.Blockers, dynBlk)
		dynInst.BLAS = uint32(len(p.Geom) - 1)
		p.Instances = append(p.Instances, dynInst)
	}
}

// signedPerm returns G R^T and whether it is a signed permutation matrix:
// whether the two rotations differ only by quarter turns about the axes, so a
// box axis-aligned in R's frame is axis-aligned in G's as well.
func signedPerm(g, r [3][3]float32) ([3][3]float32, bool) {
	var m [3][3]float32
	ok := true
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			v := g[i][0]*r[j][0] + g[i][1]*r[j][1] + g[i][2]*r[j][2]
			switch {
			case math.Abs(float64(v)) < 1e-4:
				v = 0
			case math.Abs(float64(v)-1) < 1e-4:
				v = 1
			case math.Abs(float64(v)+1) < 1e-4:
				v = -1
			default:
				ok = false
			}
			m[i][j] = v
		}
	}
	return m, ok
}

// leafSA is a box's surface area: what the chance a ray enters it scales with.
func leafSA(mn, mx [3]float32) float64 {
	dx, dy, dz := float64(mx[0]-mn[0]), float64(mx[1]-mn[1]), float64(mx[2]-mn[2])
	return 2 * (dx*dy + dy*dz + dz*dx)
}
