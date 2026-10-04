package joltphys

import (
	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// Hold takes the dynamic body spawned for span out of the simulation, so it
// stops colliding (with the player too) and the caller can move it with
// PlaceHeld. It returns the body's pose when it was taken.
func (w *World) Hold(span scene.DynamicBody) (*scene.Transform, bool) {
	b := w.dynamicBySpan(span)
	if b == nil || b.body == nil {
		return nil, false
	}
	pose := transformFromJolt(w.bi.GetPosition(b.body), w.bi.GetRotation(b.body))
	w.bi.RemoveAndDestroy(b.body)
	b.body = nil
	return pose, true
}

// PlaceHeld moves the primitives of a held body to pose, the body frame Hold
// returned. It reports whether anything moved.
func (w *World) PlaceHeld(sc *scene.Scene, span scene.DynamicBody, pose *scene.Transform) bool {
	b := w.dynamicBySpan(span)
	if b == nil || b.body != nil || sc == nil {
		return false
	}
	changed := false
	for _, p := range b.prims {
		if applyPrimTransform(sc, p, pose.Compose(p.rel)) {
			changed = true
		}
	}
	if changed {
		sc.TouchTransforms()
	}
	return changed
}

// Release puts a held body back into the simulation at pose, moving at vel
// (metres per second).
func (w *World) Release(sc *scene.Scene, span scene.DynamicBody, pose *scene.Transform, vel vec.V) bool {
	b := w.dynamicBySpan(span)
	if b == nil || b.body != nil || b.shape == nil {
		return false
	}
	w.PlaceHeld(sc, span, pose)
	pos, rot := joltPoseFromTransform(pose)
	body := w.bi.CreateBodyEx(b.shape, pos, rot, jolt.MotionTypeDynamic, false,
		float32(b.mass), float32(b.spec.Friction), float32(b.spec.Restitution), b.spec.Sleep)
	if !body.Valid() {
		return false
	}
	w.bodies = append(w.bodies, ownedBody{body: body})
	b.body = body
	w.bi.ActivateBody(body)
	w.bi.ApplyImpulse(body, pos, toJoltVec(vel.Scale(b.mass)))
	return true
}

// HeldRadius is the distance from the body origin to the farthest corner of
// its primitives' bounds, for keeping a carried object clear of the camera.
func (w *World) HeldRadius(sc *scene.Scene, span scene.DynamicBody, pose *scene.Transform) float64 {
	b := w.dynamicBySpan(span)
	if b == nil || sc == nil {
		return 0
	}
	c := pose.Translation()
	r := 0.0
	grow := func(mn, mx vec.V) {
		for _, p := range []vec.V{mn, mx} {
			if d := p.Sub(c).Len(); d > r {
				r = d
			}
		}
	}
	for i := span.Boxes[0]; i < span.Boxes[1]; i++ {
		grow(sc.Boxes[i].WorldBounds())
	}
	for i := span.Cylinders[0]; i < span.Cylinders[1]; i++ {
		grow(sc.Cylinders[i].WorldBounds())
	}
	for i := span.Spheres[0]; i < span.Spheres[1]; i++ {
		grow(sc.Spheres[i].WorldBounds())
	}
	return r
}

func (w *World) dynamicBySpan(span scene.DynamicBody) *simBinding {
	if w == nil {
		return nil
	}
	for i := range w.bindings.bindings {
		b := &w.bindings.bindings[i]
		if b.shape != nil && b.span.Boxes == span.Boxes && b.span.Cylinders == span.Cylinders &&
			b.span.Spheres == span.Spheres && b.span.Lights == span.Lights {
			return b
		}
	}
	return nil
}
