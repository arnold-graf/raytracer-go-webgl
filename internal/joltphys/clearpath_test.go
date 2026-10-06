package joltphys

import (
	"math"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func TestClearPathStopsAtFloor(t *testing.T) {
	sc := &scene.Scene{Boxes: []scene.Box{{
		Min: vec.New(-5, -0.2, -5), Max: vec.New(5, 0, 5),
		Surface: scene.Surface{Mat: scene.MatDiffuse},
	}}}
	cfg := camera.DefaultConfig()
	cfg.JoltPhysics = true
	w, err := NewWorldFromScene(sc, vec.New(3, cfg.EyeHeight, 3), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Destroy()

	eye := vec.New(0, 1.3, 0)
	clear := vec.New(0.5, 1.0, 0)
	if got := w.ClearPath(eye, clear, 0.3); got.Sub(clear).Len() > 1e-9 {
		t.Fatalf("clear target moved to %v", got)
	}
	// Straight down into the floor: the sphere has to stop resting on it.
	got := w.ClearPath(eye, vec.New(0, -0.1, 0), 0.3)
	if math.Abs(got.Y-0.29) > 0.02 {
		t.Fatalf("stopped at y %.3f, want about 0.29 (radius above the floor)", got.Y)
	}
}
