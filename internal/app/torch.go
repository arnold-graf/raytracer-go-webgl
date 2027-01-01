package app

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
)

const (
	torchAnimSec  = 0.35
	torchHiddenUp = -0.38 // lowered: further below the eyes
	torchRaisedUp = -0.22 // raised: lower-right of the view
	torchRight    = 0.16
	torchForward  = 0.32 // in front of the camera so the upright stick is visible
	torchRelPath  = "scenes/objects/torch.toml"
)

// Torch is a camera-attached handheld burning torch loaded from torch.toml.
type Torch struct {
	shown   bool
	t       float64
	held    handheld
	srcPath string
	srcMod  time.Time
}

// Init loads torch.toml and adds the torch to sc, lowered: see handheld for why
// it stays there.
func (t *Torch) Init(sc *scene.Scene) error {
	t.shown = false
	t.t = 0
	t.held = handheld{name: "torch"}
	return t.reload(sc)
}

func resolveTorchPath() (string, error) {
	candidates := []string{torchRelPath}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, torchRelPath))
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			abs, err := filepath.Abs(p)
			if err != nil {
				return p, nil
			}
			return abs, nil
		}
	}
	return "", fmt.Errorf("load %s: not found (run from repo root)", torchRelPath)
}

func loadTorchTemplate() (*scene.Scene, string, error) {
	path, err := resolveTorchPath()
	if err != nil {
		return nil, "", err
	}
	s, err := sceneio.Load(path)
	if err != nil {
		return nil, path, err
	}
	return s, path, nil
}

// ReloadIfDirty reloads torch.toml when the file changes on disk. Returns true
// when a new template was applied. A failed parse keeps the current template.
func (t *Torch) ReloadIfDirty(sc *scene.Scene) (bool, error) {
	if t.srcPath == "" {
		return false, nil
	}
	cur, ok := fileModTime(t.srcPath)
	if !ok || !cur.After(t.srcMod) {
		return false, nil
	}
	if err := t.reload(sc); err != nil {
		return false, err
	}
	t.srcMod = cur
	return true, nil
}

func (t *Torch) reload(sc *scene.Scene) error {
	tmpl, path, err := loadTorchTemplate()
	t.srcPath = path
	if err != nil {
		return err
	}
	if mt, ok := fileModTime(path); ok {
		t.srcMod = mt
	}
	// One fire at most: the pose dims a single flame.
	t.held.mount(sc, heldParts{
		cylinders: tmpl.Cylinders,
		campfires: tmpl.Campfires[:min(1, len(tmpl.Campfires))],
	})
	return nil
}

// Toggle raises or lowers the torch (F key).
func (t *Torch) Toggle() { t.shown = !t.shown }

// Update animates pose and follows the camera.
func (t *Torch) Update(cam *camera.Camera, dt float64) {
	if cam == nil || (!t.shown && t.t <= 0) {
		return
	}
	step := dt / torchAnimSec
	if t.shown {
		t.t = math.Min(1, t.t+step)
	} else if t.t = math.Max(0, t.t-step); t.t == 0 {
		t.held.hide()
		return
	}
	t.applyPose(cam)
}

func torchEase(t float64) float64 {
	return t * t * (3 - 2*t)
}

func (t *Torch) applyPose(cam *camera.Camera) {
	fwd, right, up := cam.Basis()
	e := torchEase(t.t)
	origin := cam.Pos.
		Add(fwd.Scale(torchForward * e)).
		Add(right.Scale(torchRight * e)).
		Add(up.Scale(torchHiddenUp + (torchRaisedUp-torchHiddenUp)*e))
	root := scene.NewTransformYZ(origin, up, fwd)
	t.held.show(root, root, func(cf scene.Campfire) scene.Campfire {
		full := cf.Brightness
		if full == 0 {
			full = 1
		}
		cf.Center = root.ToWorld(cf.Center)
		cf.Brightness = math.Max(0.01, full*e)
		return cf
	})
}
