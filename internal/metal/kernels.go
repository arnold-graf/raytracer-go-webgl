package metal

/*
#include "metal.h"
*/
import "C"

import "raytracer/internal/scenepack"

// kernelSpec is one entry in the dispatch chain. indirect is the binding holding
// indirect dispatch arguments, or -1; traces marks the kernels that need the
// intersection functions linked.
type kernelSpec struct {
	name     string
	tx, ty   int
	indirect int
	traces   bool
}

// chain is the kernels in dispatch order. Each sees the last one's writes. The
// bounce passes sit between the reflection filter and the penumbra one, because
// the indirect term is missing from hdr_pixels until bounce_resolve puts it back
// and both the penumbra filter and aa_classify read that buffer. aa_resolve is
// dispatched indirectly from the task list aa_classify built.
var chain = []kernelSpec{
	{"trace_main", 8, 8, -1, true},
	// The shadow rays trace_main listed (msl/scene.h ShadowRay), then their
	// light into the pixels.
	{"shadow_rays", 8, 8, -1, true},
	{"shadow_apply", 8, 8, -1, false},
	// Marks shadow edges in this frame's reusable shadow answers (svFrame).
	{"sv_edges", 8, 8, -1, false},
	{"refl_fill", 8, 8, -1, false},
	{"refl_blur_h", 8, 8, -1, false},
	{"refl_blur_v", 8, 8, -1, false},
	{"bounce_temporal", 8, 8, -1, false},
	{"bounce_atrous_0", 8, 8, -1, false},
	{"bounce_atrous_1", 8, 8, -1, false},
	{"bounce_atrous_2", 8, 8, -1, false},
	{"bounce_atrous_3", 8, 8, -1, false},
	// Quarter-resolution MetalFX bounce, where the filters above would have
	// run: its temporal gradients (replaying last frame's kept samples), the
	// gather and low-resolution G-buffer, MetalFX (encoded after
	// bounce_quarter), then fxq_stab's longer memory. Dispatched over the
	// full grid; threads past the quarter grid return.
	// Paired change measurement (RT_FXQ_PAIR): replays every texel's sample
	// from last frame, ahead of bounce_quarter, which turns the change into
	// the denoiser's reactive mask.
	{"fxq_pairs", 8, 8, -1, true},
	{"fxq_grad", 8, 8, -1, true},
	{"bounce_quarter", 8, 8, -1, true},
	// ReSTIR GI on the quarter-resolution samples (RT_GI, docs/restir-gi.md):
	// MetalFX is then encoded after gi_spatial instead.
	{"gi_temporal", 8, 8, -1, false},
	{"gi_pair", 8, 8, -1, true},
	{"gi_spatial", 8, 8, -1, false},
	{"fxq_stab", 8, 8, -1, false},
	// The duplication map, from this frame's final reservoirs for the next.
	{"gi_dup", 8, 8, -1, false},
	// The haze (msl/fog.h): the light in its volume, smoothed across, then
	// summed along each quarter-resolution ray.
	{"fog_fill", 8, 8, -1, true},
	{"fog_blur_h", 8, 8, -1, false},
	{"fog_blur_v", 8, 8, -1, false},
	{"fog_march", 8, 8, -1, false},
	// Packs the soft-shadow filter's neighbour reads (msl/shadow_filter.h); ahead of
	// bounce_resolve, whose upsample reads the same normals and depths.
	{"shadow_pack", 8, 8, -1, false},
	{"bounce_resolve", 8, 8, -1, false},
	{"shadow_radius_h", 8, 8, -1, false},
	{"shadow_radius_v", 8, 8, -1, false},
	{"shadow_soften_h", 8, 8, -1, false},
	{"shadow_soften_v", 8, 8, -1, false},
	{"aa_classify", 8, 8, -1, false},
	{"aa_resolve", 64, 1, aaDispatchBinding, true},
	// Frame interpolation's depth and motion; the interpolator itself is
	// encoded after the whole chain (mtl_fi_init).
	{"fi_gbuffer", 8, 8, -1, true},
	// Sub-pixel detail under MetalFX AA (msl/thin.h).
	{"thin_find", 8, 8, -1, false},
	{"thin_fix", 64, 1, aaDispatchBinding, true},
	// MetalFX AA's dither and quantization, encoded after the scaler
	// (mtl_taa_init), never as part of the chain.
	{"taa_post", 8, 8, -1, false},
	// The G-buffer debug view (View.GBufferView), encoded last, after
	// taa_post, never as part of the chain.
	{"gbuf_show", 8, 8, -1, true},
}

// enabledChain says which kernels run this frame. The passes are not
// unconditional work: refl_fill only runs at half-res
// reflections, the reflection filter only when some primitive asks for it, the
// penumbra filter only with soft shadows, and AA only when the view wants it.
// Each of these writes pixels, so running one that should have been skipped does
// not just cost time -- it changes the frame.
func enabledChain(ks []kernelSpec, f *scenepack.Frame) []C.int {
	on := make([]C.int, len(ks))
	for i, k := range ks {
		v := true
		switch k.name {
		case "refl_fill":
			v = f.ReflFilter && f.ReflHalf
		case "refl_blur_h", "refl_blur_v":
			v = f.ReflFilter
		case "shadow_pack", "shadow_radius_h", "shadow_radius_v", "shadow_soften_h", "shadow_soften_v":
			v = f.SoftShadows
		case "aa_classify", "aa_resolve":
			v = f.AdaptiveAA
		case "bounce_temporal":
			v = f.BounceFilter && f.BounceTemporal
		case "bounce_atrous_0":
			v = f.BounceFilter && f.BounceAtrous > 0
		case "bounce_atrous_1":
			v = f.BounceFilter && f.BounceAtrous > 1
		case "bounce_atrous_2":
			v = f.BounceFilter && f.BounceAtrous > 2
		case "bounce_atrous_3":
			v = f.BounceFilter && f.BounceAtrous > 3
		case "fxq_grad", "bounce_quarter", "fxq_stab", "fxq_pairs", "fi_gbuffer", "gi_temporal", "gi_pair", "gi_spatial", "gi_dup", "sv_edges", "thin_find", "thin_fix", "taa_post", "gbuf_show", "fog_fill", "fog_blur_h", "fog_blur_v", "fog_march":
			// Set per frame by fxFrame, svFrame and the like, which know whether MetalFX, frame interpolation or shadow reuse is
			// running.
			v = false
		case "bounce_resolve":
			// Not optional once anything was held out: without it the pixel
			// keeps the ambient term this frame already subtracted and never
			// gets the indirect light that replaced it.
			v = f.BounceFilter
		}
		if v {
			on[i] = 1
		}
	}
	return on
}
