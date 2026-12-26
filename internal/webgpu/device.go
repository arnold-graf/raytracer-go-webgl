// Package webgpu contains the WebGPU renderer backend, the only renderer in the
// app. It packs the scene into GPU buffers and runs the path tracer as a compute
// shader (shaders/modules/*.wesl, linked via shaders.Source / go generate).
package webgpu

import (
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"os"
	"sync"
	"time"

	"raytracer/internal/camera"
	"raytracer/internal/gpuscene"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/texture"
	"raytracer/internal/vec"
	"raytracer/internal/webgpu/shaders"

	"github.com/rajveermalviya/go-webgpu/wgpu"
)

const (
	// WGSL Params size; must match trace_linked.wgsl (struct is padded to 16-byte alignment).
	paramsSize   = 544
	aaHitStride  = 4  // packed u32 fingerprint per pixel
	hdrPixStride = 16 // vec4<f32> per pixel
	// aa_dispatch: [workgroup_count_x, 1, 1, task_count].
	aaDispatchBytes = 16
	// Must match AA_RESOLVE_WG in types.wesl.
	aaResolveWG = 64
	// Must match BOUNCE_ATROUS_MAX in types.wesl: how many a-trous entry points
	// the shader defines, and so the most passes a frame can run.
	bounceAtrousMax = 4
	// Bits of params.bounce_temporal; must match types.wesl.
	bounceTemporalOn    = 1
	bounceTemporalReset = 2
	// params.bounce_flags bits; must match BOUNCE_FLAG_* in types.wesl.
	bounceFlagBlue        = 1
	bounceFlagHalf        = 2
	bounceFlagHalfTile    = 4
	bounceFlagHistNearest = 8
	bounceFlagMinify      = 16
	bounceFlagVelHistory  = 32
	bounceFlagReuse       = 64
	bounceFlagAdapt       = 128
	bounceFlagCoherent    = 512
	bounceFlagNoDemod     = 1024
	// Pure Metal only (msl/types.h); the WGSL shader ignores it.
	bounceFlagGlass = 2048
	// Pure Metal only: one sampled shadow ray per bounce hit instead of the
	// per-light roulette (BOUNCE_FLAG_LIGHT_SAMPLE). Set from
	// View.BounceLightSample unless RT_BOUNCE_LS=0, which is read every frame
	// so gpuprof -ab-env can A/B it in one process.
	bounceFlagLightSample = 4096
	// Bits 2 and up of params.bounce_temporal carry a free-running frame
	// counter; the sampler mixes it in so successive frames draw independent
	// directions. Must match BOUNCE_TEMPORAL_FRAME_SHIFT in types.wesl.
	bounceFrameShift = 2
	// struct ShadowAux in types.wesl (std430), one per pixel.
	// shadowAuxStride is the byte stride of one ShadowAux in types.wesl. It
	// carries the reflection filter's per-pixel record too, and the diffuse
	// bounce's reconstruction state; there is no spare buffer binding for
	// either. Two shadow channels (112) plus lobes (80) plus bounce (80).
	//
	// At maxDim 1024 this buffer is 302 MB. That is the price of a third
	// per-pixel filter in a megakernel with every Metal binding spoken for.
	shadowAuxStride = 288
	workgroupXY     = 8
	// Six square portal captures (see texture.MaxCaptureDim).
	maxCaptureDim = texture.MaxCaptureDim

	// ambientFlat is the fallback hemispheric ambient when a scene omits
	// [environment].ambient_sky / ambient_ground.
	ambientFlat = 0.04
)

func maxCapturePixels(maxDim int) int {
	if maxDim <= 0 {
		maxDim = maxCaptureDim
	}
	if maxDim > maxCaptureDim {
		maxDim = maxCaptureDim
	}
	return maxDim * maxDim * 6
}

// Renderer is the early WebGPU backend: it dispatches a compute shader into a
// storage buffer, reads that buffer back, and lets the existing Ebiten app blit
// it. This readback path is deliberately temporary; the real WebGPU renderer
// will present directly to a surface once parity is useful.
type Renderer struct {
	w, h int
	// maxDim is max(w,h); output/read buffers are sized for maxDim² so square
	// portal captures can render at 1:1 aspect without a separate allocation.
	maxDim int

	instance *wgpu.Instance
	adapter  *wgpu.Adapter
	device   *wgpu.Device
	queue    *wgpu.Queue
	dump     *bufDump

	params             *wgpu.Buffer
	prims              *wgpu.Buffer
	blockers           *wgpu.Buffer
	lights             *wgpu.Buffer
	bvhNodes           *wgpu.Buffer
	terrains           *wgpu.Buffer
	samples            *wgpu.Buffer
	terrFeat           *wgpu.Buffer
	terrPads           *wgpu.Buffer
	terrZones          *wgpu.Buffer
	terrZVerts         *wgpu.Buffer
	terrMips           *wgpu.Buffer
	waters             *wgpu.Buffer
	perm               *wgpu.Buffer
	aoVolume           *wgpu.Buffer
	aoVolumeFloats     uint64
	campfires          *wgpu.Buffer
	holes              *wgpu.Buffer
	captures           *wgpu.Buffer
	documents          *wgpu.Buffer
	boxFaces           *wgpu.Buffer
	instTmpl           *wgpu.Buffer
	instRecs           *wgpu.Buffer
	idxTables          *wgpu.Buffer
	output             *wgpu.Buffer
	hdrPixels          *wgpu.Buffer
	aaHits             *wgpu.Buffer
	aaList             *wgpu.Buffer
	aaDispatch         *wgpu.Buffer
	aaIndirect         *wgpu.Buffer
	shadowAux          *wgpu.Buffer
	read               *wgpu.Buffer
	pipeline           *wgpu.ComputePipeline
	aaClassifyPipeline *wgpu.ComputePipeline
	aaPipeline         *wgpu.ComputePipeline
	shadowRadiusH      *wgpu.ComputePipeline
	shadowRadiusV      *wgpu.ComputePipeline
	shadowPipelineH    *wgpu.ComputePipeline
	shadowPipelineV    *wgpu.ComputePipeline
	reflFillPipeline   *wgpu.ComputePipeline
	bounceTemporalPipe *wgpu.ComputePipeline
	bounceAtrousPipes  [4]*wgpu.ComputePipeline
	bounceResolvePipe  *wgpu.ComputePipeline
	bounceHist         bounceHistory
	reflBlurH          *wgpu.ComputePipeline
	reflBlurV          *wgpu.ComputePipeline
	bind               *wgpu.BindGroup

	// Scene-specialized shader. The tracer is one megakernel whose register
	// allocation is global, so optional paths (terrain, water, flame, campfire)
	// cost occupancy on every ray even when the scene has none of them. The
	// pipelines are rebuilt whenever the scene's feature set changes, from a
	// source rewrite that compiles the unused paths out; pipeLayout is retained
	// because that rebuild needs it after init returns. Feature-stripped code is
	// unreachable in such a scene, so frames are unaffected.
	pipeLayout *wgpu.PipelineLayout
	feat       shaders.Features
	featValid  bool

	// Frame pipelining: when enabled (SetPipelined), Render submits the current
	// frame and hands back the previous frame's pixels, so the CPU packs frame
	// N+1 while the GPU renders frame N instead of stalling on it. reads[] are
	// two readback staging buffers ping-ponged so one can be mapped while the
	// other receives the next copy. Portal captures and the profiling benchmark
	// keep using the synchronous path (r.read).
	pipelined    bool
	reads        [2]*wgpu.Buffer
	pipePending  bool
	pipeSlot     int
	pipeParity   int
	pipeSize     uint64
	pipeSub      wgpu.SubmissionIndex
	pipeProfiled bool
	// gpuTime is the last true GPU compute wall time (submit->idle), measured on
	// the synchronous workload-sample frames and carried on pipelined frames so
	// the HUD keeps reporting real GPU cost instead of the ~0 async submit time.
	gpuTime time.Duration
	// lastFrame retains the most recently presented pixels so the pipeline's cold
	// path (startup, or the frame after a synchronous sample) reuses them instead
	// of flashing black.
	lastFrame      []byte
	lastFrameReady bool

	cache  sceneCache  // memoized static scene buffers (see cache.go)
	timing FrameTiming // phase breakdown of the most recent Render (see profile.go)

	profiling       bool
	profileCounters GPUProfileCounters
	profile         *wgpu.Buffer
	profileRead     *wgpu.Buffer

	liveWorkload  bool
	workloadFrame int
	workload      render.GPUWorkload

	captureVer     uint64
	captureW       int
	captureH       int
	captureLoaded  bool
	captureBytes   uint64 // GPU buffer size for six square captures
	documentVer    uint64
	documentLoaded bool
	documentBytes  uint64
}

// InvalidateDocumentTextures forces document text textures to re-upload on the next frame.
func (r *Renderer) InvalidateDocumentTextures() {
	r.documentVer = 0
	r.documentLoaded = false
}

// SyncDocumentTextures uploads document text textures immediately. Used after
// scene reload so the next frame does not render with a stale document_loaded flag.
func (r *Renderer) SyncDocumentTextures() {
	r.documentVer = 0
	r.documentLoaded = false
	r.uploadDocumentTextures()
}

func (r *Renderer) uploadDocumentTextures() {
	ver := texture.DocumentGPUVersion()
	px, ok := texture.PackDocumentsGPU()
	if !ok || len(px)*4 > int(r.documentBytes) {
		return
	}
	if err := r.wb(r.documents, 0, u32Bytes(px)); err != nil {
		return
	}
	r.documentLoaded = true
	r.documentVer = ver
}

// New initializes WebGPU and compiles the skeleton sky compute pipeline.
func New(w, h int) (*Renderer, error) {
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("invalid render size %dx%d", w, h)
	}
	r := &Renderer{w: w, h: h, maxDim: w}
	if h > r.maxDim {
		r.maxDim = h
	}
	r.captureBytes = uint64(maxCapturePixels(r.maxDim) * 4)
	r.documentBytes = uint64(texture.DocumentCount * texture.DocumentTexW * texture.DocumentTexH * 4)
	if err := r.init(); err != nil {
		r.Release()
		return nil, err
	}
	return r, nil
}

