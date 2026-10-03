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
	probe := &s.Boxes[boxIdx]
	pmin, pmax := probe.WorldBounds()
	po := newOBB(probe.Xform, probe.Min, probe.Max)
	const pen = util.DefaultPenetration
	var hits []StaticHit
	for i := range s.Boxes {
		if i == boxIdx || (skipBox != nil && skipBox(i)) {
			continue
		}
		b := &s.Boxes[i]
		bmin, bmax := b.WorldBounds()
		if !util.Overlap(pmin, pmax, bmin, bmax, pen) {
			continue
		}
		for _, frag := range b.SolidFragments() {
			fmin, fmax := expandXformBounds(b.Xform, frag.Min, frag.Max)
			if util.Overlap(pmin, pmax, fmin, fmax, pen) &&
				po.overlaps(newOBB(b.Xform, frag.Min, frag.Max), pen) {
				hits = append(hits, StaticHit{Box: i})
				break
			}
		}
	}
	for i := range s.Cylinders {
		if s.IsDynamicCylinder(i) {
			continue
		}
		omn, omx := s.Cylinders[i].WorldBounds()
		if util.Overlap(pmin, pmax, omn, omx, pen) {
			hits = append(hits, StaticHit{Cylinder: i})
		}
	}
	return hits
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
