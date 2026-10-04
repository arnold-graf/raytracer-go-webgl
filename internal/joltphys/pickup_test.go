package joltphys

import (
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func TestHoldPlaceRelease(t *testing.T) {
	crate := scene.DynamicBody{Name: "crate", Boxes: [2]int{1, 2}}
	sc := &scene.Scene{
		Boxes: []scene.Box{{
			Min:     vec.New(-20, 0, -20),
			Max:     vec.New(20, 0.1, 20),
			Surface: scene.Surface{Mat: scene.MatDiffuse},
		}, {
			Min:     vec.New(-0.15, 0.1, -0.15),
			Max:     vec.New(0.15, 0.4, 0.15),
			Surface: scene.Surface{Mat: scene.MatDiffuse},
		}},
		PhysicsGroups: []scene.PhysicsGroup{{
			Name: "crate",
			Spec: scene.PhysicsSpec{Mode: scene.PhysicsCompound, MassKg: 2.0, Friction: 0.5, Sleep: true},
			Body: crate,
		}},
		DynamicBodies: []scene.DynamicBody{crate},
	}
	cfg := camera.DefaultConfig()
	cfg.JoltPhysics = true
	cam := camera.New()
	cam.SetConfig(cfg)
	cam.Pos = vec.New(-5, cfg.EyeHeight+0.1, 0)
	w, err := NewWorldFromScene(sc, cam.Pos, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Destroy()

	center := func() vec.V {
		mn, mx := sc.Boxes[1].WorldBounds()
		return mn.Add(mx).Scale(0.5)
	}
	pose, ok := w.Hold(crate)
	if !ok {
		t.Fatal("Hold failed")
	}
	if d := pose.Translation().Sub(center()).Len(); d > 1e-3 {
		t.Fatalf("held pose %v is %.4f from the crate's centre %v", pose.Translation(), d, center())
	}
	if _, ok := w.Hold(crate); ok {
		t.Fatal("second Hold of the same body succeeded")
	}

	up := scene.Translation(vec.New(0, 2, 0)).Compose(pose)
	if !w.PlaceHeld(sc, crate, up) {
		t.Fatal("PlaceHeld moved nothing")
	}
	// Held bodies are out of the simulation: stepping must not move it.
	for i := 0; i < 5; i++ {
		w.UpdatePlayer(cam, camera.Move{}, 0.1)
	}
	held := center()
	if d := held.Sub(pose.Translation().Add(vec.New(0, 2, 0))).Len(); d > 1e-3 {
		t.Fatalf("held crate at %v, want 2 above where it was picked up", held)
	}

	if !w.Release(sc, crate, up, vec.New(4, 0, 0)) {
		t.Fatal("Release failed")
	}
	// A quarter of a second: 1 m along at 4 m/s, and about 0.3 m of drop.
	for i := 0; i < 15; i++ {
		w.UpdatePlayer(cam, camera.Move{}, 0.1)
	}
	thrown := center()
	if thrown.X > held.X+1.3 {
		t.Fatalf("thrown crate x %.3f after 0.25 s at 4 m/s, want about %.3f: rigid bodies must run on real time", thrown.X, held.X+1)
	}
	if thrown.X < held.X+0.5 {
		t.Fatalf("thrown crate x %.3f, want it well past %.3f", thrown.X, held.X)
	}
	if thrown.Y >= held.Y {
		t.Fatalf("thrown crate y %.3f, want it falling from %.3f", thrown.Y, held.Y)
	}
}
