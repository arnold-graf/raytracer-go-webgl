package metal

/*
#include "metal.h"
*/
import "C"

import (
	"math"
	"os"
	"sort"
	"strconv"
	"unsafe"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/scenepack"
	"raytracer/internal/vec"
)

// Moving bodies and the bounce (docs/metal-pure.md, "The trail has two
// causes"). A dynamic primitive whose packed bytes changed since last frame
// is moving; its fade is 1, and falls to 0 over dynFadeFrames once it stops.
// Bounce rays skip it with that probability (Scene.dyn_fade), so the bounce
// behind a moving body never changes and the quarter denoiser has nothing to
// lag behind. bounce_resolve puts its shadow back from an ellipsoid proxy per
// primitive and a probe of the light it hides, weighted by the same fade,
// every frame and without history. Quarter-resolution bounce only.
//
// RT_DYN_SKIP=0 turns it off; RT_DYN_PROXY scales the proxies' occlusion
// (default 0: left out, the bodies' indirect shadow is not missed in play); RT_DYN_FORCE=1 counts every dynamic
// primitive as moving, to judge a proxy against the real occlusion of a body
// standing still. All are read every frame, for gpuprof -ab-env.

// dynFadeFrames is how long a stopped body takes to count as an occluder
// again: long enough that the denoiser follows the change without a trail.
const dynFadeFrames = 45

// dynProxyMax matches DYN_PROXY_MAX in msl/scene.h.
const dynProxyMax = 64

type dynFade struct {
	// prev: every dynamic primitive as of last frame, for mtl_fx_mov_frame.
	prev map[uint32]scenepack.GPUPrimitive
	last map[uint32]scenepack.GPUPrimitive
	fade map[uint32]float32
	buf  []float32
	// live: buf has nonzero entries that the next frame must clear.
	live []uint32
}

func dynEnv(name string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(name), 64); err == nil {
		return v
	}
	return def
}

// bodyMoved reports whether a primitive's change from old to p is a body moving.
// One that only glows is not: it has no surface whose bounce could trail. Nor is
// a small flame, whatever it is made of: swaying candles would keep the moving
// bodies' denoiser running wherever one burns.
func bodyMoved(old, p *scenepack.GPUPrimitive) bool {
	return *old != *p && !(onlyGlows(old) && onlyGlows(p))
}

// inView reports whether the sphere around a leaf's box reaches into the
// camera's view, with a margin for the jitter and the camera's own motion.
func inView(cam *camera.Camera, aspect float64, l scenepack.AccelLeaf) bool {
	lo := vec.New(float64(l.Min[0]), float64(l.Min[1]), float64(l.Min[2]))
	hi := vec.New(float64(l.Max[0]), float64(l.Max[1]), float64(l.Max[2]))
	const margin = 0.1
	rad := hi.Sub(lo).Len()/2 + margin
	d := lo.Add(hi).Scale(0.5).Sub(cam.Pos)
	fwd, right, up := cam.Basis()
	z := d.Dot(fwd)
	if z < -rad {
		return false
	}
	// The distance outside a side plane, whose normal leans by the half angle.
	in := func(x, tan float64) bool {
		return math.Abs(x)-max(z, 0)*tan <= rad*math.Hypot(1, tan)
	}
	return in(d.Dot(right), aspect*camera.FOVScale) && in(d.Dot(up), camera.FOVScale)
}

func onlyGlows(p *scenepack.GPUPrimitive) bool {
	return p.Flame() || p.Meta[1] == scene.MatEmit
}

// dynFrame updates the fades from this frame's packed primitives and hands
// them to the backend. Called once per Render, with no frame in flight.
func (r *Renderer) dynFrame(f *scenepack.Frame, cam *camera.Camera) {
	d := &r.dyn
	// Whether any dynamic primitive in view changed this frame, for the moving
	// bodies' denoiser, which runs only then: it looks at nothing but the
	// pixels a moving body covers. Independent of RT_DYN_SKIP.
	moving := false
	if f.Prims != nil {
		if d.prev == nil {
			d.prev = make(map[uint32]scenepack.GPUPrimitive, len(f.DynPrims))
		}
		for _, i := range f.DynPrims {
			if int(i) >= len(f.Prims) {
				continue
			}
			p := f.Prims[i]
			if old, ok := d.prev[i]; ok && !moving && bodyMoved(&old, &p) {
				l, bounded := scenepack.AccelLeafFor(f.Prims, i)
				moving = !bounded || inView(cam, float64(r.w)/float64(r.h), l)
			}
			d.prev[i] = p
		}
	}
	mv := C.int(0)
	if moving {
		mv = 1
	}
	light := C.int(0)
	if r.sv.light {
		light = 1
	}
	r.sv.light = false
	C.mtl_fx_mov_frame(r.b, mv, light)
	if f.Prims == nil || len(f.DynPrims) == 0 || dynEnv("RT_DYN_SKIP", 1) == 0 {
		d.last, d.fade = nil, nil
		C.mtl_dyn_frame(r.b, nil, 0, nil, 0)
		return
	}
	if d.last == nil {
		d.last = make(map[uint32]scenepack.GPUPrimitive, len(f.DynPrims))
		d.fade = make(map[uint32]float32, len(f.DynPrims))
	}
	if len(d.buf) != len(f.Prims) {
		d.buf = make([]float32, len(f.Prims))
		d.live = d.live[:0]
	}
	for _, i := range d.live {
		if int(i) < len(d.buf) {
			d.buf[i] = 0
		}
	}
	d.live = d.live[:0]
	type proxy struct {
		idx uint32
		w   float32
	}
	var proxies []proxy
	gain := float32(dynEnv("RT_DYN_PROXY", 0))
	// RT_DYN_PROXY_ISO=1: the isotropic proxy (no probe), sent as a negative
	// weight.
	if dynEnv("RT_DYN_PROXY_ISO", 0) != 0 {
		gain = -gain
	}
	force := dynEnv("RT_DYN_FORCE", 0) != 0
	for _, i := range f.DynPrims {
		if int(i) >= len(f.Prims) {
			continue
		}
		p := f.Prims[i]
		old, seen := d.last[i]
		d.last[i] = p
		fd := d.fade[i]
		if (seen && bodyMoved(&old, &p)) || force {
			fd = 1
		} else {
			fd = float32(math.Max(0, float64(fd)-1.0/dynFadeFrames))
		}
		if fd <= 0 {
			delete(d.fade, i)
			continue
		}
		d.fade[i] = fd
		d.buf[i] = fd
		d.live = append(d.live, i)
		if gain != 0 {
			proxies = append(proxies, proxy{i, fd * gain})
		}
	}
	if len(d.live) == 0 {
		C.mtl_dyn_frame(r.b, nil, 0, nil, 0)
		return
	}
	// The most moving first, if there are more than the shader takes.
	if len(proxies) > dynProxyMax {
		sort.Slice(proxies, func(a, b int) bool { return math.Abs(float64(proxies[a].w)) > math.Abs(float64(proxies[b].w)) })
		proxies = proxies[:dynProxyMax]
	}
	pr := make([]uint32, 2*len(proxies)+2)
	for k, x := range proxies {
		pr[2*k] = x.idx
		pr[2*k+1] = math.Float32bits(x.w)
	}
	C.mtl_dyn_frame(r.b, (*C.float)(unsafe.Pointer(&d.buf[0])), C.int(len(d.buf)),
		(*C.uint32_t)(unsafe.Pointer(&pr[0])), C.int(len(proxies)))
}
