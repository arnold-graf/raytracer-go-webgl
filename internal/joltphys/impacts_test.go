package joltphys

import (
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func TestImpactsHeardOnLandingNotAtRestOrRelease(t *testing.T) {
	for _, mat := range []int{scene.MatDiffuse, scene.MatGlass} {
		crate := scene.DynamicBody{Name: "crate", Boxes: [2]int{1, 2}}
		sc := &scene.Scene{
			Boxes: []scene.Box{{
				Min:     vec.New(-20, 0, -20),
				Max:     vec.New(20, 0.1, 20),
				Surface: scene.Surface{Mat: scene.MatDiffuse},
			}, {
				Min:     vec.New(-0.15, 0.1, -0.15),
				Max:     vec.New(0.15, 0.4, 0.15),
				Surface: scene.Surface{Mat: mat},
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
		step := func(n int) []Impact {
			for i := 0; i < n; i++ {
				w.UpdatePlayer(cam, camera.Move{}, 0.1)
			}
			return w.TakeImpacts()
		}

		if hits := step(90); len(hits) != 0 {
			t.Fatalf("mat %d: resting crate made %d impacts: %+v", mat, len(hits), hits)
		}
		pose, ok := w.Hold(crate)
		if !ok {
			t.Fatal("Hold failed")
		}
		up := scene.Translation(vec.New(0, 1.5, 0)).Compose(pose)
		w.Release(sc, crate, up, vec.New(3, 2, 0))
		if hits := step(10); len(hits) != 0 {
			t.Fatalf("mat %d: throw itself made impacts: %+v", mat, hits)
		}
		hits := step(110)
		if len(hits) == 0 {
			t.Fatalf("mat %d: thrown crate landed without an impact", mat)
		}
		if hits[0].Speed < 3 {
			t.Fatalf("mat %d: first landing speed %.2f m/s, want a hard hit", mat, hits[0].Speed)
		}
		if hits[0].Glass != (mat == scene.MatGlass) {
			t.Fatalf("mat %d: impact Glass = %v", mat, hits[0].Glass)
		}
		w.Destroy()
	}
}
