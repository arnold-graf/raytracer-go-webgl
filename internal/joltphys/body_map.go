package joltphys

import (
	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

type primBinding struct {
	kind  uint8 // 0 box, 1 sphere, 2 cylinder, 3 light, 4 torus
	index int
	rel   *scene.Transform // primitive pose relative to body rest pose
	dir   vec.V            // body-local emission axis for spot lights (kind 3)
}

type simBinding struct {
	body   *jolt.BodyID
	name   string
	rest   *scene.Transform
	prims  []primBinding
	isDoor bool
	// Door leaves only: the box whose motion the leaf body follows, and the
	// inverse of its transform when the body was built.
	doorRefBox int
	doorRefInv *scene.Transform
	kinematic  bool

	// Dynamic groups only: what spawned the body, so a carried one (body nil
	// while held) can be put back into the world when it is thrown.
	span  scene.DynamicBody
	shape *jolt.Shape
	spec  scene.PhysicsSpec
	mass  float64

	// Dynamic groups only, for impact sounds: whether the body is glass, the
	// reach of its primitives from its origin, and its recent motion.
	glass  bool
	radius float64
	motion bodyMotion
}

type bodyMap struct {
	bindings []simBinding
}

func (m *bodyMap) find(name string) *simBinding {
	for i := range m.bindings {
		if m.bindings[i].name == name {
			return &m.bindings[i]
		}
	}
	return nil
}