func (r *Renderer) init() error {
	r.instance = wgpu.CreateInstance(nil)
	var err error
	r.adapter, err = r.instance.RequestAdapter(&wgpu.RequestAdapterOptions{
		PowerPreference: wgpu.PowerPreference_HighPerformance,
	})
	if err != nil {
		return fmt.Errorf("request adapter: %w", err)
	}
	// Request the adapter's full supported limits so we can bind more than the
	// 8 default storage buffers (we currently need 11: prims, lights, blockers,
	// bvh, terrains, terrain samples, waters, perm table, AO volume, campfires
	// and the output buffer).
	supported := r.adapter.GetLimits().Limits
	r.device, err = r.adapter.RequestDevice(&wgpu.DeviceDescriptor{
		Label:          "raytracer webgpu skeleton",
		RequiredLimits: &wgpu.RequiredLimits{Limits: supported},
	})
	if err != nil {
		return fmt.Errorf("request device: %w", err)
	}
	r.queue = r.device.GetQueue()
	r.dump = newBufDump()

	size := uint64(r.maxDim * r.maxDim * 4)
	hdrSize := uint64(r.maxDim * r.maxDim * hdrPixStride)
	r.params, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "trace params",
		Usage: wgpu.BufferUsage_Uniform | wgpu.BufferUsage_CopyDst,
		Size:  paramsSize,
	})
	if err != nil {
		return fmt.Errorf("create params buffer: %w", err)
	}
	r.prims, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "scene primitives",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxPrims * primStride,
	})
	if err != nil {
		return fmt.Errorf("create primitives buffer: %w", err)
	}
	r.blockers, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "shadow blockers",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxPrims * primStride,
	})
	if err != nil {
		return fmt.Errorf("create blockers buffer: %w", err)
	}
	r.lights, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "scene lights",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxLights * lightStride,
	})
	if err != nil {
		return fmt.Errorf("create lights buffer: %w", err)
	}
	r.bvhNodes, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "bvh nodes",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxBVHNodes * 4 * nodeStride,
	})
	if err != nil {
		return fmt.Errorf("create bvh nodes buffer: %w", err)
	}
	r.terrains, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "terrains",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxTerrains * terrainStride,
	})
	if err != nil {
		return fmt.Errorf("create terrains buffer: %w", err)
	}
	r.samples, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "terrain samples",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxTerrainVals * 16,
	})
	if err != nil {
		return fmt.Errorf("create terrain samples buffer: %w", err)
	}
	r.terrFeat, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "terrain features",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxTerrainFeatures * terrainFeatureStride,
	})
	if err != nil {
		return fmt.Errorf("create terrain features buffer: %w", err)
	}
	r.terrPads, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "terrain pads",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxTerrainPads * terrainPadStride,
	})
	if err != nil {
		return fmt.Errorf("create terrain pads buffer: %w", err)
	}
	r.terrZones, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "terrain zones",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxTerrainZones * terrainZoneStride,
	})
	if err != nil {
		return fmt.Errorf("create terrain zones buffer: %w", err)
	}
	r.terrZVerts, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "terrain zone verts",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxTerrainZoneVerts * terrainZoneVertStride,
	})
	if err != nil {
		return fmt.Errorf("create terrain zone verts buffer: %w", err)
	}
	r.terrMips, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "terrain mip pyramid",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxTerrainMipVals * 8,
	})
	if err != nil {
		return fmt.Errorf("create terrain mips buffer: %w", err)
	}
	r.waters, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "waters",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxWaters * waterStride,
	})
	if err != nil {
		return fmt.Errorf("create waters buffer: %w", err)
	}
	r.perm, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "perlin perm",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  permCount * 4,
	})
	if err != nil {
		return fmt.Errorf("create perm buffer: %w", err)
	}
	r.aoVolumeFloats = uint64(gpuscene.AOVolumeFloats)
	r.aoVolume, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "ao volume",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst | wgpu.BufferUsage_CopySrc,
		Size:  r.aoVolumeFloats * 4,
	})
	if err != nil {
		return fmt.Errorf("create ao volume buffer: %w", err)
	}
	r.campfires, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "campfires",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxCampfires * campfireStride,
	})
	if err != nil {
		return fmt.Errorf("create campfires buffer: %w", err)
	}
	r.holes, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "box holes",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxHoles * holeStride,
	})
	if err != nil {
		return fmt.Errorf("create holes buffer: %w", err)
	}
	r.instTmpl, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "instance templates",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxInstTemplates * instTemplateStride,
	})
	if err != nil {
		return fmt.Errorf("create instance templates buffer: %w", err)
	}
	r.instRecs, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "instance records",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxInstances * instanceStride,
	})
	if err != nil {
		return fmt.Errorf("create instance records buffer: %w", err)
	}
	// Plane lists and the light cluster grid share one buffer: Metal allows a
	// stage only 32 buffer bindings and the megakernel had exhausted them, so
	// the u32 index tables are concatenated at fixed bases (see idxTables*).
	r.idxTables, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "index tables (planes, blocker planes, light grid)",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  idxTablesWords * 4,
	})
	if err != nil {
		return fmt.Errorf("create index tables buffer: %w", err)
	}
	r.profile, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "profile counters",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopySrc | wgpu.BufferUsage_CopyDst,
		Size:  profileCounterBytes,
	})
	if err != nil {
		return fmt.Errorf("create profile buffer: %w", err)
	}
	r.profileRead, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "profile readback",
		Usage: wgpu.BufferUsage_MapRead | wgpu.BufferUsage_CopyDst,
		Size:  profileCounterBytes,
	})
	if err != nil {
		return fmt.Errorf("create profile readback buffer: %w", err)
	}
	r.captures, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "capture pixels",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  r.captureBytes,
	})
	if err != nil {
		return fmt.Errorf("create captures buffer: %w", err)
	}
	r.documents, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "document pixels",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  r.documentBytes,
	})
	if err != nil {
		return fmt.Errorf("create documents buffer: %w", err)
	}
	r.boxFaces, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "box face textures",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  maxPrims * boxFacesPerPrim * 4,
	})
	if err != nil {
		return fmt.Errorf("create box face textures buffer: %w", err)
	}
	// The permutation table is constant, so upload it once up front.
	if err := r.wb(r.perm, 0, u32Bytes(PackPerm())); err != nil {
		return fmt.Errorf("upload perm table: %w", err)
	}
	r.output, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "sky output",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopySrc,
		Size:  size,
	})
	if err != nil {
		return fmt.Errorf("create output buffer: %w", err)
	}
	r.hdrPixels, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "aa hdr scratch",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  hdrSize,
	})
	if err != nil {
		return fmt.Errorf("create hdr scratch buffer: %w", err)
	}
	r.aaHits, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "aa hit scratch",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  uint64(r.maxDim * r.maxDim * aaHitStride),
	})
	if err != nil {
		return fmt.Errorf("create aa hit scratch buffer: %w", err)
	}
	// One task slot per pixel is the worst case (every pixel an edge).
	r.aaList, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "aa task list",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  uint64(r.maxDim * r.maxDim * 4),
	})
	if err != nil {
		return fmt.Errorf("create aa task list buffer: %w", err)
	}
	// [workgroup_count_x, 1, 1, task_count], written atomically by aa_classify.
	r.aaDispatch, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "aa dispatch header",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst | wgpu.BufferUsage_CopySrc,
		Size:  aaDispatchBytes,
	})
	if err != nil {
		return fmt.Errorf("create aa dispatch buffer: %w", err)
	}
	// WebGPU forbids using one buffer as a writable storage binding and as the
	// indirect source in the same pass, so the header is copied here between
	// the classify and resolve passes.
	r.aaIndirect, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "aa indirect header",
		Usage: wgpu.BufferUsage_Indirect | wgpu.BufferUsage_CopyDst,
		Size:  aaDispatchBytes,
	})
	if err != nil {
		return fmt.Errorf("create aa indirect buffer: %w", err)
	}
	r.shadowAux, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "shadow aux",
		Usage: wgpu.BufferUsage_Storage | wgpu.BufferUsage_CopyDst,
		Size:  uint64(r.maxDim * r.maxDim * shadowAuxStride),
	})
	if err != nil {
		return fmt.Errorf("create shadow aux buffer: %w", err)
	}
	r.read, err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
		Label: "sky readback",
		Usage: wgpu.BufferUsage_MapRead | wgpu.BufferUsage_CopyDst,
		Size:  size,
	})
	if err != nil {
		return fmt.Errorf("create readback buffer: %w", err)
	}
	for i := range r.reads {
		r.reads[i], err = r.device.CreateBuffer(&wgpu.BufferDescriptor{
			Label: "pipelined readback",
			Usage: wgpu.BufferUsage_MapRead | wgpu.BufferUsage_CopyDst,
			Size:  size,
		})
		if err != nil {
			return fmt.Errorf("create pipelined readback buffer %d: %w", i, err)
		}
	}

	layout, err := r.device.CreateBindGroupLayout(&wgpu.BindGroupLayoutDescriptor{
		Label: "trace bind group layout",
		Entries: []wgpu.BindGroupLayoutEntry{
			{
				Binding:    0,
				Visibility: wgpu.ShaderStage_Compute,
				Buffer: wgpu.BufferBindingLayout{
					Type:           wgpu.BufferBindingType_Uniform,
					MinBindingSize: paramsSize,
				},
			},
			{
				Binding:    1,
				Visibility: wgpu.ShaderStage_Compute,
				Buffer: wgpu.BufferBindingLayout{
					Type:           wgpu.BufferBindingType_Storage,
					MinBindingSize: size,
				},
			},
			{
				Binding:    2,
				Visibility: wgpu.ShaderStage_Compute,
				Buffer: wgpu.BufferBindingLayout{
					Type:           wgpu.BufferBindingType_ReadOnlyStorage,
					MinBindingSize: primStride,
				},
			},
			{
				Binding:    3,
				Visibility: wgpu.ShaderStage_Compute,
				Buffer: wgpu.BufferBindingLayout{
					Type:           wgpu.BufferBindingType_ReadOnlyStorage,
					MinBindingSize: lightStride,
				},
			},
			{
				Binding:    4,
				Visibility: wgpu.ShaderStage_Compute,
				Buffer: wgpu.BufferBindingLayout{
					Type:           wgpu.BufferBindingType_ReadOnlyStorage,
					MinBindingSize: primStride,
				},
			},
			{
				Binding:    5,
				Visibility: wgpu.ShaderStage_Compute,
				Buffer: wgpu.BufferBindingLayout{
					Type:           wgpu.BufferBindingType_ReadOnlyStorage,
					MinBindingSize: nodeStride,
				},
			},
			{Binding: 6, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: terrainStride}},
			{Binding: 7, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: 16}},
			{Binding: 8, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: waterStride}},
			{Binding: 9, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: 4}},
			{Binding: 10, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_Storage, MinBindingSize: 4}},
			{Binding: 11, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: campfireStride}},
			{Binding: 12, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: holeStride}},
			{Binding: 13, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: 4}},
			{Binding: 14, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: instTemplateStride}},
			{Binding: 15, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: instanceStride}},
			{Binding: 16, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_Storage, MinBindingSize: profileCounterBytes}},
			{Binding: 17, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: 4}},
			{Binding: 19, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: 4}},
			{Binding: 20, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: 4}},
			{Binding: 21, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: terrainFeatureStride}},
			{Binding: 22, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: terrainPadStride}},
			{Binding: 23, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: 8}},
			{Binding: 24, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_Storage, MinBindingSize: hdrPixStride}},
			{Binding: 25, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_Storage, MinBindingSize: aaHitStride}},
			{Binding: 26, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: terrainZoneStride}},
			{Binding: 27, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_ReadOnlyStorage, MinBindingSize: terrainZoneVertStride}},
			{Binding: 28, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_Storage, MinBindingSize: 4}},
			{Binding: 29, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_Storage, MinBindingSize: aaDispatchBytes}},
			{Binding: 18, Visibility: wgpu.ShaderStage_Compute, Buffer: wgpu.BufferBindingLayout{Type: wgpu.BufferBindingType_Storage, MinBindingSize: shadowAuxStride}},
		},
	})
	if err != nil {
		return fmt.Errorf("create bind group layout: %w", err)
	}
	defer layout.Release()

	r.pipeLayout, err = r.device.CreatePipelineLayout(&wgpu.PipelineLayoutDescriptor{
		Label:            "sky pipeline layout",
		BindGroupLayouts: []*wgpu.BindGroupLayout{layout},
	})
	if err != nil {
		return fmt.Errorf("create pipeline layout: %w", err)
	}

	// Start on the full-featured shader; the first frame specializes it once the
	// scene's contents are known.
	if err := r.buildPipelines(shaders.AllFeatures()); err != nil {
		return err
	}

	traceEntries := []wgpu.BindGroupEntry{
		{Binding: 0, Buffer: r.params, Size: paramsSize},
		{Binding: 1, Buffer: r.output, Size: size},
		{Binding: 2, Buffer: r.prims, Size: maxPrims * primStride},
		{Binding: 3, Buffer: r.lights, Size: maxLights * lightStride},
		{Binding: 4, Buffer: r.blockers, Size: maxPrims * primStride},
		{Binding: 5, Buffer: r.bvhNodes, Size: maxBVHNodes * 4 * nodeStride},
		{Binding: 6, Buffer: r.terrains, Size: maxTerrains * terrainStride},
		{Binding: 7, Buffer: r.samples, Size: maxTerrainVals * 16},
		{Binding: 8, Buffer: r.waters, Size: maxWaters * waterStride},
		{Binding: 9, Buffer: r.perm, Size: permCount * 4},
		{Binding: 10, Buffer: r.aoVolume, Size: r.aoVolumeFloats * 4},
		{Binding: 11, Buffer: r.campfires, Size: maxCampfires * campfireStride},
		{Binding: 12, Buffer: r.holes, Size: maxHoles * holeStride},
		{Binding: 13, Buffer: r.captures, Size: r.captureBytes},
		{Binding: 14, Buffer: r.instTmpl, Size: maxInstTemplates * instTemplateStride},
		{Binding: 15, Buffer: r.instRecs, Size: maxInstances * instanceStride},
		{Binding: 16, Buffer: r.profile, Size: profileCounterBytes},
		{Binding: 17, Buffer: r.idxTables, Size: idxTablesWords * 4},
		{Binding: 19, Buffer: r.documents, Size: r.documentBytes},
		{Binding: 20, Buffer: r.boxFaces, Size: maxPrims * boxFacesPerPrim * 4},
		{Binding: 21, Buffer: r.terrFeat, Size: maxTerrainFeatures * terrainFeatureStride},
		{Binding: 22, Buffer: r.terrPads, Size: maxTerrainPads * terrainPadStride},
		{Binding: 23, Buffer: r.terrMips, Size: maxTerrainMipVals * 8},
		{Binding: 24, Buffer: r.hdrPixels, Size: hdrSize},
		{Binding: 25, Buffer: r.aaHits, Size: uint64(r.maxDim * r.maxDim * aaHitStride)},
		{Binding: 26, Buffer: r.terrZones, Size: maxTerrainZones * terrainZoneStride},
		{Binding: 27, Buffer: r.terrZVerts, Size: maxTerrainZoneVerts * terrainZoneVertStride},
		{Binding: 28, Buffer: r.aaList, Size: uint64(r.maxDim * r.maxDim * 4)},
		{Binding: 29, Buffer: r.aaDispatch, Size: aaDispatchBytes},
		{Binding: 18, Buffer: r.shadowAux, Size: uint64(r.maxDim * r.maxDim * shadowAuxStride)},
	}
	// The dump needs each binding's allocated size, which only this table knows.
	// See bufdump.go for why the Metal harness reuses these bytes rather than
	// packing its own.
	for _, e := range traceEntries {
		r.dump.register(e.Binding, e.Buffer, e.Size)
	}
	r.bind, err = r.device.CreateBindGroup(&wgpu.BindGroupDescriptor{
		Label:   "trace bind group",
		Layout:  layout,
		Entries: traceEntries,
	})
	if err != nil {
		return fmt.Errorf("create bind group: %w", err)
	}
	return nil
}

