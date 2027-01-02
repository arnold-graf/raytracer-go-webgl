package joltphys

import (
	"math"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func (w *World) buildDynamicFromScene(sc *scene.Scene) {
	if sc == nil {
		return
	}
	for _, g := range sc.PhysicsGroups {
		if !g.Body.Attached(sc) {
			continue
		}
		mode := g.Spec.Mode
		if mode == scene.PhysicsDynamic {
			mode = scene.PhysicsCompound
		}
		switch mode {
		case scene.PhysicsCompound:
			w.spawnDynamicGroup(sc, g)
		case scene.PhysicsKinematic:
			w.spawnKinematicGroup(sc, g)
		}
	}
}

func (w *World) spawnDynamicGroup(sc *scene.Scene, g scene.PhysicsGroup) {
	origin := bodyOriginForGroup(sc, g.Body)
	parts, childShapes := compoundPartsForBody(sc, g.Body, origin)
	if len(parts) == 0 {
		return
	}
	compound := jolt.CreateStaticCompound(parts)
	w.addShape(compound)
	pos, rot := joltPoseFromTransform(origin)
	mass := estimateMassKg(sc, g.Body, g.Spec.MassKg)
	body := w.bi.CreateBodyEx(compound, pos, rot, jolt.MotionTypeDynamic, false,
		float32(mass), float32(g.Spec.Friction), float32(g.Spec.Restitution), g.Spec.Sleep)
	if !body.Valid() {
		return
	}
	w.bodies = append(w.bodies, ownedBody{body: body})
	b := w.newBinding(g.Name, g.Body, body, origin, sc, false)
	b.span, b.shape, b.spec, b.mass = g.Body, compound, g.Spec, mass
	b.glass, b.radius = spanIsGlass(sc, g.Body), spanRadius(sc, g.Body, origin.Translation())
	w.bindings.bindings = append(w.bindings.bindings, b)
	for _, s := range childShapes {
		w.shapes = append(w.shapes, ownedShape{shape: s})
	}
	w.bi.ActivateBody(body)
}

func (w *World) spawnKinematicGroup(sc *scene.Scene, g scene.PhysicsGroup) {
	origin := bodyOriginForGroup(sc, g.Body)
	parts, childShapes := compoundPartsForBody(sc, g.Body, origin)
	if len(parts) == 0 {
		return
	}
	compound := jolt.CreateStaticCompound(parts)
	w.addShape(compound)
	pos, rot := joltPoseFromTransform(origin)
	body := w.bi.CreateBodyEx(compound, pos, rot, jolt.MotionTypeKinematic, false,
		0, float32(g.Spec.Friction), float32(g.Spec.Restitution), false)
	if !body.Valid() {
		return
	}
	w.bodies = append(w.bodies, ownedBody{body: body})
	w.bindings.bindings = append(w.bindings.bindings, w.newBinding(g.Name, g.Body, body, origin, sc, true))
	for _, s := range childShapes {
		w.shapes = append(w.shapes, ownedShape{shape: s})
	}
	w.bi.ActivateBody(body)
}

func (w *World) newBinding(name string, db scene.DynamicBody, body *jolt.BodyID, rest *scene.Transform, sc *scene.Scene, kinematic bool) simBinding {
	restInv := rest.Inverse()
	var prims []primBinding
	for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
		prims = append(prims, primBinding{
			kind:  0,
			index: i,
			rel:   restInv.Compose(copyTransform(sc.Boxes[i].Xform)),
		})
	}
	for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
		prims = append(prims, primBinding{
			kind:  1,
			index: i,
			rel:   restInv.Compose(copyTransform(sc.Spheres[i].Xform)),
		})
	}
	for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
		prims = append(prims, primBinding{
			kind:  2,
			index: i,
			rel:   restInv.Compose(copyTransform(sc.Cylinders[i].Xform)),
		})
	}
	for i := db.Tori[0]; i < db.Tori[1]; i++ {
		prims = append(prims, primBinding{
			kind:  4,
			index: i,
			rel:   restInv.Compose(copyTransform(sc.Tori[i].Xform)),
		})
	}
	for i := db.Lights[0]; i < db.Lights[1]; i++ {
		prims = append(prims, lightPrimBinding(restInv, sc.Lights[i], i))
	}
	return simBinding{
		body:      body,
		name:      name,
		rest:      copyTransform(rest),
		prims:     prims,
		kinematic: kinematic,
	}
}

