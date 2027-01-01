package character

import (
	"math"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/vec"
)

// FootWorld is the static ground the character walks on.
type FootWorld interface {
	GroundHeight(x, z, headY float64) float64
	GroundNormal(x, z, headY float64) vec.V
}

// groundFollowRate is how fast (1/s) the root eases onto a new ground height,
// so steps read as a short rise instead of a pop.
const groundFollowRate = 12.0

// Driver moves one character along its heading and samples its clips. The
// navigator steers it through Heading/Speed; the result is a target pose per
// joint in world space (Local holds the parent-relative states).
type Driver struct {
	rig *Rig

	pos     vec.V // ground point under the character (Y = smoothed ground height)
	heading float64
	speed   float64
	head    int // joint index, -1 without one

	phase    float64 // shared normalized cycle of the moving gaits
	idleTime float64

	// HeadYaw and HeadPitch turn the head away from the clip (radians, + to
	// its left, + up), from the next Update on.
	HeadYaw, HeadPitch float64
	headDroop          float64

	poseA, poseB, target *jolt.SkeletonPose
	statesA, statesB     []jolt.JointState
	states               []jolt.JointState

	// Local is the blended parent-relative pose of every joint (Local[0] is
	// the pelvis in model space). World is the same pose placed in the world.
	Local []vec.Pose
	World []vec.Pose
}

// NewDriver places a character with its feet at spawn (snapped to the ground).
func NewDriver(rig *Rig, spawn vec.V, heading, speed float64, world FootWorld) *Driver {
	d := &Driver{
		rig:     rig,
		pos:     spawn,
		heading: heading,
		speed:   speed,
		head:    rig.JointIndex("head"),
		poseA:   jolt.NewSkeletonPose(rig.anim.skeleton),
		poseB:   jolt.NewSkeletonPose(rig.anim.skeleton),
		target:  jolt.NewSkeletonPose(rig.anim.skeleton),
		Local:   make([]vec.Pose, len(rig.Joints)),
		World:   make([]vec.Pose, len(rig.Joints)),
	}
	if world != nil {
		d.pos.Y = world.GroundHeight(spawn.X, spawn.Z, spawn.Y+rig.Navigation.Height)
	}
	d.samplePose()
	return d
}

// Destroy frees the Jolt pose buffers.
func (d *Driver) Destroy() {
	if d == nil {
		return
	}
	d.poseA.Destroy()
	d.poseB.Destroy()
	d.target.Destroy()
}

func (d *Driver) Rig() *Rig { return d.rig }

// HipPos is the reference pelvis point above the ground position.
func (d *Driver) HipPos() vec.V { return d.pos.Add(vec.V{Y: d.rig.HipHeight}) }

// GroundY is the smoothed ground height under the character.
func (d *Driver) GroundY() float64 { return d.pos.Y }

func (d *Driver) Heading() float64     { return d.heading }
func (d *Driver) Speed() float64       { return d.speed }
func (d *Driver) SetHeading(h float64) { d.heading = h }
func (d *Driver) SetSpeed(s float64)   { d.speed = math.Max(0, s) }

// TranslateXZ nudges the character horizontally (crowd separation).
func (d *Driver) TranslateXZ(v vec.V) {
	d.pos.X += v.X
	d.pos.Z += v.Z
}

// SetGroundY snaps the ground height (after a nudge or a teleport).
func (d *Driver) SetGroundY(y float64) { d.pos.Y = y }

// Forward is the unit travel direction for the current heading.
func (d *Driver) Forward() vec.V {
	s, c := math.Sincos(d.heading * math.Pi / 180)
	return vec.V{X: -s, Z: -c}
}

// Update advances position, ground height and clip time by dt seconds, then
// samples the new target pose.
func (d *Driver) Update(dt float64, world FootWorld) {
	if dt <= 0 {
		return
	}
	d.pos = d.pos.Add(d.Forward().Scale(d.speed * dt))
	if world != nil {
		g := world.GroundHeight(d.pos.X, d.pos.Z, d.pos.Y+d.rig.Navigation.Height)
		d.pos.Y += (g - d.pos.Y) * math.Min(1, dt*groundFollowRate)
	}
	d.idleTime += dt
	if a, b, w := d.blend(); d.speed > 0 {
		stride := d.stride(b)
		if a > 0 {
			stride += (d.stride(a) - stride) * (1 - w)
		}
		if stride > 0 {
			d.phase = math.Mod(d.phase+dt*d.speed/stride, 1)
		}
	}
	d.samplePose()
}

// stride is the distance one cycle of gait i covers (m).
func (d *Driver) stride(i int) float64 {
	g := d.rig.Gaits[i]
	return g.Speed * d.rig.Clips[g.Clip].Duration
}

