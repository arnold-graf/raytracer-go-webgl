package app

import "raytracer/internal/scene"

// handheld keeps a camera-attached object (torch, spyglass) in the scene for as
// long as the scene is loaded. Adding or removing primitives invalidates every
// packed buffer, the light grid and the acceleration structures, which freezes
// a large level for about a second, so raising and lowering must not do it:
// lowered, the object is shrunk to nothing and its fire switched off, which the
// renderer treats like any other moving body.
type handheld struct {
	name string
	sc   *scene.Scene
	// parts is the object as authored, in its own space.
	parts heldParts
}

type heldParts struct {
	boxes     []scene.Box
	cylinders []scene.Cylinder
	lenses    []scene.Lens
	campfires []scene.Campfire
}

// mount adds the object to sc, hidden. It replaces one already there.
func (h *handheld) mount(sc *scene.Scene, parts heldParts) {
	if sc == nil {
		return
	}
	h.sc, h.parts = sc, parts
	if old, ok := h.body(); ok {
		sc.RemoveDynamicBody(old)
	}
	b := scene.DynamicBody{Name: h.name}
	b.Boxes, sc.Boxes = appendSpan(sc.Boxes, parts.boxes)
	b.Cylinders, sc.Cylinders = appendSpan(sc.Cylinders, parts.cylinders)
	b.Lenses, sc.Lenses = appendSpan(sc.Lenses, parts.lenses)
	b.Campfires, sc.Campfires = appendSpan(sc.Campfires, parts.campfires)
	sc.DynamicBodies = append(sc.DynamicBodies, b)
	h.hide()
	sc.Touch()
}

func appendSpan[T any](dst, src []T) ([2]int, []T) {
	n := len(dst)
	dst = append(dst, src...)
	return [2]int{n, len(dst)}, dst
}

// body is where the object's primitives are now. It is looked up rather than
// remembered: a level part that changes size moves the ones after it.
func (h *handheld) body() (scene.DynamicBody, bool) {
	if h.sc == nil {
		return scene.DynamicBody{}, false
	}
	for _, b := range h.sc.DynamicBodies {
		if b.Name == h.name {
			return b, b.Attached(h.sc)
		}
	}
	return scene.DynamicBody{}, false
}

// heldHiddenSize is the size a hidden object's primitives shrink to, in metres:
// not zero, which would divide by zero in the shape tests.
const heldHiddenSize = 1e-4

// hide shrinks the object to nothing where it is and switches its fire off.
func (h *handheld) hide() {
	b, ok := h.body()
	if !ok {
		return
	}
	for i := b.Boxes[0]; i < b.Boxes[1]; i++ {
		x := &h.sc.Boxes[i]
		x.Max.X, x.Max.Y, x.Max.Z = x.Min.X+heldHiddenSize, x.Min.Y+heldHiddenSize, x.Min.Z+heldHiddenSize
	}
	for i := b.Cylinders[0]; i < b.Cylinders[1]; i++ {
		x := &h.sc.Cylinders[i]
		x.Radius, x.RadiusTop, x.YMax = heldHiddenSize, heldHiddenSize, x.YMin+heldHiddenSize
	}
	for i := b.Lenses[0]; i < b.Lenses[1]; i++ {
		x := &h.sc.Lenses[i]
		x.Aperture, x.Thickness = heldHiddenSize, heldHiddenSize
	}
	for i := b.Campfires[0]; i < b.Campfires[1]; i++ {
		h.sc.Campfires[i].Off = true
	}
	h.sc.TouchTransforms()
}

// show puts the object at full size: boxes at boxRoot, the rest at root. fire
// places and dims each fire.
func (h *handheld) show(root, boxRoot *scene.Transform, fire func(scene.Campfire) scene.Campfire) {
	b, ok := h.body()
	if !ok {
		return
	}
	for i, p := range h.parts.boxes {
		p.Xform = boxRoot
		h.sc.Boxes[b.Boxes[0]+i] = p
	}
	for i, p := range h.parts.cylinders {
		p.Xform = root
		h.sc.Cylinders[b.Cylinders[0]+i] = p
	}
	for i, p := range h.parts.lenses {
		p.Xform = root
		h.sc.Lenses[b.Lenses[0]+i] = p
	}
	for i, p := range h.parts.campfires {
		h.sc.Campfires[b.Campfires[0]+i] = fire(p)
	}
	h.sc.TouchTransforms()
}
