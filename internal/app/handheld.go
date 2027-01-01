package app

import "raytracer/internal/scene"

// handheld keeps a camera-attached object (lighter, torch, spyglass) in the scene for as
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
	spheres   []scene.Sphere
	lenses    []scene.Lens
	campfires []scene.Campfire
}

// scaled is the round parts at another size, about the object's origin; upright
// cylinders and spheres only, as a flame is made of.
func (p heldParts) scaled(wide, tall float64) heldParts {
	out := p
	out.cylinders = make([]scene.Cylinder, len(p.cylinders))
	for i, c := range p.cylinders {
		c.CX, c.CZ, c.Radius, c.RadiusTop = c.CX*wide, c.CZ*wide, c.Radius*wide, c.RadiusTop*wide
		c.YMin, c.YMax = c.YMin*tall, c.YMax*tall
		out.cylinders[i] = c
	}
	out.spheres = make([]scene.Sphere, len(p.spheres))
	for i, s := range p.spheres {
		s.Center = s.Center.Scale(wide)
		s.Radius *= wide
		out.spheres[i] = s
	}
	return out
}

// mount adds the object to sc, hidden. It replaces one already there.
func (h *handheld) mount(sc *scene.Scene, parts heldParts) {
	if sc == nil {
		return
	}
	// What the player holds is posed by its own code, flames included.
	for i := range parts.spheres {
		parts.spheres[i].Flame = false
	}
	for i := range parts.cylinders {
		parts.cylinders[i].Flame = false
	}
	h.sc, h.parts = sc, parts
	if old, ok := h.body(); ok {
		sc.RemoveDynamicBody(old)
	}
	b := scene.DynamicBody{Name: h.name}
	b.Boxes, sc.Boxes = appendSpan(sc.Boxes, parts.boxes)
	b.Cylinders, sc.Cylinders = appendSpan(sc.Cylinders, parts.cylinders)
	b.Spheres, sc.Spheres = appendSpan(sc.Spheres, parts.spheres)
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

// hide shrinks the object to nothing where it is and switches its fire off.
func (h *handheld) hide() {
	b, ok := h.body()
	if !ok {
		return
	}
	for i := b.Boxes[0]; i < b.Boxes[1]; i++ {
		h.sc.Boxes[i] = h.sc.Boxes[i].Hidden()
	}
	for i := b.Cylinders[0]; i < b.Cylinders[1]; i++ {
		h.sc.Cylinders[i] = h.sc.Cylinders[i].Hidden()
	}
	for i := b.Spheres[0]; i < b.Spheres[1]; i++ {
		h.sc.Spheres[i] = h.sc.Spheres[i].Hidden()
	}
	for i := b.Lenses[0]; i < b.Lenses[1]; i++ {
		h.sc.Lenses[i] = h.sc.Lenses[i].Hidden()
	}
	for i := b.Campfires[0]; i < b.Campfires[1]; i++ {
		h.sc.Campfires[i] = h.sc.Campfires[i].Hidden()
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
		p.Xform = boxRoot.Compose(p.Xform)
		h.sc.Boxes[b.Boxes[0]+i] = p
	}
	for i, p := range h.parts.cylinders {
		p.Xform = root.Compose(p.Xform)
		h.sc.Cylinders[b.Cylinders[0]+i] = p
	}
	for i, p := range h.parts.spheres {
		p.Xform = root.Compose(p.Xform)
		h.sc.Spheres[b.Spheres[0]+i] = p
	}
	for i, p := range h.parts.lenses {
		p.Xform = root.Compose(p.Xform)
		h.sc.Lenses[b.Lenses[0]+i] = p
	}
	for i, p := range h.parts.campfires {
		h.sc.Campfires[b.Campfires[0]+i] = fire(p)
	}
	h.sc.TouchTransforms()
}
