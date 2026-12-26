package webgpu

// One packing path, two backends.
//
// The Metal backend runs the same megakernel over the same scene, and the one
// thing that must never drift between the two is what the buffers contain. So
// it does not pack anything itself: Packer produces the exact bytes each
// binding expects, with no GPU device involved, and each backend uploads them
// its own way -- wgpu through queue writes, Metal into MTLBuffers.
//
// This is the in-memory form of what RT_DUMP_BUFFERS writes to disk (see
// bufdump.go). The dump stays useful as a parity harness; this is what a live
// renderer uses.

import (
	"fmt"
	"regexp"

	"raytracer/internal/camera"
	"raytracer/internal/gpuscene"
	"raytracer/internal/render"
	"raytracer/internal/texture"
	"raytracer/internal/webgpu/shaders"
)

// Packer holds the scene cache between frames, so a static scene is packed once
// and a moving one re-packs only what moved.
type Packer struct {
	cache  sceneCache
	maxDim int
	metal  bool // SetMetalTracing

	bounceHist bounceHistory

	packed             bool
	captureW, captureH int
	captureVer         uint64
	captureLoaded      bool
	captureDirty       bool
	capturePixels      []uint32
	documentVer        uint64
	documentLoaded     bool
	documentDirty      bool
	documentPixels     []uint32
}

// Frame is one frame's worth of packed scene: the bytes for every binding, plus
// the acceleration-structure inputs and the dirty flags that tell a Metal
// backend whether it must rebuild its structures or may refit them.
type Frame struct {
	Bindings map[uint32][]byte
	Sizes    map[uint32]uint64

	Width, Height int
	AdaptiveAA    bool
	SoftShadows   bool
	ReflFilter    bool
	ReflHalf      bool
	// BounceFilter is on when the indirect term is held out of the pixel for
	// the reconstruction passes. BounceTemporal and BounceAtrous say which of
	// them run; with BounceFilter false the term went inline at the hit and
	// none of them may run, or the frame loses its indirect light entirely.
	BounceFilter   bool
	BounceTemporal bool
	BounceAtrous   int

	// Features is what featuresFor reports for this frame's scene: which
	// optional tracer paths it uses, for backends that specialize on them.
	Features shaders.Features

	// Acceleration structure inputs, in the packed BVH's own terms.
	Nodes               []GPUBVHNode
	Templates           []GPUTemplateRecord
	Instances           []GPUInstanceRecord
	BlockerSectionStart uint32

	// StaticChanged means the geometry itself moved and structures must be
	// rebuilt. TransformsChanged alone means only placements or primitive
	// spans moved, which a refit covers.
	StaticChanged     bool
	TransformsChanged bool

	// Set only in Metal tracing mode (SetMetalTracing). Writes replaces the
	// whole-array prims/blockers bindings on a transform-only frame: just the
	// moved primitives, at their offsets. Prims, Blockers, DynPrims and
	// DynBlockers let the renderer bound the dynamic bodies' primitives for
	// their own acceleration structure (AccelDynamicLeaves).
	Writes                []BindingWrite
	Prims, Blockers       []GPUPrimitive
	DynPrims, DynBlockers []uint32
	// MovedPrims and MovedBlockers are the [start, end) spans of prims and
	// blockers whose packed bytes changed this frame, on a transform-only
	// frame; every other dynamic primitive kept last frame's bounds.
	MovedPrims, MovedBlockers [][2]int
}

// BindingWrite is a partial buffer update: Data at byte Offset of Binding.
type BindingWrite struct {
	Binding uint32
	Offset  int
	Data    []byte
}

// SetMetalTracing is for a renderer that traces Apple's acceleration
// structures rather than the packed BVH: a transform update then skips the CPU
// refit of the whole tree, uploads only the moved primitives, and the frame
// carries what the renderer needs to keep dynamic bodies in their own small
// structure. A moving body then costs in proportion to its own size, not the
// scene's.
func (p *Packer) SetMetalTracing(on bool) {
	p.metal = on
	p.cache.metal = on
}

// NewPacker returns a packer sized for a maxDim x maxDim working set, matching
// what the wgpu backend allocates.
func NewPacker(maxDim int) *Packer { return &Packer{maxDim: maxDim} }

