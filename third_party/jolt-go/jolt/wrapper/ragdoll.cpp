/*
 * Jolt Physics C Wrapper - Skeletons, skeletal animation and ragdolls
 */

#include "ragdoll.h"
#include "body.h"
#include <Jolt/Jolt.h>
#include <Jolt/Physics/PhysicsSystem.h>
#include <Jolt/Physics/Body/BodyInterface.h>
#include <Jolt/Physics/Collision/Shape/Shape.h>
#include <Jolt/Physics/Constraints/SwingTwistConstraint.h>
#include <Jolt/Physics/Ragdoll/Ragdoll.h>
#include <Jolt/Skeleton/Skeleton.h>
#include <Jolt/Skeleton/SkeletalAnimation.h>
#include <Jolt/Skeleton/SkeletonPose.h>

using namespace JPH;

// Collision layers (defined in physics.cpp)
namespace Layers
{
	static constexpr ObjectLayer NON_MOVING = 0;
	static constexpr ObjectLayer MOVING = 1;
};

static EMotionType toMotionType(int motionType)
{
	switch (motionType)
	{
	case JoltMotionTypeStatic:
		return EMotionType::Static;
	case JoltMotionTypeKinematic:
		return EMotionType::Kinematic;
	default:
		return EMotionType::Dynamic;
	}
}

static Mat44 loadMat44(const float *m)
{
	return Mat44(Vec4(m[0], m[1], m[2], m[3]),
				 Vec4(m[4], m[5], m[6], m[7]),
				 Vec4(m[8], m[9], m[10], m[11]),
				 Vec4(m[12], m[13], m[14], m[15]));
}

static void storeMat44(const Mat44 &m, float *out)
{
	for (int c = 0; c < 4; ++c)
	{
		Vec4 col = m.GetColumn4(c);
		out[c * 4 + 0] = col.GetX();
		out[c * 4 + 1] = col.GetY();
		out[c * 4 + 2] = col.GetZ();
		out[c * 4 + 3] = col.GetW();
	}
}

// --- Skeleton ---------------------------------------------------------------

JoltSkeleton JoltCreateSkeleton()
{
	Skeleton *s = new Skeleton;
	s->AddRef();
	return s;
}

void JoltDestroySkeleton(JoltSkeleton skeleton)
{
	if (skeleton != nullptr)
		static_cast<Skeleton *>(skeleton)->Release();
}

int JoltSkeletonAddJoint(JoltSkeleton skeleton, const char *name, int parentIndex)
{
	return (int)static_cast<Skeleton *>(skeleton)->AddJoint(name, parentIndex);
}

int JoltSkeletonGetJointCount(JoltSkeleton skeleton)
{
	return static_cast<Skeleton *>(skeleton)->GetJointCount();
}

int JoltSkeletonGetJointIndex(JoltSkeleton skeleton, const char *name)
{
	return static_cast<Skeleton *>(skeleton)->GetJointIndex(name);
}

int JoltSkeletonGetParentIndex(JoltSkeleton skeleton, int joint)
{
	return static_cast<Skeleton *>(skeleton)->GetJoint(joint).mParentJointIndex;
}

// --- Skeletal animation -----------------------------------------------------

JoltSkeletalAnimation JoltCreateSkeletalAnimation()
{
	SkeletalAnimation *a = new SkeletalAnimation;
	a->AddRef();
	return a;
}

void JoltDestroySkeletalAnimation(JoltSkeletalAnimation anim)
{
	if (anim != nullptr)
		static_cast<SkeletalAnimation *>(anim)->Release();
}

void JoltSkeletalAnimationAddJoint(JoltSkeletalAnimation anim, const char *jointName,
								   const float *times, const float *states, int n)
{
	SkeletalAnimation::AnimatedJoint joint;
	joint.mJointName = jointName;
	joint.mKeyframes.resize(n);
	for (int i = 0; i < n; ++i)
	{
		const float *s = states + 7 * i;
		SkeletalAnimation::Keyframe &k = joint.mKeyframes[i];
		k.mTime = times[i];
		k.mTranslation = Vec3(s[0], s[1], s[2]);
		k.mRotation = Quat(s[3], s[4], s[5], s[6]).Normalized();
	}
	static_cast<SkeletalAnimation *>(anim)->GetAnimatedJoints().push_back(std::move(joint));
}

void JoltSkeletalAnimationSetLooping(JoltSkeletalAnimation anim, int looping)
{
	static_cast<SkeletalAnimation *>(anim)->SetIsLooping(looping != 0);
}

