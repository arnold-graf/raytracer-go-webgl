package scenestate

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/scenepack"
	"raytracer/internal/vec"
)

// switchedLamp has one of everything a state may change: parts that only one
// state has, a material, a turn, a light at a bulb's centre, a fire, a sound.
const switchedLamp = `
[state]
is_on = true

[[box]]
material = "diffuse"
pos = [-0.1, 0, -0.1]
size = [0.2, 2, 0.2]
on_use = 'toggle(is_on)'

[[box]] # rocker
material = "diffuse"
pos = [0.3, 1, 0]
size = [0.1, 0.1, 0.02]
rotate_x = 'is_on ? 30 : -30'

[[torus]] # tube
material = 'is_on ? "emit" : "diffuse"'
pos = [0, 1, 0]
major = 0.4
minor = 0.03
collision = false

# if is_on
[[cone]] # flame
material = "emit"
pos = [0, 2, 0]
anchor = [0.5, 0, 0.5]
width = 0.1
height = 0.2
collision = false
shadow = false

[[sphere]]
material = "emit"
center = [0, 2.5, 0]
radius = 0.05
collision = false

[[light]]
color = [1, 1, 1]
pos = [0, 2.5, 0]
brightness = 1

[[campfire]]
pos = [1, 0, 0]
# endif
`

func loadLamps(t *testing.T, lamp string) (*scene.Scene, *Manager) {
	t.Helper()
	dir := t.TempDir()
	top := ""
	for _, x := range []int{0, 10, 20} {
		top += "[[include]]\nfile = \"lamp.toml\"\ntransform_origin = [0, 0, 0]\nat = [" + itoa(x) + ", 0, 0]\n\n"
	}
	for name, text := range map[string]string{"lamp.toml": lamp, "scene.toml": top} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sc, err := sceneio.Load(filepath.Join(dir, "scene.toml"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(sc.Reactive)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Instantiate(sc); err != nil {
		t.Fatal(err)
	}
	return sc, mgr
}

// Switching an object must never rebuild the scene, and must leave the
// renderer with exactly what a rebuild would have given it.
func TestSwitchingUpdatesInPlace(t *testing.T) {
	sc, mgr := loadLamps(t, switchedLamp)
	pack := func(p *scenepack.Packer) *scenepack.Frame {
		return p.Pack(&camera.Camera{}, &render.View{Scene: sc}, 64, 40)
	}
	p := scenepack.NewPacker(4096)
	first := pack(p)
	prims, blockers := slices.Clone(first.Prims), slices.Clone(first.Blockers)
	gen, features := sc.Generation(), first.Features

	for step := 0; step < 4; step++ {
		for _, x := range []float64{10, 0, 20} {
			ia := sc.PickInteractable(vec.Ray{Origin: vec.New(x+0.01, 0.5, 1), Dir: vec.New(0.0001, 0.0001, -1).Normalize()})
			if ia == nil {
				t.Fatalf("step %d: nothing to use at x = %v", step, x)
			}
			if err := mgr.HandleInteract(sc, ia); err != nil {
				t.Fatal(err)
			}
			f := pack(p)
			if sc.Generation() != gen || f.StaticChanged {
				t.Fatalf("step %d, lamp %v: the scene was rebuilt", step, x)
			}
			if f.Features != features {
				t.Fatalf("step %d, lamp %v: shader features changed, which compiles new pipelines", step, x)
			}
			fresh := pack(scenepack.NewPacker(4096))
			if !slices.Equal(f.Prims, fresh.Prims) || !slices.Equal(f.Blockers, fresh.Blockers) {
				t.Fatalf("step %d, lamp %v: the update in place differs from a rebuild", step, x)
			}
		}
		lit, same := litLights(sc), slices.Equal(p.Pack(&camera.Camera{}, &render.View{Scene: sc}, 64, 40).Prims, prims)
		if on := step%2 == 1; on != (lit == 3) || on != same {
			t.Fatalf("step %d: %d of 3 lamps lit, primitives as at the start: %v", step, lit, same)
		}
	}
	if !slices.Equal(pack(p).Blockers, blockers) {
		t.Fatal("shadow copies differ after switching everything back on")
	}
}

// A hidden bulb must not sit where its lamp's shadow rays end.
func TestHiddenBulbClearsItsLight(t *testing.T) {
	sc, mgr := loadLamps(t, switchedLamp)
	at := sc.Lights[0].Pos
	if err := mgr.HandleInteract(sc, sc.PickInteractable(vec.Ray{Origin: vec.New(0.01, 0.5, 1), Dir: vec.New(0.0001, 0.0001, -1).Normalize()})); err != nil {
		t.Fatal(err)
	}
	for _, s := range sc.Spheres {
		if c := s.Xform.ToWorld(s.Center); c.Sub(at).Len() <= s.Radius {
			t.Fatalf("hidden bulb of radius %v still covers the light at %v", s.Radius, at)
		}
	}
}

// Something the player bumps into that comes and goes still takes a rebuild:
// collision is built from it.
func TestSwitchingCollisionRebuilds(t *testing.T) {
	sc, mgr := loadLamps(t, `
[state]
is_on = true

[[box]]
material = "diffuse"
pos = [-0.1, 0, -0.1]
size = [0.2, 2, 0.2]
on_use = 'toggle(is_on)'

# if is_on
[[box]]
material = "diffuse"
pos = [1, 0, 0]
size = [1, 2, 0.2]
# endif
`)
	gen := sc.Generation()
	ray := vec.Ray{Origin: vec.New(0.01, 0.5, 1), Dir: vec.New(0.0001, 0.0001, -1).Normalize()}
	if err := mgr.HandleInteract(sc, sc.PickInteractable(ray)); err != nil {
		t.Fatal(err)
	}
	if sc.Generation() == gen {
		t.Fatal("a wall went without the scene's collision hearing of it")
	}
}