// Render writes the WebGPU-computed frame into buf. Phase 2 implements camera
// rays, analytic primitive intersection, flat-ambient diffuse shading, emissive
// passthrough and the clear sky on a miss. pixSize is ignored (the GPU always
// renders at full resolution).
func (r *Renderer) Render(buf []byte, cam *camera.Camera, v *render.View, _ int) {
	if len(buf) < r.w*r.h*4 {
		return
	}
	if cam == nil {
		return
	}
	packStart := time.Now()
	rp := r.buildRenderParams(v)
	r.timing = FrameTiming{
		Pack:     time.Since(packStart),
		Prims:    len(rp.prims),
		Blockers: len(rp.blockers),
		BVHNodes: len(rp.bvhNodes),
		Holes:    len(rp.holes),
	}
	// Workload-sample frames (rp.profileEnabled, ~once/sec) go through the
	// synchronous path so their submit->idle wall time gives a true GPU cost
	// reading; pipelined frames carry that value forward for the HUD.
	var err error
	if r.pipelined && !r.profiling && !rp.profileEnabled && r.lastFrameReady {
		err = r.renderPipelined(buf[:r.w*r.h*4], cam, rp)
	} else {
		// The synchronous path shares r.output/params with any in-flight
		// pipelined frame; drain it first so nothing is lost or double-mapped.
		r.discardPending()
		err = r.render(buf[:r.w*r.h*4], cam, rp, r.w, r.h)
	}
	if err != nil {
		for i := 0; i < r.w*r.h; i++ {
			o := i * 4
			buf[o], buf[o+1], buf[o+2], buf[o+3] = 255, 0, 255, 255
		}
		return
	}
	r.retainLastFrame(buf[:r.w*r.h*4])
}

// retainLastFrame snapshots the just-presented pixels so the pipeline's cold
// path can reuse them instead of showing black.
func (r *Renderer) retainLastFrame(buf []byte) {
	if len(r.lastFrame) != len(buf) {
		r.lastFrame = make([]byte, len(buf))
	}
	copy(r.lastFrame, buf)
	r.lastFrameReady = true
}

// RenderSquare fills buf (len ≥ size²×4) with a square 1:1-aspect frame. Used
// for portal capture textures mapped onto the cube's square walls.
func (r *Renderer) RenderSquare(buf []byte, size int, cam *camera.Camera, v *render.View) {
	if size <= 0 || size > r.maxDim || len(buf) < size*size*4 {
		return
	}
	if cam == nil {
		return
	}
	// Portal captures render synchronously into the shared output/params buffers;
	// drain any in-flight pipelined frame first so it isn't clobbered or lost.
	r.discardPending()
	rp := r.buildRenderParams(v)
	// The bounce's history is per-pixel and belongs to the main camera. A
	// portal renders a different camera into the same buffers, so letting it
	// run the filter would have each frame reproject into the other's history.
	rp.bounceRays, rp.bounceAtrous, rp.bounceTemporal = 0, 0, 0
	if err := r.render(buf[:size*size*4], cam, rp, size, size); err != nil {
		for i := 0; i < size*size; i++ {
			o := i * 4
			buf[o], buf[o+1], buf[o+2], buf[o+3] = 0x20, 0x20, 0x30, 0xff
		}
	}
}

// packParams turns a view into the frame's packed scene, with no GPU device
// involved. It is a free function over the cache rather than a Renderer method
// because the Metal backend needs exactly this and must not need a wgpu device
// to get it -- see Packer. Everything after it in buildRenderParams (capture
// and document uploads, pipeline specialization, profiling) is wgpu-specific.
func packParams(r *sceneCache, v *render.View) renderParams {
	uploadStatic := false
	uploadPartial := false
	timeSec := 0.0
	shadows := false
	mirror := false
	thinGlassGhost := false
	bounceRays := uint32(0)
	bounceAmbient := float32(0)
	bounceAtrous := uint32(0)
	bounceTemporal := uint32(0)
	var bounceFilt [4]float32
	bounceShadowRR := float32(0)
	bounceFlags := uint32(0)
	bounceClamp := float32(0)
	bounceMotion := float32(0)
	bounceTile := float32(0)
	bounceSpread := float32(0)
	aoEnabled := false
	sky := 0
	var (
		bodyEnabled   bool
		bodyDir       vec.V
		bodyColor     vec.V
		bodyCosRadius float32
		bodyGlow      float32
		ambientSky    vec.V
		ambientGround vec.V
	)
	if v != nil && v.Scene != nil {
		if !r.fresh(v) {
			r.rebuild(v)
			uploadStatic = true
		} else if !r.transformsFresh(v) {
			r.updateDynamicTransforms(v.Scene)
			uploadPartial = len(r.partialPrimSpans) > 0 || len(r.partialBlockerSpans) > 0 || r.lightsDirty || r.campfiresDirty
		} else if v.AOok && v.AOVersion != r.aoVersion {
			r.ao, r.aoOK = PackAOVolume(v)
			r.aoVersion = v.AOVersion
			uploadStatic = true
		}
		timeSec = v.Time
		shadows = v.Shadow
		mirror = v.Mirror
		thinGlassGhost = v.ThinGlassGhost
		if v.BounceRays > 0 {
			bounceRays = uint32(v.BounceRays)
			bounceAmbient = float32(v.BounceAmbient)
			bounceAtrous = uint32(min(max(v.BounceAtrous, 0), bounceAtrousMax))
			if v.BounceTemporal {
				bounceTemporal = 1
			}
			// A zero element means "unset", not "zero": every one of these is a
			// denominator or a cap where zero disables the thing it tunes, and
			// an all-zero block silently reduces the filter to a no-op that
			// still costs six dispatches.
			bounceShadowRR = float32(v.BounceShadowRR)
			bounceClamp = float32(v.BounceClamp)
			if v.BounceHistNearest {
				bounceFlags |= bounceFlagHistNearest
			}
			if v.BounceMinify {
				bounceFlags |= bounceFlagMinify
			}
			if v.BounceVelHistory {
				bounceFlags |= bounceFlagVelHistory
			}
			if v.BounceReuse {
				bounceFlags |= bounceFlagReuse
			}
			if v.BounceAdapt {
				bounceFlags |= bounceFlagAdapt
			}
			if v.BounceLightSample && os.Getenv("RT_BOUNCE_LS") != "0" {
				bounceFlags |= bounceFlagLightSample
			}
			if v.BounceNoDemod {
				bounceFlags |= bounceFlagNoDemod
			}
			if v.BounceGlass {
				bounceFlags |= bounceFlagGlass
			}
			if v.BounceCoherent {
				bounceFlags |= bounceFlagCoherent
				bounceTile = float32(v.BounceTile)
				bounceSpread = float32(v.BounceSpread)
			}
			if v.BounceBlueNoise {
				bounceFlags |= bounceFlagBlue
			}
			// Half rate leans on the temporal filter to cover the frame each
			// pixel skips, so it is only offered when that filter is running.
			if v.BounceHalf && v.BounceTemporal {
				bounceFlags |= bounceFlagHalf
				if v.BounceHalfTile {
					bounceFlags |= bounceFlagHalfTile
				}
			}
			for i := range bounceFilt {
				if v.BounceFilter[i] != 0 {
					bounceFilt[i] = float32(v.BounceFilter[i])
				} else {
					bounceFilt[i] = float32(render.DefaultBounceFilter[i])
				}
			}
		}
		aoEnabled = v.AO
		eg := EnvGPUFor(v.Scene.Env)
		sky = eg.Sky
		ambientSky, ambientGround = eg.AmbientSky, eg.AmbientGround
		bodyEnabled, bodyDir, bodyColor = eg.BodyEnabled, eg.BodyDir, eg.BodyColor
		bodyCosRadius, bodyGlow = eg.BodyCosRadius, eg.BodyGlow
	}
	c := r
	rp := renderParams{
		prims: c.prims, blockers: c.blockers, lights: c.lights, lightGrid: c.lightGrid,
		planeIdx: c.planeIdx, blockerPlaneIdx: c.blockerPlaneIdx,
		bvhNodes: c.bvhNodes, bvhNodeCount: c.bvhNodeCount, blockerNodeCount: c.blockerNodeCount,
		instTemplates: c.instTemplates, instPlacements: c.instPlacements,
		instNodeBase: c.instNodeBase, instNodeCount: c.instNodeCount,
		blockerSecStart: c.blockerSecStart, blockerInstBase: c.blockerInstBase,
		blockerInstCount: c.blockerInstCount,
		terrains:         c.terrains, samples: c.samples,
		terrainFeatures: c.terrainFeatures, terrainPads: c.terrainPads,
		terrainZones: c.terrainZones, terrainZoneVerts: c.terrainZoneVerts,
		terrainMips:    c.terrainMips,
		waters:         c.waters,
		campfireParams: c.campfireParams, holes: c.holes, boxFaceTex: c.boxFaceTex, ao: c.ao, aoOK: c.aoOK && aoEnabled,
		shadows: shadows, mirror: mirror, thinGlassGhost: thinGlassGhost, timeSec: timeSec, sky: sky,
		bounceRays: bounceRays, bounceAmbient: bounceAmbient,
		bounceAtrous: bounceAtrous, bounceTemporal: bounceTemporal, bounceFilt: bounceFilt,
		bounceShadowRR: bounceShadowRR, bounceFlags: bounceFlags, bounceClamp: bounceClamp,
		bounceMotion: bounceMotion, bounceTile: bounceTile, bounceSpread: bounceSpread,
		bodyEnabled: bodyEnabled, bodyDir: bodyDir, bodyColor: bodyColor,
		bodyCosRadius: bodyCosRadius, bodyGlow: bodyGlow,
		ambientSky: ambientSky, ambientGround: ambientGround,
		uploadStatic: uploadStatic, uploadPartial: uploadPartial,
		uploadLights:        c.lightsDirty,
		uploadLightGrid:     c.gridDirty,
		uploadCampfires:     c.campfiresDirty,
		partialPrimSpans:    c.partialPrimSpans,
		partialBlockerSpans: c.partialBlockerSpans,
	}
	if v != nil {
		rp.colorQuant = v.ColorQuant
		rp.adaptiveAA = v.AdaptiveAA
		rp.maxBounceDepth = v.MaxBounceDepth
	}
	rp.softShadows = softShadowsEnabled()
	// The lobe filter is scene-driven, not a global mode: it runs only when some
	// primitive actually asks for it, so a scene that sets neither blur pays
	// nothing and renders exactly as it did before.
	rp.reflFilter = (primsWantLobeBlur(rp.prims) || zonesWantLobeBlur(rp.terrainZones)) && !reflBlurDisabled()
	rp.reflHalf = rp.reflFilter && reflHalfEnabled()
	rp.reflNoRefl, rp.reflNoRefr = reflChannels()
	if v == nil || v.Scene == nil {
		rp = renderParams{}
	}
	return rp
}

