package scenepack

// Packer turns a scene and a camera into the exact bytes each buffer binding
// expects, with no GPU device involved; internal/metal uploads them.

import (
	"raytracer/internal/camera"
	"raytracer/internal/gpuscene"
	"raytracer/internal/render"
	"raytracer/internal/texture"
)

// Packer holds the scene cache between frames, so a static scene is packed once
// and a moving one re-packs only what moved.
type Packer struct {
	cache  sceneCache
	maxDim int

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
// the acceleration-structure inputs and the dirty flags that tell the renderer
// whether it must rebuild its structures or may refit them.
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
	// optional tracer paths it uses, for the renderer to specialize on.
	Features Features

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

	// Writes replaces the whole-array prims/blockers bindings on a transform-only frame: just the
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

// NewPacker returns a packer sized for a maxDim x maxDim working set.
func NewPacker(maxDim int) *Packer { return &Packer{maxDim: maxDim} }

// BindingSizes is the allocation each binding needs. The renderer must allocate at least this much even where the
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
// moving scene into a slideshow. So:
//
//	params      every frame, it holds the camera
//	static set  only when the scene itself changed
//	prims/BVH   when transforms moved, which is what an NPC pose update does
//	lights      when the light set changed
//
// The renderer keeps whatever a frame does not mention. Scratch bindings -- output,
// shadow aux, hdr pixels, AA fingerprints and the task list -- never carry
// bytes; the renderer allocates them zeroed and the shader fills them.
func (p *Packer) Pack(cam *camera.Camera, v *render.View, w, h int) *Frame {
	rp := packParams(&p.cache, v)
	// Without this the bounce filter reprojects against a zero basis and
	// reseeds the sampler identically every frame, and averages nothing.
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

	f.Prims, f.Blockers = rp.prims, rp.blockers
	f.DynPrims, f.DynBlockers = c.dynPrims, c.dynBlockers
	// Geometry that moves.
	switch {
	case full:
		set(2, primBytes(rp.prims))
		set(4, primBytes(rp.blockers))
		set(5, nodeBytes(rp.bvhNodes))
	case rp.uploadPartial:
		f.MovedPrims, f.MovedBlockers = rp.partialPrimSpans, rp.partialBlockerSpans
		// Only the moved primitives: a moving body costs in proportion to its
		// own size, not the scene's. No nodes, which the shaders never read.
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
	// only when it is sent, and no longer than it has to be.
	if full || rp.uploadLightGrid {
		grid := rp.lightGrid.flat()
		idx := make([]byte, (idxTablesLightGridBase+min(len(grid), lightGridBufWords))*4)
		copyAt := func(wordBase int, src []byte) {
			if o := wordBase * 4; o+len(src) <= len(idx) {
				copy(idx[o:], src)
			}
		}
		copyAt(0, u32Bytes(rp.planeIdx))
		copyAt(idxTablesBlockerPlaneBase, u32Bytes(rp.blockerPlaneIdx))
		copyAt(idxTablesLightGridBase, u32Bytes(grid[:min(len(grid), lightGridBufWords)]))
		f.Bindings[17] = idx
	}

	return f
}

// syncTextures refreshes the capture and document textures when their version
// moved: the bytes land in the frame like any other binding.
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

// blockerTreeRoot is the root node of the blocker tree.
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
