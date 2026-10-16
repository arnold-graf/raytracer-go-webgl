package jolt

// #include <stdlib.h>
// #include "wrapper/ragdoll.h"
import "C"

import (
	"errors"
	"unsafe"
)

// JointState is a joint's transform relative to its parent joint.
type JointState struct {
	Translation Vec3
	Rotation    Quat
}

// BodyTransform is a rigid body's world position and rotation.
type BodyTransform struct {
	Position Vec3
	Rotation Quat
}

// Mat44 is a column-major 4x4 matrix (Jolt's layout): M[c*4+r].
type Mat44 [16]float32

// Translation returns the matrix's translation column.
func (m *Mat44) Translation() Vec3 { return Vec3{X: m[12], Y: m[13], Z: m[14]} }

// Skeleton is a joint hierarchy (JPH::Skeleton).
type Skeleton struct {
	handle C.JoltSkeleton
}

// NewSkeleton returns an empty skeleton.
func NewSkeleton() *Skeleton {
	return &Skeleton{handle: C.JoltCreateSkeleton()}
}

// Destroy releases the skeleton (objects created from it keep their own reference).
func (s *Skeleton) Destroy() {
	if s != nil && s.handle != nil {
		C.JoltDestroySkeleton(s.handle)
		s.handle = nil
	}
}

// AddJoint appends a joint; parent is a previously added joint index or -1.
func (s *Skeleton) AddJoint(name string, parent int) int {
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	return int(C.JoltSkeletonAddJoint(s.handle, cs, C.int(parent)))
}

// JointCount returns the number of joints.
func (s *Skeleton) JointCount() int { return int(C.JoltSkeletonGetJointCount(s.handle)) }

// JointIndex returns the index of the named joint, or -1.
func (s *Skeleton) JointIndex(name string) int {
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	return int(C.JoltSkeletonGetJointIndex(s.handle, cs))
}

// ParentIndex returns a joint's parent index, or -1 for a root.
func (s *Skeleton) ParentIndex(joint int) int {
	return int(C.JoltSkeletonGetParentIndex(s.handle, C.int(joint)))
}

// SkeletalAnimation holds keyframe tracks per joint name (JPH::SkeletalAnimation).
type SkeletalAnimation struct {
	handle C.JoltSkeletalAnimation
}

// NewSkeletalAnimation returns an empty, looping animation.
func NewSkeletalAnimation() *SkeletalAnimation {
	return &SkeletalAnimation{handle: C.JoltCreateSkeletalAnimation()}
}

// Destroy releases the animation.
func (a *SkeletalAnimation) Destroy() {
	if a != nil && a.handle != nil {
		C.JoltDestroySkeletalAnimation(a.handle)
		a.handle = nil
	}
}

// AddJointTrack adds a keyframe track for a joint; times must be ascending.
func (a *SkeletalAnimation) AddJointTrack(joint string, times []float32, states []JointState) error {
	if len(times) != len(states) {
		return errors.New("jolt: keyframe times and states differ in length")
	}
	if len(times) == 0 {
		return nil
	}
	packed := make([]float32, 7*len(states))
	for i, s := range states {
		packJointState(packed[7*i:], s)
	}
	cs := C.CString(joint)
	defer C.free(unsafe.Pointer(cs))
	C.JoltSkeletalAnimationAddJoint(a.handle, cs,
		(*C.float)(unsafe.Pointer(&times[0])), (*C.float)(unsafe.Pointer(&packed[0])), C.int(len(times)))
	return nil
}

// SetLooping sets whether sampling past the end wraps around.
func (a *SkeletalAnimation) SetLooping(loop bool) {
	C.JoltSkeletalAnimationSetLooping(a.handle, C.int(boolToInt(loop)))
}

// Duration returns the animation length in seconds.
func (a *SkeletalAnimation) Duration() float32 {
	return float32(C.JoltSkeletalAnimationGetDuration(a.handle))
}

// Sample writes the interpolated local joint states at time t into pose.
func (a *SkeletalAnimation) Sample(t float32, pose *SkeletonPose) {
	C.JoltSkeletalAnimationSample(a.handle, C.float(t), pose.handle)
}

// SkeletonPose is a pose instance of a skeleton (JPH::SkeletonPose).
type SkeletonPose struct {
	handle C.JoltSkeletonPose
	n      int
	buf    []float32
}

