// Package metal renders with Apple's ray-tracing acceleration structures in
// place of the WGSL BVH traversal.
//
// It is a sibling of internal/webgpu, not a replacement: the same megakernel,
// generated from the same WGSL (gen.sh), fed by the same packer
// (webgpu.Packer). Traversal is the only thing that differs, which is what
// keeps the two backends from drifting. See docs/metal-backend.md.
package metal

/*
#cgo CFLAGS: -x objective-c -fmodules -Wno-unused-command-line-argument
#cgo LDFLAGS: -framework Metal -framework MetalFX -framework Foundation
#include "metal.h"
#include <stdlib.h>
*/
import "C"

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"raytracer/internal/camera"
	"raytracer/internal/frametrace"
	"raytracer/internal/probe"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
	"raytracer/internal/webgpu"
	"raytracer/internal/webgpu/shaders"
)

//go:embed trace.metallib
var traceLib []byte

//go:embed trace.metal.json
var traceManifest []byte

//go:embed trace.sha256
var traceModulesSHA string

// warnIfStale reports when the embedded Metal library was built from different
// shader sources than the ones on disk.
//
// The two backends fail differently here and only one of them is loud. The
// WebGPU path relinks itself -- shaders/resolve.go reruns link.sh whenever a
// module is newer than trace_linked.wgsl -- so a .wesl edit is picked up by the
// next `go run`. The Metal library is embedded, so the same edit changes
// nothing at all until `sh internal/metal/gen.sh` is run *and* the binary is
// rebuilt. Since -backend auto prefers Metal, the default experience of editing
// a shader is that it silently does not take effect.
//
// That has cost real time more than once, so it is a warning rather than a
// comment somewhere.
func warnIfStale() {
	dir, err := shaders.Dir()
	if err != nil {
		// No source tree next to the binary: a shipped build, where the
		// embedded library is authoritative and there is nothing to compare.
		return
	}
	live, err := shaders.ModulesSHA256(dir)
	if err != nil {
		return
	}
	if want := strings.TrimSpace(traceModulesSHA); want != "" && want != live {
		log.Printf("metal: WARNING -- trace.metallib was built from different shader sources "+
			"(embedded %s, on disk %s). Shader edits will NOT take effect on this backend. "+
			"Run `sh internal/metal/gen.sh` and rebuild, or use -backend webgpu.",
			want[:12], live[:12])
	}
}

const (
	// sizesBinding parks naga's runtime-array size table past the real
	// bindings, which run 0..29. rtHandleBinding is where mslpatch puts the
	// argument buffer holding the structures and function tables.
	sizesBinding      = 31
	rtHandleBinding   = 30
	aaDispatchBinding = 29
	aaListBinding     = 28
	outputBinding     = 1
	// bufferSizesFields is how many uints naga's size table holds. Most back
	// bounds checks that never fire for a valid index; the one that is
	// semantic is found and set explicitly. See sizeTable.
	bufferSizesFields = 64
)

// Supported reports whether this machine can run the Metal backend at all.
func Supported() bool { return C.mtl_supported() == 1 }

type argBinding struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
}

type tgBinding struct {
	Index int `json:"index"`
	Bytes int `json:"bytes"`
}

// Renderer implements render.Renderer.
type Renderer struct {
	b *C.MTLBackend
	// phase is the CPU side of the last Render, for LastPhaseTimings.
	phase  render.PhaseTimings
	packer *webgpu.Packer
	w, h   int
	maxDim int

	built bool
	// accelRot is the rotation-group threshold the structures were last
	// built with (accelRotMinSA); 0 is off.
	accelRot float64
	builds   int
	refits   int
	lastAcc  *webgpu.AccelPack
	// The dynamic bodies' leaves in the pure backend's structures; frames
	// since those were last built, and whether a body has moved since.
	dynGeom, dynBlk map[uint32]dynLeaf
	accelAge        int
	accelMoved      bool

	// pure selects the hand-written MSL library and its bindless binding
	// model (pure.go); chain is the dispatch order for whichever is loaded.
	pure      bool
	chain     []kernelSpec
	aaListLen uint32

	// Pipelining (SetPipelined): a frame is in flight between Render calls.
	pipelined bool
	inflight  bool
	presented bool

	// MetalFX state (pure only).
	fxOK       bool
	fxWasOn    bool
	fxPrevCam  [16]float32
	portals    portalState
	fxHavePrev bool
	aaReset    []byte

	// Frame interpolation (pure only; SetFrameInterpolation). fiBuf holds the
	// frame halfway between the one Render last returned and the one before;
	// fiReady says it is current.
	fiOK     bool
	fiOn     bool
	fiReady  bool
	fiBuf    []byte
	fiLastAt time.Time

	// MetalFX AA (pure only; View.MetalFXAA): available, and the frame
	// count that walks the jitter sequence.
	taaOK bool
	taaN  int
	// This frame's jitter in pixels, zero with MetalFX AA off.
	taaJ [2]float32

	// The FEAT_* set asked of the pure pipelines for featScene (pure only);
	// see syncFeatures.
	featMask  uint32
	featScene *scene.Scene

	// Shadow visibility reuse (pure only; shadowreuse.go).
	sv svState

	// Moving bodies' fades and proxies (pure only; dynfade.go).
	dyn dynFade

	// Volumetric fog (pure only; fog.go, msl/trace.h's fog_march): the last
	// medium hash the fog history was built against. Only the medium and a
	// scene rebuild reset it -- see fogFrame.
	fogKey uint64

	// The clay face (pure only; clay.go, msl/clay.h).
	clay clayState
	// The floral wallpaper's tile is on the GPU (floralFrame).
	floralUp bool

	// Shader workload counters (SetProfiling): profiling arms the next frames,
	// profInflight says the frame in flight was armed, prof holds the last
	// collected frame's counts.
	profiling    bool
	profInflight bool
	prof         webgpu.GPUProfileCounters
	// heat arms the cost heatmap (SetHeatmap); heatInflight and lastHeat
	// mirror profInflight and prof.
	heat, heatInflight bool
	lastHeat           render.Heatmap
	// aaPrev is the last frame's aaKey, for aaStaticFrame.
	aaPrev aaKey
	aaHave bool

	errBuf   []byte
	frameErr error
}

