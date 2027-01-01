package character

import (
	"fmt"
	"math"
	"slices"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// Face is what a look's eyes do on top of the pose, in the head's own frame.
type Face struct {
	Yaw, Pitch float64 // gaze, radians: + turns to the character's left, + looks up
	Lid        float64 // 0 open .. 1 shut
}

// The joints of the face. They hang on the head and turn about the origin of
// their include's file. Left is the character's own left (-X).
var faceJoints = [...]string{"eye_l", "eye_r", "lid_l", "lid_r"}

// lidShut is how far an upper eyelid swings to close (radians).
const lidShut = 34 * math.Pi / 180

// SpawnLook appends the look's primitives to sc. A look is modelled standing
// in the rig's reference pose, so each part needs only its joint's name.
func SpawnLook(rig *Rig, look *scene.Scene, sc *scene.Scene) (SpawnedBody, error) {
	if n := len(look.Cones) + len(look.Rings) + len(look.Lenses) + len(look.Planes) + len(look.Lights) + len(look.Campfires); n > 0 {
		return SpawnedBody{}, fmt.Errorf("a look can hold only boxes, spheres, cylinders, rounded cones and tori")
	}
	b := SpawnedBody{
		Boxes:     [2]int{len(sc.Boxes), len(sc.Boxes) + len(look.Boxes)},
		Cylinders: [2]int{len(sc.Cylinders), len(sc.Cylinders) + len(look.Cylinders)},
		Spheres:   [2]int{len(sc.Spheres), len(sc.Spheres) + len(look.Spheres)},
		Tori:      [2]int{len(sc.Tori), len(sc.Tori) + len(look.Tori)},
	}
	head := rig.JointIndex("head")
	covered := 0
	for _, part := range look.JointParts {
		joint, rest := rig.JointIndex(part.Joint), vec.Pose{}
		if joint >= 0 {
			rest = rig.Reference[joint]
		} else if i := slices.Index(faceJoints[:], part.Joint); i >= 0 && head >= 0 {
			joint = len(rig.Joints) + i
			rest = vec.Pose{Pos: part.Pivot, Rot: vec.Quat{W: 1}}
			if i < len(b.eyes) {
				b.eyes[i] = part.Pivot
			}
		} else {
			return SpawnedBody{}, fmt.Errorf("rig %q has no joint %q", rig.Name, part.Joint)
		}
		inv := poseTransform(rest.Inverse())
		add := func(kind primKind, first, from, to int, xform func(int) *scene.Transform) {
			for i := from; i < to; i++ {
				b.prims = append(b.prims, spawnedPrim{kind: kind, index: first + i, joint: joint, local: inv.Compose(xform(i))})
			}
			covered += to - from
		}
		add(primBox, b.Boxes[0], part.From.Boxes, part.To.Boxes, func(i int) *scene.Transform { return look.Boxes[i].Xform })
		add(primCylinder, b.Cylinders[0], part.From.Cylinders, part.To.Cylinders, func(i int) *scene.Transform { return look.Cylinders[i].Xform })
		add(primSphere, b.Spheres[0], part.From.Spheres, part.To.Spheres, func(i int) *scene.Transform { return look.Spheres[i].Xform })
		add(primTorus, b.Tori[0], part.From.Tori, part.To.Tori, func(i int) *scene.Transform { return look.Tori[i].Xform })
	}
	if all := len(look.Boxes) + len(look.Cylinders) + len(look.Spheres) + len(look.Tori); covered != all {
		return SpawnedBody{}, fmt.Errorf("%d of the look's %d primitives hang on no joint", all-covered, all)
	}
	sc.Boxes = append(sc.Boxes, look.Boxes...)
	sc.Cylinders = append(sc.Cylinders, look.Cylinders...)
	sc.Spheres = append(sc.Spheres, look.Spheres...)
	sc.Tori = append(sc.Tori, look.Tori...)
	return b, nil
}

// headFrame is how the head has moved from the reference pose.
func headFrame(rig *Rig, joints []vec.Pose) vec.Pose {
	h := rig.JointIndex("head")
	if h < 0 || h >= len(joints) {
		return vec.Pose{Rot: vec.Quat{W: 1}}
	}
	return joints[h].Mul(rig.Reference[h].Inverse())
}

func (b *SpawnedBody) eyeCentre() vec.V { return b.eyes[0].Add(b.eyes[1]).Scale(0.5) }

// Eyes returns the point between the eyes in the world.
func (b *SpawnedBody) Eyes(rig *Rig, joints []vec.Pose) vec.V {
	return headFrame(rig, joints).Apply(b.eyeCentre())
}

// Aim returns the yaw and pitch, in the head's frame, that point the eyes at
// a world point.
func (b *SpawnedBody) Aim(rig *Rig, joints []vec.Pose, at vec.V) (yaw, pitch float64) {
	return YawPitch(headFrame(rig, joints).Inverse().Apply(at).Sub(b.eyeCentre()))
}

// ApplyLook is ApplyPose with a face.
func ApplyLook(sc *scene.Scene, b *SpawnedBody, rig *Rig, joints []vec.Pose, f Face) {
	h := headFrame(rig, joints)
	// The lids ride along a little when the eyes look up or down.
	lid := vec.QuatAxisAngle(vec.New(1, 0, 0), f.Pitch*0.5*(1-f.Lid)-f.Lid*lidShut)
	b.joints = append(b.joints[:0], joints...)
	for _, rot := range [2]vec.Quat{yawPitchQuat(f.Yaw, f.Pitch), lid} {
		for _, at := range b.eyes {
			b.joints = append(b.joints, h.Mul(vec.Pose{Pos: at, Rot: rot}))
		}
	}
	ApplyPose(sc, *b, b.joints)
}

// YawPitch is a direction's turn left and tilt up from straight ahead (-Z).
func YawPitch(d vec.V) (yaw, pitch float64) {
	return math.Atan2(-d.X, -d.Z), math.Atan2(d.Y, math.Hypot(d.X, d.Z))
}

func yawPitchQuat(yaw, pitch float64) vec.Quat {
	return vec.QuatAxisAngle(vec.New(0, 1, 0), yaw).Mul(vec.QuatAxisAngle(vec.New(1, 0, 0), pitch))
}