func (r *Renderer) buildRenderParams(v *render.View) renderParams {
	rp := packParams(&r.cache, v)
	if ver := texture.CaptureGPUVersion(); ver != r.captureVer {
		r.captureLoaded = false
		if w, h, px, ok := texture.PackCapturesGPU(); ok && len(px)*4 <= int(r.captureBytes) {
			r.captureW, r.captureH = w, h
			if err := r.wb(r.captures, 0, u32Bytes(px)); err == nil {
				r.captureLoaded = true
			}
		} else {
			r.captureW, r.captureH = 0, 0
		}
		r.captureVer = ver
	}
	if ver := texture.DocumentGPUVersion(); ver != r.documentVer || !r.documentLoaded {
		r.uploadDocumentTextures()
	}
	r.syncPipelineFeatures(&rp)
	r.maybeProfileWorkload(&rp)
	return rp
}

// featuresFor reports which optional tracer paths this frame's scene actually
// uses. A path is only stripped when its buffer is empty, which is exactly the
// condition under which the shader's own `count == 0` loop bounds already skip
// it — so a stripped shader renders identical frames to the full one.
func featuresFor(p *renderParams) shaders.Features {
	f := shaders.Features{
		Terrain:  len(p.terrains) > 0,
		Water:    len(p.waters) > 0,
		Campfire: len(p.campfireParams) > 0,
	}
	// Blockers go through the same hit_prim dispatch as prims, so a kind used
	// only for shadow casting must keep its arm.
	for _, src := range [][]GPUPrimitive{p.prims, p.blockers} {
		for i := range src {
			if k := src[i].Meta[0]; k < shaders.PrimKindCount {
				f.Prim[k] = true
			}
		}
	}
	return f
}

// softShadowsOverride caches the switch for contact-hardening penumbrae, which
// are **on by default**. RAYTRACER_SOFT_SHADOWS=0 or RAYTRACER_NO_SOFT_SHADOWS=1
// turns them off, which is what to reach for when A/B-ing against hard shadows;
// see docs/soft-shadows.md.
var softShadowsOverride = struct {
	once sync.Once
	on   bool
}{}

// primsWantLobeBlur reports whether any primitive asks for the lobe filter, by
// setting reflect_blur or transmit_blur. Params2.x/y carry them; see
// surfaceParams2.
func primsWantLobeBlur(prims []GPUPrimitive) bool {
	for i := range prims {
		if prims[i].Params2[0] > 0 || prims[i].Params2[1] > 0 {
			return true
		}
	}
	return false
}

// zonesWantLobeBlur is the same question for terrain zones, which reach the
// shader through their own buffer and would otherwise never switch the filter
// on. Surf2.x carries reflect_blur; a zone has no transmitted lobe.
func zonesWantLobeBlur(zones []GPUTerrainZone) bool {
	for i := range zones {
		if zones[i].Surf2[0] > 0 {
			return true
		}
	}
	return false
}

// reflBlurDisabled reads RAYTRACER_NO_REFL_BLUR, which forces every lobe back
// inline. Debug only, for A/B against the unfiltered image.
var reflBlurOffOverride = struct {
	once sync.Once
	on   bool
}{}

func reflBlurDisabled() bool {
	reflBlurOffOverride.once.Do(func() {
		reflBlurOffOverride.on = os.Getenv("RAYTRACER_NO_REFL_BLUR") == "1"
	})
	return reflBlurOffOverride.on
}

// reflHalfEnabled caches RAYTRACER_REFL_HALF, which traces the glossy lobe for
// one pixel in four wherever the blur is wide enough to hide it. Implies the
// filter, which is the thing that makes the missing three affordable.
var reflHalfOverride = struct {
	once sync.Once
	on   bool
}{}

// reflChannels reads RAYTRACER_REFL_CHANNELS and reports which channels to leave
// alone. "refl" filters reflections only, "refr" refractions only; anything else
// (including unset) filters both. Glass forks the two at one hit and blurs them
// by different amounts, so being able to judge them apart is worth a switch.
var reflChannelOverride = struct {
	once           sync.Once
	noRefl, noRefr bool
}{}

func reflChannels() (noRefl, noRefr bool) {
	reflChannelOverride.once.Do(func() {
		switch os.Getenv("RAYTRACER_REFL_CHANNELS") {
		case "refl":
			reflChannelOverride.noRefr = true
		case "refr":
			reflChannelOverride.noRefl = true
		}
	})
	return reflChannelOverride.noRefl, reflChannelOverride.noRefr
}

func reflHalfEnabled() bool {
	reflHalfOverride.once.Do(func() {
		reflHalfOverride.on = os.Getenv("RAYTRACER_REFL_HALF") == "1"
	})
	return reflHalfOverride.on
}

// bakedGIPath names a baked probe volume to load, or "" for none.
//
// Read once at device init rather than per frame, because the volume's size
// decides how large ao_volume has to be.
func bakedGIPath() string {
	bakedGIOverride.once.Do(func() {
		bakedGIOverride.path = os.Getenv("RAYTRACER_GI_BAKE")
	})
	return bakedGIOverride.path
}

var bakedGIOverride struct {
	once sync.Once
	path string
}

// liveGIEnabled turns on the traced probe field.
//
// Off by default. With it off the megakernel renders byte-identically, which
// is checked against a pre-feature build on five scenes.
//
// Two earlier designs lived behind this flag — a camera-culled grid solved by
// an all-pairs gather, and the same grid layered over the authored ambient.
// Both are gone: the gather was O(cells^2), which is what forced the grid to
// be small, which is what made it pop and kept indirect light within 9 m of
// the camera. docs/live-gi.md keeps what they measured.
func liveGIEnabled() bool {
	liveGIOverride.once.Do(func() {
		liveGIOverride.on = os.Getenv("RAYTRACER_LIVE_GI") == "1"
	})
	return liveGIOverride.on
}

var liveGIOverride struct {
	once sync.Once
	on   bool
}

// aoIndirectOnlyEnabled restricts the baked AO volume to the ambient term.
//
// Off by default because it brightens every scene: the volume currently
// multiplies direct light as well, so turning that off removes darkening the
// scenes were authored against. It is the physically right thing to do —
// direct light already has shadow rays — and it matters most exactly where
// indirect light matters most, which is why it pairs with ambient zones.
func aoIndirectOnlyEnabled() bool {
	aoIndirectOnlyOverride.once.Do(func() {
		aoIndirectOnlyOverride.on = os.Getenv("RAYTRACER_AO_INDIRECT_ONLY") == "1"
	})
	return aoIndirectOnlyOverride.on
}

var aoIndirectOnlyOverride struct {
	once sync.Once
	on   bool
}

// ambientZonesEnabled gates per-region ambient cubes. Off by default: it
// changes authored lighting everywhere a zone covers, so it is opt-in until
// the scenes carry baked zones.
func ambientZonesEnabled() bool {
	ambientZonesOverride.once.Do(func() {
		ambientZonesOverride.on = os.Getenv("RAYTRACER_AMBIENT_ZONES") == "1"
	})
	return ambientZonesOverride.on
}

var ambientZonesOverride struct {
	once sync.Once
	on   bool
}

func softShadowsEnabled() bool {
	softShadowsOverride.once.Do(func() {
		// Default on. Both spellings of "off" are honoured: =0 for anyone who
		// already had the variable set, and the NO_ form this codebase uses
		// elsewhere for kill switches.
		softShadowsOverride.on = os.Getenv("RAYTRACER_SOFT_SHADOWS") != "0" &&
			os.Getenv("RAYTRACER_NO_SOFT_SHADOWS") != "1"
	})
	return softShadowsOverride.on
}