// blend returns the two gaits bracketing the current speed and the weight of
// the faster one.
func (d *Driver) blend() (a, b int, w float64) {
	gaits := d.rig.Gaits
	if len(gaits) == 1 || d.speed <= 0 {
		return 0, 0, 0
	}
	for i := 1; i < len(gaits); i++ {
		if d.speed <= gaits[i].Speed {
			return i - 1, i, (d.speed - gaits[i-1].Speed) / (gaits[i].Speed - gaits[i-1].Speed)
		}
	}
	n := len(gaits) - 1
	return n, n, 0
}

// clipTime is where gait i is sampled: the idle runs on its own clock, the
// moving gaits share one phase so their footfalls line up.
func (d *Driver) clipTime(i int) float32 {
	c := d.rig.Clips[d.rig.Gaits[i].Clip]
	if i == 0 {
		return float32(math.Mod(d.idleTime, c.Duration))
	}
	return float32(d.phase * c.Duration)
}

func (d *Driver) samplePose() {
	a, b, w := d.blend()
	d.rig.Clips[d.rig.Gaits[a].Clip].anim.Sample(d.clipTime(a), d.poseA)
	d.statesA = d.poseA.JointStates(d.statesA)
	if w > 0 && b != a {
		d.rig.Clips[d.rig.Gaits[b].Clip].anim.Sample(d.clipTime(b), d.poseB)
		d.statesB = d.poseB.JointStates(d.statesB)
	}
	root := vec.Pose{Pos: d.pos, Rot: vec.QuatAxisAngle(vec.New(0, 1, 0), d.heading*math.Pi/180)}
	for i := range d.rig.Joints {
		l := fromJoltState(d.statesA[i])
		if w > 0 && b != a {
			o := fromJoltState(d.statesB[i])
			l = vec.Pose{
				Pos: l.Pos.Add(o.Pos.Sub(l.Pos).Scale(w)),
				Rot: l.Rot.Slerp(o.Rot, w),
			}
		}
		d.Local[i] = l
		if p := d.rig.Joints[i].Parent; p >= 0 {
			d.World[i] = d.World[p].Mul(l)
			if i == d.head {
				d.turnHead(root.Rot, d.World[p].Rot)
			}
		} else {
			d.World[i] = root.Mul(l)
		}
	}
}

// turnHead applies HeadYaw/HeadPitch to the clip's head, about the axes of
// the body it stands on (root), whose neck is at rotation neck.
func (d *Driver) turnHead(root, neck vec.Quat) {
	w := &d.World[d.head]
	face := w.Rot.Mul(d.rig.Reference[d.head].Rot.Conj()).Rotate(vec.V{Z: -1})
	_, d.headDroop = YawPitch(root.Conj().Rotate(face))
	if d.HeadYaw == 0 && d.HeadPitch == 0 {
		return
	}
	turn := root.Mul(yawPitchQuat(d.HeadYaw, d.HeadPitch)).Mul(root.Conj())
	w.Rot = turn.Mul(w.Rot).Normalize()
	d.Local[d.head].Rot = neck.Conj().Mul(w.Rot).Normalize()
}

// HeadDroop is the pitch the clip itself gives the face (radians, + up).
func (d *Driver) HeadDroop() float64 { return d.headDroop }

// targetPose loads the current target into a Jolt pose: the root joint holds
// the full world pose (zero root offset), so the joint matrices are world
// matrices and the other joints hold their parent-relative motor targets.
func (d *Driver) targetPose() *jolt.SkeletonPose {
	if cap(d.states) < len(d.Local) {
		d.states = make([]jolt.JointState, len(d.Local))
	}
	d.states = d.states[:len(d.Local)]
	for i := range d.Local {
		if i == 0 {
			d.states[i] = toJoltState(d.World[0])
		} else {
			d.states[i] = toJoltState(d.Local[i])
		}
	}
	d.target.SetJointStates(d.states)
	d.target.SetRootOffset(jolt.Vec3{})
	d.target.CalculateJointMatrices()
	return d.target
}

// SampleClip returns the parent-relative pose of every joint in clip name at
// time t (seconds, wrapped), with joint 0 in model space.
func (r *Rig) SampleClip(name string, t float64, out []vec.Pose) []vec.Pose {
	c := r.Clips[name]
	if c == nil {
		return out[:0]
	}
	pose := jolt.NewSkeletonPose(r.anim.skeleton)
	defer pose.Destroy()
	c.anim.Sample(float32(math.Mod(t, c.Duration)), pose)
	states := pose.JointStates(nil)
	if cap(out) < len(states) {
		out = make([]vec.Pose, len(states))
	}
	out = out[:len(states)]
	for i, s := range states {
		out[i] = fromJoltState(s)
	}
	return out
}

// ModelPoses composes parent-relative joint poses into model space.
func (r *Rig) ModelPoses(local []vec.Pose) []vec.Pose {
	out := make([]vec.Pose, len(local))
	for i := range local {
		if p := r.Joints[i].Parent; p >= 0 {
			out[i] = out[p].Mul(local[i])
		} else {
			out[i] = local[i]
		}
	}
	return out
}