func copyTransform(x *scene.Transform) *scene.Transform {
	if x == nil {
		return nil
	}
	cpy := *x
	return &cpy
}

func lightPrimBinding(restInv *scene.Transform, l scene.Light, index int) primBinding {
	rel := restInv.Compose(scene.Translation(l.Pos))
	var localDir vec.V
	if l.IsSpot() {
		localDir = restInv.RotateDir(l.Dir)
	}
	return primBinding{kind: 3, index: index, rel: rel, dir: localDir}
}

func bodyOriginForGroup(sc *scene.Scene, db scene.DynamicBody) *scene.Transform {
	var sum vec.V
	n := 0
	for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
		mn, mx := sc.Boxes[i].WorldBounds()
		sum = sum.Add(vec.New((mn.X+mx.X)*0.5, (mn.Y+mx.Y)*0.5, (mn.Z+mx.Z)*0.5))
		n++
	}
	for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
		c := sc.Spheres[i].Center
		if sc.Spheres[i].Xform != nil {
			c = sc.Spheres[i].Xform.ToWorld(c)
		}
		sum = sum.Add(c)
		n++
	}
	for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
		c := vec.New(sc.Cylinders[i].CX, (sc.Cylinders[i].YMin+sc.Cylinders[i].YMax)*0.5, sc.Cylinders[i].CZ)
		if sc.Cylinders[i].Xform != nil {
			c = sc.Cylinders[i].Xform.ToWorld(c)
		}
		sum = sum.Add(c)
		n++
	}
	for i := db.Tori[0]; i < db.Tori[1]; i++ {
		c := sc.Tori[i].Center
		if sc.Tori[i].Xform != nil {
			c = sc.Tori[i].Xform.ToWorld(c)
		}
		sum = sum.Add(c)
		n++
	}
	if n == 0 {
		return scene.NewRigidTransform(0, 0, 0, vec.V{})
	}
	return scene.NewRigidTransform(0, 0, 0, sum.Scale(1/float64(n)))
}

func compoundPartsForBody(sc *scene.Scene, db scene.DynamicBody, origin *scene.Transform) ([]jolt.CompoundPart, []*jolt.Shape) {
	inv := origin.Inverse()
	var parts []jolt.CompoundPart
	var shapes []*jolt.Shape
	for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
		p, s := boxCompoundPart(sc.Boxes[i], inv, false)
		if p.Shape != nil {
			parts = append(parts, p)
			shapes = append(shapes, s)
		}
	}
	for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
		p, s := sphereCompoundPart(sc.Spheres[i], inv)
		if p.Shape != nil {
			parts = append(parts, p)
			shapes = append(shapes, s)
		}
	}
	for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
		p, s := cylinderCompoundPart(sc.Cylinders[i], inv, false)
		if p.Shape != nil {
			parts = append(parts, p)
			shapes = append(shapes, s)
		}
	}
	for i := db.Tori[0]; i < db.Tori[1]; i++ {
		ps, ss := torusCompoundParts(sc.Tori[i], inv)
		parts = append(parts, ps...)
		shapes = append(shapes, ss...)
	}
	return parts, shapes
}