// buildPipelines compiles the tracer specialized to f and swaps in the new
// pipelines. Callers must not hold the old pipelines across this.
func (r *Renderer) buildPipelines(f shaders.Features) error {
	src := shaders.Specialize(shaders.Source(), f)
	shader, err := r.device.CreateShaderModule(&wgpu.ShaderModuleDescriptor{
		Label:          "trace shader (" + f.Describe() + ")",
		WGSLDescriptor: &wgpu.ShaderModuleWGSLDescriptor{Code: src},
	})
	if err != nil {
		return fmt.Errorf("create shader module: %w", err)
	}
	defer shader.Release()

	pipeline, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "sky pipeline",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "main"},
	})
	if err != nil {
		return fmt.Errorf("create compute pipeline: %w", err)
	}
	aaClassifyPipeline, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "aa classify pipeline",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "aa_classify"},
	})
	if err != nil {
		pipeline.Release()
		return fmt.Errorf("create aa classify pipeline: %w", err)
	}
	aaPipeline, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "aa resolve pipeline",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "aa_resolve"},
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		return fmt.Errorf("create aa resolve pipeline: %w", err)
	}

	shadowRadiusH, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "shadow radius pipeline (horizontal)",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "shadow_radius_h"},
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		aaPipeline.Release()
		return fmt.Errorf("create shadow radius h pipeline: %w", err)
	}
	shadowRadiusV, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "shadow radius pipeline (vertical)",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "shadow_radius_v"},
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		aaPipeline.Release()
		shadowRadiusH.Release()
		return fmt.Errorf("create shadow radius v pipeline: %w", err)
	}
	shadowPipelineH, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "shadow soften pipeline (horizontal)",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "shadow_soften_h"},
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		aaPipeline.Release()
		shadowRadiusH.Release()
		shadowRadiusV.Release()
		return fmt.Errorf("create shadow soften h pipeline: %w", err)
	}
	shadowPipelineV, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "shadow soften pipeline (vertical)",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "shadow_soften_v"},
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		aaPipeline.Release()
		shadowRadiusH.Release()
		shadowRadiusV.Release()
		shadowPipelineH.Release()
		return fmt.Errorf("create shadow soften v pipeline: %w", err)
	}
	reflFillPipeline, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "reflection fill pipeline",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "refl_fill"},
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		aaPipeline.Release()
		shadowRadiusH.Release()
		shadowRadiusV.Release()
		shadowPipelineH.Release()
		shadowPipelineV.Release()
		return fmt.Errorf("create reflection fill pipeline: %w", err)
	}
	reflBlurH, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "reflection blur pipeline (horizontal)",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "refl_blur_h"},
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		aaPipeline.Release()
		shadowRadiusH.Release()
		shadowRadiusV.Release()
		shadowPipelineH.Release()
		shadowPipelineV.Release()
		reflFillPipeline.Release()
		return fmt.Errorf("create reflection blur h pipeline: %w", err)
	}

	reflBlurV, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
		Label:   "reflection blur pipeline (vertical)",
		Layout:  r.pipeLayout,
		Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: "refl_blur_v"},
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		aaPipeline.Release()
		shadowRadiusH.Release()
		shadowRadiusV.Release()
		shadowPipelineH.Release()
		shadowPipelineV.Release()
		reflFillPipeline.Release()
		reflBlurH.Release()
		return fmt.Errorf("create reflection blur v pipeline: %w", err)
	}

	// The bounce reconstruction's six entry points, built through a helper
	// rather than another rung of the release ladder above: six more manual
	// unwinds would be six more places to forget one.
	bouncePipes, err := r.buildEntryPipelines(shader, []string{
		"bounce_temporal",
		"bounce_atrous_0", "bounce_atrous_1", "bounce_atrous_2", "bounce_atrous_3",
		"bounce_resolve",
	})
	if err != nil {
		pipeline.Release()
		aaClassifyPipeline.Release()
		aaPipeline.Release()
		shadowRadiusH.Release()
		shadowRadiusV.Release()
		shadowPipelineH.Release()
		shadowPipelineV.Release()
		reflFillPipeline.Release()
		reflBlurH.Release()
		reflBlurV.Release()
		return err
	}

	if r.pipeline != nil {
		r.pipeline.Release()
	}
	if r.aaClassifyPipeline != nil {
		r.aaClassifyPipeline.Release()
	}
	if r.aaPipeline != nil {
		r.aaPipeline.Release()
	}
	if r.shadowRadiusH != nil {
		r.shadowRadiusH.Release()
	}
	if r.shadowRadiusV != nil {
		r.shadowRadiusV.Release()
	}
	if r.shadowPipelineH != nil {
		r.shadowPipelineH.Release()
	}
	if r.shadowPipelineV != nil {
		r.shadowPipelineV.Release()
	}
	if r.reflFillPipeline != nil {
		r.reflFillPipeline.Release()
	}
	if r.reflBlurH != nil {
		r.reflBlurH.Release()
	}
	if r.reflBlurV != nil {
		r.reflBlurV.Release()
	}
	if r.bounceTemporalPipe != nil {
		r.bounceTemporalPipe.Release()
	}
	for i := range r.bounceAtrousPipes {
		if r.bounceAtrousPipes[i] != nil {
			r.bounceAtrousPipes[i].Release()
		}
	}
	if r.bounceResolvePipe != nil {
		r.bounceResolvePipe.Release()
	}
	r.bounceTemporalPipe = bouncePipes[0]
	copy(r.bounceAtrousPipes[:], bouncePipes[1:5])
	r.bounceResolvePipe = bouncePipes[5]
	r.reflFillPipeline = reflFillPipeline
	r.reflBlurH, r.reflBlurV = reflBlurH, reflBlurV
	r.pipeline, r.aaClassifyPipeline, r.aaPipeline = pipeline, aaClassifyPipeline, aaPipeline
	r.shadowRadiusH, r.shadowRadiusV = shadowRadiusH, shadowRadiusV
	r.shadowPipelineH, r.shadowPipelineV = shadowPipelineH, shadowPipelineV
	r.feat, r.featValid = f, true
	return nil
}

// buildEntryPipelines creates one compute pipeline per entry point, releasing
// whatever it already built if any of them fails.
func (r *Renderer) buildEntryPipelines(shader *wgpu.ShaderModule, entries []string) ([]*wgpu.ComputePipeline, error) {
	out := make([]*wgpu.ComputePipeline, 0, len(entries))
	for _, e := range entries {
		pl, err := r.device.CreateComputePipeline(&wgpu.ComputePipelineDescriptor{
			Label:   e + " pipeline",
			Layout:  r.pipeLayout,
			Compute: wgpu.ProgrammableStageDescriptor{Module: shader, EntryPoint: e},
		})
		if err != nil {
			for _, p := range out {
				p.Release()
			}
			return nil, fmt.Errorf("create %s pipeline: %w", e, err)
		}
		out = append(out, pl)
	}
	return out, nil
}

// syncPipelineFeatures recompiles the tracer when the scene gains or loses an
// optional feature. Recompiles are rare — a scene's feature set is stable once
// loaded — and a failure keeps the working pipelines, since the only thing lost
// is the specialization.
func (r *Renderer) syncPipelineFeatures(p *renderParams) {
	f := featuresFor(p)
	if os.Getenv("RAYTRACER_NO_SHADER_SPECIALIZE") != "" {
		f = shaders.AllFeatures()
	}
	if r.featValid && f == r.feat {
		return
	}
	if err := r.buildPipelines(f); err != nil {
		log.Printf("webgpu: shader specialization (%s) failed, keeping current pipeline: %v", f.Describe(), err)
		r.feat, r.featValid = f, true
	}
}

// renderParams bundles one frame's packed scene buffers, keeping render's
// signature manageable as the GPU scene model grows.
type renderParams struct {
	prims, blockers  []GPUPrimitive
	planeIdx         []uint32
	blockerPlaneIdx  []uint32
	lights           []GPULight
	lightGrid        lightGrid
	bvhNodes         []GPUBVHNode
	bvhNodeCount     uint32
	blockerNodeCount uint32
	instTemplates    []GPUTemplateRecord
	instPlacements   []GPUInstanceRecord
	instNodeBase     uint32
	instNodeCount    uint32
	blockerSecStart  uint32
	blockerInstBase  uint32
	blockerInstCount uint32
	terrains         []GPUTerrain
	samples          []float32
	terrainFeatures  []GPUTerrainFeature
	terrainPads      []GPUTerrainPad
	terrainZones     []GPUTerrainZone
	terrainZoneVerts []GPUTerrainZoneVert
	terrainMips      []float32
	waters           []GPUWater
	campfireParams   []CampfireParams
	holes            []GPUHole
	boxFaceTex       []uint32
	ao               AOVolume
	aoOK             bool
	shadows          bool
	mirror           bool
	thinGlassGhost   bool
	bounceRays       uint32
	bounceAmbient    float32
	bounceAtrous     uint32
	bounceTemporal   uint32
	bounceFilt       [4]float32
	bounceShadowRR   float32
	bounceFlags      uint32
	bounceClamp      float32
	bounceMotion     float32
	bounceTile       float32
	bounceSpread     float32
	prevCamPos       vec.V
	prevFwd          vec.V
	prevRight        vec.V
	prevUp           vec.V
	timeSec          float64
	sky              int
	// Visible celestial body (sun/moon disc) drawn in the sky. bodyDir points
	// from the camera toward the body (= -Env.SunDir); bodyCosRadius is the
	// cosine of its angular radius.
	bodyEnabled    bool
	bodyDir        vec.V
	bodyColor      vec.V
	bodyCosRadius  float32
	bodyGlow       float32
	ambientSky     vec.V
	ambientGround  vec.V
	colorQuant     uint32
	maxBounceDepth uint32
	adaptiveAA     bool
	softShadows    bool
	reflFilter     bool
	reflHalf       bool
	reflNoRefl     bool
	reflNoRefr     bool
	profileEnabled bool
	// uploadStatic is set when the cached scene buffers changed this frame and
	// must be re-sent to the GPU. When false, render() uploads only the per-frame
	// params; the static SSBOs already hold the right data.
	uploadStatic bool
	// uploadPartial re-sends only dirty primitive spans + refit BVH after NPC pose updates.
	uploadPartial       bool
	uploadLights        bool
	uploadLightGrid     bool // lightGrid was rebuilt; lights alone reuse the uploaded one
	uploadCampfires     bool
	partialPrimSpans    [][2]int
	partialBlockerSpans [][2]int
}

