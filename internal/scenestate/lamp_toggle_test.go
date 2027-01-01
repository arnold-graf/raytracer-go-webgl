package scenestate

import (
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/interactlight"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
)

// stateLamp is a lamp whose light, and that light's own use handler, only
// exist while it is on: turning it off removes an interactable.
const stateLamp = `
[state]
is_on = true

[[box]]
material = "diffuse"
pos = [-0.1, 0, -0.1]
size = [0.2, 2, 0.2]
on_use = 'toggle(is_on)'

# if is_on
[[light]]
color = [1, 1, 1]
pos = [0, 2.5, 0]
brightness = 1
on_use = 'toggle(is_on)'
# endif
`

// Using one lamp must toggle that lamp, also after an earlier lamp's
// light came and went and moved every later interactable along.
func TestLampToggleHitsTheLampUsed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lamp.toml"), []byte(stateLamp), 0o644); err != nil {
		t.Fatal(err)
	}
	scenePath := filepath.Join(dir, "scene.toml")
	top := ""
	for _, x := range []int{0, 10, 20, 30} {
		top += "[[include]]\nfile = \"lamp.toml\"\ntransform_origin = [0, 0, 0]\nat = [" + itoa(x) + ", 0, 0]\n\n"
	}
	if err := os.WriteFile(scenePath, []byte(top), 0o644); err != nil {
		t.Fatal(err)
	}
	sc, err := sceneio.Load(scenePath)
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

	use := func(x float64) {
		t.Helper()
		ray := vec.Ray{Origin: vec.New(x+0.01, 1, 1), Dir: vec.New(0.0001, 0.0001, -1).Normalize()}
		ia := sc.PickInteractable(ray)
		if ia == nil {
			t.Fatalf("nothing to use at lamp x = %v", x)
		}
		if err := mgr.HandleInteract(sc, ia); err != nil {
			t.Fatal(err)
		}
	}
	litAt := func() map[int]bool {
		out := map[int]bool{}
		for _, l := range sc.Lights {
			if l.Color.LenSq() > 0 {
				out[int(l.Pos.X+0.5)] = true
			}
		}
		return out
	}
	want := func(step string, on ...int) {
		t.Helper()
		got := litAt()
		if len(got) != len(on) {
			t.Fatalf("%s: lamps lit at %v, want %v", step, got, on)
		}
		for _, x := range on {
			if !got[x] {
				t.Fatalf("%s: lamps lit at %v, want %v", step, got, on)
			}
		}
	}

	use(0)
	want("lamp 0 off", 10, 20, 30)
	use(20)
	want("then lamp 20 off", 10, 30)
	use(0)
	want("lamp 0 back on", 0, 10, 30)
	use(30)
	want("then lamp 30 off", 0, 10)
	use(20)
	want("lamp 20 back on", 0, 10, 20)
	if !sceneHasLightBodies(sc) {
		t.Fatal("lit lamps lost their state light bodies")
	}
}

