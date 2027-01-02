package scene

import (
	"raytracer/internal/vec"
)

const (
	defaultInteractRange = 3.0
	interactPickMargin   = 0.2 // extra hit volume on each side (metres)
)

// Interactable is a world-space use target bound to scene geometry or a light.
type Interactable struct {
	Hint        string
	Handler     string
	Range       float64 // max ray distance (metres) from the camera
	BoxIndex    int     // index into Scene.Boxes; set by PickInteractable
	SphereIndex int     // index into Scene.Spheres; set by PickInteractable
	LightIndex  int     // index into Scene.Lights; set by PickInteractable
	DoorID      string  // links handler "door" to a [[door]] id
	DocumentID  string  // links handler "document" to a [[document]] id
	ScreenID    string  // links handler "screen" to a [[screen]] id
	StateAction string  // state mutation expression when Handler == "state"
	// Pickup is the physics body a "pickup" handler carries; picking tests
	// its primitives, wherever the simulation has moved them.
	Pickup DynamicBody
	index  int // index in Scene.Interactables; set by RegisterInteractable
}

// Index returns this interactable's index in Scene.Interactables.
func (ia *Interactable) Index() int {
	if ia == nil {
		return -1
	}
	return ia.index
}

// RegisterInteractable appends ia and returns its index in Interactables.
func (s *Scene) RegisterInteractable(ia Interactable) int {
	ia.index = len(s.Interactables)
	s.Interactables = append(s.Interactables, ia)
	return ia.index
}

// SetBoxInteract maps a box index to an interactable index for ray picking.
func (s *Scene) SetBoxInteract(boxIdx, iaIdx int) {
	if s.boxInteract == nil {
		s.boxInteract = make(map[int]int)
	}
	s.boxInteract[boxIdx] = iaIdx
}

// SetSphereInteract maps a sphere index to an interactable index for ray picking.
func (s *Scene) SetSphereInteract(sphereIdx, iaIdx int) {
	if s.sphereInteract == nil {
		s.sphereInteract = make(map[int]int)
	}
	s.sphereInteract[sphereIdx] = iaIdx
}

// PrimKind names the primitive slice a PrimRef indexes. Boxes, spheres and
// lights have maps of their own; these are every other primitive.
type PrimKind uint8

const (
	PrimPlane PrimKind = iota + 1
	PrimCylinder
	PrimCone
	PrimTorus
	PrimRing
	PrimLens
)

// PrimRef is one primitive: its kind and its index in that kind's slice.
type PrimRef struct {
	Kind  PrimKind
	Index int
}

// SetPrimInteract maps a plane, cylinder, cone, torus, ring or lens to an
// interactable index for ray picking.
func (s *Scene) SetPrimInteract(ref PrimRef, iaIdx int) {
	if s.primInteract == nil {
		s.primInteract = make(map[PrimRef]int)
	}
	s.primInteract[ref] = iaIdx
}

// SetLightInteract maps a light index to an interactable index for ray picking.
func (s *Scene) SetLightInteract(lightIdx, iaIdx int) {
	if s.lightInteract == nil {
		s.lightInteract = make(map[int]int)
	}
	s.lightInteract[lightIdx] = iaIdx
}

// LightInteractIndex returns the interactable index registered for lightIdx.
func (s *Scene) LightInteractIndex(lightIdx int) (int, bool) {
	if s == nil || s.lightInteract == nil {
		return 0, false
	}
	ia, ok := s.lightInteract[lightIdx]
	return ia, ok
}

// InteractableSphereIndex returns the sphere index used to pick iaIdx, if any.
func (s *Scene) InteractableSphereIndex(iaIdx int) (sphereIdx int, ok bool) {
	if s == nil || s.sphereInteract == nil {
		return -1, false
	}
	for sphereIdx, ia := range s.sphereInteract {
		if ia == iaIdx {
			return sphereIdx, true
		}
	}
	return -1, false
}

// InteractBindingOffsets maps local primitive and interactable indices onto a parent scene.
type InteractBindingOffsets struct {
	Boxes, Spheres, Lights, Interactables int
	Planes, Cylinders, Cones, Tori, Rings, Lenses int
	// NoPlanes leaves planes unbound: a reactive fragment's span has none, so
	// a refresh never moves them and their indices have no offset.
	NoPlanes bool
}

