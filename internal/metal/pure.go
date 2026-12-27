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
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unsafe"

	"raytracer/internal/camera"
	"raytracer/internal/render"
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
	{"trace_main", 8, 8, -1, true},
	// The shadow rays trace_main listed (msl/scene.h ShadowRay), then their
	// light into the pixels.
	{"shadow_rays", 8, 8, -1, true},
	{"shadow_apply", 8, 8, -1, false},
	// Marks shadow edges in this frame's reusable shadow answers (svFrame).
	{"sv_edges", 8, 8, -1, false},
	{"refl_fill", 8, 8, -1, false},
	{"refl_blur_h", 8, 8, -1, false},
	{"refl_blur_v", 8, 8, -1, false},
	{"bounce_temporal", 8, 8, -1, false},
	{"bounce_atrous_0", 8, 8, -1, false},
	{"bounce_atrous_1", 8, 8, -1, false},
	{"bounce_atrous_2", 8, 8, -1, false},
	{"bounce_atrous_3", 8, 8, -1, false},
	// Quarter-resolution MetalFX bounce, where the filters above would have
	// run: its temporal gradients (replaying last frame's kept samples), the
	// gather and low-resolution G-buffer, MetalFX (encoded after
	// bounce_quarter), then fxq_stab's longer memory. Dispatched over the
	// full grid; threads past the quarter grid return.
	// Paired change measurement (RT_FXQ_PAIR): replays every texel's sample
	// from last frame, ahead of bounce_quarter, which turns the change into
	// the denoiser's reactive mask.
	{"fxq_pairs", 8, 8, -1, true},
	{"fxq_grad", 8, 8, -1, true},
	{"bounce_quarter", 8, 8, -1, true},
	// ReSTIR GI on the quarter-resolution samples (RT_GI, docs/restir-gi.md):
	// MetalFX is then encoded after gi_spatial instead.
	{"gi_temporal", 8, 8, -1, false},
	{"gi_pair", 8, 8, -1, true},
	{"gi_spatial", 8, 8, -1, false},
	{"fxq_stab", 8, 8, -1, false},
	// The duplication map, from this frame's final reservoirs for the next.
	{"gi_dup", 8, 8, -1, false},
	{"fog_march", 8, 8, -1, true}, // quarter-res fog in-scatter (msl/trace.h)
	// Packs the soft-shadow filter's neighbour reads (msl/trace.h); ahead of
	// bounce_resolve, whose upsample reads the same normals and depths.
	{"shadow_pack", 8, 8, -1, false},
	{"bounce_resolve", 8, 8, -1, false},
	{"shadow_radius_h", 8, 8, -1, false},
	{"shadow_radius_v", 8, 8, -1, false},
	{"shadow_soften_h", 8, 8, -1, false},
	{"shadow_soften_v", 8, 8, -1, false},
	{"aa_classify", 8, 8, -1, false},
	{"aa_resolve", 64, 1, aaDispatchBinding, true},
	// Frame interpolation's depth and motion; the interpolator itself is
	// encoded after the whole chain (mtl_fi_init).
	{"fi_gbuffer", 8, 8, -1, true},
	// MetalFX AA's dither and quantization, encoded after the scaler
	// (mtl_taa_init), never as part of the chain.
	{"taa_post", 8, 8, -1, false},
	// The G-buffer debug view (View.GBufferView), encoded last, after
	// taa_post, never as part of the chain.
	{"gbuf_show", 8, 8, -1, true},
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
	// The pure shaders trace Apple's structures and never read the packed
	// BVH: dynamic bodies get a structure of their own (syncAccelSplit).
	r.packer.SetMetalTracing(true)
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	r.b = C.mtl_new(unsafe.Pointer(&pureLib[0]), C.size_t(len(pureLib)),
		errp, C.int(len(r.errBuf)))
	if r.b == nil {
		return nil, fmt.Errorf("metal: %s", cstr(r.errBuf))
	}
	sizes := webgpu.BindingSizes(maxDim)
	// The cost heatmap's planes follow the profile counters (msl/profile.h
	// heat_flush, Renderer.SetHeatmap).
	sizes[webgpu.ProfileBinding] += uint64(heatPlanes * maxDim * maxDim * 4)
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
		ok := C.mtl_pure_kernel(r.b, name, C.int(k.tx), C.int(k.ty), C.int(k.indirect),
			C.int(traces), errp, C.int(len(r.errBuf)))
		C.free(unsafe.Pointer(name))
		if ok == 0 {
			r.Release()
			return nil, fmt.Errorf("metal: %s", cstr(r.errBuf))
		}
	}
	r.aaReset = aaResetBytes(16)
	// The gradient replay reads last frame's slots and the gather writes this
	// frame's: independent, so they share the GPU (see fxq_grad).
	C.mtl_kernel_overlap_next(r.b, C.int(chainIndex(chainPure, "fxq_grad")))
	// MetalFX is optional: without it the bounce keeps its SVGF filters and
	// View.MetalFXBounceQuarter is ignored.
	if C.mtl_fx_init(r.b, C.int(w), C.int(h), C.int(chainIndex(chainPure, "bounce_quarter")), errp,
		C.int(len(r.errBuf))) == 1 {
		r.fxOK = true
		// Frame interpolation reprojects through the previous camera fxFrame
		// hands over, so it needs the rest of MetalFX too.
		if C.mtl_fi_init(r.b, C.int(w), C.int(h), C.int(outputBinding), C.float(camera.FOVDeg), errp, C.int(len(r.errBuf))) == 1 {
			r.fiOK = true
			r.fiBuf = make([]byte, w*h*4)
			// MetalFX AA reads the interpolator's depth and motion.
			if C.mtl_taa_init(r.b, C.int(w), C.int(h), C.int(chainIndex(chainPure, "taa_post")), errp, C.int(len(r.errBuf))) == 1 {
				r.taaOK = true
			} else {
				log.Printf("metal: MetalFX AA unavailable: %s", cstr(r.errBuf))
			}
		} else {
			log.Printf("metal: frame interpolation unavailable: %s", cstr(r.errBuf))
		}
	} else {
		log.Printf("metal: MetalFX unavailable: %s", cstr(r.errBuf))
	}
	return r, nil
}

