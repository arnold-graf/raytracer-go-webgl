package character

import (
	"fmt"
	"math"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/gltf"
	"raytracer/internal/joltphys"
	"raytracer/internal/vec"
)

// Clip is an animation collapsed onto the rig's joints and loaded into Jolt.
type Clip struct {
	Name     string
	Duration float64
	anim     *jolt.SkeletalAnimation
}

// animSet holds the Jolt skeleton shared by the rig's clips and poses.
type animSet struct {
	skeleton *jolt.Skeleton
	ragdoll  *jolt.RagdollSettings // built on first use
}

type importOptions struct {
	forward    string // which way the source character faces: "+z" (glTF default) or "-z"
	reference  string
	sampleRate float64
	clips      []string
}

// importClips reads the source glTF, fills r.Reference, joint lengths and
// axes, and converts every requested clip into a Jolt SkeletalAnimation on a
// skeleton made of the rig's joints. Bones between two mapped joints (e.g. a
// second spine bone or the clavicle) are folded into the child's local
// transform, so mapped joints keep their exact model-space pose.
func importClips(r *Rig, path string, opt importOptions) error {
	doc, err := gltf.ReadFile(path)
	if err != nil {
		return err
	}
	var fix vec.Pose
	switch opt.forward {
	case "", "+z":
		fix = vec.Pose{Rot: vec.QuatAxisAngle(vec.New(0, 1, 0), math.Pi)}
	case "-z":
		fix = vec.PoseIdentity
	default:
		return fmt.Errorf("source.forward must be +z or -z, got %q", opt.forward)
	}
	rate := opt.sampleRate
	if rate <= 0 {
		rate = 30
	}
	nodes := make([]int, len(r.Joints))
	for i, j := range r.Joints {
		nodes[i] = doc.NodeIndex(j.Bone)
		if nodes[i] < 0 {
			return fmt.Errorf("joint %q: bone %q not found in %s", j.Name, j.Bone, path)
		}
	}
	modelPoses := func(a *gltf.Animation, t float64) []vec.Pose {
		model := doc.ModelPoses(doc.SampleLocals(a, t))
		out := make([]vec.Pose, len(nodes))
		for i, n := range nodes {
			out[i] = fix.Mul(model[n])
		}
		return out
	}

	refAnim := doc.Animation(opt.reference)
	if refAnim == nil {
		return fmt.Errorf("reference clip %q not found", opt.reference)
	}
	r.Reference = modelPoses(refAnim, 0)
	r.HipHeight = r.Reference[0].Pos.Y
	for i := range r.Joints {
		j := &r.Joints[i]
		j.Axis = vec.New(0, 1, 0)
		for c := range r.Joints {
			if r.Joints[c].Parent != i {
				continue
			}
			d := r.Reference[i].Rot.Conj().Rotate(r.Reference[c].Pos.Sub(r.Reference[i].Pos))
			if l := d.Len(); l > 1e-4 {
				j.Axis = d.Scale(1 / l)
				if j.Length == 0 {
					j.Length = l
				}
			}
			break
		}
	}

	if err := joltphys.Init(); err != nil {
		return err
	}
	set := &animSet{skeleton: jolt.NewSkeleton()}
	for _, j := range r.Joints {
		set.skeleton.AddJoint(j.Name, j.Parent)
	}
	r.anim = set

	for _, name := range opt.clips {
		if _, ok := r.Clips[name]; ok {
			continue
		}
		a := doc.Animation(name)
		if a == nil {
			return fmt.Errorf("clip %q not found in %s", name, path)
		}
		frames := int(math.Ceil(a.Duration*rate)) + 1
		times := make([]float32, frames)
		tracks := make([][]jolt.JointState, len(r.Joints))
		for i := range tracks {
			tracks[i] = make([]jolt.JointState, frames)
		}
		for k := 0; k < frames; k++ {
			t := math.Min(float64(k)/rate, a.Duration)
			times[k] = float32(t)
			world := modelPoses(a, t)
			for i, j := range r.Joints {
				local := world[i]
				if j.Parent >= 0 {
					local = world[j.Parent].Inverse().Mul(world[i])
				}
				tracks[i][k] = toJoltState(local)
			}
		}
		anim := jolt.NewSkeletalAnimation()
		for i, j := range r.Joints {
			if err := anim.AddJointTrack(j.Name, times, tracks[i]); err != nil {
				anim.Destroy()
				return fmt.Errorf("clip %q: %w", name, err)
			}
		}
		anim.SetLooping(true)
		r.Clips[name] = &Clip{Name: name, Duration: a.Duration, anim: anim}
	}
	return nil
}

func toJoltState(p vec.Pose) jolt.JointState {
	return jolt.JointState{
		Translation: jolt.Vec3{X: float32(p.Pos.X), Y: float32(p.Pos.Y), Z: float32(p.Pos.Z)},
		Rotation:    jolt.Quat{X: float32(p.Rot.X), Y: float32(p.Rot.Y), Z: float32(p.Rot.Z), W: float32(p.Rot.W)},
	}
}

func fromJoltState(s jolt.JointState) vec.Pose {
	return vec.Pose{
		Pos: vec.New(float64(s.Translation.X), float64(s.Translation.Y), float64(s.Translation.Z)),
		Rot: vec.Quat{X: float64(s.Rotation.X), Y: float64(s.Rotation.Y), Z: float64(s.Rotation.Z), W: float64(s.Rotation.W)},
	}
}
