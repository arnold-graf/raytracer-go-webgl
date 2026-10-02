package metal

/*
#include "metal.h"
#include <stdlib.h>
*/
import "C"

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unsafe"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/webgpu"
	"raytracer/internal/webgpu/shaders"
)

// The pure-Metal backend: the same megakernel, written in MSL (msl/) rather
// than generated from WGSL by naga. Everything outside the shader is shared
// with the naga backend -- the packer, the buffers, the acceleration
// structures and their refit -- so the two differ only in the shader source and
// in how kernels reach their buffers: one argument buffer (msl/scene.h) instead
// of 30 bind slots.
//
// See docs/metal-pure.md.

//go:embed pure.metallib
var pureLib []byte

//go:embed pure.sha256
var pureSourcesSHA string

// chainPure is chain in the pure library's names. Same order and the same
// gating (enabledChain), so the two backends run the same passes on the same
// frame.
var chainPure = []kernelSpec{
	// SVGF's temporal gradients (default; RT_SVGF_GRAD=0 off): last frame's kept samples
	// replayed before trace_main keeps this frame's. Pure only.
	{"bounce_grad", 8, 8, -1, true},
	{"trace_main", 8, 8, -1, true},
	{"refl_fill", 8, 8, -1, false},
	{"refl_blur_h", 8, 8, -1, false},
	{"refl_blur_v", 8, 8, -1, false},
	// SVGF's quarter-resolution gather (default; RT_SVGF_QUARTER=0 off) and its per-surface
	// upsample into the records the passes below read. Pure only.
	{"svgf_quarter", 8, 8, -1, true},
	{"svgf_qup", 8, 8, -1, false},
	{"bounce_temporal", 8, 8, -1, false},
	// SVGF's guard band (default; RT_SVGF_GUARD=0 off): the history beyond the screen,
	// updated from the pass above. Pure only.
	{"svgf_guard", 8, 8, -1, true},
	{"bounce_atrous_0", 8, 8, -1, false},
	{"bounce_atrous_1", 8, 8, -1, false},
	{"bounce_atrous_2", 8, 8, -1, false},
	{"bounce_atrous_3", 8, 8, -1, false},
	// Bounce-only MetalFX: where the filters above would have run. The scaler
	// is encoded right after it.
	{"fx_bounce_in", 8, 8, -1, false},
	// Quarter-resolution bounce: the gather and the low-resolution G-buffer.
	// Dispatched over the full grid; threads past the quarter grid return.
	// Its temporal gradients, replaying last frame's kept samples first.
	{"fxq_grad", 8, 8, -1, true},
	{"bounce_quarter", 8, 8, -1, true},
	// Its anchored accumulation, after MetalFX (encoded after bounce_quarter).
	// After MetalFX (encoded after bounce_quarter): its longer memory, then
	// the opt-in world-space cache.
	{"fxq_stab", 8, 8, -1, false},
	{"fxq_cache_mark", 8, 8, -1, false},
	{"fxq_cache_update", 8, 8, -1, false},
	{"fxq_cache_resolve", 8, 8, -1, false},
	{"bounce_resolve", 8, 8, -1, false},
	{"shadow_radius_h", 8, 8, -1, false},
	{"shadow_radius_v", 8, 8, -1, false},
	{"shadow_soften_h", 8, 8, -1, false},
	{"shadow_soften_v", 8, 8, -1, false},
	{"aa_classify", 8, 8, -1, false},
	{"aa_resolve", 64, 1, aaDispatchBinding, true},
	// MetalFX runs between these two; see mtl_fx_init's fx_after.
	{"fx_color", 8, 8, -1, false},
	{"fx_present", 8, 8, -1, false},
	// Frame interpolation's depth and motion; the interpolator itself is
	// encoded after the whole chain (mtl_fi_init).
	{"fi_gbuffer", 8, 8, -1, true},
}