// New creates the backend and uploads nothing; the first Render packs the scene
// and builds the acceleration structures.
func New(w, h int) (*Renderer, error) {
	if !Supported() {
		return nil, fmt.Errorf("metal: no ray-tracing capable device")
	}
	warnIfStale()
	maxDim := w
	if h > maxDim {
		maxDim = h
	}
	r := &Renderer{
		packer: webgpu.NewPacker(maxDim),
		w:      w, h: h, maxDim: maxDim,
		errBuf: make([]byte, 1024),
		chain:  chain,
	}
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	r.b = C.mtl_new(unsafe.Pointer(&traceLib[0]), C.size_t(len(traceLib)),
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
	if err := r.allocSizeTable(); err != nil {
		r.Release()
		return nil, err
	}
	if err := r.addKernels(); err != nil {
		r.Release()
		return nil, err
	}
	r.aaReset = aaResetBytes(16)
	return r, nil
}

// aaResetBytes is the indirect header aa_classify starts from each frame: zero
// threadgroups, and y = z = 1. The task list must start empty or the previous
// frame's work is redispatched. n is the header's size: 16, or for the pure
// backend 16 more for the per-class task counts of the AA cost buckets.
func aaResetBytes(n int) []byte {
	b := make([]byte, n)
	for h := 0; h+16 <= n; h += 16 {
		binary.LittleEndian.PutUint32(b[h+4:], 1)
		binary.LittleEndian.PutUint32(b[h+8:], 1)
	}
	return b
}

func (r *Renderer) Release() {
	if r.b != nil {
		C.mtl_free(r.b)
		r.b = nil
	}
}

// Render fills buf by packing the scene, updating the acceleration structures
// and running the kernel chain.
func (r *Renderer) Render(buf []byte, cam *camera.Camera, v *render.View, _ int) {
	if r.b == nil || cam == nil || len(buf) < r.w*r.h*4 {
		return
	}
	n := r.w * r.h * 4
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	t0 := time.Now()
	var tWait, tRead time.Time
	// Pipelined: finish the frame the GPU was rendering while the game ran its
	// update and draw, and hand it back. This has to happen before packing:
	// the buffers are shared-storage and written in place, and so are the
	// acceleration structures a refit updates, so nothing below may run while
	// that frame can still read them.
	if r.inflight {
		r.inflight = false
		if C.mtl_wait(r.b, errp, C.int(len(r.errBuf))) == 0 {
			r.fail(buf, fmt.Errorf("%s", cstr(r.errBuf)))
			return
		}
		tWait = time.Now()
		C.mtl_read(r.b, C.int(outputBinding), unsafe.Pointer(&buf[0]), C.size_t(n))
		r.readInterpolated()
		r.readProfile()
		r.traceGPU()
		tRead = time.Now()
	} else {
		tWait, tRead = t0, t0
	}
	fv := r.fxView(v)
	f := r.packer.Pack(cam, fv, r.w, r.h)
	tPack := time.Now()
	if r.profiling || r.heat {
		// params.profile_enabled, which the packer only sets for the wgpu
		// renderer's own sample frames: bit 0 the counters, bit 1 the heatmap
		// (msl/profile_decl.h PROF_COUNTERS, PROF_HEAT).
		var bits byte
		zero := 0
		if r.profiling {
			bits |= 1
			zero = webgpu.ProfileCounterBytes
		}
		if r.heat {
			bits |= 2
			zero = webgpu.ProfileCounterBytes + heatPlanes*r.w*r.h*4
		}
		f.Bindings[0][webgpu.ProfileEnabledOffset] = bits
		C.mtl_zero(r.b, C.int(webgpu.ProfileBinding), C.size_t(zero))
	}
	r.profInflight = r.profiling
	r.heatInflight = r.heat
	for b, data := range f.Bindings {
		if C.mtl_write(r.b, C.int(b), unsafe.Pointer(&data[0]), C.size_t(len(data))) == 0 {
			r.fail(buf, fmt.Errorf("write binding %d", b))
			return
		}
	}
	for _, w := range f.Writes {
		if len(w.Data) == 0 {
			continue
		}
		if C.mtl_write_at(r.b, C.int(w.Binding), C.size_t(w.Offset), unsafe.Pointer(&w.Data[0]), C.size_t(len(w.Data))) == 0 {
			r.fail(buf, fmt.Errorf("write binding %d at %d", w.Binding, w.Offset))
			return
		}
	}
	tUpload := time.Now()
	if err := r.syncAccel(f); err != nil {
		r.fail(buf, err)
		return
	}
	tAccel := time.Now()
	C.mtl_write(r.b, C.int(aaDispatchBinding), unsafe.Pointer(&r.aaReset[0]), C.size_t(len(r.aaReset)))

	if r.pure {
		r.syncFeatures(fv, f.Features)
		r.floralFrame()
		r.clayFrame(fv.Scene)
		r.portalFrame(fv.Scene)
	}
	gx, gy := C.int((r.w+7)/8), C.int((r.h+7)/8)
	enabled := enabledChain(r.chain, f)
	// MetalFX AA's jitter first: the quarter bounce's denoiser is told it.
	r.taaFrame(fv, enabled)
	if r.pure {
		C.mtl_gbuf_view(r.b, C.int(chainIndex(chainPure, "gbuf_show")), C.int(fv.GBufferView))
	}
	r.fxFrame(cam, fv, enabled)
	r.fiFrame(enabled)
	if r.pure {
		r.svFrame(cam, enabled)
		r.dynFrame(f)
		r.fogFrame(fv.Scene, enabled, f.StaticChanged)
	}
	// The first pipelined frame still waits, or it would present black.
	wait := C.int(1)
	if r.pipelined && r.presented {
		wait = 0
	}
	var ok C.int
	if r.pure {
		c := C.int(0)
		if r.aaStaticFrame(cam, fv, f) {
			c = 1
		}
		C.mtl_aa_frame(r.b, c)
		ok = C.mtl_pure_frame(r.b, gx, gy, &enabled[0], C.uint32_t(r.aaListLen), wait, errp, C.int(len(r.errBuf)))
	} else {
		ok = C.mtl_frame(r.b, gx, gy, &enabled[0], wait, errp, C.int(len(r.errBuf)))
	}
	if ok == 0 {
		r.fail(buf, fmt.Errorf("%s", cstr(r.errBuf)))
		return
	}
	tSubmit := time.Now()
	ms := func(a, b time.Time) float64 { return float64(b.Sub(a).Microseconds()) / 1000 }
	r.phase = render.PhaseTimings{
		Wait: ms(t0, tWait), Readback: ms(tWait, tRead), Pack: ms(tRead, tPack),
		Upload: ms(tPack, tUpload), Accel: ms(tUpload, tAccel), Submit: ms(tAccel, tSubmit),
		Total: ms(t0, tSubmit),
	}
	if frametrace.Active() {
		for _, s := range [...]struct {
			name     string
			from, to time.Time
		}{
			{"wait for GPU", t0, tWait}, {"readback", tWait, tRead}, {"pack", tRead, tPack},
			{"upload", tPack, tUpload}, {"accel", tUpload, tAccel}, {"submit", tAccel, tSubmit},
		} {
			if s.to.After(s.from) {
				frametrace.Add("render", s.name, s.from, s.to.Sub(s.from))
			}
		}
	}
	if wait == 0 {
		// buf keeps the previous frame, read above; this one is collected
		// next call.
		r.inflight = true
	} else {
		C.mtl_read(r.b, C.int(outputBinding), unsafe.Pointer(&buf[0]), C.size_t(n))
		r.readInterpolated()
		r.readProfile()
		r.traceGPU()
	}
	r.presented = true
	r.frameErr = nil
}

// SetPipelined enables one-frame-deep CPU/GPU pipelining, as the WebGPU
// backend's does: Render submits this frame and returns the previous one, so
// the GPU renders while the game runs everything else. Off by default, so
// single-shot callers -- tests, gpuprof, preview -- keep same-frame results.
func (r *Renderer) SetPipelined(on bool) {
	if !on && r.inflight {
		// Draining keeps a synchronous caller from reading a stale output.
		r.inflight = false
		C.mtl_wait(r.b, nil, 0)
		r.readProfile()
	}
	r.pipelined = on
}

// SetFrameInterpolation turns MetalFX frame interpolation on or off for the
// frames Render submits from now on. It reports whether it is available (pure
// backend, MetalFX present).
func (r *Renderer) SetFrameInterpolation(on bool) bool {
	r.fiOn = on && r.fiOK && r.pure && r.fxOK
	return r.fiOK && r.pure && r.fxOK
}

// InterpolatedFrame copies into buf the frame halfway between the one the last
// Render returned and the one before it. False when there is none: off, or the
// first frame after turning it on.
func (r *Renderer) InterpolatedFrame(buf []byte) bool {
	if !r.fiReady || len(buf) < len(r.fiBuf) {
		return false
	}
	copy(buf, r.fiBuf)
	return true
}

// SetProfiling arms the shader workload counters for the frames Render submits
// from now on. They cost atomics on every counted event, so frames are slower
// while on.
func (r *Renderer) SetProfiling(on bool) { r.profiling = on }

// LastGPUProfile returns the counters of the last collected profiled frame.
func (r *Renderer) LastGPUProfile() webgpu.GPUProfileCounters { return r.prof }

// readProfile collects the counters of the frame just read back, if it was
// profiled.
func (r *Renderer) readProfile() {
	if r.heatInflight {
		r.heatInflight = false
		r.readHeat()
	}
	if !r.profInflight {
		return
	}
	r.profInflight = false
	raw := make([]byte, webgpu.ProfileCounterBytes)
	C.mtl_read(r.b, C.int(webgpu.ProfileBinding), unsafe.Pointer(&raw[0]), C.size_t(len(raw)))
	r.prof = webgpu.DecodeProfileCounters(raw)
}

// heatPlanes is the cost heatmap's per-pixel planes after the profile
// counters: per layer (main pass, AA) all ray casts, then shadow casts.
const heatPlanes = 4

// SetHeatmap implements render.HeatMapper: it arms the cost heatmap for the
// frames Render submits from now on. Each counts a few uint adds per ray and
// reads 16 bytes per pixel back.
func (r *Renderer) SetHeatmap(on bool) bool {
	if !r.pure {
		return false
	}
	r.heat = on
	return true
}

// LastHeatmap implements render.HeatMapper.
func (r *Renderer) LastHeatmap() render.Heatmap { return r.lastHeat }

func (r *Renderer) readHeat() {
	px := r.w * r.h
	raw := make([]byte, webgpu.ProfileCounterBytes+heatPlanes*px*4)
	if C.mtl_read(r.b, C.int(webgpu.ProfileBinding), unsafe.Pointer(&raw[0]), C.size_t(len(raw))) == 0 {
		// The profile binding is shorter than the planes: nothing to read.
		r.lastHeat = render.Heatmap{}
		return
	}
	plane := func(i int) []uint32 {
		out := make([]uint32, px)
		off := webgpu.ProfileCounterBytes + i*px*4
		for j := range out {
			out[j] = binary.LittleEndian.Uint32(raw[off+j*4:])
		}
		return out
	}
	r.lastHeat = render.Heatmap{
		W: r.w, H: r.h,
		Rays:   [2][]uint32{plane(0), plane(2)},
		Shadow: [2][]uint32{plane(1), plane(3)},
	}
}

// traceGPU puts the frame that just completed on the frame trace's "gpu"
// track: one span per pass with pass timing on, else one for the frame.
// Called once per completed frame, so nothing is recorded twice.
func (r *Renderer) traceGPU() {
	if !frametrace.Active() {
		return
	}
	passes, at := r.LastPassTimings()
	ms := func(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
	if len(passes) == 0 || at.IsZero() {
		if g := float64(C.mtl_gpu_ms(r.b)); g > 0 {
			frametrace.Add("gpu", "frame", time.Now().Add(-ms(g)), ms(g))
		}
		return
	}
	for _, p := range passes {
		frametrace.Add("gpu", p.Name, at.Add(ms(p.StartMs)), ms(p.Ms))
	}
	frametrace.Counter("gpu ms", float64(C.mtl_gpu_ms(r.b)))
}

// BackendName implements render.BackendNamer: the -backend name, for the HUD
// and trace metadata.
func (r *Renderer) BackendName() string {
	if r.pure {
		return "puremetal"
	}
	return "metal"
}

// SetPassTiming implements render.PassTimer.
func (r *Renderer) SetPassTiming(on bool) bool {
	if r.b == nil {
		return false
	}
	c := C.int(0)
	if on {
		c = 1
	}
	return C.mtl_pass_timing(r.b, c) == 1
}

// LastPassTimings implements render.PassTimer.
func (r *Renderer) LastPassTimings() ([]render.PassTiming, time.Time) {
	if r.b == nil {
		return nil, time.Time{}
	}
	const max = 32
	var k1, k2 [max]C.int
	var start, dur [max]C.double
	n := int(C.mtl_pass_times(r.b, &k1[0], &k2[0], &start[0], &dur[0], max))
	out := make([]render.PassTiming, 0, n)
	name := func(k C.int) string {
		if int(k) >= 0 && int(k) < len(r.chain) {
			return r.chain[k].name
		}
		return fmt.Sprintf("kernel%d", int(k))
	}
	for i := 0; i < n; i++ {
		nm := name(k1[i])
		if k2[i] >= 0 {
			nm += "+" + name(k2[i])
		}
		out = append(out, render.PassTiming{Name: nm, StartMs: float64(start[i]), Ms: float64(dur[i])})
	}
	var at time.Time
	if gs := float64(C.mtl_pass_gpu_start(r.b)); gs > 0 && n > 0 {
		// The GPU start is on the host clock; carry it to time.Now's.
		ago := float64(C.mtl_host_now()) - gs
		at = time.Now().Add(-time.Duration(ago * float64(time.Second)))
	}
	return out, at
}

// LastPhaseTimings reports the last completed frame's GPU time and the CPU
// phases of the last Render call. A synchronous frame's wait for its own
// result falls after Submit and is not counted.
func (r *Renderer) LastPhaseTimings() render.PhaseTimings {
	if r.b == nil {
		return render.PhaseTimings{}
	}
	p := r.phase
	p.GPU = float64(C.mtl_gpu_ms(r.b))
	return p
}

// readInterpolated collects the interpolated frame belonging to the frame just
// read back. Before the next submit: the next frame overwrites it.
func (r *Renderer) readInterpolated() {
	r.fiReady = false
	if r.fiOK {
		r.fiReady = C.mtl_fi_read(r.b, unsafe.Pointer(&r.fiBuf[0]), C.size_t(len(r.fiBuf))) == 1
	}
}

// taaJitter is a Halton (2, 3) sequence over taaPhases frames, centred on 0:
// the primary rays' sub-pixel offsets under MetalFX AA. 32 is Apple's
// recommendation for 2x scaling, which MetalFX AA resolves to.
const taaPhases = 32

func taaHalton(i, base int) float32 {
	f, r := float32(1), float32(0)
	for ; i > 0; i /= base {
		f /= float32(base)
		r += f * float32(i%base)
	}
	return r
}

// taaFrame arms MetalFX AA for the frame about to be submitted: the next
// jitter offset, and fi_gbuffer for the depth and motion it reads.
func (r *Renderer) taaFrame(v *render.View, enabled []C.int) {
	if !r.taaOK {
		return
	}
	r.taaJ = [2]float32{}
	if !v.MetalFXAA {
		C.mtl_taa_frame(r.b, 0, 0, 0)
		return
	}
	k := r.taaN%taaPhases + 1
	r.taaN++
	r.taaJ = [2]float32{taaHalton(k, 2) - 0.5, taaHalton(k, 3) - 0.5}
	enabled[chainIndex(chainPure, "fi_gbuffer")] = 1
	C.mtl_taa_frame(r.b, 1, C.float(r.taaJ[0]), C.float(r.taaJ[1]))
}

// fiFrame arms interpolation for the frame about to be submitted, with the
// real time since the last one (what the interpolator's deltaTime means).
func (r *Renderer) fiFrame(enabled []C.int) {
	if !r.fiOK {
		return
	}
	now := time.Now()
	dt := float32(1.0 / 60)
	if !r.fiLastAt.IsZero() {
		dt = float32(now.Sub(r.fiLastAt).Seconds())
	}
	r.fiLastAt = now
	on := C.int(0)
	if r.fiOn {
		on = 1
		enabled[chainIndex(chainPure, "fi_gbuffer")] = 1
	}
	C.mtl_fi_frame(r.b, on, C.float(dt))
}

// syncAccel builds the structures the first time and afterwards refits them
// when only transforms moved. A refit keeps the topology, which is cheap and
// degrades as geometry travels from where the tree was built -- the same trade
// bvh_refit.go makes on the CPU side, and it is the CPU-side BVH refit that
// decides when a rebuild is due, since these structures are derived from it.
func (r *Renderer) syncAccel(f *webgpu.Frame) error {
	if r.pure {
		return r.syncAccelPure(f)
	}
	rebuild := !r.built || f.StaticChanged
	if !refitEnabled() {
		// Rebuilding on every transform change is slower but cannot wedge the
		// device, so it is the default. See refitEnabled.
		rebuild = rebuild || f.TransformsChanged
	}
	if !rebuild && !f.TransformsChanged {
		return nil
	}
	pack := webgpu.AccelPackFrom(f.Nodes, f.Templates, f.Instances, f.BlockerSectionStart)
	if r.built && !rebuild && !r.sameShape(pack) {
		// A refit cannot change how many boxes a structure holds.
		rebuild = true
	}
	if err := r.uploadAccel(pack, rebuild); err != nil {
		return err
	}
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	if rebuild {
		if C.mtl_accel_build(r.b, errp, C.int(len(r.errBuf))) == 0 {
			return fmt.Errorf("accel build: %s", cstr(r.errBuf))
		}
		r.built = true
		r.builds++
	} else {
		if C.mtl_accel_refit(r.b, errp, C.int(len(r.errBuf))) == 0 {
			return fmt.Errorf("accel refit: %s", cstr(r.errBuf))
		}
		r.refits++
	}
	r.lastAcc = pack
	return nil
}

// syncAccelPure is syncAccel for the pure backend: one geometry and one blocker
// structure hold the whole scene, with no top level, so a ray walks a single
// tree. Placements are flattened into it (AccelPack.FlattenInstances) and so
// are the dynamic bodies (MergeDynamic).
//
// It is built once per scene change. A frame where bodies moved re-bounds just
// their boxes in place and refits; the GPU does both without the CPU waiting.
// A refit keeps the tree's topology, so boxes grow around bodies that travel;
// a fresh build, also not waited for, replaces the tree every accelRebuildEvery
// frames while something has moved.
func (r *Renderer) syncAccelPure(f *webgpu.Frame) error {
	full := !r.built || f.StaticChanged
	if rot := accelRotMinSA(); rot != r.accelRot || !r.built {
		// RT_ACCEL_ROT changed (an in-process A/B): rebuild to apply it.
		r.accelRot = rot
		full = true
	}
	r.accelAge++
	if !full && f.TransformsChanged && len(f.DynPrims)+len(f.DynBlockers) > 0 {
		// With no dynamic bodies a transform-only frame is a light or campfire
		// change, and the structures stay as they are.
		if !refitEnabled() {
			full = true
		} else if ok, err := r.moveBodies(f); err != nil {
			return err
		} else if !ok {
			full = true
		} else {
			return nil
		}
	}
	if !full {
		if r.accelMoved && r.accelAge >= accelRebuildEvery {
			return r.updateAccel(true) // the bodies came to rest
		}
		return nil
	}
	pack := webgpu.AccelPackSplit(f.Nodes, f.Templates, f.Instances, f.BlockerSectionStart,
		f.Prims, f.Blockers, f.DynPrims, f.DynBlockers)
	pack.FlattenInstances(f.Prims, f.Blockers)
	if r.accelRot > 0 {
		pack.GroupRotations(f.Prims, f.Blockers, r.accelRot)
	}
	pack.MergeDynamic(f.Prims, f.Blockers)
	r.sv.reset = true
	if err := r.uploadAccel(pack, true); err != nil {
		return err
	}
	if g, rotated := pack.Frame(); rotated {
		C.mtl_accel_frame(r.b, (*C.float)(unsafe.Pointer(&g[0][0])))
	} else {
		C.mtl_accel_frame(r.b, nil)
	}
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	if C.mtl_accel_build(r.b, errp, C.int(len(r.errBuf))) == 0 {
		return fmt.Errorf("accel build: %s", cstr(r.errBuf))
	}
	r.built = true
	r.builds++
	r.accelAge, r.accelMoved = 0, false
	r.lastAcc = pack
	r.dynGeom = dynLeaves(pack.Geom[0], f.Prims)
	r.dynBlk = dynLeaves(pack.Blockers[0], f.Blockers)
	return nil
}

// accelRebuildEvery is how many frames a refit tree is kept while bodies move
// before a fresh build replaces it.
const accelRebuildEvery = 90

// dynLeaf is a dynamic primitive's leaf: its position in the structure, and
// its bounds in the world (the structure may be built in a rotated frame).
type dynLeaf struct {
	at    int
	world webgpu.AccelLeaf
}

// dynLeaves indexes the dynamic bodies' leaves of a structure just packed.
func dynLeaves(bl webgpu.AccelBLAS, prims []webgpu.GPUPrimitive) map[uint32]dynLeaf {
	m := map[uint32]dynLeaf{}
	for i, l := range bl.Leaves {
		if l.Dyn {
			w, _ := webgpu.AccelLeafFor(prims, l.Prim)
			m[l.Prim] = dynLeaf{at: i, world: w}
		}
	}
	return m
}

// sweptLeaves re-reads the bounds of the dynamic primitives in spans, records
// them in dyn, and returns the primitives whose bounds changed with the world
// box each swept. ok is false when a primitive gained or lost its leaf, which
// a refit cannot express.
func sweptLeaves(dyn map[uint32]dynLeaf, prims []webgpu.GPUPrimitive, spans [][2]int) (moved []uint32, swept []svBox, ok bool) {
	for _, sp := range spans {
		for i := sp[0]; i < sp[1]; i++ {
			d, has := dyn[uint32(i)]
			l, bounded := webgpu.AccelLeafFor(prims, uint32(i))
			if has != bounded {
				return nil, nil, false
			}
			if !has || l == d.world {
				continue
			}
			var b svBox
			for k := 0; k < 3; k++ {
				b.min[k] = min(d.world.Min[k], l.Min[k])
				b.max[k] = max(d.world.Max[k], l.Max[k])
			}
			moved, swept = append(moved, uint32(i)), append(swept, b)
			dyn[uint32(i)] = dynLeaf{at: d.at, world: l}
		}
	}
	return moved, swept, true
}

// moveBodies re-bounds the primitives the packer saw move and updates the
// structures. False, with no error, when only a rebuild will do.
func (r *Renderer) moveBodies(f *webgpu.Frame) (bool, error) {
	geom, _, ok := sweptLeaves(r.dynGeom, f.Prims, f.MovedPrims)
	if !ok {
		return false, nil
	}
	blk, swept, ok := sweptLeaves(r.dynBlk, f.Blockers, f.MovedBlockers)
	if !ok {
		return false, nil
	}
	put := func(blocker C.int, dyn map[uint32]dynLeaf, prims []webgpu.GPUPrimitive, moved []uint32) {
		for _, i := range moved {
			l, _ := r.lastAcc.LeafFor(prims, i)
			box := [6]float32{l.Min[0], l.Min[1], l.Min[2], l.Max[0], l.Max[1], l.Max[2]}
			C.mtl_accel_move(r.b, blocker, C.int(dyn[i].at), (*C.float)(unsafe.Pointer(&box[0])))
		}
	}
	put(0, r.dynGeom, f.Prims, geom)
	put(1, r.dynBlk, f.Blockers, blk)
	// Shadow reuse re-traces the rays that cross what the blockers swept.
	r.sv.dyn = svMerge(swept, int(C.SV_DYN_MAX))
	if len(geom)+len(blk) == 0 {
		return true, nil
	}
	r.accelMoved = true
	return true, r.updateAccel(r.accelAge >= accelRebuildEvery)
}

// updateAccel refits the structures to their boxes, or builds them afresh.
func (r *Renderer) updateAccel(rebuild bool) error {
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	fresh := C.int(0)
	if rebuild {
		fresh = 1
	}
	if C.mtl_accel_update(r.b, fresh, errp, C.int(len(r.errBuf))) == 0 {
		return fmt.Errorf("%s", cstr(r.errBuf))
	}
	if rebuild {
		r.builds++
		r.accelAge, r.accelMoved = 0, false
	} else {
		r.refits++
	}
	return nil
}

func (r *Renderer) sameShape(p *webgpu.AccelPack) bool {
	o := r.lastAcc
	if o == nil || len(o.Geom) != len(p.Geom) || len(o.Blockers) != len(p.Blockers) ||
		len(o.Instances) != len(p.Instances) {
		return false
	}
	for i := range p.Geom {
		if len(o.Geom[i].Leaves) != len(p.Geom[i].Leaves) {
			return false
		}
	}
	for i := range p.Blockers {
		if len(o.Blockers[i].Leaves) != len(p.Blockers[i].Leaves) {
			return false
		}
	}
	return true
}

func (r *Renderer) uploadAccel(p *webgpu.AccelPack, rebuild bool) error {
	instances := len(p.Instances)
	if r.pure {
		instances = 0 // one structure, traced without a top level
	}
	if rebuild {
		if C.mtl_accel_begin(r.b, C.int(len(p.Geom)), C.int(len(p.Blockers)),
			C.int(instances)) == 0 {
			return fmt.Errorf("accel begin")
		}
	}
	put := func(blocker int, sets []webgpu.AccelBLAS) error {
		for slot, bl := range sets {
			if err := r.putBLAS(blocker, slot, bl); err != nil {
				return err
			}
		}
		return nil
	}
	if err := put(0, p.Geom); err != nil {
		return err
	}
	if err := put(1, p.Blockers); err != nil {
		return err
	}
	if rebuild {
		for _, in := range p.Instances[:instances] {
			xf := in.Xf
			if C.mtl_accel_instance(r.b, (*C.float)(unsafe.Pointer(&xf[0])),
				C.uint32_t(in.BLAS), 1) == 0 {
				return fmt.Errorf("accel instance")
			}
		}
	}
	return nil
}

// putBLAS hands one bottom-level structure's leaves to the harness.
func (r *Renderer) putBLAS(blocker, slot int, bl webgpu.AccelBLAS) error {
	bounds := make([]float32, len(bl.Leaves)*6)
	gidx := make([]uint32, 2*len(bl.Leaves))
	for i, l := range bl.Leaves {
		// The placement word: msl/bvh_decl.h ACCEL_NO_PLACEMENT,
		// ACCEL_DYNAMIC, or the inst_records index.
		gidx[i*2], gidx[i*2+1] = l.Prim, l.Inst-1
		if l.Dyn {
			gidx[i*2+1] = 0xfffffffe
		}
		copy(bounds[i*6:], l.Min[:])
		copy(bounds[i*6+3:], l.Max[:])
	}
	var bp *C.float
	var gp *C.uint32_t
	if len(bl.Leaves) > 0 {
		bp = (*C.float)(unsafe.Pointer(&bounds[0]))
		gp = (*C.uint32_t)(unsafe.Pointer(&gidx[0]))
	}
	if C.mtl_accel_blas(r.b, C.int(blocker), C.int(slot), bp, gp, C.int(len(bl.Leaves))) == 0 {
		return fmt.Errorf("accel blas %d", slot)
	}
	return nil
}

// fail blacks the frame and reports once. Reporting every frame would bury the
// first and only cause of the failure under thousands of copies of it, and a
// renderer that silently draws black is the hardest kind of bug to notice.
func (r *Renderer) fail(buf []byte, err error) {
	if r.frameErr == nil {
		log.Printf("metal: render failed, frames will be black until it recovers: %v", err)
	}
	r.frameErr = err
	for i := 0; i+3 < len(buf); i += 4 {
		buf[i], buf[i+1], buf[i+2], buf[i+3] = 0, 0, 0, 255
	}
}

// Err reports why the last frame failed, if it did.
func (r *Renderer) Err() error { return r.frameErr }

// AccelStats reports how many times the acceleration structures were rebuilt
// from scratch and how many times they were refit in place. A moving scene
// should settle into refits; a climbing rebuild count means something is
// invalidating static geometry every frame.
func (r *Renderer) AccelStats() (builds, refits int) { return r.builds, r.refits }

// refitEnabled gates in-place refitting. RT_METAL_REFIT=0 forces a rebuild on
// every transform change, which is slower but exercises none of the refit path.
//
// It was off by default for a while, and the reason is worth keeping: refitting
// a structure not built with MTLAccelerationStructureUsageRefit is undefined,
// and here it hung the GPU until the watchdog killed the command buffer, taking
// the machine with it. The flag is set now, and TestRefitMatchesRebuild checks
// the stronger property that "it did not hang" does not -- that a refit
// structure still traces the scene correctly, on both a non-instanced and an
// instanced scene.
func refitEnabled() bool { return os.Getenv("RT_METAL_REFIT") != "0" }

// accelRotMinSA is GroupRotations' threshold: static primitives sharing a
// rotation get a structure of their own in that rotation's frame when it takes
// at least this much leaf surface area off them. RT_ACCEL_ROT sets it (0 keeps
// everything in the world-aligned static structure, for A/B).
func accelRotMinSA() float64 {
	if v, err := strconv.ParseFloat(os.Getenv("RT_ACCEL_ROT"), 64); err == nil && v >= 0 {
		return v
	}
	return webgpu.RotGroupMinSavedSA
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

var _ render.Renderer = (*Renderer)(nil)

// allocSizeTable fills naga's runtime-array size table. Most fields back bounds
// checks that never fire for a valid index, so they are set permissively. The
// shader calls arrayLength() exactly once, in aa_classify's guard against the
// task list, and that use is semantic: left permissive, threads past the list
// read uninitialised entries and write them to the frame.
func (r *Renderer) allocSizeTable() error {
	if C.mtl_alloc(r.b, C.int(sizesBinding), C.size_t(bufferSizesFields*4)) == 0 {
		return fmt.Errorf("metal: allocate size table")
	}
	sz := make([]byte, bufferSizesFields*4)
	for i := 0; i < bufferSizesFields; i++ {
		binary.LittleEndian.PutUint32(sz[i*4:], ^uint32(0)/4)
	}
	if slot, ok := aaListSizeSlot(); ok {
		binary.LittleEndian.PutUint32(sz[slot*4:], uint32(webgpu.BindingSizes(r.maxDim)[aaListBinding]))
	}
	C.mtl_write(r.b, C.int(sizesBinding), unsafe.Pointer(&sz[0]), C.size_t(len(sz)))
	return nil
}

// aaKey is what a frame's AA taps depend on besides the scene data: the
// camera pose and every render setting (the animation clock aside, which the
// taps' own tap_volatile covers, and the AO volume, which AOVersion does).
type aaKey struct {
	pos        vec.V
	yaw, pitch float64
	view       render.View
}

// aaStaticFrame reports whether this frame changed nothing an AA tap depends
// on since the last one, so the pure backend may reuse last frame's taps
// (msl/trace_decl.h AA_MODE_REUSE): the same camera pose and settings, and the
// packer uploaded nothing but the per-frame parameters.
func (r *Renderer) aaStaticFrame(cam *camera.Camera, v *render.View, f *webgpu.Frame) bool {
	k := aaKey{pos: cam.Pos, yaw: cam.Yaw, pitch: cam.Pitch}
	if v != nil {
		k.view = *v
		k.view.Time = 0
		k.view.AOData = probe.AOData{}
	}
	same := r.aaHave && reflect.DeepEqual(k, r.aaPrev)
	r.aaPrev, r.aaHave = k, true
	if !same || f.StaticChanged || f.TransformsChanged || len(f.Writes) > 0 || r.clay.changed {
		return false
	}
	for b := range f.Bindings {
		if b != 0 {
			return false
		}
	}
	return true
}
