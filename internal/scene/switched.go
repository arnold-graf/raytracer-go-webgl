package scene

import (
	"math"
	"slices"
)

// Objects with a [state] may have parts that exist in only some of its states:
// a candle's flame and light. Adding and removing those would repack the whole
// level on every use, so a state that lacks a part hides it where it is. The
// slots for every state's parts are reserved once, when the scene is loaded
// (scenestate.Manager.Reserve), and the renderer updates just them.

// hiddenSize is the size a hidden primitive shrinks to, in metres: not zero,
// which would divide by zero in the shape tests.
const hiddenSize = 1e-4

// hiddenAside is how far a hidden sphere moves from its centre, in metres.
const hiddenAside = 0.03

// The Hidden methods return the primitive shrunk to nothing where it is, and
// out of the way of collision. A box keeps its holes, whose packed records
// belong to fixed places.

func (s Sphere) Hidden() Sphere {
	s.Radius, s.CutOff, s.NoCollision = hiddenSize, 0, true
	// A bulb's light is often at its centre, where every shadow ray to it
	// ends: even a speck there would block them all.
	s.Center.X += hiddenAside
	s.Center.Y -= hiddenAside
	return s
}

func (b Box) Hidden() Box {
	b.Max.X, b.Max.Y, b.Max.Z = b.Min.X+hiddenSize, b.Min.Y+hiddenSize, b.Min.Z+hiddenSize
	b.NoCollision = true
	return b
}

func (c Cylinder) Hidden() Cylinder {
	c.Radius, c.RadiusTop, c.YMax, c.NoCollision, c.Round = hiddenSize, hiddenSize, c.YMin+hiddenSize, true, false
	return c
}

func (c Cone) Hidden() Cone {
	c.RBase, c.YTip, c.NoCollision = hiddenSize, c.YBase+hiddenSize, true
	return c
}

func (tr Torus) Hidden() Torus {
	tr.R, tr.Rm, tr.NoCollision = hiddenSize, hiddenSize/2, true
	return tr
}

func (r Ring) Hidden() Ring {
	r.Radius, r.Height, r.Thickness, r.NoCollision = hiddenSize, hiddenSize, 0, true
	return r
}

func (l Lens) Hidden() Lens {
	l.Aperture, l.Thickness, l.NoCollision = hiddenSize, hiddenSize, true
	return l
}

// Hidden is the light switched off. It keeps its place and reach, so the
// renderer's light grid still covers it when it comes back on.
func (l Light) Hidden() Light {
	l.Color.X, l.Color.Y, l.Color.Z = 0, 0, 0
	l.Interactive = false
	return l
}

func (c Campfire) Hidden() Campfire {
	c.Off = true
	return c
}

// Hidden is an interactable nothing can use; no primitive may point at it.
func (ia Interactable) Hidden() Interactable {
	return Interactable{LightIndex: -1, index: ia.index}
}

// SwitchedPrims lists primitives that an object's states change, by kind. In a
// ReactiveFragment the indices count from the start of its span.
//
// Rings are missing: the renderer cuts them into several leaves, which it can
// only do in a full rebuild. A box whose holes or face textures change needs
// one too, as does anything that changes what blocks the player.
type SwitchedPrims struct {
	Spheres, Boxes, Cylinders, Cones, Tori, Lenses []int
}

// Empty reports whether nothing is listed.
func (p SwitchedPrims) Empty() bool {
	return len(p.Spheres)+len(p.Boxes)+len(p.Cylinders)+len(p.Cones)+len(p.Tori)+len(p.Lenses) == 0
}

// flameCache keeps what Flames found while the scene is as it was then.
type flameCache struct {
	valid              bool
	gen                uint64
	spheres, cylinders int
	found              SwitchedPrims
}