// featGatherBit is FEAT_GATHER's bit in the pure feature mask (function
// constant 14, msl/types.h): trace_main gathers the bounce itself.
const featGatherBit = 1 << 13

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
func (r *Renderer) syncFeatures(v *render.View, f shaders.Features) {
	sc := v.Scene
	mask := pureFeatureMask(f) | clayFeature(sc) | portalFeature(sc)
	if v.BounceRays > 0 && !(r.fxOK && v.MetalFXBounceQuarter) {
		mask |= featGatherBit
	}
	if os.Getenv("RAYTRACER_NO_SHADER_SPECIALIZE") != "" {
		mask = pureFeatureMask(shaders.AllFeatures()) | featClayBit | featPortalBit | featGatherBit
	}
	// Diagnostics: RT_FEAT_MASK=0x… forces a feature set, to time one constant
	// at a time.
	if v, err := strconv.ParseUint(os.Getenv("RT_FEAT_MASK"), 0, 32); err == nil {
		mask = uint32(v)
	}
	if sc != r.featScene {
		r.featScene, r.featMask = sc, mask
	} else {
		r.featMask |= mask
	}
	if C.mtl_pure_set_features(r.b, C.uint32_t(r.featMask)) == 1 {
		log.Printf("metal: specializing pipelines for %s (in the background)", f.Describe())
		// A benchmark must not time the generic pipelines while the
		// specialized ones compile.
		if os.Getenv("RT_SPECIALIZE_WAIT") != "" {
			C.mtl_pure_wait_features(r.b)
		}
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

// fxView is the view the frame is actually packed with. The quarter-resolution
// bounce needs the bounce *held out*, as its filters do, and the temporal flag
// is what holds it out -- and what makes the packer send the frame counter and
// previous camera the sampler and adaptive rays depend on. So the flag stays on
// and fxFrame skips the temporal kernel itself. A-trous goes, and so does half
// rate: MetalFX would average the skipped tiles in as zero.
func (r *Renderer) fxView(v *render.View) *render.View {
	if !r.pure || !r.fxOK || !v.MetalFXBounceQuarter || v.BounceRays == 0 {
		return v
	}
	vv := *v
	vv.BounceTemporal = true
	vv.BounceAtrous = 0
	vv.BounceHalf = false
	// Every quarter-resolution sample its own full rotation. At the ordinary
	// 0.15 neighbouring samples in a coherence tile share most of their
	// directions, and MetalFX takes their shared error for signal: it
	// flickered in fast motion and swam at the column tops. At 1 both drop by
	// ~30% (tmp/fs_bench.py), at no cost -- one sample per 2x2 block has
	// little coherence to lose. RT_FXQ_SPREAD overrides it, for A/B.
	vv.BounceSpread = 1
	if s, err := strconv.ParseFloat(os.Getenv("RT_FXQ_SPREAD"), 64); err == nil {
		vv.BounceSpread = s
	}
	return &vv
}

// fxFrame hands this frame's matrices and previous camera to the host and
// turns the quarter-resolution bounce's kernels on or off to match.
func (r *Renderer) fxFrame(cam *camera.Camera, v *render.View, enabled []C.int) {
	if !r.pure || !r.fxOK {
		return
	}
	// Only with bounce on (key 8). Run with no rays, the quarter gather
	// divided by zero and its NaNs filled the history before the bounce was
	// ever switched on.
	on := v.MetalFXBounceQuarter && v.BounceRays > 0
	// Switching on is a cut as far as MetalFX's history goes.
	reset := on && !r.fxWasOn
	r.fxWasOn = on
	// Nothing is jittered, but the bounce sample, the top-left pixel of its
	// k-pixel block (RT_FXQ_RES), sits 0.5 - 0.5/k of a low-resolution pixel
	// up and left of that pixel's centre: a quarter for the default 2x2,
	// nothing along an axis with a sample per pixel. MetalFX is told the
	// *negative* of an offset ("the offset this scaler samples to return to the
	// frame's reference frame"); measured in motion, the positive sign left
	// every accumulated sample up to a pixel out. (Rotating the sample through
	// the block by frame was measured again 2026-09-30: 8% less flicker
	// sprinting, 26% more swim at the column tops.)
	var kx, ky C.uint32_t
	C.mtl_fxq_res(&kx, &ky)
	tx, ty := 0.5-0.5/float32(kx), 0.5-0.5/float32(ky)
	// Under MetalFX AA the sample moves by the jitter as well, in pixels: a
	// k-th of that in quarter texels, told negated like the rest.
	tx -= r.taaJ[0] / float32(kx)
	ty -= r.taaJ[1] / float32(ky)
	w2v, v2c := fxMatrices(cam, r.w, r.h)
	// The previous camera for motion vectors: last frame's, or this one's on
	// the first frame (zero motion, and the history is being reset anyway).
	// Handed over whether or not the bounce is on: fi_gbuffer needs it too.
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
	flag, rst := C.int(0), C.int(0)
	if on {
		flag = 1
	}
	if reset {
		rst = 1
	}
	gi, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("RT_GI")))
	giOn := gi > 0
	after := chainIndex(chainPure, "bounce_quarter")
	if giOn {
		after = chainIndex(chainPure, "gi_spatial")
	}
	C.mtl_fx_frame(r.b, flag, C.float(tx), C.float(ty),
		(*C.float)(unsafe.Pointer(&w2v[0])), (*C.float)(unsafe.Pointer(&v2c[0])),
		(*C.float)(unsafe.Pointer(&prev[0])), C.int(after), rst)
	if !on {
		return
	}
	if giOn {
		enabled[chainIndex(chainPure, "gi_temporal")] = 1
		enabled[chainIndex(chainPure, "gi_spatial")] = 1
	}
	if gi >= 2 {
		enabled[chainIndex(chainPure, "gi_pair")] = 1
	}
	if gi >= 3 {
		enabled[chainIndex(chainPure, "gi_dup")] = 1
	}
	// The gather itself moves here from trace_main; see bounce_quarter.
	// RT_FXQ_GRAD=0 skips the replay, so no change is ever measured (A/B).
	if os.Getenv("RT_FXQ_GRAD") != "0" {
		enabled[chainIndex(chainPure, "fxq_grad")] = 1
	}
	enabled[chainIndex(chainPure, "bounce_quarter")] = 1
	enabled[chainIndex(chainPure, "fxq_stab")] = 1
	// The paired replay: only on a frame where something moved (the boxes
	// syncAccel found), as metal.m arms the shaders.
	if os.Getenv("RT_FXQ_PAIR") != "0" && len(r.sv.dyn) > 0 {
		enabled[chainIndex(chainPure, "fxq_pairs")] = 1
	}
	enabled[chainIndex(chainPure, "bounce_temporal")] = 0
}

// fxMatrices are column-major, as simd_float4x4 is. View space is the tracer's
// camera frame (x right, y up, z forward), and the projection is the reversed-Z
// one bounce_quarter and fi_gbuffer write depth with (FX_NEAR / FX_FAR in
// msl/scene.h). The field of view and aspect are the packer's: tan(30 deg) and
// w/h.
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
	fs := camera.FOVScale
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
