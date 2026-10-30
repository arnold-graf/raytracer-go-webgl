package joltphys

import (
	"math"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// Impact is a dynamic body hitting something hard enough to be heard.
type Impact struct {
	Pos vec.V
	// Speed is how much the body's surface velocity changed in one tick (m/s),
	// over and above what gravity alone would have done.
	Speed float64
	Mass  float64
	Glass bool
}

// The binding wrapper has no contact listener, so impacts are read off each
// body's motion instead: a contact is the only thing that changes a body's
// velocity by more than gravity does within a single tick.
const (
	// impactMinSpeed is the smallest velocity change heard. Sliding friction
	// and the player's walk push stay well below it.
	impactMinSpeed = 0.8
	// impactQuietTicks keeps a bouncing or rattling body from retriggering on
	// every tick of one hit.
	impactQuietTicks = 5
	// impactSettleTicks ignores the scene settling onto its supports right
	// after the world is built.
	impactSettleTicks = 30
	// maxPendingImpacts bounds the queue when nobody drains it (tools).
	maxPendingImpacts = 64
)

// joltGravity is the PhysicsSystem's default gravity (m/s²).
var joltGravity = vec.V{Y: -9.81}

// bodyMotion is what the last ticks saw of a dynamic body. samples counts how
// many poses back it can see: one gives a position, two a velocity.
type bodyMotion struct {
	samples int
	pos     vec.V
	rot     jolt.Quat
	vel     vec.V
	ang     vec.V
	quiet   int
}

// atRest records a sleeping body: it has not moved, so its velocity is zero.
func (m *bodyMotion) atRest() {
	if m.samples > 0 {
		m.samples = 2
	}
	m.vel, m.ang = vec.V{}, vec.V{}
}

// trackMotion folds this tick's pose into b's motion and queues an Impact when
// the body's velocity jumped.
func (w *World) trackMotion(b *simBinding, jp jolt.Vec3, rot jolt.Quat) {
	m := &b.motion
	pos := vec.New(float64(jp.X), float64(jp.Y), float64(jp.Z))
	if m.samples == 0 {
		*m = bodyMotion{samples: 1, pos: pos, rot: rot}
		return
	}
	vel := pos.Sub(m.pos).Scale(1 / physicsTick)
	ang := angularVelocity(m.rot, rot, physicsTick)
	if m.samples >= 2 {
		// A point on the rim feels the spin change as well, which is how a
		// bottle toppling over lands.
		dv := vel.Sub(m.vel.Add(joltGravity.Scale(physicsTick))).Len() + ang.Sub(m.ang).Len()*b.radius
		if m.quiet > 0 {
			m.quiet--
		} else if dv >= impactMinSpeed && w.ticks > impactSettleTicks && len(w.impacts) < maxPendingImpacts {
			w.impacts = append(w.impacts, Impact{Pos: pos, Speed: dv, Mass: b.mass, Glass: b.glass})
			m.quiet = impactQuietTicks
		}
	}
	m.samples, m.pos, m.rot, m.vel, m.ang = 2, pos, rot, vel, ang
}

// TakeImpacts returns the impacts since the last call and clears them.
func (w *World) TakeImpacts() []Impact {
	if w == nil {
		return nil
	}
	out := w.impacts
	w.impacts = nil
	return out
}

// angularVelocity is the rotation rate (rad/s, world axis) that turns q0 into
// q1 over dt.
func angularVelocity(q0, q1 jolt.Quat, dt float64) vec.V {
	ax, ay, az, aw := float64(q1.X), float64(q1.Y), float64(q1.Z), float64(q1.W)
	bx, by, bz, bw := -float64(q0.X), -float64(q0.Y), -float64(q0.Z), float64(q0.W)
	// d = q1 * conj(q0)
	dw := aw*bw - ax*bx - ay*by - az*bz
	dx := aw*bx + ax*bw + ay*bz - az*by
	dy := aw*by - ax*bz + ay*bw + az*bx
	dz := aw*bz + ax*by - ay*bx + az*bw
	if dw < 0 {
		dw, dx, dy, dz = -dw, -dx, -dy, -dz
	}
	s := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if s < 1e-12 {
		return vec.V{}
	}
	angle := 2 * math.Atan2(s, dw)
	return vec.New(dx, dy, dz).Scale(angle / (s * dt))
}

// spanIsGlass reports whether most of a body's primitives are glass, so a
// bottle with a cork still clinks.
func spanIsGlass(sc *scene.Scene, db scene.DynamicBody) bool {
	glass, total := 0, 0
	count := func(s scene.Surface) {
		total++
		if s.Mat == scene.MatGlass {
			glass++
		}
	}
	for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
		count(sc.Boxes[i].Surface)
	}
	for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
		count(sc.Cylinders[i].Surface)
	}
	for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
		count(sc.Spheres[i].Surface)
	}
	for i := db.Tori[0]; i < db.Tori[1]; i++ {
		count(sc.Tori[i].Surface)
	}
	return glass*2 > total
}
