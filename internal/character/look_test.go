package character_test

import (
	"math"
	"strings"
	"testing"

	"raytracer/internal/character"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func humanoid(t *testing.T) *character.Rig {
	t.Helper()
	r, err := character.LoadRig("../../data/rigs/humanoid.yaml", "../..")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// lookWith is a look of one small sphere per joint name, each sitting at its
// own place in the reference pose.
func lookWith(at map[string]vec.V, joints ...string) *scene.Scene {
	l := &scene.Scene{}
	for _, j := range joints {
		before := scene.CountPrimitives(l)
		l.Spheres = append(l.Spheres, scene.Sphere{Radius: 0.01, Surface: scene.Surface{Xform: scene.Translation(at[j])}})
		l.JointParts = append(l.JointParts, scene.JointPart{Joint: j, From: before, To: scene.CountPrimitives(l), Pivot: at[j]})
	}
	return l
}

func TestLookFollowsItsJoints(t *testing.T) {
	rig := humanoid(t)
	at := map[string]vec.V{"head": {Y: 1.8}, "hand_r": {X: 0.8, Y: 1.44}, "eye_l": {X: -0.03, Y: 1.65, Z: -0.07}, "eye_r": {X: 0.03, Y: 1.65, Z: -0.07}}
	look := lookWith(at, "head", "hand_r", "eye_l", "eye_r")
	sc := &scene.Scene{Spheres: make([]scene.Sphere, 3)} // others come first
	body, err := character.SpawnLook(rig, look, sc)
	if err != nil {
		t.Fatal(err)
	}
	// The whole body moved and turned: every part must go with it.
	move := vec.Pose{Pos: vec.New(4, 1, -2), Rot: vec.QuatAxisAngle(vec.New(0, 1, 0), 1.1)}
	joints := make([]vec.Pose, len(rig.Joints))
	for i := range joints {
		joints[i] = move.Mul(rig.Reference[i])
	}
	target := move.Apply(vec.New(-0.4, 1.9, -2))
	yaw, pitch := body.Aim(rig, joints, target)
	character.ApplyLook(sc, &body, rig, joints, character.Face{Yaw: yaw, Pitch: pitch})
	for i, j := range []string{"head", "hand_r", "eye_l", "eye_r"} {
		got := sc.Spheres[3+i].Xform.ToWorld(vec.V{})
		if d := got.Sub(move.Apply(at[j])).Len(); d > 1e-6 {
			t.Errorf("%s is %.4f m off", j, d)
		}
	}
	// An eye looks along its -Z, at the target as seen from between the eyes.
	ahead := sc.Spheres[5].Xform.RotateDir(vec.V{Z: -1})
	want := target.Sub(body.Eyes(rig, joints)).Normalize()
	if c := ahead.Dot(want); c < 1-1e-6 {
		t.Errorf("the eyes miss the target by %.2f degrees", math.Acos(c)*180/math.Pi)
	}
}

func TestLookErrors(t *testing.T) {
	rig := humanoid(t)
	if _, err := character.SpawnLook(rig, lookWith(nil, "tail"), &scene.Scene{}); err == nil || !strings.Contains(err.Error(), "tail") {
		t.Errorf("unknown joint: %v", err)
	}
	loose := lookWith(nil, "head")
	loose.Boxes = append(loose.Boxes, scene.Box{})
	if _, err := character.SpawnLook(rig, loose, &scene.Scene{}); err == nil {
		t.Error("a part on no joint was accepted")
	}
}
