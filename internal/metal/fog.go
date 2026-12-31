package metal

/*
#include "metal.h"
*/
import "C"

import (
	"math"
	"os"
	"strconv"
	"strings"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

const (
	fogAirFloats = 8  // sizeof(FogAir) / 4
	fogBoxFloats = 12 // sizeof(FogBox) / 4
	fogAirs      = scene.CellMaxCount + scene.FogBoxMax
	// fogReach is how far the haze volume goes, in the thickest-reaching
	// medium's visibility distances: half as far again, for a hazy level seen
	// from some way off. fogReachMax keeps the slices useful in thin air.
	fogReach    = 1.5
	fogReachMax = 300.0
)

// fogState is what the last frame told the backend about the air.
type fogState struct {
	air  [fogAirs * fogAirFloats]float32
	box  [scene.FogBoxMax * fogBoxFloats]float32
	on   bool
	prev fogEye
	have bool
}

// fogEye is a camera as the shader reads one back (Scene.fog_prev).
type fogEye struct{ pos, fwd, right, up vec.V }

func (e fogEye) pack() (out [16]float32) {
	for i, v := range [4]vec.V{e.pos, e.fwd, e.right, e.up} {
		out[4*i], out[4*i+1], out[4*i+2] = float32(v.X), float32(v.Y), float32(v.Z)
	}
	return out
}

// through is the eye carried across a portal's link.
func (e fogEye) through(xf *scene.Transform) fogEye {
	return fogEye{xf.ToWorld(e.pos), xf.RotateDir(e.fwd), xf.RotateDir(e.right), xf.RotateDir(e.up)}
}

// fogMedia is each level's own [fog], by cell; one entry for a scene without
// portals. Clear air is nil.
func fogMedia(sc *scene.Scene) []*scene.Fog {
	if sc == nil {
		return nil
	}
	clear := func(f *scene.Fog) *scene.Fog {
		if f == nil || f.Density <= 0 {
			return nil
		}
		return f
	}
	if len(sc.Cells) == 0 {
		return []*scene.Fog{clear(sc.Fog)}
	}
	out := make([]*scene.Fog, min(len(sc.Cells), scene.CellMaxCount))
	for i := range out {
		out[i] = clear(sc.Cells[i].Fog)
	}
	return out
}

// fogSeen is what haze can be seen through from eye: the haze boxes ahead of it
// and the portals ahead that lead to some, within far. inside means the eye
// stands in a hazy level, with haze everywhere it looks. Neither: nothing to draw.
func fogSeen(sc *scene.Scene, media []*scene.Fog, eye fogEye, far float64) (gates []scene.FogBox, inside bool) {
	here := 0
	if sc != nil && len(sc.Cells) > 0 {
		here = sc.CellAt(eye.pos)
	}
	if here < len(media) && media[here] != nil {
		return nil, true
	}
	if sc == nil {
		return nil, false
	}
	ahead := func(e fogEye, at vec.V, r float64) bool {
		to := at.Sub(e.pos)
		return to.Len() < far+r && to.Dot(e.fwd) > -r
	}
	boxes := func(e fogEye) (out []scene.FogBox) {
		for _, b := range sc.FogBoxes {
			if ahead(e, b.Center, b.Radius()) {
				out = append(out, b)
			}
		}
		return out
	}
	gates = boxes(eye)
	// Which cells haze can be seen from, through one portal more each round.
	sees := make([]bool, len(media))
	for i := range sees {
		sees[i] = media[i] != nil
	}
	for range scene.PortalMaxDepth - 1 {
		next := append([]bool(nil), sees...)
		for _, p := range sc.Portals {
			if to := sc.Portals[p.Link].Cell; to < len(sees) && p.Cell < len(sees) && sees[to] {
				next[p.Cell] = true
			}
		}
		sees = next
	}
	for _, p := range sc.Portals {
		if p.Cell != here || !ahead(eye, p.Center, math.Hypot(p.Width, p.Height)/2) {
			continue
		}
		if to := sc.Portals[p.Link].Cell; (to < len(sees) && sees[to]) || p.ToLink != nil && len(boxes(eye.through(p.ToLink))) > 0 {
			gates = append(gates, scene.FogBox{Center: p.Center, HX: p.Right.Scale(p.Width / 2),
				HY: p.Up.Scale(p.Height / 2), HZ: p.Normal.Scale(0.1)})
		}
	}
	return gates, false
}

// packFogBox is the box as the shader reads it: world to its own -1..1.
func packFogBox(b scene.FogBox) (out [fogBoxFloats]float32) {
	for i, h := range [3]vec.V{b.HX, b.HY, b.HZ} {
		r := h.Scale(1 / h.Dot(h))
		for j, v := range [4]float64{r.X, r.Y, r.Z, -r.Dot(b.Center)} {
			out[4*i+j] = float32(v)
		}
	}
	return out
}

// fogPrevEye is where last frame's camera stood as seen from the level the
// camera is in now. Going through a portal moves the camera kilometres in one
// frame but not the air around it: carried over the same link, the old camera
// lines up and the haze's history survives the crossing.
func fogPrevEye(sc *scene.Scene, prev, now fogEye) fogEye {
	if sc == nil || len(sc.Cells) == 0 {
		return prev
	}
	best, bestD := prev, prev.pos.Sub(now.pos).Len()
	if bestD < 1 {
		return prev
	}
	for _, p := range sc.Portals {
		if p.ToLink == nil {
			continue
		}
		e := prev.through(p.ToLink)
		if d := e.pos.Sub(now.pos).Len(); d < bestD {
			best, bestD = e, d
		}
	}
	return best
}

func fogEnv(name string, def float64) float64 {
	if v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(name)), 64); err == nil {
		return v
	}
	return def
}