// Flames lists the parts of swaying flames. Those of instanced objects are left
// out, which stand still, and those of dynamic bodies, which their own code poses:
// the flame of the lighter in the player's hand.
func (s *Scene) Flames() SwitchedPrims {
	if s == nil {
		return SwitchedPrims{}
	}
	c := &s.flames
	if c.valid && c.gen == s.gen && c.spheres == len(s.Spheres) && c.cylinders == len(s.Cylinders) {
		return c.found
	}
	*c = flameCache{valid: true, gen: s.gen, spheres: len(s.Spheres), cylinders: len(s.Cylinders)}
	nSph, nCyl := len(s.Spheres), len(s.Cylinders)
	if s.staticCountsValid {
		nSph, nCyl = min(nSph, s.staticCounts.Spheres), min(nCyl, s.staticCounts.Cylinders)
	}
	posed := func(i int, span func(DynamicBody) [2]int) bool {
		return slices.ContainsFunc(s.DynamicBodies, func(b DynamicBody) bool {
			sp := span(b)
			return i >= sp[0] && i < sp[1]
		})
	}
	for i := range s.Spheres[:nSph] {
		if s.Spheres[i].Flame && !posed(i, func(b DynamicBody) [2]int { return b.Spheres }) {
			c.found.Spheres = append(c.found.Spheres, i)
		}
	}
	for i := range s.Cylinders[:nCyl] {
		if s.Cylinders[i].Flame && !posed(i, func(b DynamicBody) [2]int { return b.Cylinders }) {
			c.found.Cylinders = append(c.found.Cylinders, i)
		}
	}
	return c.found
}

// SwitchedPrims collects every object's, as indices into the scene's slices,
// and the flames, which change in place just the same.
func (s *Scene) SwitchedPrims() SwitchedPrims {
	flames := s.Flames()
	out := SwitchedPrims{Spheres: slices.Clone(flames.Spheres), Cylinders: slices.Clone(flames.Cylinders)}
	if s == nil || s.Reactive == nil {
		return out
	}
	add := func(dst *[]int, src []int, span [2]int, n int) {
		for _, i := range src {
			if at := span[0] + i; at < span[1] && at < n {
				*dst = append(*dst, at)
			}
		}
	}
	for i := range s.Reactive.Fragments {
		sp, sw := &s.Reactive.Fragments[i].Span, &s.Reactive.Fragments[i].Switched
		add(&out.Spheres, sw.Spheres, sp.Spheres, len(s.Spheres))
		add(&out.Boxes, sw.Boxes, sp.Boxes, len(s.Boxes))
		add(&out.Cylinders, sw.Cylinders, sp.Cylinders, len(s.Cylinders))
		add(&out.Cones, sw.Cones, sp.Cones, len(s.Cones))
		add(&out.Tori, sw.Tori, sp.Tori, len(s.Tori))
		add(&out.Lenses, sw.Lenses, sp.Lenses, len(s.Lenses))
	}
	return out
}

// MarkSwitched adds to sw every primitive that differs between dst's span and
// local, another state of the same object with the same counts.
func MarkSwitched(sw *SwitchedPrims, dst *Scene, span ReactiveSpan, local *Scene) {
	mark(&sw.Spheres, dst.Spheres, span.Spheres, local.Spheres, sameSphere)
	mark(&sw.Boxes, dst.Boxes, span.Boxes, local.Boxes, sameBox)
	mark(&sw.Cylinders, dst.Cylinders, span.Cylinders, local.Cylinders, sameCylinder)
	mark(&sw.Cones, dst.Cones, span.Cones, local.Cones, sameCone)
	mark(&sw.Tori, dst.Tori, span.Tori, local.Tori, sameTorus)
	mark(&sw.Lenses, dst.Lenses, span.Lenses, local.Lenses, sameLens)
}

func mark[T any](out *[]int, dst []T, span [2]int, local []T, same func(o, n *T) bool) {
	for i := range local {
		if !same(&dst[span[0]+i], &local[i]) && !slices.Contains(*out, i) {
			*out = append(*out, i)
		}
	}
	slices.Sort(*out)
}