// BindingSizes is the allocation each binding needs, mirroring the bind group
// in device.go. A backend must allocate at least this much even where the
// frame's bytes are shorter, because the shader indexes the whole range.
func BindingSizes(maxDim int) map[uint32]uint64 {
	md := uint64(maxDim)
	return map[uint32]uint64{
		0:  paramsSize,
		1:  md * md * 4,
		2:  maxPrims * primStride,
		3:  maxLights * lightStride,
		4:  maxPrims * primStride,
		5:  maxBVHNodes * 4 * nodeStride,
		6:  maxTerrains * terrainStride,
		7:  maxTerrainVals * 16,
		8:  maxWaters * waterStride,
		9:  permCount * 4,
		10: uint64(gpuscene.AOVolumeFloats) * 4,
		11: maxCampfires * campfireStride,
		12: maxHoles * holeStride,
		13: uint64(maxCapturePixels(maxDim) * 4),
		14: maxInstTemplates * instTemplateStride,
		15: maxInstances * instanceStride,
		16: profileCounterBytes,
		17: idxTablesWords * 4,
		18: md * md * shadowAuxStride,
		19: uint64(texture.DocumentCount * texture.DocumentTexW * texture.DocumentTexH * 4),
		20: maxPrims * boxFacesPerPrim * 4,
		21: maxTerrainFeatures * terrainFeatureStride,
		22: maxTerrainPads * terrainPadStride,
		23: maxTerrainMipVals * 8,
		24: md * md * hdrPixStride,
		25: md * md * aaHitStride,
		26: maxTerrainZones * terrainZoneStride,
		27: maxTerrainZoneVerts * terrainZoneVertStride,
		28: md * md * 4,
		29: aaDispatchBytes,
	}
}

// Pack produces the bindings that changed this frame, not all of them.
//
// This matters more than it looks. The AO volume alone is 24 MB, and the scene
// buffers together are far larger than a frame's worth of work; serializing and
// re-uploading them every frame costs hundreds of milliseconds and turns a
// moving scene into a slideshow. uploadFrame has always been incremental --
// static buffers only when the cache was rebuilt -- and this mirrors it:
//
//	params      every frame, it holds the camera
//	static set  only when the scene itself changed
//	prims/BVH   when transforms moved, which is what an NPC pose update does
//	lights      when the light set changed
//
// A backend keeps whatever a frame does not mention. Scratch bindings -- output,
// shadow aux, hdr pixels, AA fingerprints and the task list -- never carry
// bytes; the backend allocates them zeroed and the shader fills them.
func (p *Packer) Pack(cam *camera.Camera, v *render.View, w, h int) *Frame {
	rp := packParams(&p.cache, v)
	// Same bookkeeping the wgpu path does in uploadFrame. Without it the Metal
	// backend reprojects against a zero basis and reseeds the sampler
	// identically every frame, so the filter runs and averages nothing.
	p.bounceHist.apply(cam, &rp)
	p.syncTextures()

	c := &p.cache
	f := &Frame{
		Bindings:            map[uint32][]byte{},
		Sizes:               BindingSizes(p.maxDim),
		Width:               w,
		Height:              h,
		AdaptiveAA:          rp.adaptiveAA,
		SoftShadows:         rp.softShadows,
		ReflFilter:          rp.reflFilter,
		ReflHalf:            rp.reflHalf,
		BounceFilter:        rp.bounceRays != 0 && (rp.bounceAtrous > 0 || rp.bounceTemporal&bounceTemporalOn != 0),
		BounceTemporal:      rp.bounceTemporal&bounceTemporalOn != 0,
		BounceAtrous:        int(rp.bounceAtrous),
		Nodes:               c.bvhNodes,
		Templates:           c.instTemplates,
		Instances:           c.instPlacements,
		BlockerSectionStart: blockerTreeRoot(c),
		StaticChanged:       rp.uploadStatic,
		TransformsChanged:   rp.uploadPartial,
		Features:            featuresFor(&rp),
	}

	pb := paramsBytesFor(cam, rp, w, h, p.texState())
	f.Bindings[0] = append([]byte(nil), pb[:]...)

	set := func(i uint32, b []byte) {
		if len(b) > 0 {
			f.Bindings[i] = b
		}
	}
	full := rp.uploadStatic || !p.packed
	p.packed = true

	if p.metal {
		f.Prims, f.Blockers = rp.prims, rp.blockers
		f.DynPrims, f.DynBlockers = c.dynPrims, c.dynBlockers
	}
	// Geometry that moves. On a transform-only frame these are the whole cost,
	// and they are small: prims and the BVH together are a few hundred KB.
	switch {
	case full || (rp.uploadPartial && !p.metal):
		set(2, primBytes(rp.prims))
		set(4, primBytes(rp.blockers))
		set(5, nodeBytes(rp.bvhNodes))
	case rp.uploadPartial:
		f.MovedPrims, f.MovedBlockers = rp.partialPrimSpans, rp.partialBlockerSpans
		// Metal tracing: only the moved primitives, and no nodes, which the
		// Metal shaders never read.
		for _, sp := range rp.partialPrimSpans {
			f.Writes = append(f.Writes, BindingWrite{2, sp[0] * primStride, primBytes(rp.prims[sp[0]:sp[1]])})
		}
		for _, sp := range rp.partialBlockerSpans {
			f.Writes = append(f.Writes, BindingWrite{4, sp[0] * primStride, primBytes(rp.blockers[sp[0]:sp[1]])})
		}
	}
	if full || rp.uploadLights {
		set(3, lightBytes(rp.lights))
	}
	if full || rp.uploadCampfires {
		set(11, campfireBytes(rp.campfireParams))
	}
	if full {
		set(6, terrainBytes(rp.terrains))
		set(7, floatBytes(rp.samples))
		set(8, waterBytes(rp.waters))
		set(9, u32Bytes(PackPerm()))
		if rp.aoOK {
			set(10, floatBytes(rp.ao.Data))
		}
		set(12, holeBytes(rp.holes))
		set(14, instTemplateBytes(rp.instTemplates))
		if n := rp.instPlacements; len(n) > 0 {
			if len(n) > maxInstances {
				n = n[:maxInstances]
			}
			set(15, instanceBytes(n))
		}
		set(20, u32Bytes(rp.boxFaceTex))
		set(21, terrainFeatureBytes(rp.terrainFeatures))
		set(22, terrainPadBytes(rp.terrainPads))
		set(23, floatBytes(rp.terrainMips))
		set(26, terrainZoneBytes(rp.terrainZones))
		set(27, terrainZoneVertBytes(rp.terrainZoneVerts))
	}
	// Textures carry their own version counters and re-send only on a change.
	if p.captureDirty {
		set(13, u32Bytes(p.capturePixels))
		p.captureDirty = false
	}
	if p.documentDirty {
		set(19, u32Bytes(p.documentPixels))
		p.documentDirty = false
	}

	// Binding 17 is three tables in one buffer, at fixed word offsets. Built
	// only when it is sent: it is over a megabyte.
	if full || rp.uploadLights {
		idx := make([]byte, idxTablesWords*4)
		copyAt := func(wordBase int, src []byte) {
			if o := wordBase * 4; o+len(src) <= len(idx) {
				copy(idx[o:], src)
			}
		}
		copyAt(0, u32Bytes(rp.planeIdx))
		copyAt(idxTablesBlockerPlaneBase, u32Bytes(rp.blockerPlaneIdx))
		copyAt(idxTablesLightGridBase, u32Bytes(rp.lightGrid.flat()))
		f.Bindings[17] = idx
	}

	return f
}