// boxCompoundPart builds the collider for b. A box thinner than the minimum
// collider grows away from the face that matters: below its top for static
// geometry, since that top is a floor that is walked on and that props are
// authored to stand on, and above its bottom for parts of a dynamic body,
// which stand on that bottom.
func boxCompoundPart(b scene.Box, bodyInv *scene.Transform, static bool) (jolt.CompoundPart, *jolt.Shape) {
	if !b.Collides() {
		return jolt.CompoundPart{}, nil
	}
	hx, hy, hz, localCenter := boxHalfExtents(b)
	collHy := inflateHalfY(hy)
	if hx <= 0 || collHy <= 0 || hz <= 0 {
		return jolt.CompoundPart{}, nil
	}
	if hy < minColliderHalfY {
		if static {
			localCenter.Y = b.Max.Y - float64(collHy)
		} else {
			localCenter.Y = b.Min.Y + float64(collHy)
		}
	}
	var shape *jolt.Shape
	if b.Chip.Depth > 0 { // rolls on its own corners
		var pts []jolt.Vec3
		for _, p := range b.ChipPoints() {
			pts = append(pts, jolt.Vec3{X: float32(p.X), Y: float32(p.Y), Z: float32(p.Z)})
		}
		shape = jolt.CreateConvexHull(pts)
	} else {
		shape = jolt.CreateBox(jolt.Vec3{X: hx, Y: collHy, Z: hz})
	}
	if shape == nil {
		return jolt.CompoundPart{}, nil
	}
	pose := scene.Translation(localCenter)
	if b.Xform != nil {
		pose = b.Xform.Compose(pose)
	}
	rel := bodyInv.Compose(pose)
	pos, rot := joltPoseFromTransform(rel)
	return jolt.CompoundPart{Shape: shape, LocalPos: pos, LocalRot: rot}, shape
}

func sphereCompoundPart(sp scene.Sphere, bodyInv *scene.Transform) (jolt.CompoundPart, *jolt.Shape) {
	if !sp.Collides() || sp.Radius <= 0 {
		return jolt.CompoundPart{}, nil
	}
	r := float32(sp.Radius)
	shape := jolt.CreateSphere(r)
	pose := scene.Translation(sp.Center)
	if sp.Xform != nil {
		pose = sp.Xform.Compose(pose)
	}
	rel := bodyInv.Compose(pose)
	pos, rot := joltPoseFromTransform(rel)
	return jolt.CompoundPart{Shape: shape, LocalPos: pos, LocalRot: rot}, shape
}

// cylinderCompoundPart builds the collider for c. A cylinder at least as
// tall as it is wide is a capsule; a squat one (a disc, a rug, a table top,
// a plinth) is a convex hull of its real outline, since a capsule of its
// radius would be a ball as tall as the disc is wide. A squat cylinder
// thinner than the minimum collider grows like a thin box: below its top
// for static geometry, above its bottom for parts of a dynamic body.
func cylinderCompoundPart(c scene.Cylinder, bodyInv *scene.Transform, static bool) (jolt.CompoundPart, *jolt.Shape) {
	if !c.Collides() {
		return jolt.CompoundPart{}, nil
	}
	h := c.YMax - c.YMin
	if h <= 0 {
		return jolt.CompoundPart{}, nil
	}
	r := float32(c.MaxRadius())
	if r <= 0 {
		return jolt.CompoundPart{}, nil
	}
	var shape *jolt.Shape
	if halfH := float32(h*0.5) - r; halfH >= 0 {
		shape = jolt.CreateCapsule(halfH, r)
	} else {
		top, bottom := float32(h*0.5), float32(-h*0.5)
		if h*0.5 < float64(minColliderHalfY) {
			if static {
				bottom = top - 2*minColliderHalfY
			} else {
				top = bottom + 2*minColliderHalfY
			}
		}
		shape = jolt.CreateConvexHull(discHullPoints(r, bottom, top, squatCylinderSegments))
	}
	if shape == nil {
		return jolt.CompoundPart{}, nil
	}
	localCenter := vec.New(c.CX, (c.YMin+c.YMax)*0.5, c.CZ)
	pose := scene.Translation(localCenter)
	if c.Xform != nil {
		pose = c.Xform.Compose(pose)
	}
	rel := bodyInv.Compose(pose)
	pos, rot := joltPoseFromTransform(rel)
	return jolt.CompoundPart{Shape: shape, LocalPos: pos, LocalRot: rot}, shape
}

