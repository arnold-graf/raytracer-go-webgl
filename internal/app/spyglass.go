package app

import (
	"fmt"
	"math"
	"os"
	"path/filepath"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
)

const (
	spyglassAnimSec     = 0.5
	spyglassEyeBack     = 0.020 // camera local Y when raised
	spyglassHiddenUp    = -0.2
	spyglassRaisedUp    = 0.0
	spyglassBounceDepth = 6
	spyglassRelPath     = "scenes/objects/spyglass.toml"
	// Matte slab behind the camera (camera-local −Y) to block rear reflections in the lens.
	spyglassBodyBack  = 0.03
	spyglassBodyThick = 0.025
	spyglassBodyHalfW = 0.38
	spyglassBodyHalfH = 0.42
)

// Spyglass is a camera-attached handheld viewer loaded from spyglass.toml.
type Spyglass struct {
	shown bool
	t     float64
	held  handheld
}

// MaxBounceDepth returns the tracer recursion cap while the spyglass is visible.
func (sg *Spyglass) MaxBounceDepth() uint32 {
	if sg.t <= 0 {
		return 0
	}
	return spyglassBounceDepth
}

// Init loads spyglass.toml and adds the spyglass to sc, lowered: see handheld
// for why it stays there.
func (sg *Spyglass) Init(sc *scene.Scene) error {
	sg.shown = false
	sg.t = 0
	sg.held = handheld{name: "spyglass"}
	tmpl, err := loadSpyglassTemplate()
	if err != nil {
		return err
	}
	sg.held.mount(sc, heldParts{
		boxes:     []scene.Box{spyglassBodyBlocker()},
		cylinders: tmpl.Cylinders,
		lenses:    tmpl.Lenses,
	})
	return nil
}

func loadSpyglassTemplate() (*scene.Scene, error) {
	candidates := []string{spyglassRelPath}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, spyglassRelPath))
	}
	for _, p := range candidates {
		s, err := sceneio.Load(p)
		if err == nil {
			return s, nil
		}
	}
	return nil, fmt.Errorf("load %s: not found (run from repo root)", spyglassRelPath)
}

// Toggle raises or lowers the spyglass (Q key).
func (sg *Spyglass) Toggle() { sg.shown = !sg.shown }

// Update animates pose and follows the camera.
func (sg *Spyglass) Update(cam *camera.Camera, dt float64) {
	if cam == nil || (!sg.shown && sg.t <= 0) {
		return
	}
	step := dt / spyglassAnimSec
	if sg.shown {
		sg.t = math.Min(1, sg.t+step)
	} else if sg.t = math.Max(0, sg.t-step); sg.t == 0 {
		sg.held.hide()
		return
	}
	sg.applyPose(cam)
}

func spyglassEase(t float64) float64 {
	return t * t * (3 - 2*t)
}

func (sg *Spyglass) applyPose(cam *camera.Camera) {
	fwd, _, up := cam.Basis()
	e := spyglassEase(sg.t)
	origin := cam.Pos.
		Sub(fwd.Scale(spyglassEyeBack * e)).
		Add(up.Scale(spyglassHiddenUp + (spyglassRaisedUp-spyglassHiddenUp)*e))
	root := scene.NewTransformYZ(origin, fwd, up)
	camRoot := scene.NewTransformYZ(cam.Pos, fwd, up)

	sg.held.show(root, camRoot, nil)
}

func spyglassBodyBlocker() scene.Box {
	yNear := -spyglassBodyBack
	yFar := yNear - spyglassBodyThick
	return scene.Box{
		Min: vec.New(-spyglassBodyHalfW, yFar, -spyglassBodyHalfH),
		Max: vec.New(spyglassBodyHalfW, yNear, spyglassBodyHalfH),
		Surface: scene.Surface{
			Mat:         scene.MatDiffuse,
			Albedo:      vec.V{X: 0.02, Y: 0.02, Z: 0.02},
			IOR:         1.5,
			NoCollision: true,
		},
	}
}
