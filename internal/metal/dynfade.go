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

	"raytracer/internal/webgpu"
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

// dynRestFrames is how long a stopped body stays in the moving bodies'
// denoiser (RT_DYN_REST; 0: only while it moves): long enough for the static
// denoiser, handed the body at the stop, to settle before bounce_resolve
// cross-fades to it (FXQ_REST_* in msl/scene.h).
const dynRestFrames = 45

// dynProxyMax matches DYN_PROXY_MAX in msl/scene.h.
const dynProxyMax = 64

type dynFade struct {
	// prev: every dynamic primitive as of last frame, for mtl_fx_mov_frame;
	// rest: each one's rest, absent at 0; state: Scene.dyn_state, one per
	// prims[] entry (0 static, 1 + rest dynamic).
	prev  map[uint32]webgpu.GPUPrimitive
	rest  map[uint32]float32
	state []float32
	last  map[uint32]webgpu.GPUPrimitive
	fade  map[uint32]float32
	buf   []float32
	// live: buf has nonzero entries that the next frame must clear.
	live []uint32
}

func dynEnv(name string, def float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(name), 64); err == nil {
		return v
	}
	return def
}

// dynFrame updates the fades from this frame's packed primitives and hands
// them to the backend. Called once per Render, with no frame in flight.
func (r *Renderer) dynFrame(f *webgpu.Frame) {
	d := &r.dyn
	// Whether any dynamic primitive changed this frame, and each one's rest:
	// 1 while it moves, falling to 0 over restFrames after it stops. The
	// moving bodies' denoiser runs while anything moves or rests, and a
	// resting body stays in it while the static denoiser learns it
	// underneath (Scene.dyn_state). Independent of RT_DYN_SKIP.
	moving, resting := false, false
	if f.Prims != nil && len(f.DynPrims) > 0 {
		if d.prev == nil {
			d.prev = make(map[uint32]webgpu.GPUPrimitive, len(f.DynPrims))
			d.rest = make(map[uint32]float32, len(f.DynPrims))
		}
		if len(d.state) != len(f.Prims) {
			d.state = make([]float32, len(f.Prims))
		} else {
			clear(d.state)
		}
		restFrames := dynEnv("RT_DYN_REST", dynRestFrames)
		for _, i := range f.DynPrims {
			if int(i) >= len(f.Prims) {
				continue
			}
			p := f.Prims[i]
			rs := d.rest[i]
			if old, ok := d.prev[i]; ok && old != p {
				moving = true
				rs = 1
			} else if restFrames > 0 {
				rs = float32(math.Max(0, float64(rs)-1.0/restFrames))
			} else {
				rs = 0
			}
			d.prev[i] = p
			if rs > 0 {
				d.rest[i] = rs
				resting = true
			} else {
				delete(d.rest, i)
			}
			d.state[i] = 1 + rs
		}
		C.mtl_dyn_state(r.b, (*C.float)(unsafe.Pointer(&d.state[0])), C.int(len(d.state)))
	} else {
		C.mtl_dyn_state(r.b, nil, 0)
	}
	mv := C.int(0)
	if moving || resting {
		mv = 1
	}
	C.mtl_fx_mov_frame(r.b, mv)
	if f.Prims == nil || len(f.DynPrims) == 0 || dynEnv("RT_DYN_SKIP", 1) == 0 {
		d.last, d.fade = nil, nil
		C.mtl_dyn_frame(r.b, nil, 0, nil, 0)
		return
	}
	if d.last == nil {
		d.last = make(map[uint32]webgpu.GPUPrimitive, len(f.DynPrims))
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
		if (seen && p != old) || force {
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
