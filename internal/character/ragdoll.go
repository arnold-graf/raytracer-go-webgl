package character

import (
	"fmt"
	"math"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/vec"
)

// Ragdoll tuning shared by every joint.
const (
	limbFriction       = 0.8
	limbLinearDamping  = 0.05
	limbAngularDamping = 0.6
	// minPartSeparation: parts closer than this in the reference pose (thigh
	// against thigh, upper arm against chest) never collide with each other.
	minPartSeparation = 0.02
	// placeholderRadius gives joints without colliders a body to hang on.
	placeholderRadius = 0.03
)

// Ragdoll is one character's Jolt ragdoll: a kinematic pelvis that follows
// the driver and dynamic limbs pulled to the clip pose by joint motors.
type Ragdoll struct {
	rd     *jolt.Ragdoll
	bodies []jolt.BodyTransform
}

// ragdollSettings builds (once) the Jolt settings for this rig.
func (r *Rig) ragdollSettings() (*jolt.RagdollSettings, error) {
	if r.anim.ragdoll != nil {
		return r.anim.ragdoll, nil
	}
	s := jolt.NewRagdollSettings(r.anim.skeleton)
	for i, j := range r.Joints {
		shape := jointCollider(j)
		ref := r.Reference[i]
		mt := jolt.MotionTypeDynamic
		if j.Parent < 0 {
			mt = jolt.MotionTypeKinematic
		}
		s.SetPart(i, jolt.RagdollPart{
			Shape: shape, Position: joltVec(ref.Pos), Rotation: joltQuat(ref.Rot),
			MotionType: mt, MassKg: float32(j.MassKg), Friction: limbFriction,
			LinearDamping: limbLinearDamping, AngularDamping: limbAngularDamping,
		})
		shape.Destroy() // the part holds its own reference
		if j.Parent >= 0 {
			s.SetSwingTwist(i, swingTwist(r, i))
		}
	}
	bind := make([]jolt.Mat44, len(r.Joints))
	for i, p := range r.Reference {
		bind[i] = poseMatrix(p)
	}
	if err := s.Finalize(bind, minPartSeparation); err != nil {
		s.Destroy()
		return nil, fmt.Errorf("rig %q: %w", r.Name, err)
	}
	r.anim.ragdoll = s
	return s, nil
}

// jointCollider combines a joint's colliding shapes in its frame.
func jointCollider(j Joint) *jolt.Shape {
	var parts []jolt.CompoundPart
	for _, s := range j.Shapes {
		if !s.Collide {
			continue
		}
		var base *jolt.Shape
		switch s.Kind {
		case ShapeLimb:
			half := math.Max(s.Length/2-s.Radius, 0.01)
			base = jolt.CreateCapsule(float32(half), float32(s.Radius))
		case ShapeBox:
			base = jolt.CreateBox(joltVec(s.Size.Scale(0.5)))
		case ShapeSphere:
			base = jolt.CreateSphere(float32(s.Radius))
		}
		if base != nil {
			parts = append(parts, jolt.CompoundPart{Shape: base, LocalPos: joltVec(s.Local.Pos), LocalRot: joltQuat(s.Local.Rot)})
		}
	}
	if len(parts) == 0 {
		return jolt.CreateSphere(placeholderRadius)
	}
	var out *jolt.Shape
	if len(parts) == 1 {
		out = jolt.CreateRotatedTranslated(parts[0].Shape, parts[0].LocalPos, parts[0].LocalRot)
	} else {
		out = jolt.CreateStaticCompound(parts)
	}
	for _, p := range parts {
		p.Shape.Destroy()
	}
	return out
}

