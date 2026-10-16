package jolt

import (
	"math"
	"testing"
)

func quatAxisAngle(axis Vec3, angle float64) Quat {
	s := float32(math.Sin(angle / 2))
	return Quat{X: axis.X * s, Y: axis.Y * s, Z: axis.Z * s, W: float32(math.Cos(angle / 2))}
}

func TestSkeletalAnimationSamplesInterpolatedKeys(t *testing.T) {
	if err := Init(); err != nil {
		t.Fatal(err)
	}
	sk := NewSkeleton()
	defer sk.Destroy()
	root := sk.AddJoint("root", -1)
	sk.AddJoint("child", root)

	anim := NewSkeletalAnimation()
	defer anim.Destroy()
	id := Quat{W: 1}
	if err := anim.AddJointTrack("child", []float32{0, 1}, []JointState{
		{Translation: Vec3{Y: 1}, Rotation: id},
		{Translation: Vec3{Y: 3}, Rotation: quatAxisAngle(Vec3{X: 1}, math.Pi/2)},
	}); err != nil {
		t.Fatal(err)
	}
	if d := anim.Duration(); d != 1 {
		t.Fatalf("duration = %v, want 1", d)
	}
	pose := NewSkeletonPose(sk)
	defer pose.Destroy()
	anim.Sample(0.5, pose)
	states := pose.JointStates(nil)
	if got := states[1].Translation.Y; math.Abs(float64(got-2)) > 1e-4 {
		t.Fatalf("child y at t=0.5 = %v, want 2", got)
	}
	pose.CalculateJointMatrices()
	m := pose.JointMatrices(nil)
	if got := m[1].Translation().Y; math.Abs(float64(got-2)) > 1e-4 {
		t.Fatalf("child matrix y = %v, want 2", got)
	}
}

// A two-body ragdoll with a kinematic root: the motor must swing the hanging
// child to the animated 90 degree target.
func TestRagdollMotorTracksTarget(t *testing.T) {
	if err := Init(); err != nil {
		t.Fatal(err)
	}
	ps := NewPhysicsSystem()
	defer ps.Destroy()

	sk := NewSkeleton()
	defer sk.Destroy()
	root := sk.AddJoint("root", -1)
	sk.AddJoint("arm", root)

	box := CreateBox(Vec3{X: 0.1, Y: 0.1, Z: 0.1})
	defer box.Destroy()
	// Arm hangs down from its joint: shape centred 0.25 m below the joint.
	armShape := CreateCapsule(0.2, 0.05)
	defer armShape.Destroy()
	arm := CreateRotatedTranslated(armShape, Vec3{Y: -0.25}, Quat{W: 1})
	defer arm.Destroy()

	id := Quat{W: 1}
	settings := NewRagdollSettings(sk)
	defer settings.Destroy()
	settings.SetPart(0, RagdollPart{Shape: box, Position: Vec3{Y: 2}, Rotation: id, MotionType: MotionTypeKinematic, Friction: 0.5})
	settings.SetPart(1, RagdollPart{Shape: arm, Position: Vec3{Y: 2}, Rotation: id, MotionType: MotionTypeDynamic, Friction: 0.5, AngularDamping: 0.5})
	settings.SetSwingTwist(1, SwingTwist{
		Position: Vec3{Y: 2}, TwistAxis: Vec3{Y: -1}, PlaneAxis: Vec3{Z: 1},
		NormalHalfCone: math.Pi / 2, PlaneHalfCone: math.Pi / 2,
		TwistMin: -0.5, TwistMax: 0.5,
		Motor: Motor{FrequencyHz: 10, Damping: 1},
	})
	if err := settings.Finalize(nil, 0); err != nil {
		t.Fatal(err)
	}
	rd := ps.CreateRagdoll(settings, 1, 0)
	if rd == nil {
		t.Fatal("CreateRagdoll returned nil")
	}
	defer rd.Destroy()
	rd.AddToPhysicsSystem(true)
	defer rd.RemoveFromPhysicsSystem()

	pose := NewSkeletonPose(sk)
	defer pose.Destroy()
	target := quatAxisAngle(Vec3{X: 1}, math.Pi/2)
	pose.SetJointStates([]JointState{{Rotation: id}, {Rotation: target}})
	pose.SetRootOffset(Vec3{Y: 2})
	pose.CalculateJointMatrices()

	for i := 0; i < 120; i++ {
		rd.MoveKinematic(0, Vec3{Y: 2}, id, 1.0/60)
		rd.DriveToPoseUsingMotors(pose)
		ps.Update(1.0 / 60)
	}
	bodies := rd.BodyTransforms(nil)
	if got := bodies[0].Position.Y; math.Abs(float64(got-2)) > 1e-3 {
		t.Fatalf("kinematic root drifted to y=%v", got)
	}
	q := bodies[1].Rotation
	dot := math.Abs(float64(q.X*target.X + q.Y*target.Y + q.Z*target.Z + q.W*target.W))
	if angle := 2 * math.Acos(math.Min(1, dot)); angle > 0.1 {
		t.Fatalf("arm is %.1f deg from motor target", angle*180/math.Pi)
	}

	// Motors off: gravity swings the arm back down.
	rd.SetMotorsOff()
	for i := 0; i < 240; i++ {
		rd.MoveKinematic(0, Vec3{Y: 2}, id, 1.0/60)
		ps.Update(1.0 / 60)
	}
	q = rd.BodyTransforms(bodies)[1].Rotation
	dot = math.Abs(float64(q.W))
	if angle := 2 * math.Acos(math.Min(1, dot)); angle > 0.6 {
		t.Fatalf("limp arm still %.1f deg from hanging", angle*180/math.Pi)
	}
}
