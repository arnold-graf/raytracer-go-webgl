// Package metal is the renderer: hand-written Metal shaders (msl/) tracing
// Apple's ray-tracing acceleration structures, fed by scenepack.Packer. See
// docs/metal-pure.md.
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
	"slices"
	"strconv"
	"time"
	"unsafe"

	"raytracer/internal/camera"
	"raytracer/internal/frametrace"
	"raytracer/internal/probe"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/scenepack"
	"raytracer/internal/texture"
	"raytracer/internal/vec"
)

const (
	aaDispatchBinding = 29
	aaListBinding     = 28
	outputBinding     = 1
)

// Supported reports whether this machine can run the Metal backend at all.
func Supported() bool { return C.mtl_supported() == 1 }

// Renderer implements render.Renderer.
type Renderer struct {
	b *C.MTLBackend
	// phase is the CPU side of the last Render, for LastPhaseTimings.
	phase  render.PhaseTimings
	packer *scenepack.Packer
	w, h   int
	maxDim int

	built bool
	// accelRot is the rotation-group threshold the structures were last
	// built with (accelRotMinSA); 0 is off.
	accelRot float64
	builds   int
	refits   int
	lastAcc  *scenepack.AccelPack
	// The dynamic bodies' leaves in the structures; frames
	// since those were last built, and whether a body has moved since.
	dynGeom, dynBlk map[uint32]dynLeaf
	swayBox         map[uint32]scenepack.AccelLeaf // see roomyBoxes
	accelAge        int
	accelMoved      bool

	aaListLen uint32

	// Pipelining (SetPipelined): a frame is in flight between Render calls.
	pipelined bool
	inflight  bool
	presented bool
	queued    int // frames submitted behind one still in flight

	// MetalFX state.
	fxOK       bool
	fxWasOn    bool
	fxPrevCam  [16]float32
	portals    portalState
	fxHavePrev bool
	aaReset    []byte

	// Frame interpolation (SetFrameInterpolation). fiBuf holds the
	// frame halfway between the one Render last returned and the one before;
	// fiReady says it is current.
	fiOK     bool
	fiOn     bool
	fiReady  bool
	fiBuf    []byte
	fiLastAt time.Time

	// MetalFX AA (View.MetalFXAA): available, and the frame
	// count that walks the jitter sequence.
	taaOK bool
	taaN  int
	// This frame's jitter in pixels, zero with MetalFX AA off.
	taaJ [2]float32

	// The FEAT_* set asked of the pipelines for featScene;
	// see syncFeatures.
	featMask uint32
	// featProfile: the pipelines were last asked for with the counters in.
	featProfile bool
	featScene   *scene.Scene

	// Shadow visibility reuse (shadowreuse.go).
	sv svState

	// Moving bodies' fades and proxies (dynfade.go).
	dyn dynFade

	// Volumetric fog (fog.go): the air and camera last handed over.
	fog fogState

	// The clay face (clay.go, msl/clay.h).
	clay clayState
	// The floral wallpaper's tile is on the GPU (floralFrame).
	floralUp bool
	// The version of the pictures from files on the GPU (imageFrame).
	imageVer uint64

	// Shader workload counters (SetProfiling): profiling arms the next frames,
	// profInflight says the frame in flight was armed, prof holds the last
	// collected frame's counts.
	profiling    bool
	profInflight bool
	prof         scenepack.GPUProfileCounters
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

// aaResetBytes is the indirect header aa_classify starts from each frame: zero
// threadgroups, and y = z = 1. The task list must start empty or the previous
// frame's work is redispatched. n is the header's size: 16, or
// 16 more with per-class task counts for the AA cost buckets.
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
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	r.phase = render.PhaseTimings{}
	t0 := time.Now()
	fv := r.fxView(v)
	f := r.packer.Pack(cam, fv, r.w, r.h)
	at := r.phaseDone("pack", &r.phase.Pack, t0)
	// Pipelined, the GPU may still be rendering the last frame. Queue this one
	// behind it and only then wait for it: waiting first left the GPU idle for
	// about 3 ms a frame. When this frame cannot be queued, the last one has to
	// finish first, since the buffers below are then written in place.
	ahead := r.inflight && r.canQueue(f)
	if r.inflight && !ahead {
		r.inflight = false
		if !r.collect(buf) {
			return
		}
		at = time.Now()
	}
	stage := C.int(0)
	if ahead {
		stage = 1
		r.queued++
	}
	C.mtl_frame_begin(r.b, stage)
	if r.profiling || r.heat {
		// params.profile_enabled: bit 0 the counters, bit 1 the heatmap
		// (msl/profile_decl.h PROF_COUNTERS, PROF_HEAT).
		var bits byte
		zero := 0
		if r.profiling {
			bits |= 1
			zero = scenepack.ProfileCounterBytes
		}
		if r.heat {
			bits |= 2
			zero = scenepack.ProfileCounterBytes + heatPlanes*r.w*r.h*4
		}
		f.Bindings[0][scenepack.ProfileEnabledOffset] = bits
		C.mtl_zero(r.b, C.int(scenepack.ProfileBinding), C.size_t(zero))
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
	at = r.phaseDone("upload", &r.phase.Upload, at)
	if err := r.syncAccel(f); err != nil {
		r.fail(buf, err)
		return
	}
	at = r.phaseDone("accel", &r.phase.Accel, at)
	C.mtl_write(r.b, C.int(aaDispatchBinding), unsafe.Pointer(&r.aaReset[0]), C.size_t(len(r.aaReset)))

	r.syncFeatures(fv, f.Features)
	r.floralFrame()
	r.imageFrame()
	r.clayFrame(fv.Scene)
	r.portalFrame(fv.Scene)
	gx, gy := C.int((r.w+7)/8), C.int((r.h+7)/8)
	enabled := enabledChain(chain, f)
	// MetalFX AA's jitter first: the quarter bounce's denoiser is told it.
	r.taaFrame(fv, enabled)
	C.mtl_gbuf_view(r.b, C.int(chainIndex(chain, "gbuf_show")), C.int(fv.GBufferView))
	r.fxFrame(cam, fv, enabled)
	r.fiFrame(enabled)
	r.svFrame(cam, enabled)
	r.dynFrame(f, cam)
	r.fogFrame(fv.Scene, cam, enabled, f.StaticChanged, fv.NoFog)
	// The first pipelined frame still waits, or it would present black.
	wait := C.int(1)
	if r.pipelined && r.presented {
		wait = 0
	}
	static := C.int(0)
	if r.aaStaticFrame(cam, fv, f) {
		static = 1
	}
	C.mtl_aa_frame(r.b, static)
	if C.mtl_pure_frame(r.b, gx, gy, &enabled[0], C.uint32_t(r.aaListLen), wait, errp, C.int(len(r.errBuf))) == 0 {
		r.fail(buf, fmt.Errorf("%s", cstr(r.errBuf)))
		return
	}
	r.phaseDone("submit", &r.phase.Submit, at)
	r.inflight = wait == 0
	switch {
	case ahead:
		if !r.collect(buf) { // the last frame; this one is collected next call
			return
		}
	case wait == 1:
		r.readFrame(buf)
	}
	r.phase.Total = msSince(t0)
	r.presented = true
	r.frameErr = nil
}

func msSince(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }

// phaseDone records a phase of Render that began at from, and returns the time
// it ended.
func (r *Renderer) phaseDone(name string, ms *float64, from time.Time) time.Time {
	now := time.Now()
	*ms = float64(now.Sub(from).Microseconds()) / 1000
	if frametrace.Active() {
		frametrace.Add("render", name, from, now.Sub(from))
	}
	return now
}

// canQueue reports whether the frame can be submitted while the GPU renders the
// last one. Not when it replaces or rebuilds what that one reads, nor when
// counters that both would write are on. RT_QUEUE=0 never does, to compare.
func (r *Renderer) canQueue(f *scenepack.Frame) bool {
	if f.StaticChanged || !r.built || r.profiling || r.heat || r.profInflight || r.heatInflight {
		return false
	}
	if _, ver := texture.Images(); ver != r.imageVer {
		return false
	}
	return os.Getenv("RT_QUEUE") != "0"
}

// collect waits for the oldest submitted frame and copies out its picture.
func (r *Renderer) collect(buf []byte) bool {
	from := time.Now()
	if C.mtl_wait(r.b, (*C.char)(unsafe.Pointer(&r.errBuf[0])), C.int(len(r.errBuf))) == 0 {
		r.fail(buf, fmt.Errorf("%s", cstr(r.errBuf)))
		return false
	}
	from = r.phaseDone("wait for GPU", &r.phase.Wait, from)
	r.readFrame(buf)
	r.phaseDone("readback", &r.phase.Readback, from)
	return true
}

// readFrame copies out what the frame collected last left for the host.
func (r *Renderer) readFrame(buf []byte) {
	C.mtl_read_frame(r.b, unsafe.Pointer(&buf[0]), C.size_t(r.w*r.h*4))
	r.readInterpolated()
	r.readProfile()
	r.traceGPU()
}

// SetPipelined enables one-frame-deep CPU/GPU pipelining: Render submits this frame and returns the previous one, so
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
// frames Render submits from now on. It reports whether it is available
// (MetalFX present).
func (r *Renderer) SetFrameInterpolation(on bool) bool {
	r.fiOn = on && r.fiOK && r.fxOK
	return r.fiOK && r.fxOK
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
func (r *Renderer) LastGPUProfile() scenepack.GPUProfileCounters { return r.prof }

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
	raw := make([]byte, scenepack.ProfileCounterBytes)
	C.mtl_read(r.b, C.int(scenepack.ProfileBinding), unsafe.Pointer(&raw[0]), C.size_t(len(raw)))
	r.prof = scenepack.DecodeProfileCounters(raw)
}

// heatPlanes is the cost heatmap's per-pixel planes after the profile
// counters: per layer (main pass, AA) all ray casts, then shadow casts.
const heatPlanes = 4

// SetHeatmap implements render.HeatMapper: it arms the cost heatmap for the
// frames Render submits from now on. Each counts a few uint adds per ray and
// reads 16 bytes per pixel back.
func (r *Renderer) SetHeatmap(on bool) bool {
	r.heat = on
	return true
}

// LastHeatmap implements render.HeatMapper.
func (r *Renderer) LastHeatmap() render.Heatmap { return r.lastHeat }

func (r *Renderer) readHeat() {
	px := r.w * r.h
	raw := make([]byte, scenepack.ProfileCounterBytes+heatPlanes*px*4)
	if C.mtl_read(r.b, C.int(scenepack.ProfileBinding), unsafe.Pointer(&raw[0]), C.size_t(len(raw))) == 0 {
		// The profile binding is shorter than the planes: nothing to read.
		r.lastHeat = render.Heatmap{}
		return
	}
	plane := func(i int) []uint32 {
		out := make([]uint32, px)
		off := scenepack.ProfileCounterBytes + i*px*4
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

// BackendName implements render.BackendNamer, for the HUD and trace metadata.
func (r *Renderer) BackendName() string { return "metal" }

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
		if int(k) >= 0 && int(k) < len(chain) {
			return chain[k].name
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
// read back.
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
	enabled[chainIndex(chain, "fi_gbuffer")] = 1
	if os.Getenv("RT_THIN") != "0" {
		enabled[chainIndex(chain, "thin_find")] = 1
		enabled[chainIndex(chain, "thin_fix")] = 1
	}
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
		enabled[chainIndex(chain, "fi_gbuffer")] = 1
	}
	C.mtl_fi_frame(r.b, on, C.float(dt))
}

// syncAccel brings the acceleration structures up to date with the frame: one
// geometry and one blocker structure hold the whole scene, with no top level, so
// a ray walks a single tree. Placements are flattened into it
// (AccelPack.FlattenInstances) and so are the dynamic bodies (MergeDynamic).
//
// It is built once per scene change. A frame where bodies moved re-bounds just
// their boxes in place and refits; the GPU does both without the CPU waiting.
// A refit keeps the tree's topology, so boxes grow around bodies that travel;
// a fresh build, also not waited for, replaces the tree every accelRebuildEvery
// frames while something has moved.
func (r *Renderer) syncAccel(f *scenepack.Frame) error {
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
			return r.updateAccel(true, 3) // the bodies came to rest
		}
		return nil
	}
	// The structures the last frame may still be tracing are about to change.
	C.mtl_settle(r.b)
	pack := scenepack.AccelPackSplit(f.Nodes, f.Templates, f.Instances, f.BlockerSectionStart,
		f.Prims, f.Blockers, f.DynPrims, f.DynBlockers)
	pack.FlattenInstances(f.Prims, f.Blockers)
	if r.accelRot > 0 {
		pack.GroupRotations(f.Prims, f.Blockers, r.accelRot)
	}
	pack.SplitRings(f.Prims, f.Blockers)
	pack.MergeDynamic(f.Prims, f.Blockers)
	r.sv.reset = true
	if err := r.uploadAccel(pack); err != nil {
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
	r.swayBox = nil
	return nil
}

// accelRebuildEvery is how many frames a refit tree is kept while bodies move
// before a fresh build replaces it.
const accelRebuildEvery = 90

// dynLeaf is a dynamic primitive's leaf: its position in the structure, and
// its bounds in the world (the structure may be built in a rotated frame).
type dynLeaf struct {
	at    int
	world scenepack.AccelLeaf
}

// dynLeaves indexes the dynamic bodies' leaves of a structure just packed.
func dynLeaves(bl scenepack.AccelBLAS, prims []scenepack.GPUPrimitive) map[uint32]dynLeaf {
	m := map[uint32]dynLeaf{}
	for i, l := range bl.Leaves {
		if l.Dyn {
			w, _ := scenepack.AccelLeafFor(prims, l.Prim)
			m[l.Prim] = dynLeaf{at: i, world: w}
		}
	}
	return m
}

// sweptLeaves re-reads the bounds of the dynamic primitives in spans, records
// them in dyn, and returns the primitives whose bounds changed with the world
// box each swept. ok is false when a primitive gained or lost its leaf, which
// a refit cannot express.
func sweptLeaves(dyn map[uint32]dynLeaf, prims []scenepack.GPUPrimitive, spans [][2]int) (moved []uint32, swept []svBox, ok bool) {
	for _, sp := range spans {
		for i := sp[0]; i < sp[1]; i++ {
			d, has := dyn[uint32(i)]
			l, bounded := scenepack.AccelLeafFor(prims, uint32(i))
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
func (r *Renderer) moveBodies(f *scenepack.Frame) (bool, error) {
	geom, _, ok := sweptLeaves(r.dynGeom, f.Prims, f.MovedPrims)
	if !ok {
		return false, nil
	}
	blk, swept, ok := sweptLeaves(r.dynBlk, f.Blockers, f.MovedBlockers)
	if !ok {
		return false, nil
	}
	geom = r.roomyBoxes(f.Prims, geom)
	put := func(blocker C.int, dyn map[uint32]dynLeaf, prims []scenepack.GPUPrimitive, moved []uint32) {
		// In the structure's order, so neighbours reach the GPU in one copy.
		slices.SortFunc(moved, func(a, b uint32) int { return dyn[a].at - dyn[b].at })
		for _, i := range moved {
			l, _ := r.lastAcc.LeafFor(prims, i)
			if b, ok := r.swayBox[i]; ok && blocker == 0 {
				l = b
			}
			box := [6]float32{l.Min[0], l.Min[1], l.Min[2], l.Max[0], l.Max[1], l.Max[2]}
			C.mtl_accel_move(r.b, blocker, C.int(dyn[i].at), (*C.float)(unsafe.Pointer(&box[0])))
		}
	}
	put(0, r.dynGeom, f.Prims, geom)
	put(1, r.dynBlk, f.Blockers, blk)
	pairMin := float32(dynEnv("RT_FXQ_PAIR_MIN", fxqPairMin))
	for _, b := range swept {
		r.sv.light = r.sv.light || b.longest() >= pairMin
	}
	// Shadow reuse re-traces the rays that cross what the blockers swept.
	r.sv.dyn = svMerge(swept, int(C.SV_DYN_MAX))
	if len(geom)+len(blk) == 0 {
		return true, nil
	}
	r.accelMoved = true
	which := 0
	if len(geom) > 0 {
		which |= 1
	}
	if len(blk) > 0 {
		which |= 2
	}
	return true, r.updateAccel(r.accelAge >= accelRebuildEvery, which)
}

// roomyBoxes gives a flame or glowing primitive, which may only sway, a box
// with room for its whole sway, and returns the moved primitives whose box has
// to change. A refit costs the GPU about a millisecond in a large level, and a
// candle would ask for one every frame; its box stops growing after a few
// seconds. One that travels, like the flame of a carried lighter, outgrows
// roomyMax and gets its exact box again.
func (r *Renderer) roomyBoxes(prims []scenepack.GPUPrimitive, moved []uint32) []uint32 {
	out := moved[:0]
	for _, i := range moved {
		if !onlyGlows(&prims[i]) {
			delete(r.swayBox, i) // it may have glowed before
			out = append(out, i)
			continue
		}
		l, _ := r.lastAcc.LeafFor(prims, i)
		if r.swayBox == nil {
			r.swayBox = map[uint32]scenepack.AccelLeaf{}
		}
		old, have := r.swayBox[i]
		inside, fits := have, have
		box := l
		for k := 0; k < 3; k++ {
			size := l.Max[k] - l.Min[k]
			inside = inside && old.Min[k] <= l.Min[k] && old.Max[k] >= l.Max[k]
			box.Min[k] = min(old.Min[k], l.Min[k]-size*roomyGrow)
			box.Max[k] = max(old.Max[k], l.Max[k]+size*roomyGrow)
			fits = fits && box.Max[k]-box.Min[k] <= size*roomyMax
		}
		if inside && fits {
			continue
		}
		if !fits {
			box = l
		}
		r.swayBox[i] = box
		out = append(out, i)
	}
	return out
}

const (
	roomyGrow = 0.05
	roomyMax  = 2.5
)

// updateAccel refits the structures in which (bit 0: geometry, bit 1: blockers)
// to their boxes, or builds both afresh.
func (r *Renderer) updateAccel(rebuild bool, which int) error {
	errp := (*C.char)(unsafe.Pointer(&r.errBuf[0]))
	fresh := C.int(0)
	if rebuild {
		fresh = 1
	}
	if C.mtl_accel_update(r.b, fresh, C.int(which), errp, C.int(len(r.errBuf))) == 0 {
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

// uploadAccel hands both structures' leaves to the host. The pack holds one of
// each: instances are flattened and dynamic bodies merged by now.
func (r *Renderer) uploadAccel(p *scenepack.AccelPack) error {
	if len(p.Geom) != 1 || len(p.Blockers) != 1 {
		return fmt.Errorf("accel pack: %d geometry and %d blocker structures, want one each",
			len(p.Geom), len(p.Blockers))
	}
	if err := r.putBLAS(0, p.Geom[0]); err != nil {
		return err
	}
	return r.putBLAS(1, p.Blockers[0])
}

// putBLAS hands one structure's leaves to the host.
func (r *Renderer) putBLAS(blocker int, bl scenepack.AccelBLAS) error {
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
	if C.mtl_accel_blas(r.b, C.int(blocker), bp, gp, C.int(len(bl.Leaves))) == 0 {
		return fmt.Errorf("accel boxes (blocker=%d)", blocker)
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
	return scenepack.RotGroupMinSavedSA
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

// aaKey is what a frame's AA taps depend on besides the scene data: the
// camera pose and every render setting (the animation clock aside, which the
// taps' own tap_volatile covers, and the AO volume, which AOVersion does).
type aaKey struct {
	pos        vec.V
	yaw, pitch float64
	view       render.View
}

// aaStaticFrame reports whether this frame changed nothing an AA tap depends
// on since the last one, so the renderer may reuse last frame's taps
// (msl/trace_decl.h AA_MODE_REUSE): the same camera pose and settings, and the
// packer uploaded nothing but the per-frame parameters.
func (r *Renderer) aaStaticFrame(cam *camera.Camera, v *render.View, f *scenepack.Frame) bool {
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