// NewSkeletonPose creates a pose for skeleton in its identity state.
func NewSkeletonPose(s *Skeleton) *SkeletonPose {
	return &SkeletonPose{handle: C.JoltCreateSkeletonPose(s.handle), n: s.JointCount()}
}

// Destroy frees the pose.
func (p *SkeletonPose) Destroy() {
	if p != nil && p.handle != nil {
		C.JoltDestroySkeletonPose(p.handle)
		p.handle = nil
	}
}

// JointCount returns the number of joints in the pose.
func (p *SkeletonPose) JointCount() int { return p.n }

// SetRootOffset sets the world offset applied to the root joint.
func (p *SkeletonPose) SetRootOffset(v Vec3) {
	C.JoltSkeletonPoseSetRootOffset(p.handle, C.float(v.X), C.float(v.Y), C.float(v.Z))
}

// JointStates reads all local joint states into out (resized to JointCount).
func (p *SkeletonPose) JointStates(out []JointState) []JointState {
	if p.n == 0 {
		return out[:0]
	}
	buf := p.scratch(7 * p.n)
	C.JoltSkeletonPoseGetJointStates(p.handle, (*C.float)(unsafe.Pointer(&buf[0])))
	out = resize(out, p.n)
	for i := range out {
		out[i] = unpackJointState(buf[7*i:])
	}
	return out
}

// SetJointStates overwrites all local joint states (len must be JointCount).
func (p *SkeletonPose) SetJointStates(states []JointState) {
	if p.n == 0 || len(states) < p.n {
		return
	}
	buf := p.scratch(7 * p.n)
	for i := 0; i < p.n; i++ {
		packJointState(buf[7*i:], states[i])
	}
	C.JoltSkeletonPoseSetJointStates(p.handle, (*C.float)(unsafe.Pointer(&buf[0])))
}

// CalculateJointMatrices converts local joint states into model-space matrices.
func (p *SkeletonPose) CalculateJointMatrices() {
	C.JoltSkeletonPoseCalculateJointMatrices(p.handle)
}

// JointMatrices reads model-space joint matrices (relative to the root offset).
func (p *SkeletonPose) JointMatrices(out []Mat44) []Mat44 {
	out = resize(out, p.n)
	if p.n > 0 {
		C.JoltSkeletonPoseGetJointMatrices(p.handle, (*C.float)(unsafe.Pointer(&out[0][0])))
	}
	return out
}

func (p *SkeletonPose) scratch(n int) []float32 {
	if cap(p.buf) < n {
		p.buf = make([]float32, n)
	}
	return p.buf[:n]
}

// RagdollPart describes one body of a ragdoll, in bind pose world space.
type RagdollPart struct {
	// Shape is expressed in the joint frame (body frame == joint frame).
	Shape          *Shape
	Position       Vec3
	Rotation       Quat
	MotionType     MotionType
	MassKg         float32 // <= 0 uses the shape's density
	Friction       float32
	LinearDamping  float32
	AngularDamping float32
}

// SwingTwist describes the constraint from a part to its parent, in bind pose
// world space. Angles are in radians. TwistAxis/PlaneAxis are the child's
// frame; ParentTwistAxis/ParentPlaneAxis (zero = same as the child's) let the
// limit range be centred away from the bind pose.
type SwingTwist struct {
	Position          Vec3
	TwistAxis         Vec3
	PlaneAxis         Vec3
	ParentTwistAxis   Vec3
	ParentPlaneAxis   Vec3
	NormalHalfCone    float32
	PlaneHalfCone     float32
	TwistMin          float32
	TwistMax          float32
	MaxFrictionTorque float32
	Motor             Motor
}

// Motor is a position-motor spring.
type Motor struct {
	FrequencyHz float32
	Damping     float32
	MaxTorque   float32 // <= 0 is unlimited
}

// RagdollSettings is the shared structure of a ragdoll type (JPH::RagdollSettings).
type RagdollSettings struct {
	handle C.JoltRagdollSettings
}

// NewRagdollSettings creates settings with one empty part per skeleton joint.
func NewRagdollSettings(s *Skeleton) *RagdollSettings {
	return &RagdollSettings{handle: C.JoltCreateRagdollSettings(s.handle)}
}

