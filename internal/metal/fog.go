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

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// fogFadeFrames is how long the haze takes to come up, or clear, after the
// camera crosses a portal into a level with other air.
const fogFadeFrames = 45

// fogAir is the medium around the camera and how much of it is there.
type fogAir struct {
	medium *scene.Fog
	amount float64 // 0..1 of the medium's density
}

// fogAt is the medium of the level p is in: each level joined by portals keeps
// its own [fog].
func fogAt(sc *scene.Scene, p vec.V) *scene.Fog {
	if sc == nil {
		return nil
	}
	f := sc.Fog
	if len(sc.Cells) > 0 {
		f = sc.Cells[sc.CellAt(p)].Fog
	}
	if f == nil || f.Density <= 0 {
		return nil
	}
	return f
}

// step moves the air one frame toward the target medium: the old one clears
// before the new one comes up. snap goes there at once.
func (a *fogAir) step(target *scene.Fog, snap bool) {
	if snap {
		*a = fogAir{medium: target, amount: 1}
		return
	}
	const d = 1.0 / fogFadeFrames
	if a.medium == target {
		a.amount = math.Min(1, a.amount+d)
		return
	}
	a.amount -= d
	if a.medium == nil || a.amount <= 0 {
		*a = fogAir{medium: target}
	}
}

// fogFrame hands the camera's level's [fog] to the backend and arms the fog pass. Called
// once a frame before the chain runs. reset invalidates the fog's temporal
// history: the medium or the scene changed this frame.
//
// The fog is opt-in, so no scene changes look unless its author asks: it draws
// only for a scene that writes [fog] with a positive density, or for RT_FOG=1 on
// a scene that does not (then with neutral defaults, RT_FOG_DENSITY for the
// thickness). RT_FOG=0 forces it off either way, for A/B.
//
// The pass itself (msl/trace.h's fog_march) keeps a reprojected history per
// texel, so a still view converges and the per-frame march jitter averages out
// instead of swimming. Only the medium's own parameters reset it. A light that
// changes, or a body that moves, does *not*: both change the in-scatter little
// and smoothly, the reprojected estimate follows them, and a reset every frame
// is exactly the no-filter case -- which is what a scene full of animated lights
// and moving bodies (the villa) had until 2026-11-05, and why the fog swam in
// every scene. A scene rebuild or an edit to the medium is the discontinuity
// worth throwing the history away for.
func (r *Renderer) fogFrame(sc *scene.Scene, eye vec.V, enabled []C.int, sceneChanged bool) {
	var (
		on      C.int
		density C.float
		albedo  [3]C.float
		g       C.float
		atten   C.int
		lights  C.int
	)
	key := uint64(1469598103934665603) // FNV-1a
	mix := func(h uint64, v uint64) uint64 {
		return (h ^ v) * 1099511628211
	}
	r.fogAir.step(fogAt(sc, eye), sceneChanged)
	f, amount := r.fogAir.medium, r.fogAir.amount
	if f == nil {
		amount = 0
	}
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("RT_FOG"))); err == nil && v > 0 && f == nil {
		// RT_FOG=1 without a [fog] table: a neutral medium, so a scene can be
		// tried with fog from the environment alone.
		f = &scene.Fog{Density: 0.02, Albedo: vec.New(1, 1, 1), Anisotropy: 0.5, AttenuateLights: true}
		amount = 1
	}
	if f != nil && amount > 0 {
		on = 1
		density = C.float(f.Density * amount)
		albedo = [3]C.float{C.float(f.Albedo.X), C.float(f.Albedo.Y), C.float(f.Albedo.Z)}
		g = C.float(f.Anisotropy)
		atten = 1
		if !f.AttenuateLights {
			atten = 0
		}
		lights = C.int(f.Lights)
		key = mix(key, uint64(f.Lights))
		key = mix(key, math.Float64bits(f.Density))
		key = mix(key, math.Float64bits(f.Albedo.X))
		key = mix(key, math.Float64bits(f.Albedo.Y))
		key = mix(key, math.Float64bits(f.Albedo.Z))
		key = mix(key, math.Float64bits(f.Anisotropy))
		if f.AttenuateLights {
			key = mix(key, 1)
		}
	}
	reset := sceneChanged || key != r.fogKey
	r.fogKey = key
	C.mtl_fog(r.b, on, density, &albedo[0], g, atten, lights, cbool(reset))
	if on != 0 {
		enabled[chainIndex(chain, "fog_march")] = 1
	}
}

func cbool(b bool) C.int {
	if b {
		return 1
	}
	return 0
}