float JoltSkeletalAnimationGetDuration(JoltSkeletalAnimation anim)
{
	return static_cast<SkeletalAnimation *>(anim)->GetDuration();
}

void JoltSkeletalAnimationSample(JoltSkeletalAnimation anim, float time, JoltSkeletonPose pose)
{
	static_cast<SkeletalAnimation *>(anim)->Sample(time, *static_cast<SkeletonPose *>(pose));
}

// --- Skeleton pose ----------------------------------------------------------

JoltSkeletonPose JoltCreateSkeletonPose(JoltSkeleton skeleton)
{
	SkeletonPose *p = new SkeletonPose;
	p->SetSkeleton(static_cast<Skeleton *>(skeleton));
	return p;
}

void JoltDestroySkeletonPose(JoltSkeletonPose pose)
{
	delete static_cast<SkeletonPose *>(pose);
}

void JoltSkeletonPoseSetRootOffset(JoltSkeletonPose pose, float x, float y, float z)
{
	static_cast<SkeletonPose *>(pose)->SetRootOffset(RVec3(x, y, z));
}

void JoltSkeletonPoseGetJointStates(JoltSkeletonPose pose, float *out)
{
	const SkeletonPose *p = static_cast<SkeletonPose *>(pose);
	for (uint i = 0; i < p->GetJointCount(); ++i)
	{
		const SkeletonPose::JointState &j = p->GetJoint(i);
		float *o = out + 7 * i;
		o[0] = j.mTranslation.GetX();
		o[1] = j.mTranslation.GetY();
		o[2] = j.mTranslation.GetZ();
		o[3] = j.mRotation.GetX();
		o[4] = j.mRotation.GetY();
		o[5] = j.mRotation.GetZ();
		o[6] = j.mRotation.GetW();
	}
}

void JoltSkeletonPoseSetJointStates(JoltSkeletonPose pose, const float *in)
{
	SkeletonPose *p = static_cast<SkeletonPose *>(pose);
	for (uint i = 0; i < p->GetJointCount(); ++i)
	{
		const float *s = in + 7 * i;
		SkeletonPose::JointState &j = p->GetJoint(i);
		j.mTranslation = Vec3(s[0], s[1], s[2]);
		j.mRotation = Quat(s[3], s[4], s[5], s[6]).Normalized();
	}
}

void JoltSkeletonPoseCalculateJointMatrices(JoltSkeletonPose pose)
{
	static_cast<SkeletonPose *>(pose)->CalculateJointMatrices();
}

void JoltSkeletonPoseGetJointMatrices(JoltSkeletonPose pose, float *out)
{
	const SkeletonPose *p = static_cast<SkeletonPose *>(pose);
	for (uint i = 0; i < p->GetJointCount(); ++i)
		storeMat44(p->GetJointMatrix(i), out + 16 * i);
}

// --- Ragdoll settings -------------------------------------------------------

JoltRagdollSettings JoltCreateRagdollSettings(JoltSkeleton skeleton)
{
	RagdollSettings *s = new RagdollSettings;
	s->AddRef();
	s->mSkeleton = static_cast<Skeleton *>(skeleton);
	s->mParts.resize(s->mSkeleton->GetJointCount());
	return s;
}

void JoltDestroyRagdollSettings(JoltRagdollSettings settings)
{
	if (settings != nullptr)
		static_cast<RagdollSettings *>(settings)->Release();
}

void JoltRagdollSettingsSetPart(JoltRagdollSettings settings, int part, JoltShape shape,
								float px, float py, float pz,
								float qx, float qy, float qz, float qw,
								int motionType, float mass, float friction,
								float linearDamping, float angularDamping)
{
	RagdollSettings::Part &p = static_cast<RagdollSettings *>(settings)->mParts[part];
	p.SetShape(static_cast<const Shape *>(shape));
	p.mPosition = RVec3(px, py, pz);
	p.mRotation = Quat(qx, qy, qz, qw).Normalized();
	p.mMotionType = toMotionType(motionType);
	p.mObjectLayer = Layers::MOVING;
	p.mFriction = friction;
	p.mLinearDamping = linearDamping;
	p.mAngularDamping = angularDamping;
	// A kinematic root must be able to switch to dynamic when the ragdoll goes limp.
	p.mAllowDynamicOrKinematic = true;
	if (mass > 0.0f)
	{
		p.mOverrideMassProperties = EOverrideMassProperties::CalculateInertia;
		p.mMassPropertiesOverride.mMass = mass;
	}
}