// sceneHasLightBodies reports whether every light rides a dynamic body, the
// way the renderer learns that a state light can change.
func sceneHasLightBodies(sc *scene.Scene) bool {
	for i := range sc.Lights {
		found := false
		for _, b := range sc.DynamicBodies {
			if i >= b.Lights[0] && i < b.Lights[1] {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// litLights counts the lights that give light: one that is off stays in the
// scene, dark.
func litLights(sc *scene.Scene) int {
	n := 0
	for i := range sc.Lights {
		if sc.Lights[i].Color.LenSq() > 0 {
			n++
		}
	}
	return n
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

// A state lamp's light coming and going moves the interactive lights after it
// to new light and interactable indices; each must keep its own on/off.
func TestInteractiveLightsKeepStateAcrossLampToggle(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lamp.toml"), []byte(stateLamp), 0o644); err != nil {
		t.Fatal(err)
	}
	top := "[[include]]\nfile = \"lamp.toml\"\ntransform_origin = [0, 0, 0]\nat = [0, 0, 0]\n\n"
	for _, x := range []int{10, 20, 30} {
		top += "[[light]]\ninteractive = true\ncolor = [1, 1, 1]\nbrightness = 1\npos = [" + itoa(x) + ", 2.5, 0]\n\n"
	}
	scenePath := filepath.Join(dir, "scene.toml")
	if err := os.WriteFile(scenePath, []byte(top), 0o644); err != nil {
		t.Fatal(err)
	}
	sc, err := sceneio.Load(scenePath)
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
	lights := interactlight.NewManager()
	skip := func(i int) bool { return mgr.IsStateLight(i) }
	lights.Instantiate(sc, skip)

	lightAt := func(x float64) int {
		for i, l := range sc.Lights {
			if l.Pos.X == x && !mgr.IsStateLight(i) {
				return i
			}
		}
		t.Fatalf("no interactive light at x = %v", x)
		return -1
	}
	iaIdx, _ := sc.LightInteractIndex(lightAt(20))
	lights.ToggleInteract(&sc.Interactables[iaIdx])
	for i := 0; i < 120; i++ {
		lights.Update(sc, 1.0/60)
	}

	ray := vec.Ray{Origin: vec.New(0.01, 1, 1), Dir: vec.New(0.0001, 0.0001, -1).Normalize()}
	if err := mgr.HandleInteract(sc, sc.PickInteractable(ray)); err != nil {
		t.Fatal(err)
	}
	if litLights(sc) != 2 {
		t.Fatalf("%d lights lit, want 2: the lamp's and one other are off", litLights(sc))
	}
	lights.Rebind(sc, skip)
	for i := 0; i < 120; i++ {
		lights.Update(sc, 1.0/60)
	}
	wantDark := func(step string, off float64) {
		t.Helper()
		for _, x := range []float64{10, 20, 30} {
			dark := sc.Lights[lightAt(x)].Color.Len() < 1e-6
			if dark != (x == off) {
				t.Fatalf("%s: light at x = %v dark = %v, want only %v dark", step, x, dark, off)
			}
		}
	}
	wantDark("after the lamp toggle", 20)

	// The agents must still know which of them is off: switching 20 back on
	// and 30 off has to do just that.
	toggle := func(x float64) {
		iaIdx, _ := sc.LightInteractIndex(lightAt(x))
		lights.ToggleInteract(&sc.Interactables[iaIdx])
		for i := 0; i < 120; i++ {
			lights.Update(sc, 1.0/60)
		}
	}
	toggle(20)
	toggle(30)
	wantDark("after switching 20 on and 30 off", 30)
}

// cylinderLamp is used by its cylinder stem, and while on it carries one more
// cylinder and one more box: turning it off shrinks both slices, so every
// later lamp's stem and switch box move to lower indices.
const cylinderLamp = `
[state]
is_on = true

[[cylinder]] # stem
material = "diffuse"
pos = [0, 0, 0]
anchor = [0.5, 0, 0.5]
width = 0.2
height = 2
on_use = 'toggle(is_on)'

[[box]] # switch on the base
material = "diffuse"
pos = [-0.1, 0, 0.3]
size = [0.2, 0.2, 0.2]
on_use = 'toggle(is_on)'

# if is_on
[[cylinder]] # glow
material = "diffuse"
pos = [0, 2, 0]
anchor = [0.5, 0, 0.5]
width = 0.4
height = 0.1

[[box]] # pilot light
material = "diffuse"
pos = [-0.05, 0.1, -0.05]
size = [0.1, 0.1, 0.1]

[[light]]
color = [1, 1, 1]
pos = [0, 2.5, 0]
brightness = 1
# endif
`

// Lamps used by a cylinder or a box must each toggle themselves, also after
// earlier lamps changed how many cylinders and boxes the scene has.
func TestCylinderAndBoxUseSurviveSplices(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lamp.toml"), []byte(cylinderLamp), 0o644); err != nil {
		t.Fatal(err)
	}
	top := ""
	for _, x := range []int{0, 10, 20, 30} {
		top += "[[include]]\nfile = \"lamp.toml\"\ntransform_origin = [0, 0, 0]\nat = [" + itoa(x) + ", 0, 0]\n\n"
	}
	scenePath := filepath.Join(dir, "scene.toml")
	if err := os.WriteFile(scenePath, []byte(top), 0o644); err != nil {
		t.Fatal(err)
	}
	sc, err := sceneio.Load(scenePath)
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
	// The stem from the front at head height, or the switch box low down.
	use := func(x float64, part string) {
		t.Helper()
		ray := vec.Ray{Origin: vec.New(x+0.01, 1.5, 1.2), Dir: vec.New(0.0001, 0.0001, -1).Normalize()}
		if part == "switch" {
			ray = vec.Ray{Origin: vec.New(x+0.01, 0.1, 1.2), Dir: vec.New(0.0001, 0.0001, -1).Normalize()}
		}
		ia := sc.PickInteractable(ray)
		if ia == nil {
			t.Fatalf("nothing to use on the %s of lamp x = %v", part, x)
		}
		if err := mgr.HandleInteract(sc, ia); err != nil {
			t.Fatal(err)
		}
	}
	litAt := func() map[int]bool {
		out := map[int]bool{}
		for _, l := range sc.Lights {
			if l.Color.LenSq() > 0 {
				out[int(l.Pos.X+0.5)] = true
			}
		}
		return out
	}
	want := func(step string, on ...int) {
		t.Helper()
		got := litAt()
		ok := len(got) == len(on)
		for _, x := range on {
			ok = ok && got[x]
		}
		if !ok {
			t.Fatalf("%s: lamps lit at %v, want %v", step, got, on)
		}
	}
	use(0, "stem")
	want("lamp 0 off by its stem", 10, 20, 30)
	use(20, "stem")
	want("then lamp 20 off by its stem", 10, 30)
	use(30, "switch")
	want("then lamp 30 off by its switch", 10)
	use(0, "switch")
	want("lamp 0 back on by its switch", 0, 10)
	use(20, "stem")
	want("lamp 20 back on by its stem", 0, 10, 20)
	use(30, "stem")
	want("lamp 30 back on by its stem", 0, 10, 20, 30)
}
