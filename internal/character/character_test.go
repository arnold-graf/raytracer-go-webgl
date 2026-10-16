package character_test

import (
	"math"
	"testing"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/character"
	"raytracer/internal/character/chartest"
	"raytracer/internal/joltphys"
	"raytracer/internal/vec"
)

type flatWorld struct{}

func (flatWorld) GroundHeight(x, z, headY float64) float64 { return 0 }
func (flatWorld) GroundNormal(x, z, headY float64) vec.V   { return vec.V{Y: 1} }

func loadBiped(t testing.TB) *character.Rig {
	t.Helper()
	r, err := character.LoadRig(chartest.Biped(t), "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func near(a, b vec.V, tol float64) bool { return a.Sub(b).Len() <= tol }

func TestLoadRigImportsReferencePose(t *testing.T) {
	r := loadBiped(t)
	if math.Abs(r.HipHeight-0.9) > 1e-4 {
		t.Fatalf("hip height = %v, want 0.9", r.HipHeight)
	}
	thigh, calf, foot := r.JointIndex("thigh_l"), r.JointIndex("calf_l"), r.JointIndex("foot_l")
	// The source faces +Z; the rig faces -Z, so the left leg is on -X.
	if p := r.Reference[thigh].Pos; !near(p, vec.New(-0.1, 0.9, 0), 1e-4) {
		t.Fatalf("thigh_l at %+v, want (-0.1, 0.9, 0)", p)
	}
	if p := r.Reference[foot].Pos; !near(p, vec.New(-0.1, 0.05, 0), 1e-4) {
		t.Fatalf("foot_l at %+v, want (-0.1, 0.05, 0)", p)
	}
	if l := r.Joints[thigh].Length; math.Abs(l-0.45) > 1e-4 {
		t.Fatalf("thigh length = %v, want 0.45", l)
	}
	if l := r.Joints[calf].Length; math.Abs(l-0.4) > 1e-4 {
		t.Fatalf("calf length = %v, want 0.4", l)
	}
	if len(r.Joints[foot].Shapes) != 1 || r.Joints[foot].Shapes[0].Kind != character.ShapeBox {
		t.Fatalf("foot shapes = %+v", r.Joints[foot].Shapes)
	}
}

func TestDriverWalksAlongHeadingAndSwingsLegs(t *testing.T) {
	r := loadBiped(t)
	d := character.NewDriver(r, vec.V{}, 0, 1.44, flatWorld{})
	defer d.Destroy()
	knee := r.JointIndex("calf_l")
	minZ, maxZ := math.Inf(1), math.Inf(-1)
	for i := 0; i < 60; i++ {
		d.Update(1.0/60, flatWorld{})
		rel := d.World[knee].Pos.Z - d.HipPos().Z
		minZ, maxZ = math.Min(minZ, rel), math.Max(maxZ, rel)
	}
	if z := d.HipPos().Z; math.Abs(z+1.44) > 0.02 {
		t.Fatalf("after 1 s at 1.44 m/s heading 0 the hip is at z=%.3f, want -1.44", z)
	}
	// ±25° thigh swing at 0.45 m: the knee travels about ±0.19 m.
	if swing := maxZ - minZ; swing < 0.3 {
		t.Fatalf("knee swing %.3f m, want the walk clip to move the leg", swing)
	}
	d.SetSpeed(0)
	d.Update(1.0/60, flatWorld{})
	if p := d.World[knee].Pos; math.Abs(p.Z-d.HipPos().Z) > 0.01 {
		t.Fatalf("idle knee %.3f m off the hip line", p.Z-d.HipPos().Z)
	}
}

// The ragdoll on a floor, its pelvis kinematic, must follow the walk clip
// through its motors.
func TestRagdollTracksWalkClip(t *testing.T) {
	if err := joltphys.Init(); err != nil {
		t.Fatal(err)
	}
	r := loadBiped(t)
	ps := jolt.NewPhysicsSystem()
	defer ps.Destroy()
	bi := ps.GetBodyInterface()
	floorShape := jolt.CreateBox(jolt.Vec3{X: 50, Y: 0.5, Z: 50})
	defer floorShape.Destroy()
	floor := bi.CreateBodyEx(floorShape, jolt.Vec3{Y: -0.5}, jolt.QuatIdentity(), jolt.MotionTypeStatic, false, 0, 0.8, 0, true)
	defer bi.RemoveAndDestroy(floor)

	d := character.NewDriver(r, vec.V{}, 0, 1.44, flatWorld{})
	defer d.Destroy()
	rd, err := character.NewRagdoll(d, ps, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Destroy()

	const dt = 1.0 / 60
	var poses []vec.Pose
	worst, sum, n := 0.0, 0.0, 0
	for i := 0; i < 180; i++ {
		d.Update(dt, flatWorld{})
		rd.Drive(d, dt)
		ps.Update(dt)
		if i < 30 {
			continue // settle
		}
		poses = rd.Poses(poses)
		for j := range r.Joints {
			e := poses[j].Pos.Sub(d.World[j].Pos).Len()
			worst = math.Max(worst, e)
			sum += e
			n++
		}
	}
	// The test clip reverses its swing abruptly at each key, so the feet
	// overshoot briefly there; on average the bodies must sit on the clip.
	if mean := sum / float64(n); worst > 0.15 || mean > 0.02 {
		t.Fatalf("ragdoll joints off the clip by %.3f m on average, %.3f m at worst", mean, worst)
	}
}