// PadFragment gives local, a new state of the object at span, a hidden
// stand-in for every part of the span it lacks, so that it can be copied over
// it. False, with local untouched, when it has more parts than the span.
// Ambiences are not padded: see SpliceAmbiences.
func PadFragment(dst *Scene, span ReactiveSpan, local *Scene) bool {
	if dst == nil || local == nil {
		return false
	}
	have, room := CountPrimitives(local), span.Counts()
	if have.Spheres > room.Spheres || have.Boxes > room.Boxes || have.Cylinders > room.Cylinders ||
		have.Cones > room.Cones || have.Tori > room.Tori || have.Rings > room.Rings ||
		have.Lenses > room.Lenses || have.Lights > room.Lights || have.Campfires > room.Campfires ||
		len(local.Interactables) > span.Interactables[1]-span.Interactables[0] {
		return false
	}
	extendFragment(local, &Scene{
		Spheres:       dst.Spheres[span.Spheres[0]:span.Spheres[1]],
		Boxes:         dst.Boxes[span.Boxes[0]:span.Boxes[1]],
		Cylinders:     dst.Cylinders[span.Cylinders[0]:span.Cylinders[1]],
		Cones:         dst.Cones[span.Cones[0]:span.Cones[1]],
		Tori:          dst.Tori[span.Tori[0]:span.Tori[1]],
		Rings:         dst.Rings[span.Rings[0]:span.Rings[1]],
		Lenses:        dst.Lenses[span.Lenses[0]:span.Lenses[1]],
		Lights:        dst.Lights[span.Lights[0]:span.Lights[1]],
		Campfires:     dst.Campfires[span.Campfires[0]:span.Campfires[1]],
		Interactables: dst.Interactables[span.Interactables[0]:span.Interactables[1]],
	})
	return true
}

// ExtendFragment gives local a hidden copy of every part that from, another
// state of the same object, has beyond it. It reports whether there were any.
func ExtendFragment(local, from *Scene) bool {
	return extendFragment(local, from)
}

func extendFragment(local, from *Scene) bool {
	grew := extend(&local.Spheres, from.Spheres, Sphere.Hidden)
	grew = extend(&local.Boxes, from.Boxes, Box.Hidden) || grew
	grew = extend(&local.Cylinders, from.Cylinders, Cylinder.Hidden) || grew
	grew = extend(&local.Cones, from.Cones, Cone.Hidden) || grew
	grew = extend(&local.Tori, from.Tori, Torus.Hidden) || grew
	grew = extend(&local.Rings, from.Rings, Ring.Hidden) || grew
	grew = extend(&local.Lenses, from.Lenses, Lens.Hidden) || grew
	grew = extend(&local.Lights, from.Lights, Light.Hidden) || grew
	grew = extend(&local.Campfires, from.Campfires, Campfire.Hidden) || grew
	return extend(&local.Interactables, from.Interactables, Interactable.Hidden) || grew
}

func extend[T any](local *[]T, from []T, hide func(T) T) bool {
	n := len(*local)
	for i := n; i < len(from); i++ {
		*local = append(*local, hide(from[i]))
	}
	return len(*local) > n
}

// SpliceAmbiences replaces the span's sounds, which may come and go: nothing
// but the audio engine reads them. It returns the change in their number.
func SpliceAmbiences(dst *Scene, span *ReactiveSpan, local *Scene) int {
	d := len(local.Ambiences) - (span.Ambiences[1] - span.Ambiences[0])
	if d != 0 {
		spliceSlice(&dst.Ambiences, span.Ambiences, local.Ambiences)
		span.Ambiences[1] += d
	}
	return d
}

// shiftStaticCounts accounts for a splice ahead of the materialized instances.
func (s *Scene) shiftStaticCounts(d PrimitiveCounts) {
	if s == nil || !s.staticCountsValid {
		return
	}
	c := &s.staticCounts
	c.Spheres += d.Spheres
	c.Boxes += d.Boxes
	c.Cylinders += d.Cylinders
	c.Cones += d.Cones
	c.Tori += d.Tori
	c.Rings += d.Rings
	c.Lenses += d.Lenses
	c.Lights += d.Lights
	c.Campfires += d.Campfires
	c.Ambiences += d.Ambiences
}

