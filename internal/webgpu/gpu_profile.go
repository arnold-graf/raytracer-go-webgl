package webgpu

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// GPU profile counter indices — keep in sync with shaders/modules/profile.wesl PROF_* constants.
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

// SetProfiling enables GPU atomic counters for the next Render call(s).
func (r *Renderer) SetProfiling(on bool) { r.profiling = on }

// LastGPUProfile returns counters from the most recent profiled frame.
func (r *Renderer) LastGPUProfile() GPUProfileCounters { return r.profileCounters }

// FormatGPUProfile renders a human-readable shader workload breakdown.
func FormatGPUProfile(c GPUProfileCounters, gpuMS float64) string {
	var b strings.Builder
	pix := float64(c.Pixels)
	if pix < 1 {
		pix = 1
	}
	fmt.Fprintf(&b, "GPU shader workload (one frame, %d pixels, %.1f ms GPU):\n", c.Pixels, gpuMS)
	fmt.Fprintf(&b, "  path segments:     %8d  (%.1f per pixel)\n", c.PathSegs, float64(c.PathSegs)/pix)
	fmt.Fprintf(&b, "  estimated GPU time mix (sky omitted):\n")
	terr, inst, water, prim := timeMixFromCounters(c)
	fmt.Fprintf(&b, "    terrain %.0f%%  inst %.0f%%  water %.0f%%  prim %.0f%%\n",
		terr, inst, water, prim)
	fmt.Fprintf(&b, "  primary screen coverage:\n")
	fmt.Fprintf(&b, "    sky               %8d  (%5.1f%% of pixels)\n", c.PriSky, 100*float64(c.PriSky)/pix)
	fmt.Fprintf(&b, "    terrain           %8d  (%5.1f%%)\n", c.PriHitTerrain, 100*float64(c.PriHitTerrain)/pix)
	fmt.Fprintf(&b, "    instanced prim    %8d  (%5.1f%%)\n", c.PriHitInst, 100*float64(c.PriHitInst)/pix)
	fmt.Fprintf(&b, "    static prim       %8d  (%5.1f%%)\n", c.PriHitPrim-c.PriHitInst, 100*float64(c.PriHitPrim-c.PriHitInst)/pix)
	fmt.Fprintf(&b, "    water             %8d  (%5.1f%%)\n", c.PriHitWater, 100*float64(c.PriHitWater)/pix)
	fmt.Fprintf(&b, "  all hits: prim %d (inst %d) terrain %d water %d sky %d\n",
		c.HitPrim, c.HitInst, c.HitTerrain, c.HitWater, c.Sky)
	if c.MaxSegs > 0 {
		fmt.Fprintf(&b, "  ray stack high-water: %d segments (MAX_SEGS in trace.wesl)\n", c.MaxSegs)
	}
	if c.ShadowRays > 0 {
		fmt.Fprintf(&b, "  shadow rays:       %8d  (%d blocked, %.1f%%)\n",
			c.ShadowRays, c.ShadowBlock, 100*float64(c.ShadowBlock)/float64(c.ShadowRays))
	}
	// Each indirect ray is a traversal plus a full direct-lighting evaluation at
	// whatever it hits, so this counter and the shadow-ray one move together:
	// the bounce is bought in shadow rays as much as in traversals.
	if c.BounceRays > 0 {
		fmt.Fprintf(&b, "  bounce rays:       %8d  (%.2f per pixel)\n",
			c.BounceRays, float64(c.BounceRays)/pix)
	}
	if c.BounceNoHist > 0 {
		fmt.Fprintf(&b, "  no history:        %8d  (%5.1f%% of pixels)  reuse found one for %d\n",
			c.BounceNoHist, 100*float64(c.BounceNoHist)/pix, c.BounceReuse)
	}
	// Adaptive AA re-traces a whole path per flagged pixel, so how many pixels
	// get flagged -- and why -- is the difference between AA costing a quarter
	// of the frame and costing a tenth. A geometry edge is a silhouette the tap
	// genuinely resolves; a shading edge may only be a gradient.
	if c.AATasks > 0 {
		px := float64(c.Pixels)
		if px == 0 {
			px = 1
		}
		fmt.Fprintf(&b, "  aa tasks:          %8d  (%.1f%% of pixels; geometry %d, shading %d)\n",
			c.AATasks, 100*float64(c.AATasks)/px, c.AAGeom, c.AAShade)
	}
	if c.TerrainSteps > 0 {
		fmt.Fprintf(&b, "  terrain march steps: %6d  (%.1f per shadow/terrain test)\n",
			c.TerrainSteps, float64(c.TerrainSteps)/float64(maxU32(c.ShadowRays+c.HitTerrain, 1)))
	}
	if c.AATasks > 0 {
		fmt.Fprintf(&b, "  adaptive AA:       %8d supersampled  (%5.1f%% of pixels)\n",
			c.AATasks, 100*float64(c.AATasks)/pix)
		fmt.Fprintf(&b, "    silhouette %d (%.1f%%)  curvature %d (%.1f%%)\n",
			c.AAGeom, 100*float64(c.AAGeom)/pix, c.AAShade, 100*float64(c.AAShade)/pix)
	}
	fmt.Fprintf(&b, "  bounces: mirror %d  glass %d  diffuse_refl %d\n",
		c.MirrorBounces, c.GlassBounces, c.DiffuseRefl)
	rays := float64(maxU32(c.PathSegs+c.ShadowRays, 1))
	fmt.Fprintf(&b, "  bvh quality (RRS): %d steps  %d prim tests  over %d rays\n",
		c.BVHSteps, c.PrimTests, c.PathSegs+c.ShadowRays)
	fmt.Fprintf(&b, "    %.1f steps/ray  %.1f prim tests/ray  (lower = better BVH)\n",
		float64(c.BVHSteps)/rays, float64(c.PrimTests)/rays)
	return b.String()
}

func maxU32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}