void JoltRagdollSettingsSetSwingTwist(JoltRagdollSettings settings, int part,
									  float px, float py, float pz,
									  float twist1X, float twist1Y, float twist1Z,
									  float plane1X, float plane1Y, float plane1Z,
									  float twist2X, float twist2Y, float twist2Z,
									  float plane2X, float plane2Y, float plane2Z,
									  float normalHalfCone, float planeHalfCone,
									  float twistMin, float twistMax,
									  float maxFrictionTorque,
									  float motorFrequency, float motorDamping, float motorMaxTorque)
{
	SwingTwistConstraintSettings *c = new SwingTwistConstraintSettings;
	c->mSpace = EConstraintSpace::WorldSpace;
	c->mPosition1 = c->mPosition2 = RVec3(px, py, pz);
	c->mTwistAxis1 = Vec3(twist1X, twist1Y, twist1Z).Normalized();
	c->mPlaneAxis1 = Vec3(plane1X, plane1Y, plane1Z).Normalized();
	c->mTwistAxis2 = Vec3(twist2X, twist2Y, twist2Z).Normalized();
	c->mPlaneAxis2 = Vec3(plane2X, plane2Y, plane2Z).Normalized();
	c->mSwingType = ESwingType::Pyramid;
	c->mNormalHalfConeAngle = normalHalfCone;
	c->mPlaneHalfConeAngle = planeHalfCone;
	c->mTwistMinAngle = twistMin;
	c->mTwistMaxAngle = twistMax;
	c->mMaxFrictionTorque = maxFrictionTorque;
	MotorSettings motor(motorFrequency, motorDamping);
	if (motorMaxTorque > 0.0f)
		motor.SetTorqueLimit(motorMaxTorque);
	c->mSwingMotorSettings = motor;
	c->mTwistMotorSettings = motor;
	static_cast<RagdollSettings *>(settings)->mParts[part].mToParent = c;
}

int JoltRagdollSettingsFinalize(JoltRagdollSettings settings, const float *bindMatrices, float minSeparation)
{
	RagdollSettings *s = static_cast<RagdollSettings *>(settings);
	s->mSkeleton->CalculateParentJointIndices();
	bool ok = s->Stabilize();
	if (bindMatrices != nullptr)
	{
		Array<Mat44> m(s->mParts.size());
		for (size_t i = 0; i < m.size(); ++i)
			m[i] = loadMat44(bindMatrices + 16 * i);
		s->DisableParentChildCollisions(m.data(), minSeparation);
	}
	else
		s->DisableParentChildCollisions();
	s->CalculateBodyIndexToConstraintIndex();
	s->CalculateConstraintIndexToBodyIdxPair();
	return ok ? 1 : 0;
}

// --- Ragdoll ----------------------------------------------------------------

struct RagdollHandle
{
	Ref<Ragdoll> ragdoll;
	PhysicsSystem *system;
};

JoltRagdoll JoltCreateRagdoll(JoltRagdollSettings settings, JoltPhysicsSystem system,
							  unsigned int groupID, unsigned long long userData)
{
	PhysicsSystem *ps = GetPhysicsSystem(static_cast<PhysicsSystemWrapper *>(system));
	Ragdoll *r = static_cast<RagdollSettings *>(settings)->CreateRagdoll(groupID, userData, ps);
	if (r == nullptr)
		return nullptr;
	return new RagdollHandle{ r, ps };
}

void JoltDestroyRagdoll(JoltRagdoll ragdoll)
{
	delete static_cast<RagdollHandle *>(ragdoll);
}

static Ragdoll *R(JoltRagdoll ragdoll)
{
	return static_cast<RagdollHandle *>(ragdoll)->ragdoll;
}

static BodyInterface &BI(JoltRagdoll ragdoll)
{
	return static_cast<RagdollHandle *>(ragdoll)->system->GetBodyInterface();
}

void JoltRagdollAddToPhysicsSystem(JoltRagdoll ragdoll, int activate)
{
	R(ragdoll)->AddToPhysicsSystem(activate ? EActivation::Activate : EActivation::DontActivate);
}

void JoltRagdollRemoveFromPhysicsSystem(JoltRagdoll ragdoll)
{
	R(ragdoll)->RemoveFromPhysicsSystem();
}

void JoltRagdollActivate(JoltRagdoll ragdoll)
{
	R(ragdoll)->Activate();
}

int JoltRagdollGetBodyCount(JoltRagdoll ragdoll)
{
	return (int)R(ragdoll)->GetBodyCount();
}