// Destroy releases the settings (live ragdolls keep their own reference).
func (r *RagdollSettings) Destroy() {
	if r != nil && r.handle != nil {
		C.JoltDestroyRagdollSettings(r.handle)
		r.handle = nil
	}
}

// SetPart configures the body for a joint.
func (r *RagdollSettings) SetPart(i int, p RagdollPart) {
	C.JoltRagdollSettingsSetPart(r.handle, C.int(i), p.Shape.handle,
		C.float(p.Position.X), C.float(p.Position.Y), C.float(p.Position.Z),
		C.float(p.Rotation.X), C.float(p.Rotation.Y), C.float(p.Rotation.Z), C.float(p.Rotation.W),
		C.int(p.MotionType), C.float(p.MassKg), C.float(p.Friction),
		C.float(p.LinearDamping), C.float(p.AngularDamping))
}

// SetSwingTwist connects part i to its parent with a motorised swing-twist constraint.
func (r *RagdollSettings) SetSwingTwist(i int, c SwingTwist) {
	t1, p1 := c.ParentTwistAxis, c.ParentPlaneAxis
	if t1 == (Vec3{}) || p1 == (Vec3{}) {
		t1, p1 = c.TwistAxis, c.PlaneAxis
	}
	C.JoltRagdollSettingsSetSwingTwist(r.handle, C.int(i),
		C.float(c.Position.X), C.float(c.Position.Y), C.float(c.Position.Z),
		C.float(t1.X), C.float(t1.Y), C.float(t1.Z),
		C.float(p1.X), C.float(p1.Y), C.float(p1.Z),
		C.float(c.TwistAxis.X), C.float(c.TwistAxis.Y), C.float(c.TwistAxis.Z),
		C.float(c.PlaneAxis.X), C.float(c.PlaneAxis.Y), C.float(c.PlaneAxis.Z),
		C.float(c.NormalHalfCone), C.float(c.PlaneHalfCone),
		C.float(c.TwistMin), C.float(c.TwistMax),
		C.float(c.MaxFrictionTorque),
		C.float(c.Motor.FrequencyHz), C.float(c.Motor.Damping), C.float(c.Motor.MaxTorque))
}

// Finalize stabilizes masses and builds collision filters and body/constraint
// maps. bind (optional) are the bind pose joint matrices: parts closer than
// minSeparation in that pose stop colliding with each other.
func (r *RagdollSettings) Finalize(bind []Mat44, minSeparation float32) error {
	var ptr *C.float
	if len(bind) > 0 {
		ptr = (*C.float)(unsafe.Pointer(&bind[0][0]))
	}
	if C.JoltRagdollSettingsFinalize(r.handle, ptr, C.float(minSeparation)) == 0 {
		return errors.New("jolt: ragdoll stabilization failed")
	}
	return nil
}

// Ragdoll is a live ragdoll instance in a physics system (JPH::Ragdoll).
type Ragdoll struct {
	handle C.JoltRagdoll
	n      int
	buf    []float32
}

// CreateRagdoll instantiates settings in ps. groupID must be unique per ragdoll.
func (ps *PhysicsSystem) CreateRagdoll(settings *RagdollSettings, groupID uint32, userData uint64) *Ragdoll {
	h := C.JoltCreateRagdoll(settings.handle, ps.handle, C.uint(groupID), C.ulonglong(userData))
	if h == nil {
		return nil
	}
	r := &Ragdoll{handle: h}
	r.n = int(C.JoltRagdollGetBodyCount(h))
	return r
}

// Destroy frees the ragdoll; remove it from the physics system first.
func (r *Ragdoll) Destroy() {
	if r != nil && r.handle != nil {
		C.JoltDestroyRagdoll(r.handle)
		r.handle = nil
	}
}

// BodyCount returns the number of bodies (== skeleton joints).
func (r *Ragdoll) BodyCount() int { return r.n }

// AddToPhysicsSystem inserts bodies and constraints into the world.
func (r *Ragdoll) AddToPhysicsSystem(activate bool) {
	C.JoltRagdollAddToPhysicsSystem(r.handle, C.int(boolToInt(activate)))
}

// RemoveFromPhysicsSystem takes bodies and constraints out of the world.
func (r *Ragdoll) RemoveFromPhysicsSystem() { C.JoltRagdollRemoveFromPhysicsSystem(r.handle) }

