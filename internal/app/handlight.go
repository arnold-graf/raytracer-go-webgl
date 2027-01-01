package app

import (
	"fmt"
	"math"
	"time"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
)

// HandLights are the lights the player can carry: the lighter and the torch.
// F raises and lowers the chosen one, R changes to the next; only one is up at
// a time. All stay in the scene, lowered: see handheld.
type HandLights struct {
	lights []*handLight
	chosen int
	raised bool
}

// handLight is one carried light. It may consist of several files that move
// against each other.
type handLight struct {
	name  string
	sec   float64 // time to raise it
	parts []*handPart
	pose  func(l *handLight, cam *camera.Camera, dt float64)

	t     float64 // 0 lowered .. 1 raised
	clock float64
	// The flame trails behind the player's movement.
	lastPos, sway vec.V
}

type handPart struct {
	path string
	held handheld
	deps map[string]time.Time
}

func newHandLights() []*handLight {
	return []*handLight{
		{name: "lighter", sec: lighterSec, pose: poseLighter, parts: []*handPart{
			{path: "scenes/objects/lighter.toml"},
			{path: "scenes/objects/lighter-lid.toml"},
			{path: "scenes/objects/lighter-flame.toml"},
		}},
		{name: "torch", sec: 0.35, pose: poseTorch, parts: []*handPart{
			{path: "scenes/objects/torch.toml"},
		}},
	}
}

