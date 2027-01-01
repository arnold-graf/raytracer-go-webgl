package app

import (
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/scenepack"
	"raytracer/internal/vec"
)

func fromRepoRoot(t *testing.T) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Join(wd, "..", "..")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
}

// Raising and lowering the torch or the spyglass must never make the renderer
// rebuild the scene: in a large level that is a second-long freeze.
func TestHandheldsNeverRebuildTheScene(t *testing.T) {
	fromRepoRoot(t)
	sc := &scene.Scene{Boxes: []scene.Box{{Min: vec.New(-5, -1, -5), Max: vec.New(5, 0, 5)}}}
	var torch Torch
	var glass Spyglass
	if err := glass.Init(sc); err != nil {
		t.Fatal(err)
	}
	if err := torch.Init(sc); err != nil {
		t.Fatal(err)
	}
	cam := camera.New()
	p := scenepack.NewPacker(64)
	frame := func() *scenepack.Frame { return p.Pack(cam, &render.View{Scene: sc}, 64, 40) }
	frame()
	gen := sc.Generation()
	fires := func() int { return len(scenepack.PackCampfireParams(sc)) }
	radius := func() float64 {
		b, ok := torch.held.body()
		if !ok {
			t.Fatal("torch is not in the scene")
		}
		return sc.Cylinders[b.Cylinders[0]].Radius
	}
	if fires() != 0 || radius() > heldHiddenSize {
		t.Fatalf("lowered torch is visible: %d fires, radius %g", fires(), radius())
	}
	full := torch.held.parts.cylinders[0].Radius
	for round := 0; round < 2; round++ {
		for _, up := range []bool{true, false} {
			torch.Toggle()
			glass.Toggle()
			sent := false
			for i := 0; i < 60; i++ {
				cam.Pos.X += 0.01
				torch.Update(cam, 1.0/60)
				glass.Update(cam, 1.0/60)
				f := frame()
				if f.StaticChanged {
					t.Fatalf("round %d, up=%v, step %d: whole scene repacked", round, up, i)
				}
				sent = sent || len(f.Writes) > 0
			}
			if !sent {
				t.Fatalf("up=%v: the move never reached the renderer", up)
			}
			wantFires, wantRadius := 0, heldHiddenSize
			if up {
				wantFires, wantRadius = 1, full
			}
			if fires() != wantFires || radius() != wantRadius {
				t.Fatalf("up=%v: %d fires, radius %g; want %d, %g", up, fires(), radius(), wantFires, wantRadius)
			}
			if (glass.MaxBounceDepth() > 0) != up {
				t.Fatalf("up=%v: spyglass bounce depth %d", up, glass.MaxBounceDepth())
			}
		}
	}
	if sc.Generation() != gen {
		t.Fatal("scene generation changed")
	}
}

// A level part that changes size moves every primitive after it.
func TestHandheldSurvivesSplice(t *testing.T) {
	sc := &scene.Scene{Cylinders: []scene.Cylinder{{Radius: 5, YMax: 1}}}
	h := handheld{name: "x"}
	h.mount(sc, heldParts{cylinders: []scene.Cylinder{{Radius: 2, YMax: 1}}})
	span := scene.ReactiveSpan{Cylinders: [2]int{0, 1}}
	scene.SpliceFragment(sc, &span, &scene.Scene{Cylinders: []scene.Cylinder{{Radius: 6, YMax: 1}, {Radius: 7, YMax: 1}}})
	h.show(nil, nil, nil)
	if len(sc.Cylinders) != 3 || sc.Cylinders[0].Radius != 6 || sc.Cylinders[1].Radius != 7 || sc.Cylinders[2].Radius != 2 {
		t.Fatalf("object written over the level: %+v", sc.Cylinders)
	}
}