// swingTwist places joint i's constraint in the reference pose. The twist
// axis runs along the bone; the bend range is centred by rotating the parent
// side of the constraint, which makes it asymmetric (knees, elbows).
func swingTwist(r *Rig, i int) jolt.SwingTwist {
	j := r.Joints[i]
	ref := r.Reference[i]
	twist := ref.Rot.Rotate(j.Axis)
	bend := j.Limits.BendAxis
	bend = bend.Sub(twist.Scale(bend.Dot(twist)))
	if bend.LenSq() < 1e-6 {
		bend = ref.Rot.Rotate(vec.New(1, 0, 0))
		bend = bend.Sub(twist.Scale(bend.Dot(twist)))
	}
	bend = bend.Normalize()
	plane := bend.Cross(twist).Normalize()

	lim := j.Limits
	deg := math.Pi / 180
	center := (lim.Bend[0] + lim.Bend[1]) / 2 * deg
	centerRot := vec.QuatAxisAngle(bend, center)
	return jolt.SwingTwist{
		Position:        joltVec(ref.Pos),
		TwistAxis:       joltVec(twist),
		PlaneAxis:       joltVec(plane),
		ParentTwistAxis: joltVec(centerRot.Rotate(twist)),
		ParentPlaneAxis: joltVec(centerRot.Rotate(plane)),
		PlaneHalfCone:   float32(math.Max((lim.Bend[1]-lim.Bend[0])/2, 0) * deg),
		NormalHalfCone:  float32(lim.Side * deg),
		TwistMin:        float32(lim.Twist[0] * deg),
		TwistMax:        float32(lim.Twist[1] * deg),
		Motor:           joltMotor(j.Motor),
	}
}

// NewRagdoll creates a ragdoll for d's character in ps, posed at d's current
// target. groupID must be unique among the world's ragdolls.
func NewRagdoll(d *Driver, ps *jolt.PhysicsSystem, groupID uint32) (*Ragdoll, error) {
	settings, err := d.rig.ragdollSettings()
	if err != nil {
		return nil, err
	}
	rd := ps.CreateRagdoll(settings, groupID, 0)
	if rd == nil {
		return nil, fmt.Errorf("jolt: out of bodies for ragdoll %q", d.rig.Name)
	}
	rd.SetPose(d.targetPose())
	rd.AddToPhysicsSystem(true)
	return &Ragdoll{rd: rd}, nil
}

// Destroy removes the ragdoll from its world and frees it.
func (r *Ragdoll) Destroy() {
	if r == nil || r.rd == nil {
		return
	}
	r.rd.RemoveFromPhysicsSystem()
	r.rd.Destroy()
	r.rd = nil
}

// Drive aims the next physics step at d's target pose: the pelvis moves
// kinematically to its target over dt and the motors chase the joint angles.
func (r *Ragdoll) Drive(d *Driver, dt float64) {
	root := d.World[0]
	r.rd.MoveKinematic(0, joltVec(root.Pos), joltQuat(root.Rot), float32(dt))
	r.rd.DriveToPoseUsingMotors(d.targetPose())
}

// Poses returns the simulated world pose of every joint.
func (r *Ragdoll) Poses(out []vec.Pose) []vec.Pose {
	r.bodies = r.rd.BodyTransforms(r.bodies)
	if cap(out) < len(r.bodies) {
		out = make([]vec.Pose, len(r.bodies))
	}
	out = out[:len(r.bodies)]
	for i, b := range r.bodies {
		out[i] = vec.Pose{
			Pos: vec.New(float64(b.Position.X), float64(b.Position.Y), float64(b.Position.Z)),
			Rot: vec.Quat{X: float64(b.Rotation.X), Y: float64(b.Rotation.Y), Z: float64(b.Rotation.Z), W: float64(b.Rotation.W)}.Normalize(),
		}
	}
	return out
}

// AddImpulse pushes one joint's body (kg m/s, world space).
func (r *Ragdoll) AddImpulse(joint int, impulse vec.V) {
	r.rd.AddImpulse(joint, joltVec(impulse))
}

func joltMotor(m MotorParams) jolt.Motor {
	return jolt.Motor{FrequencyHz: float32(m.Frequency), Damping: float32(m.Damping), MaxTorque: float32(m.MaxTorque)}
}

func joltVec(v vec.V) jolt.Vec3 {
	return jolt.Vec3{X: float32(v.X), Y: float32(v.Y), Z: float32(v.Z)}
}

func joltQuat(q vec.Quat) jolt.Quat {
	return jolt.Quat{X: float32(q.X), Y: float32(q.Y), Z: float32(q.Z), W: float32(q.W)}
}

// poseMatrix converts a pose to Jolt's column-major matrix layout.
func poseMatrix(p vec.Pose) jolt.Mat44 {
	m := p.Rot.Rows()
	return jolt.Mat44{
		float32(m[0]), float32(m[3]), float32(m[6]), 0,
		float32(m[1]), float32(m[4]), float32(m[7]), 0,
		float32(m[2]), float32(m[5]), float32(m[8]), 0,
		float32(p.Pos.X), float32(p.Pos.Y), float32(p.Pos.Z), 1,
	}
}