// Init loads every light and adds it to sc, lowered. The chosen light stays
// chosen from level to level.
func (h *HandLights) Init(sc *scene.Scene) error {
	h.raised = false
	h.lights = newHandLights()
	var first error
	for _, l := range h.lights {
		for i, p := range l.parts {
			p.held.name = fmt.Sprintf("%s %d", l.name, i)
			if err := p.load(sc); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

// load reads the part's file and mounts it. A failed parse keeps the old one.
func (p *handPart) load(sc *scene.Scene) error {
	s, deps, err := sceneio.LoadDeps(p.path)
	if err != nil {
		if p.deps == nil {
			p.deps = depTimes([]string{p.path})
		}
		return fmt.Errorf("load %s (run from the repo root): %w", p.path, err)
	}
	p.deps = depTimes(deps)
	p.held.mount(sc, heldParts{
		boxes:     s.Boxes,
		cylinders: s.Cylinders,
		spheres:   s.Spheres,
		// One fire at most: the pose dims a single flame.
		campfires: s.Campfires[:min(1, len(s.Campfires))],
	})
	return nil
}

// ReloadIfDirty reloads the parts whose files changed on disk.
func (h *HandLights) ReloadIfDirty(sc *scene.Scene) (bool, error) {
	reloaded := false
	for _, l := range h.lights {
		for _, p := range l.parts {
			if !depsChanged(p.deps) {
				continue
			}
			if err := p.load(sc); err != nil {
				return reloaded, err
			}
			reloaded = true
		}
	}
	return reloaded, nil
}

func depsChanged(deps map[string]time.Time) bool {
	for path, mt := range deps {
		if cur, ok := fileModTime(path); ok && cur.After(mt) {
			return true
		}
	}
	return false
}

// Toggle raises or lowers the chosen light.
func (h *HandLights) Toggle() { h.raised = !h.raised }

// Next puts the chosen light away and brings up the next one.
func (h *HandLights) Next() {
	if len(h.lights) == 0 {
		return
	}
	h.chosen = (h.chosen + 1) % len(h.lights)
	h.raised = true
}

// Update animates the lights and keeps them in front of the camera.
func (h *HandLights) Update(cam *camera.Camera, dt float64) {
	if cam == nil || len(h.lights) == 0 {
		return
	}
	// The hand puts one light away before it takes the next.
	free := true
	for i, l := range h.lights {
		if i != h.chosen && l.t > 0 {
			free = false
		}
	}
	for i, l := range h.lights {
		l.update(cam, dt, h.raised && i == h.chosen && free)
	}
}

func (l *handLight) update(cam *camera.Camera, dt float64, up bool) {
	if !up && l.t <= 0 {
		return
	}
	if l.t == 0 {
		l.lastPos, l.sway = cam.Pos, vec.V{}
	}
	if step := dt / l.sec; up {
		l.t = math.Min(1, l.t+step)
	} else if l.t = math.Max(0, l.t-step); l.t == 0 {
		for _, p := range l.parts {
			p.held.hide()
		}
		return
	}
	l.clock += dt
	l.pose(l, cam, dt)
}

func smooth(t float64) float64 {
	t = math.Max(0, math.Min(1, t))
	return t * t * (3 - 2*t)
}

// phase is how far along a movement is that happens between a and b.
func phase(t, a, b float64) float64 { return smooth((t - a) / (b - a)) }

const (
	torchHiddenUp = -0.38 // lowered: further below the eyes
	torchRaisedUp = -0.22 // raised: lower-right of the view
	torchRight    = 0.16
	torchForward  = 0.32 // in front of the camera so the upright stick is visible
)

func poseTorch(l *handLight, cam *camera.Camera, _ float64) {
	fwd, right, up := cam.Basis()
	e := smooth(l.t)
	origin := cam.Pos.
		Add(fwd.Scale(torchForward * e)).
		Add(right.Scale(torchRight * e)).
		Add(up.Scale(torchHiddenUp + (torchRaisedUp-torchHiddenUp)*e))
	root := scene.NewTransformYZ(origin, up, fwd)
	l.parts[0].held.show(root, root, dimmedFire(root, e))
}

// dimmedFire places a fire in front of the player at a share of its strength.
func dimmedFire(root *scene.Transform, e float64) func(scene.Campfire) scene.Campfire {
	return func(cf scene.Campfire) scene.Campfire {
		full := cf.Brightness
		if full == 0 {
			full = 1
		}
		cf.Center = root.ToWorld(cf.Center)
		cf.Brightness = math.Max(0.01*full, full*e)
		cf.Shimmer *= e
		return cf
	}
}

const (
	lighterSec      = 0.6
	lighterHiddenUp = -0.34
	lighterUp       = -0.078
	lighterRight    = 0.075
	lighterForward  = 0.23
	lighterTilt     = 6.0 // degrees, towards the middle of the view
	lidOpenDeg      = 125.0
	flameLeanMax    = 0.7
)

// Where the lid's hinge and the foot of the flame are on the lighter.
var (
	lighterHinge = vec.New(0.019, 0.036, 0)
	lighterWick  = vec.New(0.0035, 0.0545, 0)
)

// poseLighter raises the hand, flips the lid open and lets the flame come up;
// lowering it runs the same backwards.
func poseLighter(l *handLight, cam *camera.Camera, dt float64) {
	fwd, right, up := cam.Basis()
	rise, open, burn := phase(l.t, 0, 0.6), phase(l.t, 0.45, 0.8), phase(l.t, 0.8, 1)

	origin := cam.Pos.
		Add(fwd.Scale(lighterForward)).
		Add(right.Scale(lighterRight)).
		Add(up.Scale(lighterHiddenUp + (lighterUp-lighterHiddenUp)*rise))
	root := scene.NewTransformYZ(origin, up, fwd).
		Compose(scene.NewRigidTransform(0, 0, lighterTilt, vec.V{}))
	l.parts[0].held.show(root, root, nil)
	lid := root.Compose(scene.NewRigidTransform(0, 0, -lidOpenDeg*open, lighterHinge))
	l.parts[1].held.show(lid, lid, nil)

	// A flame points up however the lighter is held, and lags when it moves.
	vel := vec.V{}
	if dt > 0 {
		vel = cam.Pos.Sub(l.lastPos).Scale(1 / dt)
	}
	l.lastPos = cam.Pos
	l.sway = l.sway.Add(vel.Scale(-0.12).Sub(l.sway).Scale(math.Min(1, 7*dt)))
	flame := &l.parts[2].held
	if burn == 0 {
		flame.hide()
		return
	}
	lean, tall := flameSway(l.clock)
	lean = lean.Add(vec.New(l.sway.X, 0, l.sway.Z))
	if n := lean.Len(); n > flameLeanMax {
		lean = lean.Scale(flameLeanMax / n)
	}
	upward := vec.New(lean.X, 1, lean.Z).Normalize()
	at := scene.NewTransformYZ(root.ToWorld(lighterWick), upward, right.Cross(upward).Normalize())
	whole := flame.parts
	flame.parts = whole.scaled(burn, burn*tall)
	flame.show(at, at, dimmedFire(at, burn))
	flame.parts = whole
}

// flameSway is how a flame in still air moves at time c: which way it leans,
// as the tangent of the angle, and how tall it is against its rest.
func flameSway(c float64) (lean vec.V, tall float64) {
	return vec.New(
			0.05*math.Sin(3.1*c)+0.03*math.Sin(7.7*c), 0,
			0.05*math.Sin(2.6*c+1)+0.03*math.Sin(8.9*c)),
		1 + 0.07*math.Sin(5.3*c) + 0.05*math.Sin(13*c+2)
}
