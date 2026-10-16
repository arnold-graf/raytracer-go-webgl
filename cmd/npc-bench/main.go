// npc-bench times NPC update + Jolt step for N humanoid ragdolls walking
// on a floor (one process, prints per-round timings).
package main

import (
	"fmt"
	"time"

	"raytracer/internal/camera"
	"raytracer/internal/joltphys"
	"raytracer/internal/npc"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func main() {
	sc := &scene.Scene{Boxes: []scene.Box{{Min: vec.V{X: -30, Y: -0.2, Z: -30}, Max: vec.V{X: 30, Y: 0, Z: 30}}}}
	for i := 0; i < 10; i++ {
		x := float64(i)*1.5 - 7
		sc.NPCSpawns = append(sc.NPCSpawns, scene.NPCSpawn{Rig: "data/rigs/humanoid.yaml", Pos: vec.V{X: x, Z: 8}, Speed: 1.2,
			Patrol: []vec.V{{X: x, Z: 8}, {X: x, Z: -8}}})
	}
	m := npc.NewManager()
	fw := npc.FootWorld(sc)
	if err := m.Instantiate(sc, fw); err != nil {
		panic(err)
	}
	w, err := joltphys.NewWorldFromScene(sc, vec.V{X: 25, Y: 1.6, Z: 25}, camera.DefaultConfig())
	if err != nil {
		panic(err)
	}
	if err := m.AttachPhysics(w.PhysicsSystem()); err != nil {
		panic(err)
	}
	for round := 0; round < 5; round++ {
		var upd, step time.Duration
		const ticks = 120
		for i := 0; i < ticks; i++ {
			t0 := time.Now()
			m.Update(sc, fw, 1.0/60)
			t1 := time.Now()
			w.Step(sc)
			upd += t1.Sub(t0)
			step += time.Since(t1)
		}
		fmt.Printf("round %d: npc update %.3f ms/tick, jolt step %.3f ms/tick (10 ragdolls x 16 bodies)\n", round, float64(upd.Microseconds())/1000/ticks, float64(step.Microseconds())/1000/ticks)
	}
}
