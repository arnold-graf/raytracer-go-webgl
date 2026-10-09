package joltphys

import (
	"strings"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/door"
	"raytracer/internal/scene"
)

// buildDoorBodies gives every door leaf its own kinematic body. A door's
// DynamicBody spans all its leaves, but the leaves of a double door swing
// about different hinges, so one rigid body cannot follow them; the leaf
// ranges come from the door's spec.
func (w *World) buildDoorBodies(sc *scene.Scene) {
	if sc == nil {
		return
	}
	for _, db := range sc.DynamicBodies {
		if !strings.HasPrefix(db.Name, "door_") || !db.Attached(sc) {
			continue
		}
		for _, leaf := range doorLeafBodies(sc, db) {
			w.buildDoorLeafBody(sc, db.Name, leaf)
		}
	}
}

// doorLeafBodies splits a door's DynamicBody into one span per leaf. A door
// without a matching spec keeps its single span.
func doorLeafBodies(sc *scene.Scene, db scene.DynamicBody) []scene.DynamicBody {
	id := strings.TrimPrefix(db.Name, "door_")
	for _, spec := range sc.DoorSpecs {
		if spec.ID != id || len(spec.Panels) == 0 {
			continue
		}
		out := make([]scene.DynamicBody, 0, len(spec.Panels))
		for _, p := range spec.Panels {
			out = append(out, scene.DynamicBody{Name: db.Name, Boxes: p.Boxes, Spheres: p.Spheres, Cylinders: p.Cylinders})
		}
		return out
	}
	return []scene.DynamicBody{db}
}

func (w *World) buildDoorLeafBody(sc *scene.Scene, name string, leaf scene.DynamicBody) {
	origin := bodyOriginForGroup(sc, leaf)
	parts, childShapes := compoundPartsForBody(sc, leaf, origin)
	if len(parts) == 0 {
		return
	}
	compound := jolt.CreateStaticCompound(parts)
	w.addShape(compound)
	pos, rot := joltPoseFromTransform(origin)
	body := w.bi.CreateBodyEx(compound, pos, rot, jolt.MotionTypeKinematic, false,
		0, 0.5, 0, false)
	if !body.Valid() {
		return
	}
	w.bodies = append(w.bodies, ownedBody{body: body})
	for _, s := range childShapes {
		w.shapes = append(w.shapes, ownedShape{shape: s})
	}
	b := w.newBinding(name, leaf, body, origin, sc, true)
	b.isDoor = true
	// The leaf's pose is followed through one of its boxes: the body moves
	// by however far that box's transform has moved since the body was built.
	// A nil transform is the identity, both now and later.
	b.doorRefBox = -1
	if i := leaf.Boxes[0]; i < leaf.Boxes[1] {
		b.doorRefBox = i
		b.doorRefInv = sc.Boxes[i].Xform.Inverse()
	}
	w.bindings.bindings = append(w.bindings.bindings, b)
	w.bi.ActivateBody(body)
}

// SyncKinematicDoors updates door panel bodies from scene transforms and ghost state.
func (w *World) SyncKinematicDoors(sc *scene.Scene, doors *door.Manager) {
	if w == nil || sc == nil || doors == nil {
		return
	}
	for i := range w.bindings.bindings {
		b := &w.bindings.bindings[i]
		if !b.isDoor || b.body == nil {
			continue
		}
		pos, rot := joltPoseFromTransform(doorLeafPose(sc, b))
		w.bi.SetPositionAndRotation(b.body, pos, rot, false)
		solid := doors.PanelBlocks(strings.TrimPrefix(b.name, "door_"))
		w.bi.SetSensor(b.body, !solid)
	}
}

func bodyFromBinding(sc *scene.Scene, b *simBinding) scene.DynamicBody {
	for _, db := range sc.DynamicBodies {
		if db.Name == b.name {
			return db
		}
	}
	return scene.DynamicBody{Name: b.name}
}

// doorLeafPose is the leaf body's current pose: its rest pose carried along
// by the motion of its reference box since the body was built, so a swinging
// leaf's collider turns with it instead of only following its centroid.
func doorLeafPose(sc *scene.Scene, b *simBinding) *scene.Transform {
	if b.doorRefBox < 0 || b.doorRefBox >= len(sc.Boxes) {
		return bodyOriginForGroup(sc, bodyFromBinding(sc, b))
	}
	motion := sc.Boxes[b.doorRefBox].Xform.Compose(b.doorRefInv)
	return motion.Compose(b.rest)
}
