// Package clayrender is the glue between clayface's ClayFrame and the existing
// pure-Metal renderer: it owns the stage scene, the camera and the view, and
// turns one clay.Frame into one rendered RGBA frame. The face itself is the
// scene's [clay_face] (msl/clay.h).
package clayrender

import (
	"fmt"
	"log"
	"os"
	"time"

	"raytracer/internal/camera"
	"raytracer/internal/clay"
	"raytracer/internal/metal"
	"raytracer/internal/probe"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
)

// Renderer draws the stage with the face posed by a clay.Frame.
type Renderer struct {
	W, H int
	sc   *scene.Scene
	cam  *camera.Camera
	ren  *metal.Renderer
	view render.View
	buf  []byte

	// Face model hot reload: the file's modification time when last
	// loaded, when it was last checked, and why the last reload failed.
	faceMod     time.Time
	faceChecked time.Time
	faceErr     string
}

// New loads the stage scene at path (it must have a [clay_face]) and opens the
// pure-Metal renderer at w x h. pipelined keeps one frame in flight, as the
// game does; offline rendering wants it off so each Render returns its own
// frame.
func New(path string, w, h int, pipelined bool) (*Renderer, error) {
	sc, err := sceneio.Load(path)
	if err != nil {
		return nil, err
	}
	if sc.ClayFace == nil {
		return nil, fmt.Errorf("%s has no [clay_face] table", path)
	}
	if sc.ClayFace.Model == nil {
		return nil, fmt.Errorf("%s: [clay_face] has no face model (face = \"...\")", path)
	}
	ren, err := metal.NewPure(w, h)
	if err != nil {
		return nil, fmt.Errorf("pure Metal renderer unavailable: %w", err)
	}
	ren.SetPipelined(pipelined)
	cam := camera.New()
	if sc.Start.Set {
		cam.Pos, cam.Yaw, cam.Pitch = sc.Start.Pos, sc.Start.Yaw, sc.Start.Pitch
	}
	pb := probe.New(sc)
	aoData, aoOK := pb.BakeAO()
	giMin, giMax, giOK := pb.LitBounds()
	var mod time.Time
	if st, err := os.Stat(sc.ClayFace.FacePath); err == nil {
		mod = st.ModTime()
	}
	if u := sc.ClayFace.Model.Unmapped; len(u) > 0 {
		log.Printf("clayrender: %d channels drive nothing: %v", len(u), u)
	}
	return &Renderer{
		faceMod: mod,
		W:       w, H: h,
		sc:   sc,
		cam:  cam,
		ren:  ren,
		view: defaultView(sc, aoData, aoOK, giMin, giMax, giOK),
		buf:  make([]byte, w*h*4),
	}, nil
}

// defaultView matches the game's startup defaults (internal/app New and
// view): shadows, mirrors, AO, MetalFX AA, one denoised bounce ray with the
// MetalFX quarter-resolution denoiser.
func defaultView(sc *scene.Scene, ao probe.AOData, aoOK bool, giMin, giMax vec.V, giOK bool) render.View {
	return render.View{
		Scene:                sc,
		Shadow:               true,
		Mirror:               true,
		AO:                   true,
		AOData:               ao,
		AOok:                 aoOK,
		GIMin:                giMin,
		GIMax:                giMax,
		GIBoundsOK:           giOK,
		ColorQuant:           1,
		MetalFXAA:            true,
		BounceRays:           1,
		BounceTemporal:       true,
		BounceAtrous:         3,
		BounceShadowRR:       render.DefaultBounceShadowRR,
		BounceClamp:          render.DefaultBounceClamp,
		BounceVelHistory:     true,
		BounceAdapt:          true,
		BounceCoherent:       true,
		BounceTile:           2,
		BounceSpread:         0.15,
		MetalFXBounceQuarter: true,
		BounceBlueNoise:      true,
		BounceHalf:           true,
		BounceGlass:          true,
		BounceLightSample:    true,
		BounceHalfTile:       true,
		MaxBounceDepth:       4,
	}
}

// Render poses the face with f and renders a frame at scene time t (seconds),
// returning the RGBA pixels. The slice is reused by the next call.
func (r *Renderer) Render(f clay.Frame, t float64) ([]byte, error) {
	r.reloadFace()
	r.sc.ClayFace.Frame = f
	r.view.Time = t
	r.ren.Render(r.buf, r.cam, &r.view, 1)
	if err := r.ren.Err(); err != nil {
		return nil, err
	}
	return r.buf, nil
}

// reloadFace reloads the face model when its file changed (checked twice a
// second). A file that does not load leaves the previous face in place.
func (r *Renderer) reloadFace() {
	if time.Since(r.faceChecked) < 500*time.Millisecond {
		return
	}
	r.faceChecked = time.Now()
	cf := r.sc.ClayFace
	st, err := os.Stat(cf.FacePath)
	if err != nil || st.ModTime().Equal(r.faceMod) {
		return
	}
	r.faceMod = st.ModTime()
	m, err := clay.LoadFace(cf.FacePath)
	if err != nil {
		r.faceErr = err.Error()
		log.Printf("clayrender: face not reloaded: %v", err)
		return
	}
	cf.Model, r.faceErr = m, ""
	log.Printf("clayrender: reloaded %s", cf.FacePath)
}

// FaceStatus is "" or why the last face reload failed.
func (r *Renderer) FaceStatus() string { return r.faceErr }

// GPUms is the last completed frame's GPU time.
func (r *Renderer) GPUms() float64 { return r.ren.LastPhaseTimings().GPU }

// Release frees the renderer.
func (r *Renderer) Release() { r.ren.Release() }
