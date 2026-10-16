// Package character turns glTF animation clips into poses for physics-driven
// NPC skeletons. A rig YAML maps a coarse ragdoll skeleton onto the bones of a
// source glTF; clips are collapsed onto that skeleton at load time and played
// back with Jolt's SkeletalAnimation. Each ragdoll joint carries the analytic
// primitives that render it and the collider shapes Jolt simulates.
package character

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"raytracer/internal/vec"
)

// Rig is an immutable character type shared by all agents that use it.
type Rig struct {
	Name       string
	Joints     []Joint // parents before children; Joints[0] is the root (pelvis)
	Gaits      []Gait  // ascending by speed; Gaits[0] is the idle (speed 0)
	Navigation NavigationParams
	Motor      MotorParams // root-relative defaults; joints may override
	// Reference is the model-space pose of every joint in the reference clip's
	// first frame: feet on y=0, facing -Z. The ragdoll is built in this pose.
	Reference []vec.Pose
	// HipHeight is the reference pelvis height above the feet.
	HipHeight float64
	Clips     map[string]*Clip

	anim *animSet
}

// Joint is one body of the ragdoll skeleton.
type Joint struct {
	Name   string
	Parent int // -1 for the root
	Bone   string
	MassKg float64 // 0: from collider volume
	Limits JointLimits
	Motor  MotorParams
	Shapes []Shape
	// Length is the reference distance to the first child joint (or the
	// YAML length for leaves); limb shapes span it.
	Length float64
	// Axis is the unit bone direction in the joint's own frame.
	Axis vec.V
}

// JointLimits bound the joint relative to its reference orientation, in
// degrees, about axes given in model space (x right, y up, -z forward).
type JointLimits struct {
	BendAxis vec.V      // hinge-like axis of the main swing
	Bend     [2]float64 // rotation about BendAxis, may be asymmetric
	Side     float64    // symmetric swing about the axis perpendicular to bone and BendAxis
	Twist    [2]float64 // rotation about the bone
}

// MotorParams are the position-motor spring settings of a joint.
type MotorParams struct {
	Frequency float64 // Hz
	Damping   float64 // ratio, 1 = critical
	MaxTorque float64 // N m, 0 = unlimited
}

// ShapeKind selects a primitive.
type ShapeKind string

const (
	ShapeLimb   ShapeKind = "limb"   // cylinder along the bone (capsule collider)
	ShapeBox    ShapeKind = "box"    // box aligned with the model axes of the reference pose
	ShapeSphere ShapeKind = "sphere" // sphere
)

// Shape is one primitive attached to a joint. Local is its frame relative to
// the joint frame; the primitive is centred on that frame's origin (limbs run
// along its Y axis).
type Shape struct {
	Kind    ShapeKind
	Size    vec.V // box full extents
	Radius  float64
	Length  float64 // limb length
	Local   vec.Pose
	Albedo  vec.V
	Rough   float64
	Reflect float64
	Collide bool
}

// Gait is one entry of the speed blend space.
type Gait struct {
	Clip  string
	Speed float64 // travel speed the clip was authored at (m/s); 0 for idle
}

// NavigationParams sizes the pathfinding capsule for this creature.
type NavigationParams struct {
	Height          float64
	Radius          float64
	ClearanceRadius float64
	MaxStepUp       float64
}

// DefaultNavigationParams returns humanoid-scale navigation defaults.
func DefaultNavigationParams() NavigationParams {
	return NavigationParams{Height: 1.7, Radius: 0.3, ClearanceRadius: 0.45, MaxStepUp: 0.5}
}

// JointIndex returns the index of the named joint, or -1.
func (r *Rig) JointIndex(name string) int {
	for i := range r.Joints {
		if r.Joints[i].Name == name {
			return i
		}
	}
	return -1
}

type rigYAML struct {
	Name   string `yaml:"name"`
	Source struct {
		File          string  `yaml:"file"`
		Forward       string  `yaml:"forward"`
		ReferenceClip string  `yaml:"reference_clip"`
		SampleRate    float64 `yaml:"sample_rate"`
	} `yaml:"source"`
	Gaits      []gaitYAML     `yaml:"gaits"`
	Clips      []string       `yaml:"clips"`
	Navigation navigationYAML `yaml:"navigation"`
	Motor      motorYAML      `yaml:"motor"`
	Joints     []jointYAML    `yaml:"joints"`
	// Colors only anchors YAML aliases for shape albedos.
	Colors map[string][3]float64 `yaml:"colors"`
}