// uploadFrame writes the per-frame params and any dirty scene buffers to the
// GPU (via queue writes, which the next Submit consumes in order). It does not
// encode or submit any GPU work. It sets r.timing.Upload.
func (r *Renderer) uploadFrame(cam *camera.Camera, p renderParams, fw, fh int) error {
	uploadStart := time.Now()
	if p.profileEnabled {
		zeros := make([]byte, profileCounterBytes)
		if err := r.wb(r.profile, 0, zeros); err != nil {
			return err
		}
	}
	r.bounceHist.apply(cam, &p)
	params := r.paramsBytes(cam, p, fw, fh)
	if err := r.wb(r.params, 0, params[:]); err != nil {
		return err
	}
	// Static scene buffers are re-sent only when the cache was rebuilt this
	// frame (scene swap or scene.Touch); otherwise the GPU already holds them.
	if p.uploadStatic {
		if len(p.prims) > 0 {
			if err := r.wb(r.prims, 0, primBytes(p.prims)); err != nil {
				return err
			}
		}
		if len(p.blockers) > 0 {
			if err := r.wb(r.blockers, 0, primBytes(p.blockers)); err != nil {
				return err
			}
		}
		if err := r.uploadLightGrid(&p.lightGrid); err != nil {
			return err
		}
		if len(p.lights) > 0 {
			if err := r.wb(r.lights, 0, lightBytes(p.lights)); err != nil {
				return err
			}
		}
		if len(p.bvhNodes) > 0 {
			if err := r.wb(r.bvhNodes, 0, nodeBytes(p.bvhNodes)); err != nil {
				return err
			}
		}
		if len(p.terrains) > 0 {
			if err := r.wb(r.terrains, 0, terrainBytes(p.terrains)); err != nil {
				return err
			}
		}
		if len(p.samples) > 0 {
			if err := r.wb(r.samples, 0, floatBytes(p.samples)); err != nil {
				return err
			}
		}
		if len(p.terrainFeatures) > 0 {
			if err := r.wb(r.terrFeat, 0, terrainFeatureBytes(p.terrainFeatures)); err != nil {
				return err
			}
		}
		if len(p.terrainPads) > 0 {
			if err := r.wb(r.terrPads, 0, terrainPadBytes(p.terrainPads)); err != nil {
				return err
			}
		}
		if len(p.terrainZones) > 0 {
			if err := r.wb(r.terrZones, 0, terrainZoneBytes(p.terrainZones)); err != nil {
				return err
			}
		}
		if len(p.terrainZoneVerts) > 0 {
			if err := r.wb(r.terrZVerts, 0, terrainZoneVertBytes(p.terrainZoneVerts)); err != nil {
				return err
			}
		}
		if len(p.terrainMips) > 0 {
			if err := r.wb(r.terrMips, 0, floatBytes(p.terrainMips)); err != nil {
				return err
			}
		}
		if len(p.waters) > 0 {
			if err := r.wb(r.waters, 0, waterBytes(p.waters)); err != nil {
				return err
			}
		}
		if len(p.campfireParams) > 0 {
			if err := r.wb(r.campfires, 0, campfireBytes(p.campfireParams)); err != nil {
				return err
			}
		}
		if len(p.holes) > 0 {
			if err := r.wb(r.holes, 0, holeBytes(p.holes)); err != nil {
				return err
			}
		}
		if len(p.instTemplates) > 0 {
			if err := r.wb(r.instTmpl, 0, instTemplateBytes(p.instTemplates)); err != nil {
				return err
			}
		}
		if len(p.instPlacements) > 0 {
			placements := p.instPlacements
			if len(placements) > maxInstances {
				placements = placements[:maxInstances]
			}
			if err := r.wb(r.instRecs, 0, instanceBytes(placements)); err != nil {
				return err
			}
		}
		if len(p.boxFaceTex) > 0 {
			if err := r.wb(r.boxFaces, 0, u32Bytes(p.boxFaceTex)); err != nil {
				return err
			}
		}
		if len(p.planeIdx) > 0 {
			if err := r.wb(r.idxTables, 0, u32Bytes(p.planeIdx)); err != nil {
				return err
			}
		}
		if len(p.blockerPlaneIdx) > 0 {
			if err := r.wb(r.idxTables, idxTablesBlockerPlaneBase*4, u32Bytes(p.blockerPlaneIdx)); err != nil {
				return err
			}
		}
		// Upload whenever the cache holds an AO volume, independent of the runtime
		// AO toggle: the toggle only gates the shader's sampling (the aoOK uniform
		// in paramsBytes), so flipping it on later needs no re-pack/re-upload.
		if len(p.ao.Data) > 0 {
			if err := r.wb(r.aoVolume, 0, floatBytes(p.ao.Data)); err != nil {
				return err
			}
		}
	} else if p.uploadPartial {
		for _, span := range p.partialPrimSpans {
			if span[0] < 0 || span[1] > len(p.prims) || span[0] >= span[1] {
				continue
			}
			offset := uint64(span[0] * primStride)
			slice := p.prims[span[0]:span[1]]
			if err := r.wb(r.prims, offset, primBytes(slice)); err != nil {
				return err
			}
		}
		for _, span := range p.partialBlockerSpans {
			if span[0] < 0 || span[1] > len(p.blockers) || span[0] >= span[1] {
				continue
			}
			offset := uint64(span[0] * primStride)
			slice := p.blockers[span[0]:span[1]]
			if err := r.wb(r.blockers, offset, primBytes(slice)); err != nil {
				return err
			}
		}
		if len(p.bvhNodes) > 0 && p.bvhNodeCount > 0 {
			nodes := p.bvhNodes[:p.bvhNodeCount]
			if err := r.wb(r.bvhNodes, 0, nodeBytes(nodes)); err != nil {
				return err
			}
		}
		if len(p.bvhNodes) > 0 && p.blockerNodeCount > 0 {
			start := int(p.blockerSecStart)
			end := start + int(p.blockerNodeCount)
			if start >= 0 && end <= len(p.bvhNodes) {
				nodes := p.bvhNodes[start:end]
				offset := uint64(start * nodeStride)
				if err := r.wb(r.bvhNodes, offset, nodeBytes(nodes)); err != nil {
					return err
				}
			}
		}
		if p.uploadLightGrid {
			if err := r.uploadLightGrid(&p.lightGrid); err != nil {
				return err
			}
			r.cache.gridDirty = false
		}
		if p.uploadLights && len(p.lights) > 0 {
			if err := r.wb(r.lights, 0, lightBytes(p.lights)); err != nil {
				return err
			}
			r.cache.lightsDirty = false
		}
		if p.uploadCampfires && len(p.campfireParams) > 0 {
			if err := r.wb(r.campfires, 0, campfireBytes(p.campfireParams)); err != nil {
				return err
			}
			r.cache.campfiresDirty = false
		}
	}
	if err := r.dump.flush(); err != nil {
		return err
	}
	r.timing.Upload = time.Since(uploadStart)
	return nil
}

// submitTrace encodes and submits one compute dispatch, copying the rendered
// output (and, when profiling, the atomic counters) into dst. It does not wait
// on the GPU; the returned submission index lets the caller poll for it later.
// submitTrace records the frame's whole compute chain. It takes the frame's
// renderParams rather than a list of bools: the pass sequence is now five
// optional stages deep and every one of them was already being read off `p` at
// the call site.
func (r *Renderer) submitTrace(dst *wgpu.Buffer, fw, fh int, p renderParams) (wgpu.SubmissionIndex, error) {
	profiled := p.profileEnabled
	adaptiveAA := p.adaptiveAA
	softShadows := p.softShadows
	reflFilter := p.reflFilter
	reflHalf := p.reflHalf
	// The reconstruction runs only when the bounce is on and something asked
	// for it; with neither stage enabled the indirect term went inline at the
	// hit and there is nothing held out to add back.
	bounceAtrous := int(p.bounceAtrous)
	bounceTemporal := p.bounceTemporal&bounceTemporalOn != 0
	bounceFilter := p.bounceRays != 0 && (bounceAtrous > 0 || bounceTemporal)
	if adaptiveAA {
		// Empty task list, and an indirect header that dispatches nothing if
		// aa_classify finds no edges at all.
		if err := r.wb(r.aaDispatch, 0, u32Bytes([]uint32{0, 1, 1, 0})); err != nil {
			return 0, fmt.Errorf("reset aa dispatch header: %w", err)
		}
	}
	encoder, err := r.device.CreateCommandEncoder(&wgpu.CommandEncoderDescriptor{Label: "trace encoder"})
	if err != nil {
		return 0, err
	}
	defer encoder.Release()

	pass := encoder.BeginComputePass(&wgpu.ComputePassDescriptor{Label: "trace pass"})
	pass.SetPipeline(r.pipeline)
	pass.SetBindGroup(0, r.bind, nil)
	gx := uint32((fw + workgroupXY - 1) / workgroupXY)
	gy := uint32((fh + workgroupXY - 1) / workgroupXY)
	pass.DispatchWorkgroups(gx, gy, 1)
	if reflFilter {
		// Same pass as main, before everything downstream: the glossy lobe is
		// missing from hdr_pixels until refl_blur_v adds it back, and both the
		// penumbra filter and AA classification read that buffer.
		if reflHalf {
			// Hand the three skipped pixels of each 2x2 their lead's lobe
			// before anything gathers over the field.
			pass.SetPipeline(r.reflFillPipeline)
			pass.DispatchWorkgroups(gx, gy, 1)
		}
		pass.SetPipeline(r.reflBlurH)
		pass.DispatchWorkgroups(gx, gy, 1)
		pass.SetPipeline(r.reflBlurV)
		pass.DispatchWorkgroups(gx, gy, 1)
	}
	if bounceFilter {
		// Indirect reconstruction, between the reflection filter and the
		// penumbra one. The indirect term is missing from hdr_pixels until
		// bounce_resolve adds it back, and both the penumbra filter and AA
		// classification read that buffer -- so this has to finish first or
		// edges would be detected against a frame with no indirect light in it.
		//
		// Consecutive dispatches inside one compute pass see each other's
		// storage writes, which is what lets the a-trous levels ping-pong
		// through one record without a barrier between them.
		if bounceTemporal {
			pass.SetPipeline(r.bounceTemporalPipe)
			pass.DispatchWorkgroups(gx, gy, 1)
		}
		for i := 0; i < bounceAtrous; i++ {
			pass.SetPipeline(r.bounceAtrousPipes[i])
			pass.DispatchWorkgroups(gx, gy, 1)
		}
		pass.SetPipeline(r.bounceResolvePipe)
		pass.DispatchWorkgroups(gx, gy, 1)
	}
	if softShadows {
		// Same pass as main: consecutive dispatches inside a compute pass see
		// each other's storage writes. Ordered before AA classification so edge
		// detection sees the softened shadow rather than the hard one it
		// replaces.
		// Four dispatches, separable in pairs: the radius field is built (rows
		// then columns) before any fraction is blurred, because the gather needs
		// a radius that already exists everywhere and is smooth. Consecutive
		// dispatches inside one compute pass see each other's storage writes, so
		// each half reads what the previous one wrote.
		pass.SetPipeline(r.shadowRadiusH)
		pass.DispatchWorkgroups(gx, gy, 1)
		pass.SetPipeline(r.shadowRadiusV)
		pass.DispatchWorkgroups(gx, gy, 1)
		pass.SetPipeline(r.shadowPipelineH)
		pass.DispatchWorkgroups(gx, gy, 1)
		pass.SetPipeline(r.shadowPipelineV)
		pass.DispatchWorkgroups(gx, gy, 1)
	}
	if adaptiveAA {
		// Classify every pixel cheaply; the expensive supersample runs in a
		// second pass over just the pixels this appends.
		pass.SetPipeline(r.aaClassifyPipeline)
		pass.DispatchWorkgroups(gx, gy, 1)
	}
	if err := pass.End(); err != nil {
		pass.Release()
		return 0, err
	}
	pass.Release()

	if adaptiveAA {
		if err := encoder.CopyBufferToBuffer(r.aaDispatch, 0, r.aaIndirect, 0, aaDispatchBytes); err != nil {
			return 0, err
		}
		aaPass := encoder.BeginComputePass(&wgpu.ComputePassDescriptor{Label: "aa resolve pass"})
		aaPass.SetPipeline(r.aaPipeline)
		aaPass.SetBindGroup(0, r.bind, nil)
		aaPass.DispatchWorkgroupsIndirect(r.aaIndirect, 0)
		if err := aaPass.End(); err != nil {
			aaPass.Release()
			return 0, err
		}
		aaPass.Release()
	}

	size := uint64(fw * fh * 4)
	if profiled {
		if err := encoder.CopyBufferToBuffer(r.profile, 0, r.profileRead, 0, profileCounterBytes); err != nil {
			return 0, err
		}
	}
	if err := encoder.CopyBufferToBuffer(r.output, 0, dst, 0, size); err != nil {
		return 0, err
	}
	cmd, err := encoder.Finish(&wgpu.CommandBufferDescriptor{Label: "trace command buffer"})
	if err != nil {
		return 0, err
	}
	defer cmd.Release()
	return r.queue.Submit(cmd), nil
}

