package scenepack

import (
	"encoding/binary"
	"math"
	"os"
	"slices"
	"sync"

	"raytracer/internal/camera"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/texture"
	"raytracer/internal/vec"
)

// The per-frame parameter block: what a View asks for, resolved against the
// packed scene, and its bytes in struct Params' layout (msl/types.h).

const (
	// struct Params' size; must match msl/types.h (struct is padded to 16-byte alignment).
	paramsSize   = 544
	aaHitStride  = 4  // packed u32 fingerprint per pixel
	hdrPixStride = 16 // vec4<f32> per pixel
	// aa_dispatch: [workgroup_count_x, 1, 1, task_count].
	aaDispatchBytes = 16
	// Must match AA_RESOLVE_WG in msl/types.h.
	aaResolveWG = 64
	// Must match BOUNCE_ATROUS_MAX in msl/types.h: how many a-trous entry points
	// the shader defines, and so the most passes a frame can run.
	bounceAtrousMax = 4
	// Bits of params.bounce_temporal; must match msl/types.h.
	bounceTemporalOn    = 1
	bounceTemporalReset = 2
	// params.bounce_flags bits; must match BOUNCE_FLAG_* in msl/types.h.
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
	// Pure Metal only (msl/types.h); the shader shader ignores it.
	bounceFlagGlass = 2048
	// One sampled shadow ray per bounce hit instead of the
	// per-light roulette (BOUNCE_FLAG_LIGHT_SAMPLE). Set from
	// View.BounceLightSample unless RT_BOUNCE_LS=0, which is read every frame
	// so gpuprof -ab-env can A/B it in one process.
	bounceFlagLightSample = 4096
	// Bits 2 and up of params.bounce_temporal carry a free-running frame
	// counter; the sampler mixes it in so successive frames draw independent
	// directions. Must match BOUNCE_TEMPORAL_FRAME_SHIFT in msl/types.h.
	bounceFrameShift = 2
	// struct ShadowAux in msl/types.h (std430), one per pixel.
	// shadowAuxStride is the byte stride of one ShadowAux in msl/types.h. It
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
	// This frame carries them; the next one has nothing to send again.
	c.lightsDirty, c.gridDirty, c.campfiresDirty = false, false, false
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

// featuresFor reports which optional tracer paths this frame's scene actually
// uses. A path is only stripped when its buffer is empty, which is exactly the
// condition under which the shader's own `count == 0` loop bounds already skip
// it — so a stripped shader renders identical frames to the full one.
func featuresFor(p *renderParams) Features {
	f := Features{
		Terrain:  len(p.terrains) > 0,
		Water:    len(p.waters) > 0,
		Campfire: len(p.campfireParams) > 0,
		Arch:     slices.ContainsFunc(p.holes, func(h GPUHole) bool { return h.Max[3] != 0 }),
		Broken:   slices.ContainsFunc(p.holes, func(h GPUHole) bool { return h.Max[3] <= outlineChip }),
	}
	// Blockers go through the same hit_prim dispatch as prims, so a kind used
	// only for shadow casting must keep its arm.
	for _, src := range [][]GPUPrimitive{p.prims, p.blockers} {
		for i := range src {
			if k := src[i].Meta[0]; k < PrimKindCount {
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

func reflHalfEnabled() bool {
	reflHalfOverride.once.Do(func() {
		reflHalfOverride.on = os.Getenv("RAYTRACER_REFL_HALF") == "1"
	})
	return reflHalfOverride.on
}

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
	// ambient_sky vec4 is 16-byte aligned at offset 64 in struct Params.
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
		// Bitfield, matching AO_ENABLED / AO_INDIRECT_ONLY in msl/types.h.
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
	// internal/metal/msl for the matching layout.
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

func putU32(dst []byte, v uint32) { binary.LittleEndian.PutUint32(dst, v) }

func putF32(dst []byte, v float32) { binary.LittleEndian.PutUint32(dst, math.Float32bits(v)) }

func putVec4(dst []byte, v vec.V) {
	putF32(dst[0:4], float32(v.X))
	putF32(dst[4:8], float32(v.Y))
	putF32(dst[8:12], float32(v.Z))
	putF32(dst[12:16], 0)
}
