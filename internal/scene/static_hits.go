package scene

import (
	"math"

	"raytracer/internal/util"
	"raytracer/internal/vec"
)

// StaticHit is one overlap between a probe AABB and static scene geometry.
// Box indices are non-negative; cylinder indices are encoded as -(i+1).
type StaticHit struct {
	Box      int // >= 0 when a box was hit
	Cylinder int // >= 0 when a cylinder was hit
}

// StaticHits reports static boxes and cylinders whose world bounds overlap the
// probe AABB. skipBox excludes box indices (e.g. moving parts of the same body).
func (s *Scene) StaticHits(pmin, pmax vec.V, skipBox func(int) bool) []StaticHit {
	if s == nil {
		return nil
	}
	var hits []StaticHit
	for i := range s.Boxes {
		if skipBox != nil && skipBox(i) {
			continue
		}
		b := &s.Boxes[i]
		if len(b.Holes) > 0 {
			if b.OverlapsSolid(pmin, pmax, util.DefaultPenetration) {
				hits = append(hits, StaticHit{Box: i})
			}
			continue
		}
		omn, omx := b.WorldBounds()
		if !util.Overlap(pmin, pmax, omn, omx, util.DefaultPenetration) {
			continue
		}
		hits = append(hits, StaticHit{Box: i})
	}
	for i := range s.Cylinders {
		if s.IsDynamicCylinder(i) {
			continue
		}
		omn, omx := s.Cylinders[i].WorldBounds()
		if !util.Overlap(pmin, pmax, omn, omx, util.DefaultPenetration) {
			continue
		}
		hits = append(hits, StaticHit{Cylinder: i})
	}
	return hits
}

// BoxStaticHits returns box indices overlapping the probe. Convenience wrapper
// for callers that only care about boxes.
func (s *Scene) BoxStaticHits(pmin, pmax vec.V, skipBox func(int) bool) []int {
	hits := s.StaticHits(pmin, pmax, skipBox)
	var out []int
	for _, h := range hits {
		if h.Box >= 0 {
			out = append(out, h.Box)
		}
	}
	return out
}

// StaticHitSet converts hits to a set keyed by box index or -(cylinder+1).
func StaticHitSet(hits []StaticHit) map[int]bool {
	set := make(map[int]bool, len(hits))
	for _, h := range hits {
		if h.Box >= 0 {
			set[h.Box] = true
		} else if h.Cylinder >= 0 {
			set[-(h.Cylinder + 1)] = true
		}
	}
	return set
}

// ProbeBoxStaticHits returns static hits for a box at its current world pose.
//
// World AABBs are only the broad phase here. A box turned off the axes has a
// much fatter AABB than itself (a 0.45 x 7.1 m wall turned 18 degrees spans
// 2.6 m), so a door leaf in a rotated building met walls a metre away and
// stopped half open. Boxes, and each solid fragment of a holed one, are
// confirmed against the probe as oriented boxes.
func (s *Scene) ProbeBoxStaticHits(boxIdx int, skipBox func(int) bool) []StaticHit {
	if s == nil || boxIdx < 0 || boxIdx >= len(s.Boxes) {
		return nil
	}
	pr := s.newBoxProbe(boxIdx)
	var hits []StaticHit
	for i := range s.Boxes {
		if pr.hitsBox(s, i, skipBox) {
			hits = append(hits, StaticHit{Box: i})
		}
	}
	for i := range s.Cylinders {
		if !s.IsDynamicCylinder(i) && pr.hitsCylinder(s, i) {
			hits = append(hits, StaticHit{Cylinder: i})
		}
	}
	return hits
}

// SweepCandidates is what a probe confined to one region can hit, gathered
// once by StaticCandidates: the static boxes and cylinders overlapping the
// region, and the dynamic bodies, which can move into it at any time and are
// culled per probe by where they are then. Primitives and bodies added to the
// scene after the gather are always tested.
type SweepCandidates struct {
	Boxes, Cylinders []int
	bodies           []sweepBody
	// the scene's primitive and body counts when gathered
	nBoxes, nCylinders, nBodies int
}

// sweepBody is one dynamic body's boxes and how far they reach from its first
// box's centre; bodies are rigid, so the reach holds wherever it moves.
type sweepBody struct {
	boxes [2]int
	reach float64
}