// torusCompoundParts builds the collider for t: a ring of capsules, one per
// chord of a polygon round the tube's centre line, each as thick as the tube.
// A ring this way can be stepped through and hooked, which a hull cannot.
func torusCompoundParts(t scene.Torus, bodyInv *scene.Transform) ([]jolt.CompoundPart, []*jolt.Shape) {
	if !t.Collides() || t.R <= 0 || t.Rm <= 0 {
		return nil, nil
	}
	halfChord := float32(t.R * math.Sin(math.Pi/torusColliderSegments))
	var parts []jolt.CompoundPart
	var shapes []*jolt.Shape
	for k := 0; k < torusColliderSegments; k++ {
		shape := jolt.CreateCapsule(halfChord, float32(t.Rm))
		if shape == nil {
			continue
		}
		// The chord at +Z, its capsule axis turned from Y onto X (the
		// tangent there), then swung round the torus axis into place.
		deg := float64(k) * 360 / torusColliderSegments
		if mx, mz, c := t.ArcMid(); c > -1 {
			if s, co := math.Sincos(deg * math.Pi / 180); s*mx+co*mz < c {
				continue // outside a partial ring
			}
		}
		pose := scene.NewRigidTransform(0, deg, 0, t.Center).
			Compose(scene.NewRigidTransform(0, 0, 90, vec.New(0, 0, t.R*math.Cos(math.Pi/torusColliderSegments))))
		if t.Xform != nil {
			pose = t.Xform.Compose(pose)
		}
		pos, rot := joltPoseFromTransform(bodyInv.Compose(pose))
		parts = append(parts, jolt.CompoundPart{Shape: shape, LocalPos: pos, LocalRot: rot})
		shapes = append(shapes, shape)
	}
	return parts, shapes
}

// torusColliderSegments is how many capsules ring a torus collider: enough
// that the polygon's corners stay inside a tube of the usual thickness.
const torusColliderSegments = 12

// squatCylinderSegments is the hull outline of a squat cylinder: fine enough
// that walking round a rug or a round table doesn't catch on corners.
const squatCylinderSegments = 16

// discHullPoints is a prism of the given radius between bottom and top, round
// the local Y axis, as convex hull input.
func discHullPoints(r, bottom, top float32, segments int) []jolt.Vec3 {
	out := make([]jolt.Vec3, 0, segments*2)
	for i := 0; i < segments; i++ {
		a := 2 * math.Pi * float64(i) / float64(segments)
		x, z := r*float32(math.Cos(a)), r*float32(math.Sin(a))
		out = append(out, jolt.Vec3{X: x, Y: bottom, Z: z}, jolt.Vec3{X: x, Y: top, Z: z})
	}
	return out
}

func estimateMassKg(sc *scene.Scene, db scene.DynamicBody, authored float64) float64 {
	if authored > 0 {
		return authored
	}
	vol := primitiveVolume(sc, db)
	if vol <= 0 {
		return 1.0
	}
	return vol * scene.DefaultPropDensity
}

func primitiveVolume(sc *scene.Scene, db scene.DynamicBody) float64 {
	var v float64
	for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
		b := sc.Boxes[i]
		v += (b.Max.X - b.Min.X) * (b.Max.Y - b.Min.Y) * (b.Max.Z - b.Min.Z)
	}
	for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
		r := sc.Spheres[i].Radius
		v += 4 / 3 * math.Pi * r * r * r
	}
	for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
		c := sc.Cylinders[i]
		r := c.MaxRadius()
		h := c.YMax - c.YMin
		v += math.Pi * r * r * h
	}
	for i := db.Tori[0]; i < db.Tori[1]; i++ {
		t := sc.Tori[i]
		v += 2 * math.Pi * math.Pi * t.R * t.Rm * t.Rm
	}
	return v
}
