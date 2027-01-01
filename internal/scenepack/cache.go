package scenepack

import (
	"slices"

	"raytracer/internal/render"
	"raytracer/internal/scene"
)

// sceneCache memoizes the scene-derived GPU buffers (everything that depends
// only on geometry/materials, not on the camera or animation clock) so a static
// scene is packed and uploaded once instead of every frame. The big wins are
// the primitive/BVH builds and the terrain heightfield, which can be megabytes.
//
// Invalidation is keyed on (scene pointer, scene.Generation()) for full rebuilds
// and scene.TransformGeneration() for pose-only updates. Touch() bumps both;
// TouchTransforms() bumps only TransformGeneration so dynamic NPC poses can
// partially re-upload + refit the BVH without re-packing static geometry.
type sceneCache struct {
	// holeStart is updateDynamicTransforms' scratch: each box's first hole.
	holeStart []uint32

	scene    *scene.Scene
	gen      uint64
	xformGen uint64
	valid    bool

	layout              primLayout
	partialPrimSpans    [][2]int // coalesced GPU prim index spans dirtied last partial update
	partialBlockerSpans [][2]int
	lightsDirty         bool
	gridDirty           bool // lightGrid changed since its last upload
	campfiresDirty      bool

	// dyn lists the primitives updateDynamicTransforms repacks: the dynamic
	// bodies' and those the objects' states switch. dynPrims / dynBlockers are
	// their prims[] and blockers[] indices, whose leaves the Metal backend
	// re-bounds in place. Recomputed on every rebuild.
	dyn         []dynPrim
	dynPrims    []uint32
	dynBlockers []uint32

	prims    []GPUPrimitive
	blockers []GPUPrimitive
	// planeIdx / blockerPlaneIdx list the indices of infinite planes within
	// prims / blockers. Planes are excluded from the BVH, so the shader walks
	// these lists rather than scanning the whole primitive buffer each ray.
	planeIdx         []uint32
	blockerPlaneIdx  []uint32
	bvhNodes         []GPUBVHNode
	bvhNodeCount     uint32
	blockerNodeCount uint32
	lights           []GPULight
	lightGrid        lightGrid
	gridBasis        []GPULight // the lights lightGrid was built from
	gridCulled       int        // pairs occlusion culling dropped from lightGrid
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
	aoVersion        uint64

	// TLAS/BLAS instancing (optional).
	instTemplates    []GPUTemplateRecord
	instPlacements   []GPUInstanceRecord
	instNodeBase     uint32
	instNodeCount    uint32
	blockerSecStart  uint32
	blockerInstBase  uint32
	blockerInstCount uint32
}

// fresh reports whether the cache already holds the static buffers for this
// view's scene at its current geometry generation.
func (c *sceneCache) fresh(v *render.View) bool {
	return c.valid && c.scene == v.Scene && c.gen == v.Scene.Generation()
}

// transformsFresh reports whether transform-only GPU data matches the scene.
func (c *sceneCache) transformsFresh(v *render.View) bool {
	return c.valid && c.scene == v.Scene && c.xformGen == v.Scene.TransformGeneration()
}

// rebuild re-packs every static buffer from the scene and records the cache key.
// It is the only place the expensive PackPrimitives/PackBVH/PackTerrains work
// runs; callers gate it behind fresh. The AO volume is baked by the caller (on
// the CPU, via internal/probe) and arrives in the view; here it is only packed
// for upload.
func (c *sceneCache) rebuild(v *render.View) {
	c.clearInstancing()
	if v.Scene != nil && v.Scene.HasInstancing() {
		if prims, blockers, nodes, bvhN, blkN, isp, dynGPU, ok := packInstancedScene(v.Scene); ok {
			c.prims = prims
			c.blockers = blockers
			c.bvhNodes = nodes
			c.bvhNodeCount = bvhN
			c.blockerNodeCount = blkN
			c.instTemplates = isp.templates
			c.instPlacements = isp.instances
			c.instNodeBase = isp.instNodeBase
			c.instNodeCount = isp.instNodeCount
			c.blockerSecStart = isp.blockerSectionStart
			c.blockerInstBase = isp.blockerInstBase
			c.blockerInstCount = isp.blockerInstCount
			c.layout = computePrimLayout(v.Scene)
			c.layout.gpu = dynGPU
			goto afterPack
		} else {
			c.rebuildFlat(v.Scene)
		}
	} else {
		c.rebuildFlat(v.Scene)
	}

afterPack:

	c.setLights(v.Scene)
	c.logLightGrid()
	c.terrains, c.samples, c.terrainFeatures, c.terrainPads, c.terrainMips, c.terrainZones, c.terrainZoneVerts = PackTerrains(v.Scene)
	c.waters = PackWaters(v.Scene)
	c.campfireParams = PackCampfireParams(v.Scene)
	c.holes = PackHoles(v.Scene)
	c.boxFaceTex = PackSceneFaceTextures(v.Scene, c.prims)
	c.ao, c.aoOK = PackAOVolume(v)
	c.aoVersion = v.AOVersion

	c.planeIdx = planeIndices(c.prims)
	c.blockerPlaneIdx = planeIndices(c.blockers)

	c.scene = v.Scene
	c.gen = v.Scene.Generation()
	c.xformGen = v.Scene.TransformGeneration()
	c.dyn = dynamicPrims(&c.layout)
	c.dynPrims, c.dynBlockers = nil, nil
	for _, d := range c.dyn {
		c.dynPrims = append(c.dynPrims, uint32(d.gpu))
		if d.blocker >= 0 {
			c.dynBlockers = append(c.dynBlockers, uint32(d.blocker))
		}
	}
	c.partialPrimSpans = nil
	c.partialBlockerSpans = nil
	c.lightsDirty = false
	c.gridDirty = false
	c.campfiresDirty = false
	c.valid = true
}

