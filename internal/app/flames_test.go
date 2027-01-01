package app

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/scenepack"
	"raytracer/internal/scenestate"
	"raytracer/internal/vec"
)

// Flames near the player sway, in place, and a candle that is blown out and lit
// again meanwhile still does what it should, without a rebuild either.
func TestFlamesSwayInPlace(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	candle := write("candle.toml", `
[state]
is_on = true
[[cylinder]]
on_use = 'toggle(is_on)'
hint = "candle"
material = "diffuse"
albedo = [1, 1, 1]
pos = [0, 0, 0]
width = 0.1
height = 0.1
# if is_on
[[sphere]]
material = "emit"
albedo = [1, 1, 1]
center = [0, 0.12, 0]
radius = 0.015
flame_foot = 0.005
collision = false
[[cylinder]]
material = "emit"
albedo = [1, 1, 1]
pos = [0, 0.12, 0]
width = 0.03
height = 0.06
flame_foot = 0.02
collision = false
# endif
`)
	text := ""
	for _, at := range []string{"[0, 1, 0]", "[40, 1, 0]"} {
		text += fmt.Sprintf("[[include]]\nfile = %q\ntransform_origin = [0, 0, 0]\nat = %s\nrotate_y = 30\n", candle, at)
	}
	sc, err := sceneio.Load(write("level.toml", text))
	if err != nil {
		t.Fatal(err)
	}
	m, err := scenestate.NewManager(sc.Reactive)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Reserve(sc); err != nil {
		t.Fatal(err)
	}
	if err := m.Instantiate(sc); err != nil {
		t.Fatal(err)
	}
	found := sc.Flames()
	if len(found.Spheres) == 0 || len(found.Cylinders) != 2 {
		t.Fatalf("flame parts found: %+v", found)
	}
	tip := func(k int) vec.V {
		c := sc.Cylinders[found.Cylinders[k]]
		return c.Xform.ToWorld(vec.New(c.CX, c.YMax, c.CZ))
	}
	lit := func(k int) bool { return sc.Cylinders[found.Cylinders[k]].Radius > 1e-3 }
	restNear, restFar := tip(0), tip(1)

	cam := camera.New()
	cam.Pos = vec.New(0, 1, 1)
	pk := scenepack.NewPacker(64)
	pk.Pack(cam, &render.View{Scene: sc}, 64, 40)
	var f Flames
	run := func(what string) (moved float64) {
		t.Helper()
		for i := 0; i < 60; i++ {
			f.Update(sc, cam, 1.0/60)
			if pk.Pack(cam, &render.View{Scene: sc}, 64, 40).StaticChanged {
				t.Fatalf("%s: whole scene repacked", what)
			}
			if d := tip(0).Sub(restNear).Len(); d > moved {
				moved = d
			}
		}
		return moved
	}
	if d := run("burning"); d < 0.001 || d > 0.05 {
		t.Fatalf("the near flame's tip moved by %g m", d)
	}
	if tip(1) != restFar {
		t.Fatal("a flame 40 m away moved")
	}
	toggle := func() {
		t.Helper()
		var ia *scene.Interactable
		for i := range sc.Interactables {
			if sc.Interactables[i].Hint == "candle" {
				ia = &sc.Interactables[i]
				break
			}
		}
		if err := m.HandleInteract(sc, ia); err != nil {
			t.Fatal(err)
		}
	}
	toggle()
	run("blown out")
	if lit(0) || !lit(1) {
		t.Fatalf("blown out: near flame lit %v, far flame lit %v", lit(0), lit(1))
	}
	toggle()
	if d := run("lit again"); !lit(0) || d < 0.001 || d > 0.05 {
		t.Fatalf("lit again: lit %v, moved by %g m", lit(0), d)
	}
	cam.Pos = vec.New(0, 1, 20)
	run("walking away")
	if d := tip(0).Sub(restNear).Len(); d > 1e-9 {
		t.Fatalf("a flame left behind stays bent, by %g m", d)
	}
}
