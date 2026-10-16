/*
 * Jolt Physics C Wrapper - Skeletons, skeletal animation and ragdolls
 *
 * Transforms cross the boundary as packed floats: a joint state or body
 * transform is 7 floats (tx, ty, tz, qx, qy, qz, qw), a joint matrix is 16
 * floats in column-major order (Jolt's Mat44 layout).
 */

#ifndef JOLT_WRAPPER_RAGDOLL_H
#define JOLT_WRAPPER_RAGDOLL_H

#include "physics.h"
#include "shape.h"

#ifdef __cplusplus
extern "C" {
#endif

typedef void* JoltSkeleton;
typedef void* JoltSkeletalAnimation;
typedef void* JoltSkeletonPose;
typedef void* JoltRagdollSettings;
typedef void* JoltRagdoll;

// Skeleton: joints must be added parents first.
JoltSkeleton JoltCreateSkeleton();
void JoltDestroySkeleton(JoltSkeleton skeleton);
// Returns the new joint's index; parentIndex -1 makes it a root.
int JoltSkeletonAddJoint(JoltSkeleton skeleton, const char* name, int parentIndex);
int JoltSkeletonGetJointCount(JoltSkeleton skeleton);
int JoltSkeletonGetJointIndex(JoltSkeleton skeleton, const char* name);
int JoltSkeletonGetParentIndex(JoltSkeleton skeleton, int joint);

// Skeletal animation: one track of keyframes per joint name.
JoltSkeletalAnimation JoltCreateSkeletalAnimation();
void JoltDestroySkeletalAnimation(JoltSkeletalAnimation anim);
// times has n entries; states has 7*n (translation, rotation quaternion).
void JoltSkeletalAnimationAddJoint(JoltSkeletalAnimation anim, const char* jointName,
                                   const float* times, const float* states, int n);
void JoltSkeletalAnimationSetLooping(JoltSkeletalAnimation anim, int looping);
float JoltSkeletalAnimationGetDuration(JoltSkeletalAnimation anim);
// Samples local joint states into pose (joints the animation lacks are left as they were).
void JoltSkeletalAnimationSample(JoltSkeletalAnimation anim, float time, JoltSkeletonPose pose);

// Skeleton pose: local joint states plus model-space joint matrices.
JoltSkeletonPose JoltCreateSkeletonPose(JoltSkeleton skeleton);
void JoltDestroySkeletonPose(JoltSkeletonPose pose);
void JoltSkeletonPoseSetRootOffset(JoltSkeletonPose pose, float x, float y, float z);
// out/in hold 7 floats per joint.
void JoltSkeletonPoseGetJointStates(JoltSkeletonPose pose, float* out);
void JoltSkeletonPoseSetJointStates(JoltSkeletonPose pose, const float* in);
void JoltSkeletonPoseCalculateJointMatrices(JoltSkeletonPose pose);
// out holds 16 floats per joint (relative to the root offset).
void JoltSkeletonPoseGetJointMatrices(JoltSkeletonPose pose, float* out);

// Ragdoll settings: one part (body) per skeleton joint.
JoltRagdollSettings JoltCreateRagdollSettings(JoltSkeleton skeleton);
void JoltDestroyRagdollSettings(JoltRagdollSettings settings);
// Bind-pose body transform for part index; the shape is in the joint's frame.
// motionType uses JoltMotionType values; mass <= 0 keeps the shape-derived mass.
void JoltRagdollSettingsSetPart(JoltRagdollSettings settings, int part, JoltShape shape,
                                float px, float py, float pz,
                                float qx, float qy, float qz, float qw,
                                int motionType, float mass, float friction,
                                float linearDamping, float angularDamping);
// Swing-twist constraint to the parent part, all vectors in bind-pose world space.
// The parent side (axis 1) may differ from the child side (axis 2): the limits
// are centred where the two frames align, so a rotated parent frame gives
// asymmetric ranges (e.g. a knee that only bends one way).
// Angles are radians. Motor frequency (Hz) / damping (ratio) set the spring;
// maxTorque caps the motor torque (N m).
void JoltRagdollSettingsSetSwingTwist(JoltRagdollSettings settings, int part,
                                      float px, float py, float pz,
                                      float twist1X, float twist1Y, float twist1Z,
                                      float plane1X, float plane1Y, float plane1Z,
                                      float twist2X, float twist2Y, float twist2Z,
                                      float plane2X, float plane2Y, float plane2Z,
                                      float normalHalfCone, float planeHalfCone,
                                      float twistMin, float twistMax,
                                      float maxFrictionTorque,
                                      float motorFrequency, float motorDamping, float motorMaxTorque);
// Stabilizes masses, builds the parent/child collision filter and the body
// <-> constraint maps. bindMatrices (16 floats per joint, may be NULL) lets
// overlapping non-adjacent parts stop colliding too.
// Returns 1 on success, 0 if stabilization failed.
int JoltRagdollSettingsFinalize(JoltRagdollSettings settings, const float* bindMatrices, float minSeparation);

// Ragdoll instance.
JoltRagdoll JoltCreateRagdoll(JoltRagdollSettings settings, JoltPhysicsSystem system,
                              unsigned int groupID, unsigned long long userData);
void JoltDestroyRagdoll(JoltRagdoll ragdoll);
void JoltRagdollAddToPhysicsSystem(JoltRagdoll ragdoll, int activate);
void JoltRagdollRemoveFromPhysicsSystem(JoltRagdoll ragdoll);
void JoltRagdollActivate(JoltRagdoll ragdoll);
int JoltRagdollGetBodyCount(JoltRagdoll ragdoll);
// Teleports every body to pose (joint matrices must be calculated).
void JoltRagdollSetPose(JoltRagdoll ragdoll, JoltSkeletonPose pose);
void JoltRagdollResetWarmStart(JoltRagdoll ragdoll);
// Sets every constraint motor to Position mode with the pose's local rotation as target.
void JoltRagdollDriveToPoseUsingMotors(JoltRagdoll ragdoll, JoltSkeletonPose pose);
void JoltRagdollDriveToPoseUsingKinematics(JoltRagdoll ragdoll, JoltSkeletonPose pose, float dt);
// Turns all constraint motors off and wakes the bodies (limp ragdoll; joint
// limits and friction remain).
void JoltRagdollSetMotorsOff(JoltRagdoll ragdoll);
// Rescales the motor springs of one constraint (part index; the root has none).
void JoltRagdollSetPartMotor(JoltRagdoll ragdoll, int part,
                             float frequency, float damping, float maxTorque);
// Moves a kinematic body towards a target over dt (sets its velocity).
void JoltRagdollMoveKinematic(JoltRagdoll ragdoll, int part,
                              float px, float py, float pz,
                              float qx, float qy, float qz, float qw, float dt);
// Switches a part between kinematic and dynamic (JoltMotionType values).
void JoltRagdollSetMotionType(JoltRagdoll ragdoll, int part, int motionType);
void JoltRagdollSetLinearVelocity(JoltRagdoll ragdoll, float vx, float vy, float vz);
void JoltRagdollAddImpulse(JoltRagdoll ragdoll, int part, float ix, float iy, float iz);
// out holds 7 floats per body: world position and rotation.
void JoltRagdollGetBodyTransforms(JoltRagdoll ragdoll, float* out);
int JoltRagdollIsActive(JoltRagdoll ragdoll);

#ifdef __cplusplus
}
#endif

#endif // JOLT_WRAPPER_RAGDOLL_H