// Activate wakes every body.
func (r *Ragdoll) Activate() { C.JoltRagdollActivate(r.handle) }

// IsActive reports whether any body is awake.
func (r *Ragdoll) IsActive() bool { return C.JoltRagdollIsActive(r.handle) != 0 }

// SetPose teleports all bodies to pose (joint matrices must be calculated).
func (r *Ragdoll) SetPose(pose *SkeletonPose) { C.JoltRagdollSetPose(r.handle, pose.handle) }

// ResetWarmStart clears accumulated constraint impulses (use after SetPose).
func (r *Ragdoll) ResetWarmStart() { C.JoltRagdollResetWarmStart(r.handle) }

// DriveToPoseUsingMotors sets every joint motor's target to the pose's local rotation.
func (r *Ragdoll) DriveToPoseUsingMotors(pose *SkeletonPose) {
	C.JoltRagdollDriveToPoseUsingMotors(r.handle, pose.handle)
}

// DriveToPoseUsingKinematics moves all (kinematic) bodies to pose over dt.
func (r *Ragdoll) DriveToPoseUsingKinematics(pose *SkeletonPose, dt float32) {
	C.JoltRagdollDriveToPoseUsingKinematics(r.handle, pose.handle, C.float(dt))
}

// SetMotorsOff turns all motors off so the ragdoll goes limp.
func (r *Ragdoll) SetMotorsOff() { C.JoltRagdollSetMotorsOff(r.handle) }

// SetPartMotor changes the motor spring on the constraint above part.
func (r *Ragdoll) SetPartMotor(part int, m Motor) {
	C.JoltRagdollSetPartMotor(r.handle, C.int(part), C.float(m.FrequencyHz), C.float(m.Damping), C.float(m.MaxTorque))
}

// MoveKinematic moves a kinematic part to a target transform over dt.
func (r *Ragdoll) MoveKinematic(part int, pos Vec3, rot Quat, dt float32) {
	C.JoltRagdollMoveKinematic(r.handle, C.int(part),
		C.float(pos.X), C.float(pos.Y), C.float(pos.Z),
		C.float(rot.X), C.float(rot.Y), C.float(rot.Z), C.float(rot.W), C.float(dt))
}

// SetMotionType switches a part between kinematic and dynamic.
func (r *Ragdoll) SetMotionType(part int, mt MotionType) {
	C.JoltRagdollSetMotionType(r.handle, C.int(part), C.int(mt))
}

// SetLinearVelocity sets the same velocity on every body.
func (r *Ragdoll) SetLinearVelocity(v Vec3) {
	C.JoltRagdollSetLinearVelocity(r.handle, C.float(v.X), C.float(v.Y), C.float(v.Z))
}

// AddImpulse applies an impulse (kg m/s) at a part's centre of mass.
func (r *Ragdoll) AddImpulse(part int, impulse Vec3) {
	C.JoltRagdollAddImpulse(r.handle, C.int(part), C.float(impulse.X), C.float(impulse.Y), C.float(impulse.Z))
}

// BodyTransforms reads each body's world transform into out.
func (r *Ragdoll) BodyTransforms(out []BodyTransform) []BodyTransform {
	out = resize(out, r.n)
	if r.n == 0 {
		return out
	}
	if cap(r.buf) < 7*r.n {
		r.buf = make([]float32, 7*r.n)
	}
	buf := r.buf[:7*r.n]
	C.JoltRagdollGetBodyTransforms(r.handle, (*C.float)(unsafe.Pointer(&buf[0])))
	for i := range out {
		s := unpackJointState(buf[7*i:])
		out[i] = BodyTransform{Position: s.Translation, Rotation: s.Rotation}
	}
	return out
}

func packJointState(dst []float32, s JointState) {
	dst[0], dst[1], dst[2] = s.Translation.X, s.Translation.Y, s.Translation.Z
	dst[3], dst[4], dst[5], dst[6] = s.Rotation.X, s.Rotation.Y, s.Rotation.Z, s.Rotation.W
}

func unpackJointState(src []float32) JointState {
	return JointState{
		Translation: Vec3{X: src[0], Y: src[1], Z: src[2]},
		Rotation:    Quat{X: src[3], Y: src[4], Z: src[5], W: src[6]},
	}
}

func resize[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	return s[:n]
}
