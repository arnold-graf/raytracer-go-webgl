// Package gpuscene contains data-layout and constant definitions shared by the
// Go side and the shader (internal/metal/msl).
package gpuscene

const (
	// RayEpsilon is the shared self-intersection guard for analytic primitives.
	RayEpsilon = 1e-4

	// LightCullEps is the per-channel radiance below which a point light's
	// (unshadowed, best-case) contribution is treated as invisible and culled.
	LightCullEps = 0.0025

	// Point-light attenuation is 1/(LightAttenBase + LightAttenQuadratic*d^2).
	LightAttenBase      = 0.5
	LightAttenQuadratic = 0.08

	// AOMaxDist is the baked ambient-occlusion probe radius.
	AOMaxDist = 0.9

	// AOVolumeFloats is the size of the baked ambient-occlusion volume's buffer.
	AOVolumeFloats = 6_000_000

	// GammaLUTSize is the CPU gamma lookup resolution. The GPU path can either
	// mirror this exactly or use it in parity tests to confirm its approximation.
	GammaLUTSize = 4096

	// Wallpaper tile sizes are part of texture fidelity and must match the shader.
	WallpaperTileW = 0.55
	WallpaperTileH = 0.775

	// BVH tuning constants. The CPU builds this tree to group and bound the
	// primitives; the GPU traverses Metal's own.
	// BVHLeafSize is 1 rather than the conventional 2-4 because this tracer's
	// primitives are expensive to intersect (holed boxes, tori) while a node
	// visit is just a slab test, so it pays to split all the way down. Measured
	// on office-sunset: widening leaves to 4 cut node visits by only 8% but
	// nearly doubled primitive tests and cost 0.8%, while narrowing to 1 cut
	// primitive tests from 2.8 to 1.0 per ray for 8% more visits and gained
	// 2-5%. See docs/megakernel-optimization.md.
	BVHLeafSize = 1
	BVHSAHBins  = 32
	// BVHSAHTraverseCost only shifts every split candidate by the same amount,
	// so it cannot change which split wins; the builders also always split down
	// to BVHLeafSize instead of comparing split cost against leaf cost. It is
	// kept because both SAH implementations reference it, but tuning it is a
	// no-op until they compare against a leaf alternative.
	BVHSAHTraverseCost = 1.0
)
