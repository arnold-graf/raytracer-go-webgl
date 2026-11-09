package webgpu

import (
	"math"

	"raytracer/internal/vec"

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
// metres of leaf surface area: how much empty box a rotation's frame has to
// take off the static leaves before it is considered. Measured 2026-11-09:
//
//   - The night villa's house saves ~36,000 m2 in its own frame.
//   - Office-sunset's furniture orientations save under 3,000 each. Giving
//     them structures of their own made its frames 1.4-1.9 ms slower. At
//     5,000 none qualifies and its structures are exactly the ungrouped ones.
const RotGroupMinSavedSA = 5000

// GroupRotations chooses the frame the static structures (Geom[0],
// Blockers[0]) are built in.
//
// Why: Apple's builder bounds every leaf with a world-axis-aligned box. A
// rotated include is flattened into world space, so a thin wall turned 45
// degrees gets a box spanning a room's diagonal, and nearly every ray in the
// room enters it. In the include's own frame the same wall is axis-aligned and
// its box is the wall.
//
// Why one structure: the first version moved each rotation into a structure of
// its own beside the world-aligned one. Every ray in the house then walked two
// bottom-level structures, and that cost more than the empty space it saved:
// the night villa's hall traced 20.3 ms that way and 17.6 ms with the house's
// frame hosting everything, the garden's world-aligned boxes included, though
// those are looser there.
//
// So:
//
//  1. The candidate frames are the world's and each rotation class (rotations
//     equal up to quarter turns) whose own members save at least minSavedSA
//     of leaf surface area in it.
//  2. The static structure is built in the candidate with the least total
//     leaf surface area, every static leaf bounded in it.
//
// No second rotation gets a structure of its own. Splitting by frame was
// measured twice and lost both times: per rotation (12 overlapping
// structures, -0.5 ms against -2.4 for one), and by surface area, where the
// garden's world-aligned boxes saved enough to earn the world frame back and
// the hall went from 17.6 ms to 19.9. Surface area does not price a second
// structure overlapping the first. Two rotated estates far apart would
// deserve one each; no scene here has that.
//
// A frame is a pure rotation, so a ray's parameter t is the same in it as in
// the world. Leaves in a rotated frame are marked WorldRay and the intersection
// functions test the world-space ray, exactly as before.
//
// Hits in instance 0 read as static geometry whatever its transform
// (rt_nearest), and the dynamic bodies' slot stays last.
func (p *AccelPack) GroupRotations(prims, blockers []GPUPrimitive, minSavedSA float64) {
	identity := [3][3]float32{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}
	rotOf := func(q *GPUPrimitive) [3][3]float32 {
		return [3][3]float32{
			{q.Xf0[0], q.Xf0[1], q.Xf0[2]},
			{q.Xf1[0], q.Xf1[1], q.Xf1[2]},
			{q.Xf2[0], q.Xf2[1], q.Xf2[2]},
		}
	}
	sets := [2][]AccelLeaf{p.Geom[0].Leaves, p.Blockers[0].Leaves}
	srcs := [2][]GPUPrimitive{prims, blockers}

	// 1. Rotation classes, and what each saves for its own members.
	type class struct {
		r     [3][3]float32
		saved float64
	}
	var classes []*class
	for si, set := range sets {
		for _, l := range set {
			if int(l.Prim) >= len(srcs[si]) {
				continue
			}
			q := &srcs[si][l.Prim]
			if q.Meta[3]&primFlagTransformed == 0 {
				continue
			}
			r := rotOf(q)
			if _, ok := signedPerm(identity, r); ok {
				continue // quarter turns from the world: tight there already
			}
			var c *class
			for _, k := range classes {
				if _, ok := signedPerm(k.r, r); ok {
					c = k
					break
				}
			}
			if c == nil {
				c = &class{r: r}
				classes = append(classes, c)
			}
			if fl, ok := frameLeaf(q, c.r); ok {
				c.saved += leafSA(l.Min, l.Max) - leafSA(fl.Min, fl.Max)
			}
		}
	}
	frames := [][3][3]float32{identity}
	for _, c := range classes {
		if c.saved >= minSavedSA {
			frames = append(frames, c.r)
		}
	}
	if len(frames) == 1 {
		return
	}

	// Every static leaf bounded in every candidate frame. Frame 0 is the
	// world: the leaf as the BVH gave it.
	nf := len(frames)
	bounds := [2][][]AccelLeaf{}
	sa := [2][][]float64{}
	total := make([]float64, nf)
	for si, set := range sets {
		bounds[si] = make([][]AccelLeaf, len(set))
		sa[si] = make([][]float64, len(set))
		for li, l := range set {
			bounds[si][li] = make([]AccelLeaf, nf)
			sa[si][li] = make([]float64, nf)
			for fi := range frames {
				b, ok := l, fi == 0
				if fi > 0 && int(l.Prim) < len(srcs[si]) {
					b, ok = frameLeaf(&srcs[si][l.Prim], frames[fi])
				}
				a := math.Inf(1)
				if ok {
					a = leafSA(b.Min, b.Max)
				}
				b.Prim, b.WorldRay = l.Prim, fi > 0
				bounds[si][li][fi], sa[si][li][fi] = b, a
				total[fi] += a
			}
		}
	}

	// 2. The base frame: least total leaf surface area.
	base := 0
	for fi := range frames {
		if total[fi] < total[base] {
			base = fi
		}
	}

	// 3. Every static leaf in the base frame. A leaf the base frame cannot
	// bound (none today: localBounds covers every kind the BVH holds) would
	// have to stay world-aligned, in a structure of its own.
	var out, stray [2][]AccelLeaf
	for si := range sets {
		for li, l := range sets[si] {
			if math.IsInf(sa[si][li][base], 1) {
				stray[si] = append(stray[si], l)
				continue
			}
			out[si] = append(out[si], bounds[si][li][base])
		}
	}
	p.Geom[0].Leaves, p.Blockers[0].Leaves = out[0], out[1]
	p.Instances[0].Xf = frameXf(frames[base])
	if len(stray[0])+len(stray[1]) == 0 {
		return
	}
	var dynGeom, dynBlk AccelBLAS
	var dynInst AccelInstance
	if p.Dynamic {
		n := len(p.Geom) - 1
		dynGeom, dynBlk, dynInst = p.Geom[n], p.Blockers[n], p.Instances[len(p.Instances)-1]
		p.Geom, p.Blockers, p.Instances = p.Geom[:n], p.Blockers[:n], p.Instances[:len(p.Instances)-1]
	}
	p.Geom = append(p.Geom, AccelBLAS{Leaves: stray[0]})
	p.Blockers = append(p.Blockers, AccelBLAS{Leaves: stray[1]})
	p.Instances = append(p.Instances, AccelInstance{Xf: frameXf(frames[0]), BLAS: uint32(len(p.Geom) - 1)})
	if p.Dynamic {
		p.Geom = append(p.Geom, dynGeom)
		p.Blockers = append(p.Blockers, dynBlk)
		dynInst.BLAS = uint32(len(p.Geom) - 1)
		p.Instances = append(p.Instances, dynInst)
	}
}

// frameXf is the instance transform that places a structure built in the
// frame of rotation g (frame point o = g w): object -> world is g^T, rows of
// four, no translation.
func frameXf(g [3][3]float32) [12]float32 {
	var xf [12]float32
	for row := 0; row < 3; row++ {
		for c := 0; c < 3; c++ {
			xf[row*4+c] = g[c][row]
		}
	}
	return xf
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

// frameLeaf bounds primitive q in the frame of rotation g (frame point
// o = g w): a sphere exactly, anything else by its local box's eight corners
// carried through the world into the frame.
func frameLeaf(q *GPUPrimitive, g [3][3]float32) (AccelLeaf, bool) {
	toFrame := func(w vec.V) [3]float64 {
		return [3]float64{
			float64(g[0][0])*w.X + float64(g[0][1])*w.Y + float64(g[0][2])*w.Z,
			float64(g[1][0])*w.X + float64(g[1][1])*w.Y + float64(g[1][2])*w.Z,
			float64(g[2][0])*w.X + float64(g[2][1])*w.Y + float64(g[2][2])*w.Z,
		}
	}
	xf := q.Meta[3]&primFlagTransformed != 0
	world := func(l vec.V) vec.V {
		if xf {
			return xfToWorld(q, l)
		}
		return l
	}
	var lo, hi [3]float64
	round := q.Meta[0] == primCylinder || q.Meta[0] == primCone || q.Meta[0] == primTorus || q.Meta[0] == primRing
	if round {
		// Round about its local y axis: if that axis stays vertical in the
		// frame, the frame box is the disc's, exactly -- the corner method
		// below would add a factor of sqrt(2) in xz for a 45 degree frame.
		mn, mx, ok := localBounds(q)
		if !ok {
			return AccelLeaf{}, false
		}
		cx, cz := (mn.X+mx.X)/2, (mn.Z+mx.Z)/2
		r := (mx.X - mn.X) / 2
		o0 := toFrame(world(vec.V{X: cx, Y: mn.Y, Z: cz}))
		o1 := toFrame(world(vec.V{X: cx, Y: mx.Y, Z: cz}))
		if math.Abs(o1[0]-o0[0]) < 1e-5 && math.Abs(o1[2]-o0[2]) < 1e-5 {
			var out AccelLeaf
			out.Min = [3]float32{float32(o0[0] - r), float32(math.Min(o0[1], o1[1])), float32(o0[2] - r)}
			out.Max = [3]float32{float32(o0[0] + r), float32(math.Max(o0[1], o1[1])), float32(o0[2] + r)}
			return out, true
		}
	}
	if q.Meta[0] == primSphere {
		c := toFrame(world(vec.V{X: float64(q.GeoA[0]), Y: float64(q.GeoA[1]), Z: float64(q.GeoA[2])}))
		r := float64(q.GeoA[3])
		for i := 0; i < 3; i++ {
			lo[i], hi[i] = c[i]-r, c[i]+r
		}
	} else {
		mn, mx, ok := localBounds(q)
		if !ok {
			return AccelLeaf{}, false
		}
		lo = [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)}
		hi = [3]float64{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
		for c := 0; c < 8; c++ {
			l := mn
			if c&1 != 0 {
				l.X = mx.X
			}
			if c&2 != 0 {
				l.Y = mx.Y
			}
			if c&4 != 0 {
				l.Z = mx.Z
			}
			o := toFrame(world(l))
			for i := 0; i < 3; i++ {
				lo[i], hi[i] = math.Min(lo[i], o[i]), math.Max(hi[i], o[i])
			}
		}
	}
	var out AccelLeaf
	for i := 0; i < 3; i++ {
		out.Min[i], out.Max[i] = float32(lo[i]), float32(hi[i])
	}
	return out, true
}