// inPlace reports whether the renderer alone can take a part from o to n: it
// must leave collision alone (a part that only turns, like a switch's rocker,
// counts as doing so) and keep its shadow setting, which decides whether the
// part has a shadow copy to update.
func inPlace[T any](o, n *T, surf func(*T) *Surface, same func(o, n *T) bool) bool {
	so, sn := surf(o), surf(n)
	if so.Shadow != sn.Shadow {
		return false
	}
	if so.NoCollision || sn.NoCollision {
		return so.NoCollision == sn.NoCollision
	}
	shape := *n
	*surf(&shape) = *so
	return same(o, &shape)
}

// The same functions compare what the renderer packs of a primitive.

func sameSurface(o, n *Surface) bool {
	return surfaceShadingEqual(*o, *n) && sameXform(o.Xform, n.Xform)
}

// sameXform allows for rounding: a rebuilt object composes its transforms in
// another order than the loader did.
func sameXform(o, n *Transform) bool {
	if o == nil || n == nil || o == n {
		return o == n
	}
	const eps = 1e-6
	for i := range o.fwd {
		if math.Abs(o.fwd[i]-n.fwd[i]) > eps {
			return false
		}
	}
	return o.t.Sub(n.t).LenSq() <= eps*eps
}

func sameSphere(o, n *Sphere) bool {
	return o.Center == n.Center && o.Radius == n.Radius && o.CutOff == n.CutOff && sameSurface(&o.Surface, &n.Surface)
}

// sameBoxTables compares what boxes keep in tables of their own.
func sameBoxTables(o, n *Box) bool {
	return o.Arch == n.Arch && o.Chip == n.Chip && o.Broken.same(n.Broken) && slices.Equal(o.Holes, n.Holes) && o.FaceTex == n.FaceTex
}

func sameBox(o, n *Box) bool {
	return o.Min == n.Min && o.Max == n.Max && sameBoxTables(o, n) && sameSurface(&o.Surface, &n.Surface)
}

func sameCylinder(o, n *Cylinder) bool {
	return o.CX == n.CX && o.CZ == n.CZ && o.YMin == n.YMin && o.YMax == n.YMax &&
		o.Radius == n.Radius && o.RadiusTop == n.RadiusTop &&
		o.OpenMin == n.OpenMin && o.OpenMax == n.OpenMax && o.Round == n.Round && sameSurface(&o.Surface, &n.Surface)
}

func sameCone(o, n *Cone) bool {
	return o.CX == n.CX && o.CZ == n.CZ && o.YBase == n.YBase && o.YTip == n.YTip &&
		o.RBase == n.RBase && o.Capped == n.Capped && sameSurface(&o.Surface, &n.Surface)
}

func sameTorus(o, n *Torus) bool {
	return o.Center == n.Center && o.R == n.R && o.Rm == n.Rm &&
		o.ArcFrom == n.ArcFrom && o.ArcSweep == n.ArcSweep && sameSurface(&o.Surface, &n.Surface)
}

func sameRing(o, n *Ring) bool {
	return o.CX == n.CX && o.CY == n.CY && o.CZ == n.CZ && o.Radius == n.Radius &&
		o.Height == n.Height && o.Thickness == n.Thickness &&
		o.ArcFrom == n.ArcFrom && o.ArcSweep == n.ArcSweep && sameSurface(&o.Surface, &n.Surface)
}

func sameLens(o, n *Lens) bool {
	return o.CX == n.CX && o.CY == n.CY && o.CZ == n.CZ && o.Aperture == n.Aperture &&
		o.RFront == n.RFront && o.RBack == n.RBack && o.Thickness == n.Thickness && sameSurface(&o.Surface, &n.Surface)
}
