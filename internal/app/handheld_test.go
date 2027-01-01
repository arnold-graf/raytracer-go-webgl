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

// Raising, lowering and changing what the player holds must never make the
// renderer rebuild the scene: in a large level that is a second-long freeze.
func TestHandheldsNeverRebuildTheScene(t *testing.T) {
	fromRepoRoot(t)
	sc := &scene.Scene{Boxes: []scene.Box{{Min: vec.New(-5, -1, -5), Max: vec.New(5, 0, 5)}}}
	var lights HandLights
	var glass Spyglass
	if err := glass.Init(sc); err != nil {
		t.Fatal(err)
	}
	if err := lights.Init(sc); err != nil {
		t.Fatal(err)
	}
	cam := camera.New()
	p := scenepack.NewPacker(64)
	frame := func() *scenepack.Frame { return p.Pack(cam, &render.View{Scene: sc}, 64, 40) }
	frame()
	gen := sc.Generation()
	// visible is the light whose parts are at full size, "" for none.
	visible := func() string {
		out := ""
		for _, l := range lights.lights {
			n, full := 0, 0
			for _, p := range l.parts {
				b, ok := p.held.body()
				if !ok {
					t.Fatalf("%s is not in the scene", p.held.name)
				}
				for i, c := range p.held.parts.cylinders {
					n++
					if sc.Cylinders[b.Cylinders[0]+i].Radius > c.Radius/2 {
						full++
					}
				}
			}
			if full == n {
				out += l.name
			} else if full != 0 {
				t.Fatalf("%s: %d of %d parts visible", l.name, full, n)
			}
		}
		return out
	}
	fires := func() int { return len(scenepack.PackCampfireParams(sc)) }
	if visible() != "" || fires() != 0 {
		t.Fatalf("lowered light is visible: %q, %d fires", visible(), fires())
	}
	steps := []struct {
		do   func()
		want string
	}{
		{lights.Toggle, "lighter"},
		{lights.Toggle, ""},
		{lights.Toggle, "lighter"},
		{lights.Next, "torch"},
		{lights.Toggle, ""},
		{lights.Next, "lighter"},
		{lights.Toggle, ""},
	}
	for n, step := range steps {
		step.do()
		glass.Toggle()
		sent := false
		for i := 0; i < 90; i++ {
			cam.Pos.X += 0.01
			lights.Update(cam, 1.0/60)
			glass.Update(cam, 1.0/60)
			f := frame()
			if f.StaticChanged {
				t.Fatalf("step %d, frame %d: whole scene repacked", n, i)
			}
			sent = sent || len(f.Writes) > 0
			if fires() > 1 {
				t.Fatalf("step %d, frame %d: two lights burn at once", n, i)
			}
		}
		if !sent {
			t.Fatalf("step %d: the move never reached the renderer", n)
		}
		wantFires := 0
		if step.want != "" {
			wantFires = 1
		}
		if visible() != step.want || fires() != wantFires {
			t.Fatalf("step %d: %q visible with %d fires, want %q with %d", n, visible(), fires(), step.want, wantFires)
		}
		if (glass.MaxBounceDepth() > 0) != (n%2 == 0) {
			t.Fatalf("step %d: spyglass bounce depth %d", n, glass.MaxBounceDepth())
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