// ProbeBoxStaticHitsAmong is ProbeBoxStaticHits tested only against the given
// candidates, for a probe that never leaves the region they were gathered
// from -- a door leaf swinging about its hinge -- and is tested every frame,
// where scanning the whole scene each time is too slow.
func (s *Scene) ProbeBoxStaticHitsAmong(boxIdx int, c *SweepCandidates, skipBox func(int) bool) []StaticHit {
	if s == nil || c == nil || boxIdx < 0 || boxIdx >= len(s.Boxes) {
		return nil
	}
	pr := s.newBoxProbe(boxIdx)
	var hits []StaticHit
	for _, i := range c.Boxes {
		if i >= 0 && i < len(s.Boxes) && pr.hitsBox(s, i, skipBox) {
			hits = append(hits, StaticHit{Box: i})
		}
	}
	for _, body := range c.bodies {
		if body.boxes[1] > len(s.Boxes) {
			continue
		}
		mn, mx := s.Boxes[body.boxes[0]].WorldBounds()
		centre := mn.Add(mx).Scale(0.5)
		if distToAABB(centre, pr.pmin, pr.pmax) > body.reach {
			continue
		}
		for i := body.boxes[0]; i < body.boxes[1]; i++ {
			if pr.hitsBox(s, i, skipBox) {
				hits = append(hits, StaticHit{Box: i})
			}
		}
	}
	for _, i := range c.Cylinders {
		if i >= 0 && i < len(s.Cylinders) && pr.hitsCylinder(s, i) {
			hits = append(hits, StaticHit{Cylinder: i})
		}
	}
	// Added since the gather: new boxes, and the boxes of new dynamic bodies,
	// which may be older boxes put under physics.
	for i := c.nBoxes; i < len(s.Boxes); i++ {
		if pr.hitsBox(s, i, skipBox) {
			hits = append(hits, StaticHit{Box: i})
		}
	}
	for b := c.nBodies; b < len(s.DynamicBodies); b++ {
		db := s.DynamicBodies[b]
		for i := db.Boxes[0]; i < db.Boxes[1] && i < c.nBoxes; i++ {
			if i >= 0 && pr.hitsBox(s, i, skipBox) {
				hits = append(hits, StaticHit{Box: i})
			}
		}
	}
	for i := c.nCylinders; i < len(s.Cylinders); i++ {
		if !s.IsDynamicCylinder(i) && pr.hitsCylinder(s, i) {
			hits = append(hits, StaticHit{Cylinder: i})
		}
	}
	return hits
}

// StaticCandidates gathers what ProbeBoxStaticHits could hit for a probe that
// stays inside the world box [mn, mx]: the static boxes and cylinders whose
// world bounds overlap it now, and every dynamic body, which may move into it
// later. ProbeBoxStaticHits tests dynamic boxes but not dynamic cylinders,
// and so does this.
func (s *Scene) StaticCandidates(mn, mx vec.V) *SweepCandidates {
	return s.StaticCandidatesBatch([][2]vec.V{{mn, mx}})[0]
}

// StaticCandidatesBatch is StaticCandidates for several regions at once,
// bounding each primitive once for all of them -- one pass over the scene
// for every door leaf at load instead of one per leaf.
func (s *Scene) StaticCandidatesBatch(regions [][2]vec.V) []*SweepCandidates {
	out := make([]*SweepCandidates, len(regions))
	for r := range out {
		out[r] = &SweepCandidates{}
	}
	if s != nil {
		for r := range out {
			out[r].nBoxes, out[r].nCylinders, out[r].nBodies = len(s.Boxes), len(s.Cylinders), len(s.DynamicBodies)
		}
	}
	if s == nil || len(regions) == 0 {
		return out
	}
	const pen = util.DefaultPenetration
	dynamicBox := make([]bool, len(s.Boxes))
	var bodies []sweepBody
	for _, db := range s.DynamicBodies {
		lo, hi := db.Boxes[0], db.Boxes[1]
		if lo < 0 || lo >= hi || hi > len(s.Boxes) {
			continue
		}
		bmn, bmx := s.Boxes[lo].WorldBounds()
		centre := bmn.Add(bmx).Scale(0.5)
		var reach float64
		for i := lo; i < hi; i++ {
			dynamicBox[i] = true
			omn, omx := s.Boxes[i].WorldBounds()
			for _, x := range [2]float64{omn.X, omx.X} {
				for _, y := range [2]float64{omn.Y, omx.Y} {
					for _, z := range [2]float64{omn.Z, omx.Z} {
						reach = math.Max(reach, vec.New(x, y, z).Sub(centre).Len())
					}
				}
			}
		}
		bodies = append(bodies, sweepBody{boxes: [2]int{lo, hi}, reach: reach + pen})
	}
	for r := range out {
		out[r].bodies = bodies
		out[r].nBoxes, out[r].nCylinders, out[r].nBodies = len(s.Boxes), len(s.Cylinders), len(s.DynamicBodies)
	}
	for i := range s.Boxes {
		if dynamicBox[i] {
			continue
		}
		bmin, bmax := s.Boxes[i].WorldBounds()
		for r, reg := range regions {
			if util.Overlap(reg[0], reg[1], bmin, bmax, pen) {
				out[r].Boxes = append(out[r].Boxes, i)
			}
		}
	}
	for i := range s.Cylinders {
		if s.IsDynamicCylinder(i) {
			continue
		}
		cmin, cmax := s.Cylinders[i].WorldBounds()
		for r, reg := range regions {
			if util.Overlap(reg[0], reg[1], cmin, cmax, pen) {
				out[r].Cylinders = append(out[r].Cylinders, i)
			}
		}
	}
	return out
}

