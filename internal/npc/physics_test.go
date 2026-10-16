package npc

import (
	"math"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/joltphys"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// The app's lifecycle: ragdolls join a Jolt world built from the scene, walk
// with it, survive the world being rebuilt (scene reload), and stand on the
// floor collider instead of sinking through it.
func TestRagdollsFollowAgentsAcrossWorldRebuild(t *testing.T) {
	sc := &scene.Scene{
		Boxes: []scene.Box{{Min: vec.V{X: -10, Y: -0.2, Z: -10}, Max: vec.V{X: 10, Y: 0, Z: 10}}},
	}
	sc.NPCSpawns = []scene.NPCSpawn{{Rig: testRig(t), Speed: 1.44, Heading: 0}}
	m := NewManager()
	defer m.Destroy()
	world := FootWorld(sc)
	if err := m.Instantiate(sc, world); err != nil {
		t.Fatal(err)
	}

	newWorld := func() *joltphys.World {
		w, err := joltphys.NewWorldFromScene(sc, vec.V{X: 8, Y: 1.6, Z: 8}, camera.DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		if err := m.AttachPhysics(w.PhysicsSystem()); err != nil {
			t.Fatal(err)
		}
		return w
	}
	run := func(w *joltphys.World, ticks int) {
		for i := 0; i < ticks; i++ {
			m.Update(sc, world, 1.0/60)
			w.Step(sc)
		}
		m.Update(sc, world, 0)
	}

	w := newWorld()
	run(w, 90)
	m.DetachPhysics()
	w.Destroy()

	w = newWorld()
	defer w.Destroy()
	defer m.DetachPhysics()
	run(w, 90)

	a := &m.agents[0]
	if a.Ragdoll == nil {
		t.Fatal("agent lost its ragdoll after the rebuild")
	}
	shown := m.JointPoses(0)
	if d := shown[0].Pos.Sub(a.Driver.World[0].Pos).Len(); d > 0.05 {
		t.Fatalf("simulated pelvis %.3f m from the driver's", d)
	}
	if z := shown[0].Pos.Z; math.Abs(z+3*1.44) > 0.1 {
		t.Fatalf("after 3 s at 1.44 m/s the pelvis is at z=%.2f, want %.2f", z, -3*1.44)
	}
	for j, p := range shown {
		if p.Pos.Y < -0.02 {
			t.Fatalf("joint %s sank to y=%.3f", a.Rig.Joints[j].Name, p.Pos.Y)
		}
	}
}