void JoltRagdollSetPose(JoltRagdoll ragdoll, JoltSkeletonPose pose)
{
	R(ragdoll)->SetPose(*static_cast<SkeletonPose *>(pose));
}

void JoltRagdollResetWarmStart(JoltRagdoll ragdoll)
{
	R(ragdoll)->ResetWarmStart();
}

void JoltRagdollDriveToPoseUsingMotors(JoltRagdoll ragdoll, JoltSkeletonPose pose)
{
	R(ragdoll)->DriveToPoseUsingMotors(*static_cast<SkeletonPose *>(pose));
}

void JoltRagdollDriveToPoseUsingKinematics(JoltRagdoll ragdoll, JoltSkeletonPose pose, float dt)
{
	R(ragdoll)->DriveToPoseUsingKinematics(*static_cast<SkeletonPose *>(pose), dt);
}

void JoltRagdollSetMotorsOff(JoltRagdoll ragdoll)
{
	Ragdoll *r = R(ragdoll);
	for (int i = 0; i < (int)r->GetConstraintCount(); ++i)
	{
		TwoBodyConstraint *c = r->GetConstraint(i);
		if (c->GetSubType() == EConstraintSubType::SwingTwist)
		{
			SwingTwistConstraint *st = static_cast<SwingTwistConstraint *>(c);
			st->SetSwingMotorState(EMotorState::Off);
			st->SetTwistMotorState(EMotorState::Off);
		}
	}
	// Bodies resting at their motor targets may be asleep; wake them so they fall.
	r->Activate();
}

void JoltRagdollSetPartMotor(JoltRagdoll ragdoll, int part,
							 float frequency, float damping, float maxTorque)
{
	Ragdoll *r = R(ragdoll);
	int ci = r->GetRagdollSettings()->GetConstraintIndexForBodyIndex(part);
	if (ci < 0)
		return;
	TwoBodyConstraint *c = r->GetConstraint(ci);
	if (c->GetSubType() != EConstraintSubType::SwingTwist)
		return;
	SwingTwistConstraint *st = static_cast<SwingTwistConstraint *>(c);
	for (MotorSettings *m : { &st->GetSwingMotorSettings(), &st->GetTwistMotorSettings() })
	{
		m->mSpringSettings.mFrequency = frequency;
		m->mSpringSettings.mDamping = damping;
		if (maxTorque > 0.0f)
			m->SetTorqueLimit(maxTorque);
		else
			m->SetTorqueLimits(-FLT_MAX, FLT_MAX);
	}
}

void JoltRagdollMoveKinematic(JoltRagdoll ragdoll, int part,
							  float px, float py, float pz,
							  float qx, float qy, float qz, float qw, float dt)
{
	BI(ragdoll).MoveKinematic(R(ragdoll)->GetBodyID(part), RVec3(px, py, pz), Quat(qx, qy, qz, qw).Normalized(), dt);
}

void JoltRagdollSetMotionType(JoltRagdoll ragdoll, int part, int motionType)
{
	BI(ragdoll).SetMotionType(R(ragdoll)->GetBodyID(part), toMotionType(motionType), EActivation::Activate);
}

void JoltRagdollSetLinearVelocity(JoltRagdoll ragdoll, float vx, float vy, float vz)
{
	R(ragdoll)->SetLinearVelocity(Vec3(vx, vy, vz));
}

void JoltRagdollAddImpulse(JoltRagdoll ragdoll, int part, float ix, float iy, float iz)
{
	BI(ragdoll).AddImpulse(R(ragdoll)->GetBodyID(part), Vec3(ix, iy, iz));
}

void JoltRagdollGetBodyTransforms(JoltRagdoll ragdoll, float *out)
{
	Ragdoll *r = R(ragdoll);
	BodyInterface &bi = BI(ragdoll);
	for (int i = 0; i < (int)r->GetBodyCount(); ++i)
	{
		RVec3 p;
		Quat q;
		bi.GetPositionAndRotation(r->GetBodyID(i), p, q);
		float *o = out + 7 * i;
		o[0] = (float)p.GetX();
		o[1] = (float)p.GetY();
		o[2] = (float)p.GetZ();
		o[3] = q.GetX();
		o[4] = q.GetY();
		o[5] = q.GetZ();
		o[6] = q.GetW();
	}
}

int JoltRagdollIsActive(JoltRagdoll ragdoll)
{
	return R(ragdoll)->IsActive() ? 1 : 0;
}