// distToAABB is how far p lies outside the box [mn, mx]; 0 inside it.
func distToAABB(p, mn, mx vec.V) float64 {
	dx := math.Max(math.Max(mn.X-p.X, 0), p.X-mx.X)
	dy := math.Max(math.Max(mn.Y-p.Y, 0), p.Y-mx.Y)
	dz := math.Max(math.Max(mn.Z-p.Z, 0), p.Z-mx.Z)
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

// boxProbe is a box at its current world pose, ready to test against others.
type boxProbe struct {
	idx        int
	pmin, pmax vec.V
	po         obb
}

func (s *Scene) newBoxProbe(boxIdx int) boxProbe {
	probe := &s.Boxes[boxIdx]
	pmin, pmax := probe.WorldBounds()
	return boxProbe{idx: boxIdx, pmin: pmin, pmax: pmax, po: newOBB(probe.Xform, probe.Min, probe.Max)}
}

func (pr boxProbe) hitsBox(s *Scene, i int, skipBox func(int) bool) bool {
	if i == pr.idx || (skipBox != nil && skipBox(i)) {
		return false
	}
	const pen = util.DefaultPenetration
	b := &s.Boxes[i]
	bmin, bmax := b.WorldBounds()
	if !util.Overlap(pr.pmin, pr.pmax, bmin, bmax, pen) {
		return false
	}
	for _, frag := range b.SolidFragments() {
		fmin, fmax := expandXformBounds(b.Xform, frag.Min, frag.Max)
		if util.Overlap(pr.pmin, pr.pmax, fmin, fmax, pen) &&
			pr.po.overlaps(newOBB(b.Xform, frag.Min, frag.Max), pen) {
			return true
		}
	}
	return false
}

func (pr boxProbe) hitsCylinder(s *Scene, i int) bool {
	omn, omx := s.Cylinders[i].WorldBounds()
	return util.Overlap(pr.pmin, pr.pmax, omn, omx, util.DefaultPenetration)
}

// obb is a box in world space: centre, unit axes and half extents. Transforms
// are rigid, so a local AABB maps to one exactly.
type obb struct {
	c    vec.V
	axis [3]vec.V
	half [3]float64
}

func newOBB(xf *Transform, mn, mx vec.V) obb {
	h := mx.Sub(mn).Scale(0.5)
	return obb{
		c:    xf.ToWorld(mn.Add(h)),
		axis: [3]vec.V{xf.RotateDir(vec.V{X: 1}), xf.RotateDir(vec.V{Y: 1}), xf.RotateDir(vec.V{Z: 1})},
		half: [3]float64{h.X, h.Y, h.Z},
	}
}

// overlaps is the separating-axis test, counting a contact only once the boxes
// interpenetrate by more than pen on every axis (as util.Overlap does for
// AABBs, so axis-aligned pairs give the same answer).
func (a obb) overlaps(b obb, pen float64) bool {
	d := b.c.Sub(a.c)
	separated := func(l vec.V) bool {
		n := l.Len()
		if n < 1e-9 {
			return false // parallel edges: covered by the face axes
		}
		l = l.Scale(1 / n)
		ra, rb := 0.0, 0.0
		for i := 0; i < 3; i++ {
			ra += a.half[i] * math.Abs(a.axis[i].Dot(l))
			rb += b.half[i] * math.Abs(b.axis[i].Dot(l))
		}
		return math.Abs(d.Dot(l)) >= ra+rb-pen
	}
	for i := 0; i < 3; i++ {
		if separated(a.axis[i]) || separated(b.axis[i]) {
			return false
		}
	}
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			if separated(a.axis[i].Cross(b.axis[j])) {
				return false
			}
		}
	}
	return true
}

// PlayerOverlapsBox reports whether the player capsule overlaps a box at its
// current world pose.
func (s *Scene) PlayerOverlapsBox(boxIdx int, feetY, headY float64, pos vec.V, radius, step float64) bool {
	if s == nil || boxIdx < 0 || boxIdx >= len(s.Boxes) {
		return false
	}
	return s.Boxes[boxIdx].PlayerOverlapsBox(pos.X, pos.Z, feetY, headY, radius, step)
}