// NewPure creates the pure-Metal renderer. Like New, it uploads nothing until
// the first Render.
func NewPure(w, h int) (*Renderer, error) {
	if !Supported() {
		return nil, fmt.Errorf("metal: no ray-tracing capable device")
	}
	warnIfPureStale()
	maxDim := w
	if h > maxDim {
		maxDim = h
	}
	r := &Renderer{
		packer: webgpu.NewPacker(maxDim),
		w:      w, h: h, maxDim: maxDim,
		errBuf: make([]byte, 1024),
		pure:   true,
		chain:  chainPure,
	}
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	r.b = C.mtl_new(unsafe.Pointer(&pureLib[0]), C.size_t(len(pureLib)),
		errp, C.int(len(r.errBuf)))
	if r.b == nil {
		return nil, fmt.Errorf("metal: %s", cstr(r.errBuf))
	}
	sizes := webgpu.BindingSizes(maxDim)
	for b, n := range sizes {
		if C.mtl_alloc(r.b, C.int(b), C.size_t(n)) == 0 {
			r.Release()
			return nil, fmt.Errorf("metal: allocate binding %d (%d bytes)", b, n)
		}
	}
	// arrayLength(&aa_list) in WGSL; an argument-buffer pointer has no length.
	r.aaListLen = uint32(sizes[aaListBinding] / 4)
	for _, k := range chainPure {
		name := C.CString(k.name)
		traces := 0
		if k.traces {
			traces = 1
		}
		// trace_main also gets a MetalFX-mode pipeline; see FX_MODE in
		// msl/scene.h for why it is a separate compile, not a branch.
		fxVariant := 0
		if k.name == "trace_main" {
			fxVariant = 1
		}
		ok := C.mtl_pure_kernel(r.b, name, C.int(k.tx), C.int(k.ty), C.int(k.indirect),
			C.int(traces), C.int(fxVariant), errp, C.int(len(r.errBuf)))
		C.free(unsafe.Pointer(name))
		if ok == 0 {
			r.Release()
			return nil, fmt.Errorf("metal: %s", cstr(r.errBuf))
		}
	}
	r.aaReset = aaResetBytes()
	// The gradient replay reads last frame's slots and the gather writes this
	// frame's: independent, so they share the GPU (see fxq_grad).
	C.mtl_kernel_overlap_next(r.b, C.int(chainIndex(chainPure, "fxq_grad")))
	// MetalFX is optional: without it the backend renders exactly as before
	// and View.MetalFX is ignored.
	if C.mtl_fx_init(r.b, C.int(w), C.int(h), C.int(chainIndex(chainPure, "fx_color")), errp,
		C.int(len(r.errBuf))) == 1 {
		r.fxOK = true
		// Frame interpolation reprojects through the previous camera fxFrame
		// hands over, so it needs the rest of MetalFX too.
		if C.mtl_fi_init(r.b, C.int(w), C.int(h), C.int(outputBinding), errp, C.int(len(r.errBuf))) == 1 {
			r.fiOK = true
			r.fiBuf = make([]byte, w*h*4)
		} else {
			log.Printf("metal: frame interpolation unavailable: %s", cstr(r.errBuf))
		}
	} else {
		log.Printf("metal: MetalFX unavailable: %s", cstr(r.errBuf))
	}
	return r, nil
}

// syncFeatures specializes the pure pipelines on the scene's features, as the
// WGSL path does (featuresFor, shaders.Specialize): FEAT_* are function
// constants, so a feature the scene lacks is compiled out rather than skipped
// at run time, which frees the registers it held in the megakernel.
//
// The rebuild compiles in the background (mtl_pure_set_features) and frames
// keep rendering on the current pipelines meanwhile: done on the render thread
// it took seconds per rebuild and froze the app in the office. Within a scene
// the set only widens -- a feature once seen stays compiled in -- so whatever
// the packer reports frame to frame, a scene triggers at most a few rebuilds.
// RAYTRACER_NO_SHADER_SPECIALIZE keeps everything in, as it does there.
func (r *Renderer) syncFeatures(sc *scene.Scene, f shaders.Features) {
	if os.Getenv("RAYTRACER_NO_SHADER_SPECIALIZE") != "" {
		f = shaders.AllFeatures()
	}
	mask := pureFeatureMask(f)
	if sc != r.featScene {
		r.featScene, r.featMask = sc, mask
	} else {
		r.featMask |= mask
	}
	if C.mtl_pure_set_features(r.b, C.uint32_t(r.featMask)) == 1 {
		log.Printf("metal: specializing pipelines for %s (in the background)", f.Describe())
	}
}

