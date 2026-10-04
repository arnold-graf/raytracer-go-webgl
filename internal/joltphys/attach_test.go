package joltphys

import (
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// A screen panel and a light near a dynamic body ride on it only when they
// touch it; one sitting next to it on the same table stays put.
func TestAttachOnlyTouching(t *testing.T) {
	for _, tc := range []struct {
		name   string
		panelX float64
		want   bool
	}{
		{"touching", 0.1, true},
		{"beside", 0.45, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bottle := scene.DynamicBody{Name: "bottle", Boxes: [2]int{1, 2}}
			panel := scene.DynamicBody{Name: "screen_laptop", Boxes: [2]int{2, 3}}
			at := vec.New(tc.panelX, 0.3, 0)
			sc := &scene.Scene{
				Boxes: []scene.Box{{
					Min: vec.New(-5, 0, -5), Max: vec.New(5, 0.1, 5),
					Surface: scene.Surface{Mat: scene.MatDiffuse},
				}, {
					Min: vec.New(-0.05, 0.1, -0.05), Max: vec.New(0.05, 0.4, 0.05),
					Surface: scene.Surface{Mat: scene.MatDiffuse},
				}, {
					Min: vec.New(-0.1, -0.05, -0.005), Max: vec.New(0.1, 0.05, 0.005),
					Surface: scene.Surface{Mat: scene.MatDiffuse, Xform: scene.Translation(at)},
				}},
				Lights: []scene.Light{{Pos: at, Color: vec.New(1, 1, 1), Radius: 0.01}},
				PhysicsGroups: []scene.PhysicsGroup{{
					Name: "bottle",
					Spec: scene.PhysicsSpec{Mode: scene.PhysicsCompound, MassKg: 0.4, Sleep: true},
					Body: bottle,
				}},
				DynamicBodies: []scene.DynamicBody{bottle, panel},
			}
			cfg := camera.DefaultConfig()
			cfg.JoltPhysics = true
			w, err := NewWorldFromScene(sc, vec.New(-3, cfg.EyeHeight+0.1, 0), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Destroy()
			if got := w.isBoxBound(2); got != tc.want {
				t.Fatalf("panel bound = %v, want %v", got, tc.want)
			}
			if got := w.isLightBound(0); got != tc.want {
				t.Fatalf("light bound = %v, want %v", got, tc.want)
			}
		})
	}
}