// fogFrame hands every level's [fog] and every [[fog_box]] to the backend and arms the haze passes
// (msl/trace.h's fog_fill and fog_march) when there is some to see. Called once
// a frame before the chain runs.
//
// Haze is opt-in: a place has it only with [fog] or [[fog_box]] and a positive density, or for
// RT_FOG=1, which gives every clear level a neutral medium. RT_FOG=0 or off
// (View.NoFog) leaves it out. RT_FOG_DENSITY, RT_FOG_TAU, RT_FOG_LIGHTS and RT_FOG_TRUNC=0 override
// the media, for A/B.
//
// The volume's history is thrown away for a scene rebuild, an edit to a medium,
// or after frames without haze. A light that changes or a body that moves does
// not: the average follows within FOG_STAB frames, and a reset every frame is
// the no-filter case, which is what made the villa's haze swim until 2026-11-05.
func (r *Renderer) fogFrame(sc *scene.Scene, cam *camera.Camera, enabled []C.int, sceneChanged, off bool) {
	fwd, right, up := cam.Basis()
	eye := fogEye{cam.Pos, fwd, right, up}
	media := fogMedia(sc)
	force := fogEnv("RT_FOG", -1)
	if off {
		force = 0
	}
	if force > 0 {
		for i := range media {
			if media[i] == nil {
				media[i] = &scene.Fog{Density: 0.02, Albedo: vec.New(1, 1, 1), Anisotropy: 0.5, AttenuateLights: true}
			}
		}
	}
	var boxes []scene.FogBox
	if sc != nil {
		boxes = sc.FogBoxes[:min(len(sc.FogBoxes), scene.FogBoxMax)]
	}
	media = append(media, make([]*scene.Fog, scene.CellMaxCount-len(media))...)
	var box [scene.FogBoxMax * fogBoxFloats]float32
	for i, b := range boxes {
		media = append(media, &b.Fog)
		p := packFogBox(b)
		copy(box[i*fogBoxFloats:], p[:])
	}

	var air [fogAirs * fogAirFloats]float32
	far := 0.0
	for i, f := range media {
		if f == nil {
			continue
		}
		sigma := fogEnv("RT_FOG_DENSITY", f.Density)
		if sigma <= 0 {
			continue
		}
		vis := fogEnv("RT_FOG_TAU", 3) / sigma
		far = math.Max(far, vis)
		atten := 0.0
		if f.AttenuateLights && os.Getenv("RT_FOG_TRUNC") != "0" {
			atten = 1
		}
		rays := float64(f.Lights)
		if rays < 1 {
			rays = 1
		}
		for j, v := range [fogAirFloats]float64{f.Albedo.X * sigma, f.Albedo.Y * sigma, f.Albedo.Z * sigma, f.Anisotropy,
			sigma, vis, atten, fogEnv("RT_FOG_LIGHTS", rays)} {
			air[i*fogAirFloats+j] = float32(v)
		}
	}
	far = math.Min(far*fogReach, fogReachMax)
	gates, inside := fogSeen(sc, media[:scene.CellMaxCount], eye, far)
	on := force != 0 && far > 0 && (inside || len(gates) > 0)
	var gate [(scene.FogBoxMax + scene.PortalMaxCount) * fogBoxFloats]float32
	for i, b := range gates {
		p := packFogBox(b)
		copy(gate[i*fogBoxFloats:], p[:])
	}
	ngate := len(gates)
	if inside {
		ngate = -1
	}

	prev := eye
	if r.fog.have {
		prev = fogPrevEye(sc, r.fog.prev, eye)
	}
	reset := sceneChanged || !r.fog.on || air != r.fog.air || box != r.fog.box
	r.fog = fogState{air: air, box: box, on: on, prev: eye, have: true}
	p := prev.pack()
	C.mtl_fog(r.b, cbool(on), (*C.float)(&air[0]), (*C.float)(&box[0]), C.int(len(boxes)),
		(*C.float)(&gate[0]), C.int(ngate), (*C.float)(&p[0]), C.float(far), cbool(reset))
	if on {
		enabled[chainIndex(chain, "fog_fill")] = 1
		enabled[chainIndex(chain, "fog_blur_h")] = 1
		enabled[chainIndex(chain, "fog_blur_v")] = 1
		enabled[chainIndex(chain, "fog_march")] = 1
	}
}

func cbool(b bool) C.int {
	if b {
		return 1
	}
	return 0
}