// mapReadInto maps b (already rendered) and copies size bytes into buf. It polls
// the whole device to service the map callback, so it must only be used once the
// relevant submission is known complete (the synchronous path).
func (r *Renderer) mapReadInto(b *wgpu.Buffer, size uint64, buf []byte) error {
	done := make(chan error, 1)
	if err := b.MapAsync(wgpu.MapMode_Read, 0, size, func(status wgpu.BufferMapAsyncStatus) {
		if status != wgpu.BufferMapAsyncStatus_Success {
			done <- fmt.Errorf("map readback: %s", status)
			return
		}
		done <- nil
	}); err != nil {
		return err
	}
	r.device.Poll(true, nil)
	select {
	case err := <-done:
		if err != nil {
			return err
		}
	case <-time.After(2 * time.Second):
		return fmt.Errorf("map readback timeout")
	}
	copy(buf, b.GetMappedRange(0, uint(size)))
	return b.Unmap()
}

// mapReadOnSub maps b and copies size bytes into buf, waiting only for the given
// submission (not the entire device queue). The pipelined path uses this to read
// back the *previous* frame without blocking on the frame it just submitted.
func (r *Renderer) mapReadOnSub(b *wgpu.Buffer, size uint64, sub wgpu.SubmissionIndex, buf []byte) error {
	done := make(chan error, 1)
	if err := b.MapAsync(wgpu.MapMode_Read, 0, size, func(status wgpu.BufferMapAsyncStatus) {
		if status != wgpu.BufferMapAsyncStatus_Success {
			done <- fmt.Errorf("map readback: %s", status)
			return
		}
		done <- nil
	}); err != nil {
		return err
	}
	wrapped := wgpu.WrappedSubmissionIndex{Queue: r.queue, SubmissionIndex: sub}
	r.device.Poll(true, &wrapped)
	select {
	case err := <-done:
		if err != nil {
			return err
		}
	case <-time.After(2 * time.Second):
		return fmt.Errorf("map readback timeout")
	}
	copy(buf, b.GetMappedRange(0, uint(size)))
	return b.Unmap()
}

// render is the synchronous path: submit one frame and block until its pixels
// are read back. Used by RenderSquare (portal captures), the profiling
// benchmark, and whenever pipelining is disabled.
func (r *Renderer) render(buf []byte, cam *camera.Camera, p renderParams, fw, fh int) error {
	frameStart := time.Now()
	if err := r.uploadFrame(cam, p, fw, fh); err != nil {
		return err
	}
	gpuStart := time.Now()
	sub, err := r.submitTrace(r.read, fw, fh, p)
	if err != nil {
		return err
	}
	wrapped := wgpu.WrappedSubmissionIndex{Queue: r.queue, SubmissionIndex: sub}
	r.device.Poll(true, &wrapped)
	r.timing.GPU = time.Since(gpuStart)
	// This is a real submit->idle measurement; remember it as the true GPU cost
	// for the pipelined frames (which never block on the GPU) to report.
	r.gpuTime = r.timing.GPU

	readStart := time.Now()
	size := uint64(fw * fh * 4)
	if err := r.mapReadInto(r.read, size, buf); err != nil {
		return err
	}
	if p.profileEnabled {
		if err := r.readProfileCounters(); err != nil {
			return err
		}
	}
	r.timing.Readback = time.Since(readStart)
	r.timing.Total = time.Since(frameStart)
	return nil
}

// renderPipelined submits the current frame without waiting on it, then hands
// back the previous frame's pixels. The GPU renders frame N while the CPU packs
// and blits, instead of the whole thread stalling on device.Poll every frame.
// The cost is one frame of latency (the first frame returns black). Only the
// full-resolution main path (r.w × r.h) uses this.
func (r *Renderer) renderPipelined(buf []byte, cam *camera.Camera, p renderParams) error {
	frameStart := time.Now()
	if err := r.uploadFrame(cam, p, r.w, r.h); err != nil {
		return err
	}
	size := uint64(r.w * r.h * 4)
	curSlot := r.pipeParity

	sub, err := r.submitTrace(r.reads[curSlot], r.w, r.h, p)
	if err != nil {
		return err
	}
	// The submit itself does not block, so the async "GPU time" would be ~0 and
	// meaningless. Report the last true GPU cost measured on a sync sample frame.
	r.timing.GPU = r.gpuTime

	readStart := time.Now()
	if r.pipePending {
		if err := r.mapReadOnSub(r.reads[r.pipeSlot], r.pipeSize, r.pipeSub, buf); err != nil {
			return err
		}
		if r.pipeProfiled {
			if err := r.readProfileCounters(); err != nil {
				return err
			}
		}
	} else if r.lastFrameReady {
		// No previous frame in flight (startup, or just after a sync sample
		// frame). Reuse the last presented pixels so nothing flashes black.
		copy(buf, r.lastFrame)
	} else {
		for i := range buf {
			buf[i] = 0
		}
	}
	r.timing.Readback = time.Since(readStart)

	r.pipePending = true
	r.pipeSlot = curSlot
	r.pipeSub = sub
	r.pipeSize = size
	r.pipeProfiled = p.profileEnabled
	r.pipeParity ^= 1
	r.timing.Total = time.Since(frameStart)
	return nil
}

// discardPending drains any in-flight pipelined frame, freeing its staging
// buffer. Used before falling back to the synchronous path (e.g. profiling).
func (r *Renderer) discardPending() {
	if !r.pipePending {
		return
	}
	tmp := make([]byte, r.pipeSize)
	_ = r.mapReadOnSub(r.reads[r.pipeSlot], r.pipeSize, r.pipeSub, tmp)
	r.pipePending = false
}

// SetPipelined enables one-frame-deep CPU/GPU pipelining for the main Render
// path. Off by default so single-shot callers (tests, preview, gpuprof) and
// portal captures keep exact synchronous, same-frame semantics.
func (r *Renderer) SetPipelined(on bool) { r.pipelined = on }

func max32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}

func min32(a, b uint32) uint32 {
	if a < b {
		return a
	}
	return b
}

// EnvGPU is a scene environment as the shader's Params block carries it: the
// sky variant, the hemispheric ambient, and the visible sun or moon disc. The
// Metal backend packs one per portal cell from the same rules.
type EnvGPU struct {
	Sky                       int
	AmbientSky, AmbientGround vec.V
	BodyEnabled               bool
	BodyDir, BodyColor        vec.V
	BodyCosRadius, BodyGlow   float32
}

// EnvGPUFor derives env's shader parameters.
func EnvGPUFor(env scene.Environment) EnvGPU {
	e := EnvGPU{Sky: env.Sky}
	e.AmbientSky, e.AmbientGround = packSceneAmbient(env)
	if env.Sun.Visible() && env.SunDir != (vec.V{}) {
		e.BodyEnabled = true
		e.BodyDir = env.SunDir.Scale(-1).Normalize()
		e.BodyColor = env.Sun.Color
		radius := env.Sun.Size * 0.5 * math.Pi / 180.0
		e.BodyCosRadius = float32(math.Cos(radius))
		e.BodyGlow = float32(env.Sun.Glow)
	}
	return e
}

func packSceneAmbient(env scene.Environment) (sky, ground vec.V) {
	flat := vec.V{X: ambientFlat, Y: ambientFlat, Z: ambientFlat}
	if !env.HasAmbient() {
		return flat, flat
	}
	sky = env.AmbientSky
	ground = env.AmbientGround
	if ground == (vec.V{}) {
		ground = vec.V{X: sky.X * 0.4, Y: sky.Y * 0.4, Z: sky.Z * 0.4}
	}
	return sky, ground
}

// texState is the little bit of texture bookkeeping the params block needs.
// It is passed in rather than read off a Renderer so the Metal backend can
// build the same params without a wgpu device.
type texState struct {
	captureW, captureH int
	captureLoaded      bool
	documentLoaded     bool
}