// pureFeatureMask packs f in msl/types.h's function-constant order: terrain,
// water, campfire, then the primitive kinds. Primitive kinds stay on unless
// RT_SPECIALIZE_PRIMS is set: gating them measured slower on the Metal
// compiler before (see the note at FEAT_PRIM_* in types.h).
func pureFeatureMask(f shaders.Features) uint32 {
	// Campfire stays compiled in: with it out, the Metal compiler ran for
	// well over a minute at full CPU without finishing (office-sunset,
	// 2026-09-29), and blocking on that froze the app.
	var m uint32 = 1 << 2
	for i, on := range []bool{f.Terrain, f.Water} {
		if on {
			m |= 1 << i
		}
	}
	prims := os.Getenv("RT_SPECIALIZE_PRIMS") != ""
	for i, on := range f.Prim {
		if on || !prims {
			m |= 1 << (3 + i)
		}
	}
	return m
}

func chainIndex(ks []kernelSpec, name string) int {
	for i, k := range ks {
		if k.name == name {
			return i
		}
	}
	panic("metal: no kernel " + name)
}

// warnIfPureStale is warnIfStale for msl/: the library is embedded, so an
// edit under msl/ does nothing until genpure.sh runs and the binary is rebuilt.
func warnIfPureStale() {
	live, err := pureSourcesSHA256()
	if err != nil {
		return // no source tree next to the binary
	}
	if want := strings.TrimSpace(pureSourcesSHA); want != "" && want != live {
		log.Printf("metal: WARNING -- pure.metallib was built from different sources "+
			"(embedded %s, on disk %s). Edits under internal/metal/msl will NOT take effect. "+
			"Run `sh internal/metal/genpure.sh` and rebuild.", want[:12], live[:12])
	}
}

