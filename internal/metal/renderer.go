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
	"strings"
	"time"
	"unsafe"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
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
	b      *C.MTLBackend
	packer *webgpu.Packer
	w, h   int
	maxDim int

	built   bool
	builds  int
	refits  int
	lastAcc *webgpu.AccelPack

	// pure selects the hand-written MSL library and its bindless binding
	// model (pure.go); chain is the dispatch order for whichever is loaded.
	pure      bool
	chain     []kernelSpec
	aaListLen uint32

	// Pipelining (SetPipelined): a frame is in flight between Render calls.
	pipelined bool
	// When logFxqStats last logged (RT_FXQ_STATS), and frames since.
	fxqStatsAt     time.Time
	fxqStatsFrames int
	inflight       bool
	presented      bool

	// MetalFX state (pure only).
	fxOK       bool
	fxWasMode  int
	fxFrameNo  int
	fxPrevCam  [16]float32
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

	// The FEAT_* set asked of the pure pipelines for featScene (pure only);
	// see syncFeatures.
	featMask  uint32
	featScene *scene.Scene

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
	r.aaReset = aaResetBytes()
	return r, nil
}

// aaResetBytes is the indirect header aa_classify starts from each frame: zero
// threadgroups, and y = z = 1. The task list must start empty or the previous
// frame's work is redispatched.
func aaResetBytes() []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b[4:], 1)
	binary.LittleEndian.PutUint32(b[8:], 1)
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
		C.mtl_read(r.b, C.int(outputBinding), unsafe.Pointer(&buf[0]), C.size_t(n))
		r.readInterpolated()
	}
	r.logFxqStats()
	fv := r.fxView(v)
	f := r.packer.Pack(cam, fv, r.w, r.h)
	for b, data := range f.Bindings {
		if C.mtl_write(r.b, C.int(b), unsafe.Pointer(&data[0]), C.size_t(len(data))) == 0 {
			r.fail(buf, fmt.Errorf("write binding %d", b))
			return
		}
	}
	if err := r.syncAccel(f); err != nil {
		r.fail(buf, err)
		return
	}
	C.mtl_write(r.b, C.int(aaDispatchBinding), unsafe.Pointer(&r.aaReset[0]), C.size_t(len(r.aaReset)))

	if r.pure {
		r.syncFeatures(fv.Scene, f.Features)
	}
	gx, gy := C.int((r.w+7)/8), C.int((r.h+7)/8)
	enabled := enabledChain(r.chain, f)
	r.fxFrame(cam, fv, enabled)
	// SVGF's temporal gradients, quarter gather and guard band are on by
	// default (2026-10-02); RT_SVGF_GRAD/QUARTER/GUARD=0 turns each off.
	if r.pure && os.Getenv("RT_SVGF_GRAD") != "0" {
		// SVGF's temporal gradients: only while its temporal pass runs, which
		// the MetalFX bounce modes switch off (they replay their own).
		if i := chainIndex(chainPure, "bounce_temporal"); enabled[i] != 0 {
			enabled[chainIndex(chainPure, "bounce_grad")] = 1
		}
	}
	if q := os.Getenv("RT_SVGF_QUARTER"); r.pure && q != "0" {
		// SVGF's quarter-resolution gather, likewise only with its temporal
		// pass: trace_main gathers nothing while it is on.
		if i := chainIndex(chainPure, "bounce_temporal"); enabled[i] != 0 {
			enabled[chainIndex(chainPure, "svgf_quarter")] = 1
			enabled[chainIndex(chainPure, "svgf_qup")] = 1
		}
	}
	if r.pure && os.Getenv("RT_SVGF_GUARD") != "0" {
		// SVGF's guard band, likewise only with its temporal pass.
		if i := chainIndex(chainPure, "bounce_temporal"); enabled[i] != 0 {
			enabled[chainIndex(chainPure, "svgf_guard")] = 1
		}
	}
	r.fiFrame(enabled)
	// The first pipelined frame still waits, or it would present black.
	wait := C.int(1)
	if r.pipelined && r.presented {
		wait = 0
	}
	var ok C.int
	if r.pure {
		ok = C.mtl_pure_frame(r.b, gx, gy, &enabled[0], C.uint32_t(r.aaListLen), wait, errp, C.int(len(r.errBuf)))
	} else {
		ok = C.mtl_frame(r.b, gx, gy, &enabled[0], wait, errp, C.int(len(r.errBuf)))
	}
	if ok == 0 {
		r.fail(buf, fmt.Errorf("%s", cstr(r.errBuf)))
		return
	}
	if wait == 0 {
		// buf keeps the previous frame, read above; this one is collected
		// next call.
		r.inflight = true
	} else {
		C.mtl_read(r.b, C.int(outputBinding), unsafe.Pointer(&buf[0]), C.size_t(n))
		r.readInterpolated()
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

// LastPhaseTimings reports the last completed frame's GPU time; the Metal
// backends time nothing else.
func (r *Renderer) LastPhaseTimings() render.PhaseTimings {
	if r.b == nil {
		return render.PhaseTimings{}
	}
	return render.PhaseTimings{GPU: float64(C.mtl_gpu_ms(r.b))}
}

// readInterpolated collects the interpolated frame belonging to the frame just
// read back. Before the next submit: the next frame overwrites it.
func (r *Renderer) readInterpolated() {
	r.fiReady = false
	if r.fiOK {
		r.fiReady = C.mtl_fi_read(r.b, unsafe.Pointer(&r.fiBuf[0]), C.size_t(len(r.fiBuf))) == 1
	}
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
	if rebuild {
		if C.mtl_accel_begin(r.b, C.int(len(p.Geom)), C.int(len(p.Blockers)),
			C.int(len(p.Instances))) == 0 {
			return fmt.Errorf("accel begin")
		}
	}
	put := func(blocker int, sets []webgpu.AccelBLAS) error {
		for slot, bl := range sets {
			bounds := make([]float32, len(bl.Leaves)*6)
			gidx := make([]uint32, len(bl.Leaves))
			for i, l := range bl.Leaves {
				gidx[i] = l.Prim
				copy(bounds[i*6:], l.Min[:])
				copy(bounds[i*6+3:], l.Max[:])
			}
			var bp *C.float
			var gp *C.uint32_t
			if len(bl.Leaves) > 0 {
				bp = (*C.float)(unsafe.Pointer(&bounds[0]))
				gp = (*C.uint32_t)(unsafe.Pointer(&gidx[0]))
			}
			if C.mtl_accel_blas(r.b, C.int(blocker), C.int(slot), bp, gp,
				C.int(len(bl.Leaves))) == 0 {
				return fmt.Errorf("accel blas %d", slot)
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
		for _, in := range p.Instances {
			xf := in.Xf
			if C.mtl_accel_instance(r.b, (*C.float)(unsafe.Pointer(&xf[0])),
				C.uint32_t(in.BLAS)) == 0 {
				return fmt.Errorf("accel instance")
			}
		}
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

// logFxqStats logs a census of the quarter-resolution bounce's world-space
// cache when RT_FXQ_STATS is set: about once a second, or every frame for
// RT_FXQ_STATS=2. Only with no frame in flight -- it reads the shared buffers.
//
//	cells     in use of 2^17, and how many hold FXQ_CACHE_MAX_N samples
//	bad       non-finite cells / gradient floats
//	chains    cells at probe 8, longest probe
//	shown     over the samples shown since the last line: cache coverage
//	          (the rest is MetalFX alone), and of what the cache shows, its
//	          mean maturity (samples / 512) and the share from cells under 64
//	          samples
//	per frame cells created, failed inserts
func (r *Renderer) logFxqStats() {
	mode := os.Getenv("RT_FXQ_STATS")
	if r.inflight || mode == "" || mode == "0" {
		return
	}
	r.fxqStatsFrames++
	if mode != "2" && time.Since(r.fxqStatsAt) < time.Second {
		return
	}
	r.fxqStatsAt = time.Now()
	var o [12]C.double
	C.mtl_fxq_stats(r.b, &o[0])
	frames := float64(max(r.fxqStatsFrames, 1))
	r.fxqStatsFrames = 0
	cov, mat, yng := 0.0, 0.0, 0.0
	if o[6] > 0 {
		cov = float64(o[7] / o[6])
	}
	if o[7] > 0 {
		mat, yng = float64(o[8]/o[7]), float64(o[9]/o[7])
	}
	log.Printf("fxq cache: cells %.0f (%.0f full) | bad %.0f/%.0f | chains %.0f/%.0f | shown cov %.3f mature %.3f young %.3f | per frame new %.0f failed %.0f",
		o[0], o[5], o[1], o[4], o[2], o[3], cov, mat, yng, float64(o[10])/frames, float64(o[11])/frames)
}

// DumpFxqCells writes the quarter-resolution bounce's world-space cache cells
// (msl/scene.h's FxqCell, 2^17 of them) to path, for offline comparison of two
// runs. Drains any frame in flight first.
func (r *Renderer) DumpFxqCells(path string) error {
	if r.inflight {
		r.inflight = false
		C.mtl_wait(r.b, nil, 0)
	}
	var n C.size_t
	p := C.mtl_fxq_cells(r.b, &n)
	if p == nil || n == 0 {
		return fmt.Errorf("no world-space cache")
	}
	return os.WriteFile(path, C.GoBytes(p, C.int(n)), 0o644)
}
