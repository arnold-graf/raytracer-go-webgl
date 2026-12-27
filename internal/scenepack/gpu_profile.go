package scenepack

import (
	"encoding/binary"
)

// GPU profile counter indices — keep in sync with msl/profile.h PROF_* constants.
const (
	profPixels = iota
	profPathSegs
	profHitPrim
	profHitInst
	profHitTerrain
	profHitWater
	profSky
	profShadowRays
	profShadowBlock
	profTerrainSteps
	profMirrorBounces
	profGlassBounces
	profDiffuseRefl
	profPriHitPrim
	profPriHitInst
	profPriHitTerrain
	profPriHitWater
	profPriSky
	profBVHSteps
	profPrimTests
	profMaxSegs
	profAATasks
	profAAGeom
	profAAShade
	profBounceRays
	profBounceNoHist
	profBounceReuse
	// Metal only (msl/profile_decl.h): shadow rays by source, then how the
	// primary hit's lights fared against shadow reuse.
	profShrPrimary
	profShrAA
	profShrSegment
	profShrSpecular
	profShrBounce
	profShrCampfire
	profShrSegFirst
	profSvReused
	profSvRefresh
	profSvNoHist
	profSvDyn
	profSvEdge
	profSvNoSlot
	profSv2Reused
	profCounterCount
)

const profileCounterBytes = profCounterCount * 4

// For backends that upload the packer's bytes themselves (internal/metal): the
// counters' binding and size, and the params byte that switches them on
// (paramsBytesFor's profile_enabled).
const (
	ProfileBinding       = 16
	ProfileCounterBytes  = profileCounterBytes
	ProfileEnabledOffset = 320
)

// DecodeProfileCounters reads the counters binding's bytes.
func DecodeProfileCounters(raw []byte) GPUProfileCounters { return decodeProfileCounters(raw) }

// GPUProfileCounters holds atomic counter readback from the trace shader.
// Counts accumulate over one profiled frame (all pixels × path segments).
type GPUProfileCounters struct {
	Pixels        uint32
	PathSegs      uint32
	HitPrim       uint32
	HitInst       uint32
	HitTerrain    uint32
	HitWater      uint32
	Sky           uint32
	ShadowRays    uint32
	ShadowBlock   uint32
	TerrainSteps  uint32
	MirrorBounces uint32
	GlassBounces  uint32
	DiffuseRefl   uint32
	PriHitPrim    uint32
	PriHitInst    uint32
	PriHitTerrain uint32
	PriHitWater   uint32
	PriSky        uint32
	BVHSteps      uint32
	PrimTests     uint32
	MaxSegs       uint32
	AATasks       uint32
	AAGeom        uint32
	AAShade       uint32
	BounceRays    uint32
	BounceNoHist  uint32
	BounceReuse   uint32
	// Shadow rays traced, by who asked for them; they sum to ShadowRays.
	// Metal only.
	ShrPrimary, ShrAA, ShrSegment, ShrSpecular, ShrBounce, ShrCampfire uint32
	// The pixel's first reflected or refracted diffuse hit in the main pass;
	// counted apart from ShrSegment, which holds the rest.
	ShrSegFirst uint32
	// The primary hit's lights against shadow reuse: SvReused were not
	// traced, the rest were and say why. Metal only.
	SvReused, SvRefresh, SvNoHist, SvDyn, SvEdge, SvNoSlot uint32
	// Lights the secondary-hit record answered without a ray. Metal only.
	Sv2Reused uint32
}

func decodeProfileCounters(raw []byte) GPUProfileCounters {
	if len(raw) < profileCounterBytes {
		return GPUProfileCounters{}
	}
	var c GPUProfileCounters
	vals := make([]uint32, profCounterCount)
	for i := range vals {
		vals[i] = binary.LittleEndian.Uint32(raw[i*4:])
	}
	c.Pixels = vals[profPixels]
	c.PathSegs = vals[profPathSegs]
	c.HitPrim = vals[profHitPrim]
	c.HitInst = vals[profHitInst]
	c.HitTerrain = vals[profHitTerrain]
	c.HitWater = vals[profHitWater]
	c.Sky = vals[profSky]
	c.ShadowRays = vals[profShadowRays]
	c.ShadowBlock = vals[profShadowBlock]
	c.TerrainSteps = vals[profTerrainSteps]
	c.MirrorBounces = vals[profMirrorBounces]
	c.GlassBounces = vals[profGlassBounces]
	c.DiffuseRefl = vals[profDiffuseRefl]
	c.PriHitPrim = vals[profPriHitPrim]
	c.PriHitInst = vals[profPriHitInst]
	c.PriHitTerrain = vals[profPriHitTerrain]
	c.PriHitWater = vals[profPriHitWater]
	c.PriSky = vals[profPriSky]
	c.BVHSteps = vals[profBVHSteps]
	c.PrimTests = vals[profPrimTests]
	c.MaxSegs = vals[profMaxSegs]
	c.AATasks = vals[profAATasks]
	c.AAGeom = vals[profAAGeom]
	c.AAShade = vals[profAAShade]
	c.BounceRays = vals[profBounceRays]
	c.BounceNoHist = vals[profBounceNoHist]
	c.BounceReuse = vals[profBounceReuse]
	c.ShrPrimary = vals[profShrPrimary]
	c.ShrAA = vals[profShrAA]
	c.ShrSegment = vals[profShrSegment]
	c.ShrSpecular = vals[profShrSpecular]
	c.ShrBounce = vals[profShrBounce]
	c.ShrCampfire = vals[profShrCampfire]
	c.ShrSegFirst = vals[profShrSegFirst]
	c.SvReused = vals[profSvReused]
	c.SvRefresh = vals[profSvRefresh]
	c.SvNoHist = vals[profSvNoHist]
	c.SvDyn = vals[profSvDyn]
	c.SvEdge = vals[profSvEdge]
	c.SvNoSlot = vals[profSvNoSlot]
	c.Sv2Reused = vals[profSv2Reused]
	return c
}