// of returns the offset for primitives of kind k.
func (off InteractBindingOffsets) of(k PrimKind) int {
	switch k {
	case PrimPlane:
		return off.Planes
	case PrimCylinder:
		return off.Cylinders
	case PrimCone:
		return off.Cones
	case PrimTorus:
		return off.Tori
	case PrimRing:
		return off.Rings
	case PrimLens:
		return off.Lenses
	}
	return 0
}

// ApplyInteractBindings registers pick targets from local onto dst using off.
// When iaSpan is non-nil, only interactables within [iaSpan[0], iaSpan[1]) are wired.
func (s *Scene) ApplyInteractBindings(local *Scene, off InteractBindingOffsets, iaSpan *[2]int) {
	if s == nil || local == nil {
		return
	}
	for localBox, localIA := range local.boxInteract {
		if localIA < 0 || localIA >= len(local.Interactables) {
			continue
		}
		iaIdx := off.Interactables + localIA
		if iaSpan != nil && (iaIdx < iaSpan[0] || iaIdx >= iaSpan[1]) {
			continue
		}
		s.SetBoxInteract(off.Boxes+localBox, iaIdx)
	}
	for localSphere, localIA := range local.sphereInteract {
		if localIA < 0 || localIA >= len(local.Interactables) {
			continue
		}
		iaIdx := off.Interactables + localIA
		if iaSpan != nil && (iaIdx < iaSpan[0] || iaIdx >= iaSpan[1]) {
			continue
		}
		s.SetSphereInteract(off.Spheres+localSphere, iaIdx)
	}
	for localLight, localIA := range local.lightInteract {
		if localIA < 0 || localIA >= len(local.Interactables) {
			continue
		}
		iaIdx := off.Interactables + localIA
		if iaSpan != nil && (iaIdx < iaSpan[0] || iaIdx >= iaSpan[1]) {
			continue
		}
		s.SetLightInteract(off.Lights+localLight, iaIdx)
	}
	for ref, localIA := range local.primInteract {
		if localIA < 0 || localIA >= len(local.Interactables) {
			continue
		}
		if ref.Kind == PrimPlane && off.NoPlanes {
			continue
		}
		iaIdx := off.Interactables + localIA
		if iaSpan != nil && (iaIdx < iaSpan[0] || iaIdx >= iaSpan[1]) {
			continue
		}
		s.SetPrimInteract(PrimRef{Kind: ref.Kind, Index: off.of(ref.Kind) + ref.Index}, iaIdx)
	}
}

// MergeInteractables appends sub's interactables and remaps box/light links after a merge.
func (s *Scene) MergeInteractables(sub *Scene, boxOffset int) {
	if sub == nil || len(sub.Interactables) == 0 {
		return
	}
	iaOffset := len(s.Interactables)
	s.Interactables = append(s.Interactables, sub.Interactables...)
	for i := iaOffset; i < len(s.Interactables); i++ {
		ia := &s.Interactables[i]
		ia.index = i
		if ia.Handler == "pickup" {
			ia.Pickup = ia.Pickup.Offset(boxOffset,
				len(s.Cylinders)-len(sub.Cylinders),
				len(s.Spheres)-len(sub.Spheres),
				len(s.Tori)-len(sub.Tori),
				len(s.Lights)-len(sub.Lights))
		}
	}
	s.ApplyInteractBindings(sub, InteractBindingOffsets{
		Boxes:         boxOffset,
		Spheres:       len(s.Spheres) - len(sub.Spheres),
		Lights:        len(s.Lights) - len(sub.Lights),
		Interactables: iaOffset,
		Planes:        len(s.Planes) - len(sub.Planes),
		Cylinders:     len(s.Cylinders) - len(sub.Cylinders),
		Cones:         len(s.Cones) - len(sub.Cones),
		Tori:          len(s.Tori) - len(sub.Tori),
		Rings:         len(s.Rings) - len(sub.Rings),
		Lenses:        len(s.Lenses) - len(sub.Lenses),
	}, nil)
}