type gaitYAML struct {
	Clip  string  `yaml:"clip"`
	Speed float64 `yaml:"speed"`
}

type navigationYAML struct {
	Height          float64 `yaml:"height"`
	Radius          float64 `yaml:"radius"`
	ClearanceRadius float64 `yaml:"clearance_radius"`
	MaxStepUp       float64 `yaml:"max_step_up"`
}

type motorYAML struct {
	Frequency float64 `yaml:"frequency"`
	Damping   float64 `yaml:"damping"`
	MaxTorque float64 `yaml:"max_torque"`
}

type jointYAML struct {
	Name   string      `yaml:"name"`
	Parent string      `yaml:"parent"`
	Bone   string      `yaml:"bone"`
	Mass   float64     `yaml:"mass"`
	Length float64     `yaml:"length"`
	Limits limitsYAML  `yaml:"limits"`
	Motor  *motorYAML  `yaml:"motor"`
	Shapes []shapeYAML `yaml:"shapes"`
}

type limitsYAML struct {
	BendAxis [3]float64 `yaml:"bend_axis"`
	Bend     [2]float64 `yaml:"bend"`
	Side     float64    `yaml:"side"`
	Twist    [2]float64 `yaml:"twist"`
}

type shapeYAML struct {
	Kind    string      `yaml:"kind"`
	Size    [3]float64  `yaml:"size"`
	Radius  float64     `yaml:"radius"`
	Length  float64     `yaml:"length"`
	Center  *[3]float64 `yaml:"center"`
	Albedo  *[3]float64 `yaml:"albedo"`
	Rough   float64     `yaml:"rough"`
	Reflect float64     `yaml:"reflect"`
	Visual  bool        `yaml:"visual_only"`
}

// LoadRig reads a rig YAML and imports its clips. A relative source path is
// resolved against root (the module root), or against the YAML's directory
// when it starts with ./ or ../.
func LoadRig(path, root string) (*Rig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw rigYAML
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse rig %q: %w", path, err)
	}
	r, err := buildRig(raw, root, filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("rig %q: %w", path, err)
	}
	return r, nil
}

func buildRig(raw rigYAML, root, dir string) (*Rig, error) {
	if raw.Name == "" {
		return nil, fmt.Errorf("missing name")
	}
	if len(raw.Joints) == 0 {
		return nil, fmt.Errorf("no joints")
	}
	if len(raw.Gaits) == 0 {
		return nil, fmt.Errorf("no gaits")
	}
	r := &Rig{
		Name:       raw.Name,
		Navigation: DefaultNavigationParams(),
		Motor:      MotorParams{Frequency: 10, Damping: 1},
		Clips:      map[string]*Clip{},
	}
	if n := raw.Navigation; n.Height > 0 {
		r.Navigation = NavigationParams{Height: n.Height, Radius: n.Radius, ClearanceRadius: n.ClearanceRadius, MaxStepUp: n.MaxStepUp}
	}
	r.Motor = mergeMotor(r.Motor, &raw.Motor)
	for i, g := range raw.Gaits {
		if i > 0 && g.Speed <= raw.Gaits[i-1].Speed {
			return nil, fmt.Errorf("gaits must have increasing speeds (%q)", g.Clip)
		}
		r.Gaits = append(r.Gaits, Gait{Clip: g.Clip, Speed: g.Speed})
	}
	if r.Gaits[0].Speed != 0 {
		return nil, fmt.Errorf("first gait must be the idle (speed 0)")
	}

	for i, j := range raw.Joints {
		parent := -1
		if j.Parent != "" {
			parent = r.JointIndex(j.Parent)
			if parent < 0 {
				return nil, fmt.Errorf("joint %q: parent %q must be listed before it", j.Name, j.Parent)
			}
		} else if i != 0 {
			return nil, fmt.Errorf("joint %q: only the first joint may have no parent", j.Name)
		}
		if r.JointIndex(j.Name) >= 0 {
			return nil, fmt.Errorf("duplicate joint %q", j.Name)
		}
		bone := j.Bone
		if bone == "" {
			bone = j.Name
		}
		l := j.Limits
		r.Joints = append(r.Joints, Joint{
			Name: j.Name, Parent: parent, Bone: bone, MassKg: j.Mass, Length: j.Length,
			Motor: mergeMotor(r.Motor, j.Motor),
			Limits: JointLimits{
				BendAxis: vec.New(l.BendAxis[0], l.BendAxis[1], l.BendAxis[2]),
				Bend:     l.Bend, Side: l.Side, Twist: l.Twist,
			},
		})
	}

	src := raw.Source.File
	if src == "" {
		return nil, fmt.Errorf("missing source.file")
	}
	switch {
	case filepath.IsAbs(src):
	case strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../"):
		src = filepath.Join(dir, src)
	default:
		src = filepath.Join(root, src)
	}
	clips := append([]string{}, raw.Clips...)
	for _, g := range r.Gaits {
		clips = append(clips, g.Clip)
	}
	ref := raw.Source.ReferenceClip
	if ref == "" {
		ref = r.Gaits[0].Clip
	}
	if err := importClips(r, src, importOptions{
		forward:    raw.Source.Forward,
		reference:  ref,
		sampleRate: raw.Source.SampleRate,
		clips:      clips,
	}); err != nil {
		return nil, err
	}
	for i := range r.Joints {
		shapes, err := buildShapes(r, i, raw.Joints[i].Shapes)
		if err != nil {
			return nil, fmt.Errorf("joint %q: %w", r.Joints[i].Name, err)
		}
		r.Joints[i].Shapes = shapes
	}
	return r, nil
}