func paramsBytesFor(cam *camera.Camera, p renderParams, fw, fh int, tex texState) [paramsSize]byte {
	fwd, right, up := cam.Basis()
	var out [paramsSize]byte
	putU32(out[0:4], uint32(fw))
	putU32(out[4:8], uint32(fh))
	putU32(out[8:12], uint32(len(p.prims)))
	putU32(out[12:16], uint32(len(p.lights)))
	putU32(out[16:20], uint32(len(p.blockers)))
	if p.shadows {
		putU32(out[20:24], 1)
	}
	putU32(out[24:28], p.bvhNodeCount)
	putU32(out[28:32], p.blockerNodeCount)
	putU32(out[32:36], uint32(len(p.terrains)))
	putU32(out[36:40], uint32(len(p.waters)))
	putF32(out[40:44], float32(p.timeSec))
	putU32(out[44:48], p.maxBounceDepth)
	putF32(out[48:52], float32(float64(fw)/float64(fh)))
	putF32(out[52:56], float32(camera.FOVScale))
	// ambient_sky vec4 is 16-byte aligned at offset 64 in the WGSL Params struct.
	putVec4(out[64:80], p.ambientSky)
	putVec4(out[80:96], p.ambientGround)
	if p.mirror {
		putU32(out[96:100], 1)
	}
	putVec4(out[112:128], cam.Pos)
	putVec4(out[128:144], fwd)
	putVec4(out[144:160], right)
	putVec4(out[160:176], up)
	// Campfire + ambient-occlusion volume params.
	putU32(out[176:180], uint32(len(p.campfireParams)))
	if p.aoOK {
		// Bitfield, matching AO_ENABLED / AO_INDIRECT_ONLY in types.wesl.
		ao := uint32(1)
		if aoIndirectOnlyEnabled() {
			ao |= 2
		}
		putU32(out[180:184], ao)
		putU32(out[184:188], uint32(p.ao.NX))
		putU32(out[188:192], uint32(p.ao.NY))
		putU32(out[192:196], uint32(p.ao.NZ))
		putF32(out[196:200], float32(p.ao.Inv))
		putF32(out[200:204], float32(p.ao.Cell))
		putF32(out[204:208], float32(p.ao.Bias))
		putVec4(out[208:224], p.ao.Min)
	}
	putU32(out[224:228], uint32(p.sky))
	// Celestial body (sun/moon disc): enable flag + disc geometry, then the
	// direction and color vec4s (16-byte aligned at 240/256). See Params in
	// trace.wgsl for the matching layout.
	if p.bodyEnabled {
		putU32(out[228:232], 1)
	}
	putF32(out[232:236], p.bodyCosRadius)
	putF32(out[236:240], p.bodyGlow)
	putVec4(out[240:256], p.bodyDir)
	putVec4(out[256:272], p.bodyColor)
	putU32(out[272:276], p.colorQuant)
	if tex.captureLoaded {
		putU32(out[276:280], 1)
		putU32(out[280:284], uint32(tex.captureW))
		putU32(out[284:288], uint32(tex.captureH))
	}
	if tex.documentLoaded {
		putU32(out[288:292], 1)
	}
	putU32(out[292:296], uint32(len(p.instTemplates)))
	putU32(out[296:300], uint32(len(p.instPlacements)))
	putU32(out[300:304], p.instNodeBase)
	putU32(out[304:308], p.instNodeCount)
	putU32(out[308:312], p.blockerSecStart)
	putU32(out[312:316], p.blockerInstBase)
	putU32(out[316:320], p.blockerInstCount)
	if p.profileEnabled {
		putU32(out[320:324], 1)
	}
	putU32(out[324:328], uint32(len(p.planeIdx)))
	putU32(out[328:332], uint32(len(p.blockerPlaneIdx)))
	putU32(out[332:336], 0) // flame_particle_count (legacy; volumetric flames use campfire params)
	if p.adaptiveAA {
		putU32(out[336:340], 1)
	}
	if p.thinGlassGhost {
		putU32(out[340:344], 1)
	}
	if p.softShadows {
		putU32(out[344:348], 1)
	}
	if p.reflFilter {
		// bit 0 enables the filter, bit 1 halves the rate the lobe is traced at.
		// Packed into one word because 348 is the last u32 before light_grid_min's
		// vec4 alignment and there is no spare slot.
		v := uint32(1)
		if p.reflHalf {
			v |= 2
		}
		// Bits 2 and 3 leave a channel inline and jittered, so reflection and
		// refraction blur can be judged, tuned and shipped independently.
		if p.reflNoRefl {
			v |= 4
		}
		if p.reflNoRefr {
			v |= 8
		}
		putU32(out[348:352], v)
	}
	// Light cluster grid transform (vec4-aligned): world -> cell index.
	putVec4(out[352:368], p.lightGrid.Min)
	putVec4(out[368:384], p.lightGrid.InvCell)
	putU32(out[384:388], p.lightGrid.Dim[0])
	putU32(out[388:392], p.lightGrid.Dim[1])
	putU32(out[392:396], p.lightGrid.Dim[2])
	putU32(out[396:400], p.lightGrid.idxBase())
	// Base word offsets of the three tables inside the shared idx_tables buffer.
	putU32(out[400:404], idxTablesBlockerPlaneBase)
	putU32(out[404:408], idxTablesLightGridBase)
	putU32(out[408:412], p.lightGrid.wideCount())
	putU32(out[412:416], p.lightGrid.farBase())
	// Traced diffuse bounce (key 8). Past table_base's vec4, so these two need
	// no packing games -- Params grew from 416 to 432 bytes to hold them.
	putU32(out[416:420], p.bounceRays)
	putF32(out[420:424], p.bounceAmbient)
	putU32(out[424:428], p.bounceAtrous)
	putU32(out[428:432], p.bounceTemporal)
	// Previous frame's basis, for the temporal pass's reprojection.
	putVec4(out[432:448], p.prevCamPos)
	putVec4(out[448:464], p.prevFwd)
	putVec4(out[464:480], p.prevRight)
	putVec4(out[480:496], p.prevUp)
	putF32(out[496:500], p.bounceFilt[0])
	putF32(out[500:504], p.bounceFilt[1])
	putF32(out[504:508], p.bounceFilt[2])
	putF32(out[508:512], p.bounceFilt[3])
	putF32(out[512:516], p.bounceShadowRR)
	putU32(out[516:520], p.bounceFlags)
	putF32(out[520:524], p.bounceClamp)
	putF32(out[524:528], p.bounceMotion)
	putF32(out[528:532], p.bounceTile)
	putF32(out[532:536], p.bounceSpread)
	return out
}

// bounceHistory is the frame-to-frame state the indirect reconstruction needs:
// the previous camera basis to reproject against, and a counter that
// decorrelates the sampler between frames. Both backends keep one, because both
// drive the same passes off the same params block.
type bounceHistory struct {
	camPos, fwd, right, up vec.V
	basisOK                bool
	wasOn                  bool
	frame                  uint32
}

// apply hands the frame the previous basis and decides whether the history
// buffer may be trusted at all.
//
// The buffer is never cleared -- it holds whatever the last frame that ran the
// filter left in it. Reprojecting across a gap (the toggle off and back, a
// scene swap, the first frame after a resize) would blend this frame against an
// estimate of something else, so any gap starts clean instead.
func (b *bounceHistory) apply(cam *camera.Camera, p *renderParams) {
	fwd, right, up := cam.Basis()
	on := p.bounceRays != 0 && p.bounceTemporal&bounceTemporalOn != 0
	if on {
		p.prevCamPos, p.prevFwd = b.camPos, b.fwd
		p.prevRight, p.prevUp = b.right, b.up
		if b.basisOK {
			// Translation plus a rotation term in the same units: a radian of
			// yaw sweeps about as much of the frame as one focal length of
			// travel, which is what fov_scale is.
			turn := math.Acos(math.Min(1, math.Max(-1, fwd.Dot(b.fwd))))
			p.bounceMotion = float32(cam.Pos.Sub(b.camPos).Len() + turn/camera.FOVScale)
		}
		if !b.basisOK || !b.wasOn {
			p.bounceTemporal |= bounceTemporalReset
		}
		b.frame++
		p.bounceTemporal |= b.frame << bounceFrameShift
	}
	b.camPos, b.fwd, b.right, b.up = cam.Pos, fwd, right, up
	b.basisOK = true
	b.wasOn = on
}

func (r *Renderer) paramsBytes(cam *camera.Camera, p renderParams, fw, fh int) [paramsSize]byte {
	return paramsBytesFor(cam, p, fw, fh, texState{
		captureW: r.captureW, captureH: r.captureH,
		captureLoaded: r.captureLoaded, documentLoaded: r.documentLoaded,
	})
}

func (r *Renderer) readProfileCounters() error {
	done := make(chan error, 1)
	if err := r.profileRead.MapAsync(wgpu.MapMode_Read, 0, profileCounterBytes, func(status wgpu.BufferMapAsyncStatus) {
		if status != wgpu.BufferMapAsyncStatus_Success {
			done <- fmt.Errorf("map profile readback: %s", status)
			return
		}
		done <- nil
	}); err != nil {
		return err
	}
	r.device.Poll(true, nil)
	select {
	case err := <-done:
		if err != nil {
			return err
		}
	case <-time.After(2 * time.Second):
		return fmt.Errorf("map profile readback timeout")
	}
	raw := r.profileRead.GetMappedRange(0, profileCounterBytes)
	r.profileCounters = decodeProfileCounters(raw)
	if err := r.profileRead.Unmap(); err != nil {
		return err
	}
	if !r.profiling {
		r.absorbWorkloadSample(r.profileCounters)
	}
	return nil
}

func putU32(dst []byte, v uint32) { binary.LittleEndian.PutUint32(dst, v) }

func putF32(dst []byte, v float32) { binary.LittleEndian.PutUint32(dst, math.Float32bits(v)) }

func putVec4(dst []byte, v vec.V) {
	putF32(dst[0:4], float32(v.X))
	putF32(dst[4:8], float32(v.Y))
	putF32(dst[8:12], float32(v.Z))
	putF32(dst[12:16], 0)
}

// Release frees WebGPU resources. The app currently lives for process lifetime,
// but tests and later backend switching can call this explicitly.
func (r *Renderer) Release() {
	if r == nil {
		return
	}
	if r.bind != nil {
		r.bind.Release()
	}
	if r.pipeline != nil {
		r.pipeline.Release()
	}
	if r.bounceTemporalPipe != nil {
		r.bounceTemporalPipe.Release()
	}
	for i := range r.bounceAtrousPipes {
		if r.bounceAtrousPipes[i] != nil {
			r.bounceAtrousPipes[i].Release()
		}
	}
	if r.bounceResolvePipe != nil {
		r.bounceResolvePipe.Release()
	}
	if r.aaPipeline != nil {
		r.aaPipeline.Release()
	}
	if r.shadowRadiusH != nil {
		r.shadowRadiusH.Release()
	}
	if r.shadowRadiusV != nil {
		r.shadowRadiusV.Release()
	}
	if r.shadowPipelineH != nil {
		r.shadowPipelineH.Release()
	}
	if r.shadowPipelineV != nil {
		r.shadowPipelineV.Release()
	}
	if r.pipeLayout != nil {
		r.pipeLayout.Release()
	}
	if r.profileRead != nil {
		r.profileRead.Release()
	}
	if r.profile != nil {
		r.profile.Release()
	}
	if r.read != nil {
		r.read.Release()
	}
	for i := range r.reads {
		if r.reads[i] != nil {
			r.reads[i].Release()
		}
	}
	if r.idxTables != nil {
		r.idxTables.Release()
	}
	if r.output != nil {
		r.output.Release()
	}
	if r.hdrPixels != nil {
		r.hdrPixels.Release()
	}
	if r.aaList != nil {
		r.aaList.Release()
		r.aaList = nil
	}
	if r.aaDispatch != nil {
		r.aaDispatch.Release()
		r.aaDispatch = nil
	}
	if r.aaIndirect != nil {
		r.aaIndirect.Release()
		r.aaIndirect = nil
	}
	if r.shadowAux != nil {
		r.shadowAux.Release()
		r.shadowAux = nil
	}
	if r.aaHits != nil {
		r.aaHits.Release()
	}
	if r.holes != nil {
		r.holes.Release()
	}
	if r.instTmpl != nil {
		r.instTmpl.Release()
	}
	if r.instRecs != nil {
		r.instRecs.Release()
	}
	if r.captures != nil {
		r.captures.Release()
	}
	if r.documents != nil {
		r.documents.Release()
	}
	if r.boxFaces != nil {
		r.boxFaces.Release()
	}
	if r.campfires != nil {
		r.campfires.Release()
	}
	if r.aoVolume != nil {
		r.aoVolume.Release()
	}
	if r.perm != nil {
		r.perm.Release()
	}
	if r.waters != nil {
		r.waters.Release()
	}
	if r.samples != nil {
		r.samples.Release()
	}
	if r.terrFeat != nil {
		r.terrFeat.Release()
	}
	if r.terrPads != nil {
		r.terrPads.Release()
	}
	if r.terrZones != nil {
		r.terrZones.Release()
	}
	if r.terrZVerts != nil {
		r.terrZVerts.Release()
	}
	if r.terrMips != nil {
		r.terrMips.Release()
	}
	if r.terrains != nil {
		r.terrains.Release()
	}
	if r.bvhNodes != nil {
		r.bvhNodes.Release()
	}
	if r.lights != nil {
		r.lights.Release()
	}
	if r.blockers != nil {
		r.blockers.Release()
	}
	if r.prims != nil {
		r.prims.Release()
	}
	if r.params != nil {
		r.params.Release()
	}
	if r.queue != nil {
		r.queue.Release()
	}
	if r.device != nil {
		r.device.Release()
	}
	if r.adapter != nil {
		r.adapter.Release()
	}
	if r.instance != nil {
		r.instance.Release()
	}
}