// pureSourcesSHA256 must match the stamp genpure.sh writes: for each file in
// sorted order, its name, a newline, then its bytes.
func pureSourcesSHA256() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", os.ErrInvalid
	}
	dir := filepath.Join(filepath.Dir(file), "msl")
	var names []string
	for _, pat := range []string{"*.h", "*.metal"} {
		m, err := filepath.Glob(filepath.Join(dir, pat))
		if err != nil {
			return "", err
		}
		for _, p := range m {
			names = append(names, filepath.Base(p))
		}
	}
	if len(names) == 0 {
		return "", os.ErrNotExist
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\n", n)
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// --- MetalFX ----------------------------------------------------------------------

// fxView is the view the frame is actually packed with. With the denoiser on
// it switches off what the denoiser replaces -- the bounce's temporal and
// a-trous filters -- and gathers the bounce on every pixel: half rate only works
// with a temporal filter to carry the skipped tiles, and without one a temporal
// accumulator converges to half the indirect light.
//
// Adaptive (spatial) AA is left to the caller in every mode: it is its own
// switch (RAYTRACER_AA_SPATIAL in the game), and with MetalFX on its
// supersampled edges are what MetalFX receives. Temporal AA alone changes
// nothing here -- the bounce keeps its filters.
//
// Bounce-only MetalFX needs the bounce *held out*, as its filters do, and the
// temporal flag is what holds it out -- and what makes the packer send the frame
// counter and previous camera the sampler and adaptive rays depend on. So the
// flag stays on and fxFrame skips the temporal kernel itself. A-trous goes, and
// half rate goes for the same reason as above: MetalFX would average the
// skipped tiles in as zero.
func (r *Renderer) fxView(v *render.View) *render.View {
	if !r.pure || !r.fxOK {
		return v
	}
	switch {
	case v.MetalFX:
		vv := *v
		vv.BounceTemporal = false
		vv.BounceAtrous = 0
		vv.BounceHalf = false
		return &vv
	case (v.MetalFXBounce || v.MetalFXBounceQuarter) && v.BounceRays > 0:
		vv := *v
		vv.BounceTemporal = true
		vv.BounceAtrous = 0
		vv.BounceHalf = false
		if v.MetalFXBounceQuarter {
			// Every quarter-resolution sample its own full rotation. At the
			// ordinary 0.15 neighbouring samples in a coherence tile share
			// most of their directions, and MetalFX takes their shared error
			// for signal: it flickered in fast motion and swam at the column
			// tops. At 1 both drop by ~30% (tmp/fs_bench.py), at no cost --
			// one sample per 2x2 block has little coherence to lose.
			// RT_FXQ_SPREAD overrides it, for A/B.
			vv.BounceSpread = 1
			if s, err := strconv.ParseFloat(os.Getenv("RT_FXQ_SPREAD"), 64); err == nil {
				vv.BounceSpread = s
			}
		}
		return &vv
	}
	return v
}

// fxFrame hands this frame's jitter and matrices to the host and turns the two
// FX kernels on or off to match.
func (r *Renderer) fxFrame(cam *camera.Camera, v *render.View, enabled []C.int) {
	if !r.pure || !r.fxOK {
		return
	}
	// The host's mode values are msl/scene.h's: 1 the denoiser on the frame,
	// 3 temporal AA, 4 the denoiser on the bounce alone. One scaler per frame;
	// the whole-frame denoiser does its own temporal AA, so it wins.
	mode := 0
	switch {
	case v.MetalFX:
		mode = 1
	// The bounce modes only with bounce on (key 8). Run with no rays, the
	// quarter gather divided by zero and its NaNs filled the world-space
	// cache before the bounce was ever switched on.
	case v.MetalFXBounceQuarter && v.BounceRays > 0:
		mode = 5
	case v.MetalFXBounce && v.BounceRays > 0:
		mode = 4
	case v.TemporalAA:
		mode = 3
	}
	on := mode != 0
	// Switching modes is a cut as far as either scaler's history goes.
	reset := on && mode != r.fxWasMode
	r.fxWasMode = mode
	if on {
		r.fxFrameNo++
	}
	// jx, jy jitter the camera ray; tx, ty are what MetalFX is told.
	var jx, jy, tx, ty float32
	switch mode {
	case 1, 3:
		i := r.fxFrameNo%16 + 1
		jx = float32(halton(i, 2) - 0.5)
		jy = float32(halton(i, 3) - 0.5)
		// MetalFX is told the *negative* of the offset the ray was jittered
		// by -- "the offset this scaler samples to return to the frame's
		// reference frame". The header does not say which, and it is not
		// visible on a still frame; measured in motion, the positive sign left
		// every accumulated sample up to a pixel out and the worst block 57
		// levels off, against 14.
		tx, ty = -jx, -jy
	case 5:
		// Nothing is jittered, but the bounce sample, the top-left pixel of
		// its k-pixel block (RT_FXQ_RES), sits 0.5 - 0.5/k of a low-resolution
		// pixel up and left of that pixel's centre: a quarter for the default
		// 2x2, nothing along an axis with a sample per pixel. Told negated, as
		// above. (Rotating it through the block by frame, now that the
		// upsample is our own, was measured again 2026-09-30: 8% less flicker
		// sprinting, 26% more swim at the column tops.)
		var kx, ky C.uint32_t
		C.mtl_fxq_res(&kx, &ky)
		tx, ty = 0.5-0.5/float32(kx), 0.5-0.5/float32(ky)
	}
	// Mode 4 does not jitter at all: the bounce is low-frequency and needs no
	// antialiasing from MetalFX, and a jittered primary ray would change the
	// rest of the frame, which modes 4 and 5 leave exactly as it is.
	w2v, v2c := fxMatrices(cam, r.w, r.h)
	// The previous camera for motion vectors: last frame's, or this one's on
	// the first frame (zero motion, and the history is being reset anyway).
	fwd, right, up := cam.Basis()
	cur := [16]float32{
		float32(cam.Pos.X), float32(cam.Pos.Y), float32(cam.Pos.Z), 0,
		float32(fwd.X), float32(fwd.Y), float32(fwd.Z), 0,
		float32(right.X), float32(right.Y), float32(right.Z), 0,
		float32(up.X), float32(up.Y), float32(up.Z), 0,
	}
	prev := r.fxPrevCam
	if reset || !r.fxHavePrev {
		prev = cur
	}
	r.fxPrevCam, r.fxHavePrev = cur, true
	flag := C.int(mode)
	after := chainIndex(chainPure, "fx_color")
	switch mode {
	case 4:
		after = chainIndex(chainPure, "fx_bounce_in")
	case 5:
		after = chainIndex(chainPure, "bounce_quarter")
	}
	rst := C.int(0)
	if reset {
		rst = 1
	}
	C.mtl_fx_frame(r.b, flag, C.float(jx), C.float(jy), C.float(tx), C.float(ty),
		(*C.float)(unsafe.Pointer(&w2v[0])), (*C.float)(unsafe.Pointer(&v2c[0])),
		C.uint32_t(r.fxFrameNo), (*C.float)(unsafe.Pointer(&prev[0])), C.int(after), rst)
	switch mode {
	case 1, 3:
		enabled[chainIndex(chainPure, "fx_color")] = 1
		enabled[chainIndex(chainPure, "fx_present")] = 1
	case 4:
		// MetalFX in place of the bounce's temporal filter: the kernel is
		// skipped while its flag stays on (see fxView).
		enabled[chainIndex(chainPure, "fx_bounce_in")] = 1
		enabled[chainIndex(chainPure, "bounce_temporal")] = 0
	case 5:
		// The gather itself moves here from trace_main; see bounce_quarter.
		// RT_FXQ_GRAD=0 skips the replay, so no change is ever measured (A/B).
		if os.Getenv("RT_FXQ_GRAD") != "0" {
			enabled[chainIndex(chainPure, "fxq_grad")] = 1
		}
		enabled[chainIndex(chainPure, "bounce_quarter")] = 1
		enabled[chainIndex(chainPure, "fxq_stab")] = 1
		enabled[chainIndex(chainPure, "fxq_cache_mark")] = 1
		enabled[chainIndex(chainPure, "fxq_cache_update")] = 1
		enabled[chainIndex(chainPure, "fxq_cache_resolve")] = 1
		enabled[chainIndex(chainPure, "bounce_temporal")] = 0
	}
}

func halton(i, base int) float64 {
	f, r := 1.0, 0.0
	for i > 0 {
		f /= float64(base)
		r += f * float64(i%base)
		i /= base
	}
	return r
}

// fxMatrices are column-major, as simd_float4x4 is. View space is the tracer's
// camera frame (x right, y up, z forward), and the projection is the reversed-Z
// one fx_gbuffer writes depth with (FX_NEAR / FX_FAR in msl/scene.h). The
// field of view and aspect are the packer's: tan(30 deg) and w/h.
func fxMatrices(cam *camera.Camera, w, h int) (w2v, v2c [16]float32) {
	const near, far = 0.05, 4000.0
	fwd, right, up := cam.Basis()
	p := cam.Pos
	w2v = [16]float32{
		float32(right.X), float32(up.X), float32(fwd.X), 0,
		float32(right.Y), float32(up.Y), float32(fwd.Y), 0,
		float32(right.Z), float32(up.Z), float32(fwd.Z), 0,
		float32(-right.Dot(p)), float32(-up.Dot(p)), float32(-fwd.Dot(p)), 1,
	}
	fs := math.Tan(math.Pi / 6)
	aspect := float64(w) / float64(h)
	a := -near / (far - near)
	b := near * far / (far - near)
	v2c = [16]float32{
		float32(1 / (aspect * fs)), 0, 0, 0,
		0, float32(1 / fs), 0, 0,
		0, 0, float32(a), 1,
		0, 0, float32(b), 0,
	}
	return
}