func mergeMotor(base MotorParams, m *motorYAML) MotorParams {
	if m == nil {
		return base
	}
	if m.Frequency > 0 {
		base.Frequency = m.Frequency
	}
	if m.Damping > 0 {
		base.Damping = m.Damping
	}
	if m.MaxTorque > 0 {
		base.MaxTorque = m.MaxTorque
	}
	return base
}

// buildShapes converts YAML shapes (authored in model axes of the reference
// pose, centred relative to the joint) into joint-frame primitives.
func buildShapes(r *Rig, ji int, in []shapeYAML) ([]Shape, error) {
	j := &r.Joints[ji]
	refRot := r.Reference[ji].Rot
	toJoint := refRot.Conj() // model axes -> joint frame
	var out []Shape
	for _, s := range in {
		sh := Shape{
			Kind: ShapeKind(s.Kind), Radius: s.Radius, Rough: s.Rough, Reflect: s.Reflect,
			Albedo: vec.New(0.7, 0.7, 0.7), Collide: !s.Visual,
		}
		if s.Albedo != nil {
			sh.Albedo = vec.New(s.Albedo[0], s.Albedo[1], s.Albedo[2])
		}
		var center vec.V
		if s.Center != nil {
			center = toJoint.Rotate(vec.New(s.Center[0], s.Center[1], s.Center[2]))
		}
		switch sh.Kind {
		case ShapeLimb:
			length := s.Length
			if length <= 0 {
				length = j.Length
			}
			if length <= 0 || sh.Radius <= 0 {
				return nil, fmt.Errorf("limb needs a radius and a length")
			}
			sh.Length = length
			if s.Center == nil {
				center = j.Axis.Scale(length / 2)
			}
			sh.Local = vec.Pose{Pos: center, Rot: rotationFromTo(vec.New(0, 1, 0), j.Axis)}
		case ShapeBox:
			sh.Size = vec.New(s.Size[0], s.Size[1], s.Size[2])
			if sh.Size.X <= 0 || sh.Size.Y <= 0 || sh.Size.Z <= 0 {
				return nil, fmt.Errorf("box needs a positive size")
			}
			sh.Local = vec.Pose{Pos: center, Rot: toJoint}
		case ShapeSphere:
			if sh.Radius <= 0 {
				return nil, fmt.Errorf("sphere needs a radius")
			}
			sh.Local = vec.Pose{Pos: center, Rot: vec.QuatIdentity}
		default:
			return nil, fmt.Errorf("unknown shape kind %q", s.Kind)
		}
		out = append(out, sh)
	}
	return out, nil
}

// rotationFromTo returns the shortest rotation taking unit a onto unit b.
func rotationFromTo(a, b vec.V) vec.Quat {
	d := a.Dot(b)
	if d > 0.999999 {
		return vec.QuatIdentity
	}
	if d < -0.999999 {
		axis := a.Cross(vec.New(1, 0, 0))
		if axis.LenSq() < 1e-6 {
			axis = a.Cross(vec.New(0, 0, 1))
		}
		return vec.QuatAxisAngle(axis, math.Pi)
	}
	c := a.Cross(b)
	return vec.Quat{X: c.X, Y: c.Y, Z: c.Z, W: 1 + d}.Normalize()
}