// PickInteractable returns the interactable on the nearest primitive, light or
// pickup hit along ray, or nil.
func (s *Scene) PickInteractable(ray vec.Ray) *Interactable {
	if s == nil {
		return nil
	}
	bestIA := -1
	bestBox := -1
	bestSphere := -1
	bestLight := -1
	bestT := Inf
	if len(s.boxInteract) > 0 {
		for boxIdx, iaIdx := range s.boxInteract {
			if boxIdx < 0 || boxIdx >= len(s.Boxes) {
				continue
			}
			b := &s.Boxes[boxIdx]
			t := interactBoxHit(b, b.Xform.LocalRay(ray))
			if t <= 0 || t >= bestT {
				continue
			}
			maxDist := interactMaxDist(s, iaIdx)
			if t > maxDist {
				continue
			}
			bestT = t
			bestIA = iaIdx
			bestBox = boxIdx
			bestSphere = -1
			bestLight = -1
		}
	}
	if len(s.sphereInteract) > 0 {
		for sphereIdx, iaIdx := range s.sphereInteract {
			if sphereIdx < 0 || sphereIdx >= len(s.Spheres) {
				continue
			}
			t := interactSphereHit(&s.Spheres[sphereIdx], ray)
			if t <= 0 || t >= bestT {
				continue
			}
			maxDist := interactMaxDist(s, iaIdx)
			if t > maxDist {
				continue
			}
			bestT = t
			bestIA = iaIdx
			bestBox = -1
			bestSphere = sphereIdx
			bestLight = -1
		}
	}
	if len(s.lightInteract) > 0 {
		for lightIdx, iaIdx := range s.lightInteract {
			if lightIdx < 0 || lightIdx >= len(s.Lights) {
				continue
			}
			t := interactLightHit(&s.Lights[lightIdx], ray)
			if t <= 0 || t >= bestT {
				continue
			}
			maxDist := interactMaxDist(s, iaIdx)
			if t > maxDist {
				continue
			}
			bestT = t
			bestIA = iaIdx
			bestBox = -1
			bestSphere = -1
			bestLight = lightIdx
		}
	}
	for ref, iaIdx := range s.primInteract {
		t := interactPrimHit(s, ref, ray)
		if t <= 0 || t >= bestT || t > interactMaxDist(s, iaIdx) {
			continue
		}
		bestT = t
		bestIA = iaIdx
		bestBox, bestSphere, bestLight = -1, -1, -1
	}
	for iaIdx := range s.Interactables {
		ia := &s.Interactables[iaIdx]
		if ia.Handler != "pickup" {
			continue
		}
		t := pickupHit(s, ia.Pickup, ray)
		if t <= 0 || t >= bestT || t > interactMaxDist(s, iaIdx) {
			continue
		}
		bestT = t
		bestIA = iaIdx
		bestBox, bestSphere, bestLight = -1, -1, -1
	}
	if bestIA < 0 {
		return nil
	}
	ia := &s.Interactables[bestIA]
	ia.BoxIndex = bestBox
	ia.SphereIndex = bestSphere
	ia.LightIndex = bestLight
	return ia
}

func interactMaxDist(s *Scene, iaIdx int) float64 {
	maxDist := defaultInteractRange
	if iaIdx >= 0 && iaIdx < len(s.Interactables) {
		if r := s.Interactables[iaIdx].Range; r > 0 {
			maxDist = r
		}
	}
	return maxDist
}

const defaultLightPickRadius = 0.12

func interactSphereHit(sp *Sphere, ray vec.Ray) float64 {
	if sp == nil {
		return Inf
	}
	lr := ray
	if sp.Xform != nil {
		lr = sp.Xform.LocalRay(ray)
	}
	s := Sphere{Center: sp.Center, Radius: sp.Radius + interactPickMargin}
	return s.Intersect(lr)
}