// syncTextures mirrors the capture/document refresh buildRenderParams does,
// minus the upload: the bytes land in the frame like any other binding.
func (p *Packer) syncTextures() {
	if ver := texture.CaptureGPUVersion(); ver != p.captureVer || !p.captureLoaded {
		p.captureLoaded = false
		p.capturePixels = nil
		if w, h, px, ok := texture.PackCapturesGPU(); ok && len(px) <= maxCapturePixels(p.maxDim) {
			p.captureW, p.captureH, p.capturePixels = w, h, px
			p.captureLoaded = true
		} else {
			p.captureW, p.captureH = 0, 0
		}
		p.captureDirty = true
		p.captureVer = ver
	}
	if ver := texture.DocumentGPUVersion(); ver != p.documentVer || !p.documentLoaded {
		if px, ok := texture.PackDocumentsGPU(); ok {
			p.documentPixels = px
			p.documentLoaded = true
			p.documentDirty = true
		}
		p.documentVer = ver
	}
}

func (p *Packer) texState() texState {
	return texState{
		captureW: p.captureW, captureH: p.captureH,
		captureLoaded: p.captureLoaded, documentLoaded: p.documentLoaded,
	}
}

// reBinding matches the megakernel's resource declarations. naga names each
// Metal kernel argument after the WGSL global it came from, and it numbers
// those arguments in signature order rather than by binding, so this map is the
// only link from a generated MSL argument back to a @group(0) @binding(n).
var reBinding = regexp.MustCompile(`@group\(0\)\s+@binding\((\d+)\)\s+var(?:<[^>]*>)?\s+(\w+)\s*:`)

// BindingNames maps each resource's WGSL name to its binding number, read from
// the linked shader itself so it cannot fall out of step with it.
func BindingNames() map[string]uint32 {
	out := map[string]uint32{}
	for _, m := range reBinding.FindAllStringSubmatch(shaders.LinkedWGSL(), -1) {
		var n uint32
		if _, err := fmt.Sscanf(m[1], "%d", &n); err == nil {
			out[m[2]] = n
		}
	}
	return out
}

// blockerTreeRoot mirrors blocker_bvh_any_hit's
//
//	blocker_off = select(bvh_node_count, blocker_section_start, inst_count > 0)
//
// A scene without instancing appends its blocker tree straight after the main
// one and has no separate section start. Using blockerSecStart unconditionally
// points at node zero, which is the main tree's root, so the blocker structure
// silently fills with view geometry.
func blockerTreeRoot(c *sceneCache) uint32 {
	if len(c.instPlacements) > 0 {
		return c.blockerSecStart
	}
	return c.bvhNodeCount
}
