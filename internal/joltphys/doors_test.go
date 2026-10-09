package joltphys

import (
	"math"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/door"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// An open double door must leave its doorway passable: each leaf's collider
// has to turn with the leaf about its own hinge, not slide sideways with the
// centroid of both leaves still in its closed orientation.
func TestOpenDoubleDoorClearsDoorway(t *testing.T) {
	sc := &scene.Scene{
		Boxes: []scene.Box{
			{Min: vec.New(-1, 0, -0.03), Max: vec.New(0, 2.5, 0.03)}, // left leaf
			{Min: vec.New(0, 0, -0.03), Max: vec.New(1, 2.5, 0.03)},  // right leaf
		},
		DoorSpecs: []scene.DoorSpec{{
			ID:         "double",
			Kind:       "double",
			Hinge:      vec.New(-1, 0, 0),
			HingeRight: vec.New(1, 0, 0),
			Axis:       "y",
			OpenAngle:  math.Pi / 2,
			Swing:      "one_way",
			OpenSign:   1,
			Speed:      100,
			CanClose:   true,
			Panels: []scene.DoorPanelGeom{
				{Boxes: [2]int{0, 1}},
				{Boxes: [2]int{1, 2}},
			},
		}},
	}
	mgr := door.NewManager()
	if err := mgr.Instantiate(sc); err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	sc.SetDoorGhost(mgr.GhostBox)

	cfg := camera.DefaultConfig()
	far := vec.New(0, cfg.EyeHeight, -20)
	w, err := NewWorldFromScene(sc, far, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Destroy()

	feetY, headY, r, step := 0.0, 2.0, 0.3, 0.45
	w.SyncKinematicDoors(sc, mgr)
	if !w.Blocked(0, 0, feetY, headY, r, step) {
		t.Fatal("closed double door should block its doorway")
	}

	if !mgr.Toggle(sc, "double", far) {
		t.Fatal("toggle did not open the door")
	}
	for i := 0; i < 200; i++ {
		mgr.Update(sc, far, feetY, headY, 1.0/60)
	}
	w.SyncKinematicDoors(sc, mgr)

	for _, z := range []float64{-0.5, 0, 0.5} {
		if w.Blocked(0, z, feetY, headY, r, step) {
			t.Fatalf("open double door still blocks the doorway at (0, %v)", z)
		}
	}
	// Each open leaf now stands square to the wall at its hinge.
	leftOpen := w.Blocked(-1, 0.5, feetY, headY, r, step) || w.Blocked(-1, -0.5, feetY, headY, r, step)
	rightOpen := w.Blocked(1, 0.5, feetY, headY, r, step) || w.Blocked(1, -0.5, feetY, headY, r, step)
	if !leftOpen || !rightOpen {
		t.Fatalf("open leaves should block beside their hinges (left %v, right %v)", leftOpen, rightOpen)
	}
}