// interactPrimHit is where ray meets ref's local bounding box grown by
// interactPickMargin, the same allowance a box gets; a plane, being
// unbounded, is hit exactly.
func interactPrimHit(s *Scene, ref PrimRef, ray vec.Ray) float64 {
	var lmin, lmax vec.V
	var xf *Transform
	i := ref.Index
	switch ref.Kind {
	case PrimPlane:
		if i < 0 || i >= len(s.Planes) {
			return Inf
		}
		return s.Planes[i].Intersect(ray)
	case PrimCylinder:
		if i < 0 || i >= len(s.Cylinders) {
			return Inf
		}
		lmin, lmax = s.Cylinders[i].LocalBounds()
		xf = s.Cylinders[i].Xform
	case PrimCone:
		if i < 0 || i >= len(s.Cones) {
			return Inf
		}
		lmin, lmax = s.Cones[i].LocalBounds()
		xf = s.Cones[i].Xform
	case PrimTorus:
		if i < 0 || i >= len(s.Tori) {
			return Inf
		}
		lmin, lmax = s.Tori[i].LocalBounds()
		xf = s.Tori[i].Xform
	case PrimRing:
		if i < 0 || i >= len(s.Rings) {
			return Inf
		}
		lmin, lmax = s.Rings[i].LocalBounds()
		xf = s.Rings[i].Xform
	case PrimLens:
		if i < 0 || i >= len(s.Lenses) {
			return Inf
		}
		lmin, lmax = s.Lenses[i].LocalBounds()
		xf = s.Lenses[i].Xform
	default:
		return Inf
	}
	b := Box{Min: lmin, Max: lmax}
	return interactBoxHit(&b, xf.LocalRay(ray))
}

func interactLightHit(l *Light, ray vec.Ray) float64 {
	if l == nil {
		return Inf
	}
	// A floor, not an override: Radius is the emitter's physical size and can be
	// centimetres, which is not something a player can aim at.
	r := l.Radius
	if r < defaultLightPickRadius {
		r = defaultLightPickRadius
	}
	r += interactPickMargin
	sp := Sphere{Center: l.Pos, Radius: r}
	return sp.Intersect(ray)
}

// pickupPickMargin is smaller than interactPickMargin: pickups are small
// things that sit next to each other on desks and shelves.
const pickupPickMargin = 0.05

// pickupHit is the nearest hit along ray on the boxes, spheres and cylinders
// of db (cylinders by their bounding box), each grown by pickupPickMargin.
func pickupHit(s *Scene, db DynamicBody, ray vec.Ray) float64 {
	if !db.Attached(s) {
		return Inf
	}
	best := Inf
	m := vec.New(pickupPickMargin, pickupPickMargin, pickupPickMargin)
	hitBox := func(b Box) {
		b.Min, b.Max, b.Holes, b.Arch, b.Broken, b.Chip = b.Min.Sub(m), b.Max.Add(m), nil, Arch{}, nil, Chip{}
		if t := b.Intersect(b.Xform.LocalRay(ray)); t > 0 && t < best {
			best = t
		}
	}
	for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
		hitBox(s.Boxes[i])
	}
	for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
		c := &s.Cylinders[i]
		r := c.MaxRadius()
		var b Box
		b.Min = vec.New(c.CX-r, c.YMin, c.CZ-r)
		b.Max = vec.New(c.CX+r, c.YMax, c.CZ+r)
		b.Xform = c.Xform
		hitBox(b)
	}
	for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
		sp := s.Spheres[i]
		sp.Radius += pickupPickMargin
		lr := ray
		if sp.Xform != nil {
			lr = sp.Xform.LocalRay(ray)
		}
		if t := sp.Intersect(lr); t > 0 && t < best {
			best = t
		}
	}
	for i := db.Tori[0]; i < db.Tori[1]; i++ {
		var b Box
		b.Min, b.Max = s.Tori[i].LocalBounds()
		b.Xform = s.Tori[i].Xform
		hitBox(b)
	}
	return best
}

// interactBoxHit raycasts against the box with interactPickMargin added on every
// local axis. Rendering and physics still use the tight bounds.
func interactBoxHit(b *Box, ray vec.Ray) float64 {
	if b == nil {
		return Inf
	}
	m := interactPickMargin
	expanded := *b
	expanded.Min = vec.New(b.Min.X-m, b.Min.Y-m, b.Min.Z-m)
	expanded.Max = vec.New(b.Max.X+m, b.Max.Y+m, b.Max.Z+m)
	expanded.Holes, expanded.Arch, expanded.Broken, expanded.Chip = nil, Arch{}, nil, Chip{}
	return expanded.Intersect(ray)
}