// updateDynamicTransforms re-packs the primitives in c.dyn and records the
// spans that changed for a partial GPU upload. Called when only xformGen
// changed.
func (c *sceneCache) updateDynamicTransforms(s *scene.Scene) {
	if s == nil || !c.valid {
		return
	}
	var dirtyPrim []int
	var dirtyBlocker []int
	// Every dynamic box needs the index of its first hole, which is a sum
	// over the boxes before it: taken once here, not once per box.
	c.holeStart = boxHolePrefix(c.holeStart, s)
	// Every one is repacked -- a transform is not the only thing a
	// TouchTransforms frame may change -- but only those whose packed bytes
	// differ are dirty. A swinging cupboard door must not re-upload and
	// re-bound every resting chair in the building.
	for i := range c.dyn {
		d := &c.dyn[i]
		if d.gpu >= len(c.prims) {
			continue
		}
		p, blocker := d.pack(s, c.holeStart)
		if c.prims[d.gpu] != p {
			c.prims[d.gpu] = p
			dirtyPrim = append(dirtyPrim, d.gpu)
		}
		if d.blocker >= 0 && d.blocker < len(c.blockers) && c.blockers[d.blocker] != blocker {
			c.blockers[d.blocker] = blocker
			dirtyBlocker = append(dirtyBlocker, d.blocker)
		}
	}
	if len(dirtyPrim) == 0 && len(dirtyBlocker) == 0 {
		c.refreshDynamicLights(s)
		c.xformGen = s.TransformGeneration()
		c.partialPrimSpans = nil
		c.partialBlockerSpans = nil
		return
	}
	// No refit here: nothing on the GPU reads the packed tree, and the renderer
	// bounds the moved primitives itself.
	c.partialPrimSpans = coalesceIndices(dirtyPrim)
	c.partialBlockerSpans = coalesceIndices(dirtyBlocker)
	c.refreshDynamicLights(s)
	c.xformGen = s.TransformGeneration()
}

// refreshDynamicLights repacks lights and campfires when the scene has dynamic
// ones, flagging an upload only for what actually changed. Any transform edit
// lands here, so a swinging door must not cost a light re-upload.
func (c *sceneCache) refreshDynamicLights(s *scene.Scene) {
	if sceneHasDynamicLights(s) {
		c.refreshLights(s)
	}
	if sceneHasDynamicCampfires(s) {
		if params := PackCampfireParams(s); !slices.Equal(params, c.campfireParams) {
			c.campfireParams = params
			c.campfiresDirty = true
		}
	}
}

func sceneHasDynamicCampfires(s *scene.Scene) bool {
	if s == nil {
		return false
	}
	for _, db := range s.DynamicBodies {
		if db.Campfires[1] > db.Campfires[0] {
			return true
		}
	}
	return false
}

func sceneHasDynamicLights(s *scene.Scene) bool {
	if s == nil {
		return false
	}
	for _, db := range s.DynamicBodies {
		if db.Lights[1] > db.Lights[0] {
			return true
		}
	}
	return false
}

func (c *sceneCache) rebuildFlat(s *scene.Scene) {
	if s != nil && (len(s.DynamicBodies) > 0 || !s.SwitchedPrims().Empty()) {
		c.prims = packPrimitivesWithoutDynamic(s)
		c.blockers = packBlockersWithoutDynamic(s)
		var blkMap gpuIndexMap
		var primMap gpuIndexMap
		c.prims, primMap = appendDynamicBodyPrimitives(s, c.prims)
		c.blockers, blkMap = appendDynamicBodyBlockers(s, c.blockers)
		primMap.primToBlocker = linkPrimToBlocker(primMap, blkMap)
		c.layout = computePrimLayout(s)
		c.layout.gpu = primMap
	} else {
		c.prims = PackPrimitives(s)
		c.blockers = PackBlockers(s)
		c.layout = computePrimLayout(s)
	}
	bvhNodes := PackBVH(c.prims)
	blkNodes := PackBVH(c.blockers)
	c.bvhNodes = append(append([]GPUBVHNode(nil), bvhNodes...), blkNodes...)
	c.bvhNodeCount = uint32(len(bvhNodes))
	c.blockerNodeCount = uint32(len(blkNodes))
	c.blockerSecStart = c.bvhNodeCount
}

// planeIndices returns the indices of every infinite plane in prims, in
// ascending order — matching the order the shader's old full-buffer scan hit
// them, so switching to the index list is output-identical.
func planeIndices(prims []GPUPrimitive) []uint32 {
	var out []uint32
	for i := range prims {
		if prims[i].Meta[0] == primPlane {
			out = append(out, uint32(i))
		}
	}
	return out
}

func (c *sceneCache) clearInstancing() {
	c.instTemplates = nil
	c.instPlacements = nil
	c.instNodeBase = 0
	c.instNodeCount = 0
	c.blockerSecStart = 0
	c.blockerInstBase = 0
	c.blockerInstCount = 0
}

func (c *sceneCache) hasInstancing() bool {
	return len(c.instPlacements) > 0
}
