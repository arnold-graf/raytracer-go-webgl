// trace_decl.h -- ported from internal/webgpu/shaders/modules/trace.wesl.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// trace.wesl — Megakernel: bounce loop and pixel output.
// The heart of the renderer: ray_color() walks a small stack of reflection and
// refraction segments, dispatches by material, then main() tonemaps, dithers,
// quantizes to retro color depth, and writes RGBA8 pixels.

// RaySeg is one pending ray in the bounded work stack: a ray plus the
// multiplicative weight (throughput) its radiance contributes to the pixel, and
// its bounce depth. The stack lets glass blend its reflected and refracted
// lobes (a real ray tree) instead of picking one.
struct RaySeg {
    float3 ro;
    float3 rd;
    packed_float3 w;
    uint depth;
    uint tag;
};

constant uint RAYSEG_GHOST = 1u;

// A segment's tag carries, from bit RAYSEG_HOP_SHIFT up, how many portals its
// ray has already passed (ray_color's portal continuation); the flags below
// live in the low byte, RAYSEG_TAG_MASK. From RAYSEG_PATH_SHIFT up it carries
// the way there from the camera: the slots passed, four bits each (slot + 1),
// the latest lowest. Children start their count afresh but inherit the path,
// which tells where the camera stands as seen from their side (Tracer.eye).
// It holds four portals; a longer way forgets its oldest.
constant uint RAYSEG_HOP_SHIFT = 8u;
constant uint RAYSEG_PATH_SHIFT = 16u;
constant uint RAYSEG_TAG_MASK = 0xffu;

// RAYSEG_REFL and RAYSEG_REFR mark the two primary lobes the filter can hold
// out: everything reached through the reflection, and everything reached through
// the transmission. Segments carrying one accumulate into its register instead
// of the pixel colour. The tag is inherited by every child, because a pane seen
// inside the reflection belongs to the reflection.
//
// Two tags rather than one because glass forks both at a single hit and blurs
// them by different amounts — jitter_dir gets `rough` on the reflection and
// `rough * 0.35` on the refraction — and because they are the pair an author
// wants to set independently. A diffuse glossy surface only raises RAYSEG_REFL.
constant uint RAYSEG_REFL = 2u;

constant uint RAYSEG_REFR = 4u;

constant uint RAYSEG_LOBE = 6u;
// BOUNCE_FLAG_GLASS: the camera ray, and what continues it through clear glass
// and nothing else. `inherit` drops it from every child; only a glass
// transmission that is not held out as a lobe carries it on.
constant uint RAYSEG_THRU = 16u;

// How a ray_color call should treat the primary glossy lobe.
//
// GLOSS_ALWAYS traces it, which is what the filter-off path, a lead pixel and an
// adaptive-AA tap want. GLOSS_IF_SHARP traces it only when the surface is too
// near-mirror to survive being sampled at half rate — a non-lead pixel, in other
// words, whose lobe will otherwise be filled from its block's lead. GLOSS_NEVER
// skips it outright and is currently unused: a tap has to trace its lobe because
// it cannot know until it has hit something whether it landed on the centre's
// surface, and only a tap that did not gets to keep what it traced. See
// supersample_edge.
constant uint GLOSS_ALWAYS = 0u;

constant uint GLOSS_IF_SHARP = 1u;

constant uint GLOSS_NEVER = 2u;

// refl_half_ok is the pre-trace half-resolution test. The blur radius needs the
// reflected distance, which is exactly what has not been traced yet, so it is
// estimated from the part that is known: radius saturates at
// 0.5 * rough * focal_px as the reflected hit recedes, and a reflected hit at
// about the surface's own distance gives half of that. Sampling at half rate
// costs nothing the blur was not about to destroy anyway — but only above a
// couple of pixels, which is why a near-mirror surface stays full rate.
constant float REFL_HALF_MIN_PX = 3.0;

struct TraceResult {
    float3 color;                    // The primary glossy lobe, already weighted, and *excluded* from color when
                                     // params.refl_filter is set. Each *_t is the distance from the surface to
                                     // what that lobe hit, or -1 for no lobe.
    packed_float3 refl;
    float refl_t;
    float refl_blur;
    packed_float3 refr;
    float refr_t;
    float refr_blur;                 // The surface the two lobes left from, for the filter's same-surface gate.
    packed_float3 lobe_n;
    float lobe_d;
    Hit primary;                     // The primary hit's dominant-light shadow record, snapshotted out of the
                                     // private accumulators in shade.wesl. Zero contribution means this pixel has
                                     // no shadow worth softening.
    ShadowAux sh;                    // The albedo of the surface the indirect term belongs to, held out of it so
                                     // the filters run on irradiance. See bounce_alb in types.wesl.
    float3 bounce_alb;               // The traced indirect term, *excluded* from color when bounce_held_out().
                                     // Already carries the glossy (1 - refl) split, so the reconstruction passes
                                     // can add it straight back into hdr_pixels.
    float3 bounce;                   // The ambient constant still *included* in color, which is nonzero only for
                                     // an AA tap. Everywhere else the bounce replaced it and this is zero.
                                     // supersample_edge needs it to put the tap on the centre's footing.
    float3 ambient;
};

// MAX_SEGS bounds the ray tree work stack. `stack` is a dynamically indexed
// local array, which Metal backs with per-thread scratch memory, and that
// allocation is charged to every invocation of this megakernel whether or not a
// ray ever branches. At 44 bytes per RaySeg it is the largest such array in the
// tracer, so oversizing it costs occupancy on every pixel of every scene.
//
// Counting worst cases on paper gives 1 + 2 + 4 = 7 (glass forking into two
// children at depths 0 and 1). That bound is not reachable: the Fresnel and
// SEG_MIN_CONTRIB gates prune one of the two lobes long before the tree fills
// out. TestRayStackHighWaterMark measures PROF_MAX_SEGS over every scene in
// scenes/ across a ring of 24 camera orientations each; the worst observed is 5
// (office-sunset, the facing glass panes of the skyway). 6 keeps one spare
// segment over that measurement.
//
// Raise this if the test reports a scene reaching MAX_SEGS: on overflow the
// `sp < MAX_SEGS` push guards silently drop a lobe rather than corrupt memory.
constant uint MAX_SEGS = 6u;

// Thin-glass double-pane ghost (key 8). Parallel panes share the same normal, so
// a second reflect() at the same surface point only superimposes (brighter, no
// shift). Real double-pane reads as the reflection field sampled from a
// neighboring point on the glass — model that by shifting the incoming view
// direction along the surface before reflecting.
constant float THIN_GLASS_GHOST_WEIGHT = 0.42;

constant float THIN_GLASS_PANE_GAP = 0.045;

constant float THIN_GLASS_GHOST_ANG_MAX = 0.045;

// ray_color evaluates the radiance along the camera ray by walking a small work
// stack: sky on a miss, emissive passthrough, single-bounce mirror/metal, the
// two-lobe Fresnel glass blend, diffuse direct lighting, and semi-reflective
// diffuse/checker. Reflections are gated by params.mirror.
// The shading inputs of a hit: material, albedo, normal and the surface
// parameters, for every kind of geometry the tracer knows.
struct Surface {
    uint mat;                        // rough, ior, reflect, _
    float4 surf;                     // reflect_blur, transmit_blur
    float2 blur;
    float3 alb;
    packed_float3 n;
    float spec_strength;
    float shininess;
};

// --------------------------------------------------- one diffuse bounce ----
//
// An experiment (key 8, off by default): primary diffuse hits cast
// cosine-weighted rays into the hemisphere, shade whatever they land on with
// the same direct-lighting loop, and add that back as indirect light. Path
// depth 2 and no further -- the second hit's own bounce is not traced, so a
// third-order path never exists.
//
// This is the one thing the megakernel does not otherwise do. Every other
// recursion here is deterministic: a mirror has exactly one outgoing direction
// and glass has two, so the ray *tree* in ray_color resolves them exactly.
// A diffuse surface reflects into the whole hemisphere, and there is no
// direction that stands for it. The integral has to be sampled, which is the
// line between this renderer and cmd/pathtrace -- see docs/path-tracer.md.
//
// What each ray is worth. The rendering equation's diffuse term is
//
//     integral over hemisphere of  (albedo/PI) * L_in(w) * cos(theta) dw
//
// and a cosine-weighted sample has pdf cos(theta)/PI. Estimator = f*L*cos/pdf,
// so the cosine and both PIs cancel and the whole weight a bounce ray carries
// is the albedo. Nothing else to divide out, and nothing here to tune: if the
// bounce reads too bright or too dim against cmd/pathtrace, the bug is
// elsewhere. This is exactly the cancellation pt_linked.wgsl relies on when it
// writes `beta = beta * s.alb` next to `rd = pt_cosine_dir(s.n)`.
//
// Noise. One sample per pixel is an unbiased estimate of that integral with
// enormous variance, and this path has no denoiser -- the temporal + a-trous
// reconstruction lives in pathtrace.go and serves the offline tracer only. So
// the sample count is a real knob (RAYTRACER_BOUNCE_RAYS) and the default is
// low. Expect to see the variance; that *is* the experiment.

// Sample count above which the loop is not worth entering unrolled. Purely a
// guard on the uniform so a bad value cannot hang the GPU.
constant uint BOUNCE_MAX_RAYS = 16u;

// Quantisation of the hit point used to seed the sampler, in cells per metre.
// The seed is world-anchored rather than pixel-anchored on purpose: the noise
// then sticks to the surface and stays put as the camera moves, instead of
// boiling frame to frame. It also decorrelates the adaptive-AA taps, which
// re-enter ray_color at sub-pixel offsets and would otherwise draw the same
// directions as the centre ray and average to nothing.
//
// The cost is that the grain has a world size: back away and it goes below a
// pixel, walk up to a wall and it grows into visible blotches. 1024/m puts the
// crossover at roughly arm's length for this renderer's field of view.
//
// The frame counter is mixed in *only* when temporal accumulation is on, and
// that is not a detail -- it is the whole relationship between the sampler and
// the denoiser. A world-anchored seed alone draws the same directions every
// frame, so a still camera accumulates the identical sample over and over and
// the running mean converges to the one noisy estimate it started with:
// temporal accumulation does exactly nothing, which is precisely what the first
// build of this filter did. Averaging needs independent samples. With the
// denoiser off, that same stability is what keeps the grain from boiling -- so
// the two halves of this feature want opposite things from the sampler, and the
// flag decides which one is being asked for.
constant float BOUNCE_SEED_SCALE = 1024.0;

// --- low-discrepancy sampling (BOUNCE_FLAG_BLUE) ---
//
// White noise is the worst estimator that is still unbiased: two neighbouring
// pixels can draw nearly the same direction, or two wildly different ones, and
// nothing in the sequence prevents clumps. At one or two samples per pixel that
// clumping *is* the noise the reconstruction then has to remove.
//
// What replaces it has two halves, and neither needs a texture -- which matters,
// because every Metal buffer binding is spoken for and a blue-noise mask would
// need one.
//
//   R2, over (frame, sample). Roberts' generalised golden ratio: very low
//   discrepancy from two multiplies. It spreads a *pixel's own* samples evenly
//   over the frames the temporal filter will average, which is where most of
//   the variance reduction comes from.
//
//   Interleaved gradient noise, over the pixel. A Cranley-Patterson rotation by
//   a per-pixel offset, so neighbouring pixels sit at different points of that
//   sequence instead of all starting together. IGN is the cheap screen-space
//   function with a genuinely blue spectrum -- energy pushed to high
//   frequencies, which is what a spatial filter removes best.
//
// Rotating a low-discrepancy sequence by a per-pixel offset keeps it
// low-discrepancy, because the rotation is measure-preserving on the unit
// torus, so the estimator stays unbiased.
constant float BOUNCE_R2_A1 = 0.7548776662466927;

constant float BOUNCE_R2_A2 = 0.5698402909980532;

// ---------------------------------------------------------------- grain ----
//
// COLOR_QUANT_GRAIN replaces the ordered dither with Monte-Carlo-shaped grain,
// matched to the experimental path tracer's own noise rather than guessed at.
// Measured by differencing a 2spp render against a 512spp reference of the same
// frame, in linear radiance:
//
//   sigma vs brightness   sigma ~ L^0.79. Absolute grain grows with brightness,
//                         but *relative* grain falls -- sigma/L is 2.5 down in
//                         the shadows against 1.3 in the lit areas. That is the
//                         whole reason path-traced shadows read as grainier, and
//                         a flat-amplitude noise misses it completely.
//   channel correlation   R-G 0.94, G-B 0.83, R-B 0.66. Mostly common-mode with
//                         a real chromatic component, blue the least tied.
//   autocorrelation       0.002 at lag 1, and nothing above 0.003 out to lag 16.
//                         The grain is *white*: one band, no structure at any
//                         coarser scale. Spatially banded noise would look less
//                         like the path tracer, not more.
//   tails                 p50 0.42 sigma, p90 1.19, p99 4.26, p99.9 7.48,
//                         against a gaussian's 0.67 / 1.64 / 2.58 / 3.29. Most
//                         pixels nearly clean and a few far out -- that sparse
//                         speckle is what the eye reads as "path traced", and a
//                         plain gaussian looks like video noise instead.
//
// The tails are reproduced with a two-component scale mixture, which fits all
// four percentiles at once: GRAIN_HEAVY_FRAC of pixels get GRAIN_HEAVY_SCALE
// times the width. Predicted from that mixture: 0.42 / 1.14 / 4.46 / 6.98.
constant uint COLOR_QUANT_GRAIN = 4u;
// taa_post's ordered dither in 15-bit mode, in quantization steps (1: a full
// step, the classic ordered-dither look). Lower shows banding, higher a
// coarser pattern.
constant float TAA_POST_DITHER = 1.0;
// fxq_pair_ratio: the most one texel's replayed sample may differ from its
// original, as a factor either way.
// taa_same_surface: relative distance within which the centre and jittered
// rays' hits on one primitive are one surface (a curved one included).
constant float TAA_SAME_T = 0.03;
// taa_hysteresis holds a pixel only while its motion is under this many
// pixels a frame. The hold is per screen pixel: on a slow pan over a dark
// gradient the value creeps by less than the band each frame, and held
// pixels pinned the dither's bands to the screen like smears.
constant float TAA_HYST_MOTION_PX = 0.05;
// lobe_from_centre: the least blur radius, in pixels, at which a primary
// glossy lobe is traced from the pixel centre. Under a pixel the blur no
// longer hides the lost sub-pixel variation and a curved mirror goes jagged.
constant float TAA_LOBE_CENTRE_MIN_PX = 1.0;

constant float FXQ_PAIR_CLAMP = 2.0;
// The paired measurement: its Gaussian window's radius in quarter texels
// (4: 9x9; 2 scored worse, 6 and 8 no better), and how strongly a measured
// change makes the quarter denoiser drop its history (a 0.1% change makes a
// texel fully reactive; 1, 10 and 100 times less were each worse on the
// chair harness, 2026-10-15).
constant int FXQ_PAIR_R = 4;
constant float FXQ_PAIR_REACT = 1000.0;
// Motion, in pixels a frame, at which the sharpening reaches its full gain.
// It switches on almost at once: MetalFX softens equally at 1.5 and 12 px a
// frame.
constant float TAA_SHARP_MOTION_PX = 0.5;

// The knob. Grain is linear in it, and it is an equivalent sample count that
// sets the scale: the measured 2spp frame sits at about 1.08, and halving the
// strength is worth 4x the samples. 0.13 is roughly a 128spp look.
constant float GRAIN_STRENGTH = 0.07;

// Measured exponent of sigma against brightness. 0 would be flat-amplitude
// noise, 1 would be purely multiplicative.
constant float GRAIN_EXP = 0.79;

// The scale mixture behind the heavy tails.
constant float GRAIN_HEAVY_FRAC = 0.10;

constant float GRAIN_HEAVY_SCALE = 5.0;

// Per-channel independent share, the rest being common to all three. Set so the
// channel correlations land near the measured ones; blue is given more of its
// own because it measured least correlated.
constant float GRAIN_CHROMA_RG = 0.30;

constant float GRAIN_CHROMA_B = 0.60;

// Grain resampled every frame, as the path tracer does. Off by default: a still
// frame that keeps crawling reads as a broken screen rather than as grain, and
// this is a *dither* -- it belongs to the pixel grid, the way the bayer pattern
// it replaces does.
constant bool GRAIN_ANIMATE = false;

// AA_GEOM_MIN_LEVELS is the display-space luminance gap, in 8-bit levels, that
// two neighboring pixels on *different surfaces* must span before their shared
// boundary is worth a supersample.
//
// The pass-1 fingerprint test (hits_edge_packed) answers "do these pixels sit on
// different primitives", which is a weaker signal than "is there a visible jaggy
// here". Scene geometry is authored as many small boxes — a server rack, a wall
// of panels, a skyscraper facade — so a continuous, uniformly lit surface is
// covered in fingerprint boundaries with nothing to antialias. The gate is safe
// because the output is quantized: at 15-bit color depth (color_quant == 1) each
// channel keeps 32 levels, ~8.2 display levels apart, so neighbors closer than
// that largely land in the same bucket. Kept well below one quantization step so
// dithered near-threshold edges still resolve.
constant float AA_GEOM_MIN_LEVELS = 3.0;

// AA_SHADE_MIN_CURVE is the same idea for edges *within* one surface: shadow
// terminators, contact shadows, and texture boundaries, none of which change the
// primary hit and so were invisible to the fingerprint test.
//
// The test is the second difference of luminance across the pixel,
// |lo + hi - 2*center|, rather than a plain neighbor gap. A plain gap fires
// everywhere on the smooth falloff of a point light, where a supersample only
// re-averages a value the gradient already got right — a large ray cost for no
// visible change. Curvature is near zero along any linear ramp and jumps to the
// full step height where luminance *bends*, which is exactly where a hard shadow
// boundary produces a staircase.
//
// Sits just above one 15-bit quantization step (~8.2 levels), so a staircase
// that is merely a banding artifact — where the extra ray would land in the same
// output bucket — does not qualify. Measured on the office-sunset views, cost
// over the silhouette-only detector is +0.8ms at 10.0 and +1.2ms at 5.0, the
// latter mostly spent chasing dither noise.
//
//	 5.0 → below one quantization step; pays for dither noise
//	10.0 → current default; hard shadow and contact-shadow edges
//	48.0 → only the highest-contrast shadow boundaries
constant float AA_SHADE_MIN_CURVE = 10.0;

// AANeighbor is one neighboring pixel's contribution to the edge decision.
struct AANeighbor {
    // luma is the neighbor's display luminance, or the center's when off-screen
    // so it reads as a flat continuation and never invents an edge.
    float luma;                      // surface_edge is true when the neighbor's primary hit is a different
                                     // surface, i.e. the boundary is a silhouette rather than shading.
    bool surface_edge;
    bool inside;
};

// supersample_edge blends the pass-1 center sample with one tap toward the edge.
//
// The tap traces a *hard* shadow while `center` has already been softened, so
// blending them 50/50 would put a hard edge back into exactly the pixels the
// penumbra filter smoothed. The tap has to be given the same treatment — but it
// is a different sub-pixel, and AA fires precisely where that sub-pixel lands on
// *different geometry*, which is the whole reason the pixel was flagged.
//
// So the tap is corrected with the filter's conclusion, not its arithmetic. The
// filter's conclusion is a target visibility: "a pixel here should be blocking
// this fraction of its light". That is a property of the neighbourhood, it is
// smooth by construction, and it transfers one sub-pixel over. The correction is
// then evaluated against the tap's *own* occlusion and its *own* unoccluded
// light, both of which ray_color already computed for it.
//
// Adding the centre's finished radiance delta instead — which is what this did —
// pushes the centre's surface, albedo and light onto a sample that may be on
// another step of a staircase entirely. Along stair nosings, where every shadow
// edge crosses a geometric edge, that read as the softening being undone: ragged,
// re-hardened shadow borders visible only with AA on.
// AA_TAPS is how many extra rays a flagged pixel traces. Shipping value is 1:
// the resolve pass is throughput-bound, so cost is very close to linear in this
// (measured 2.05x / 3.05x / 5.05x / 6.97x at 2 / 3 / 5 / 7 taps). Higher values
// exist to generate a reference for tuning the single tap against.
constant uint AA_TAPS = 1u;

// AA_TAP_REACH is how far from the pixel centre the single aimed tap sits.
//
// With one extra ray the pixel is estimated from two samples, the centre plus
// this one, and the pair is *not* symmetric about the centre — so the estimator
// is biased toward whichever side the tap was aimed at, and the reach sets how
// strong that bias is. Tuned against a 31-tap reference; see
// docs/adaptive-aa.md.
constant float AA_TAP_REACH = 0.35;

// Scene.aa_mode bits. AA_MODE_REUSE (RT_AA_REUSE, on by default): the host
// found nothing changed since the last frame -- camera, render settings and
// scene data all the same -- so an AA tap whose pixel kept a record of the same
// task, traced since the last change (aa_since), rebuilds its TraceResult from
// it instead of tracing. A record from a tap that touched anything animated is
// never kept (tap_volatile). Every pixel still re-traces one frame in
// AA_REUSE_REFRESH, staggered by tile, as a bound on anything missed.
constant uint AA_MODE_REUSE = 1u;
constant uint AA_REUSE_REFRESH = 16u;

// AA_TAP_WEIGHT is the tap's share of the blend, the centre taking the rest.
constant float AA_TAP_WEIGHT = 0.30;

// REFL_SPREAD converts a surface's `rough` into the half-angle its reflection is
// scattered through. jitter_dir perturbed the direction by up to 0.5*rough per
// component, so this keeps the filtered result the same width as the jittered
// one it replaces; it is the knob for overall reflection softness.
constant float REFL_SPREAD = 0.5;

// The same for the transmitted lobe. Equal to REFL_SPREAD today because the
// difference between the two is already carried in the roughness each lobe
// records — glass jitters transmission at `rough * 0.35` — so this is the knob
// for making them differ *beyond* that, which is the point of the split.
constant float REFR_SPREAD = 0.5;

// Cap and tap count are a matched pair, on the same rule as the penumbra comb:
// two more than twice the cap, so the comb steps at most one pixel at the widest
// radius and has nothing to alias against. Raise one and raise the other.
constant float REFL_MAX_PX = 16.0;

constant uint REFL_TAPS = 33u;

constant float REFL_MIN_DOT = 0.9;

constant float REFL_MIN_DENOM = 0.02;

constant float REFL_DEPTH_REL = 0.02;

// ------------------------------- indirect reconstruction (SVGF-shaped) ----
//
// One sample per pixel of a hemisphere integral is unwatchable on its own (see
// docs/diffuse-bounce.md: 52% RMS at one ray). These three passes are what make
// it watchable, and they are the reason a real-time path tracer is a denoiser
// with a tracer attached rather than the other way round.
//
//   bounce_temporal   reproject last frame's estimate through the camera's
//                     motion and blend -- an exponential moving average whose
//                     effective sample count is the history length.
//   bounce_atrous_0..3  edge-avoiding wavelet passes over what is left, each
//                     doubling its hole size.
//   bounce_resolve    add the result back into hdr_pixels, roll the history
//                     forward, and stamp this frame's geometry as next frame's
//                     reprojection target.
//
// They run inside the same compute pass as main(), after the reflection filter
// and before the penumbra filter and AA classification -- so edge detection
// sees the reconstructed image rather than the noise.
//
// Deliberately *not* SVGF: there are no stored luminance moments. SVGF keeps a
// running mean and mean-of-squares per pixel to estimate variance and drive the
// luminance edge-stop. That is two more floats of per-pixel state in a record
// that has no binding to spare, and the signal it produces is largely the one
// the history length already carries -- a pixel with four frames behind it is
// noisy, a pixel with thirty is not. So the history length drives the edge-stop
// directly. The cost is a filter that cannot tell a genuinely high-variance
// region from a merely young one, which shows up as slightly over-filtered
// indirect detail just after a disocclusion.

// How far a reprojected sample may disagree in depth before its history is
// dropped, relative to the distance itself.
constant float BOUNCE_REPROJ_DEPTH_REL = 0.05;

// Minimum normal agreement for a reprojected pixel to count as the same
// surface. Looser than the reflection filter's REFL_MIN_DOT because indirect
// light is low-frequency: mixing two nearby orientations costs little, while
// rejecting history costs a visible burst of noise.
constant float BOUNCE_REPROJ_MIN_DOT = 0.85;

// The reprojected history, gathered bilinearly over the four pixels the
// previous frame's sample point falls between.
//
// Nearest sampling is fine while the camera pushes forward, because the history
// is then magnified and neighbouring pixels land on the same previous pixel --
// blocky, but stable. Backing up is the opposite: the world contracts, the
// previous frame was magnified relative to now, and adjacent pixels reproject
// more than one apart, so nearest sampling skips history pixels outright. That
// is undersampling, and it is why moving backwards looked so much worse than
// moving forwards.
//
// Each tap is kept only if it was looking at the same surface and the weights
// are renormalised over whichever survive, so a reprojection straddling a
// silhouette takes the side that matches rather than being rejected outright.
// One bounce ray's result: the radiance it brings back, and where it hit (t
// along the ray, -1 for sky) with the hit's normal -- a ReSTIR GI sample.
struct BounceHit {
    float3 lo;
    float t;
    float3 n;
};

struct BounceHistory {
    packed_float3 color;
    float len;
    float w;
};


// --- spatial reuse on disocclusion ---
//
// A pixel whose reprojection failed has nothing to average: it shows its raw
// one-or-two-sample estimate, and the a-trous -- whose phi_lum is 4/sqrt(len+1),
// so it filters hardest exactly where history is shortest -- turns that into a
// coarse blotch. Backing up produces a band of these along the bottom of the
// frame continuously, because the camera keeps revealing floor that has never
// accumulated anything. That band is what the streaks on the floor are.
//
// Its neighbours are not in that position. They have been accumulating for
// frames, on the same surface. Borrowing one is the same approximation the
// a-trous already makes -- that indirect light is low-frequency across a
// surface -- except it starts from a converged value rather than two samples.
//
// Reads neighbours' bounce_hist, which is last frame's and which nothing in
// this dispatch writes (the temporal pass writes bounce_hist_w), so it cannot
// see a neighbour half-updated.
struct BounceReuse {
    float3 color;
    bool ok;
};

// --- neighbourhood clamping ---
//
// The reprojection test is geometry only: same normal, same depth. It cannot
// tell a wall from the same wall in different light, so walking past a doorway
// hands a pixel a history that is bright where the surface is now shadowed, and
// the alpha floor then drags that error out over ~20 frames. That is the
// ghosting, and it is worst exactly where the contrast is.
//
// So the history is also checked against what the neighbourhood *currently*
// looks like, and pulled back inside it when it disagrees. Mean plus or minus
// gamma standard deviations rather than a min/max box: at one or two samples
// per pixel the extremes of a 3x3 are noise, and a box drawn round them is too
// wide to clamp anything.
//
// The statistics come from bounce_h, the pong slot, which holds this frame's
// raw samples and which nothing in this dispatch writes -- the same property
// that makes bounce_fill safe.
struct BounceBox {
    float3 mean;
    packed_float3 sd;
    float n;
};

// SHADOW_SOFTEN_TAPS is how many neighbours the penumbra filter gathers.
//
// This is a filter width, not a sample count in the sampling sense: every tap
// reads an *exact* visibility that some pixel already computed with a real ray.
// More taps make a smoother gradient, they do not reduce noise, because there is
// no noise to reduce. That is the whole reason this beats jittering the shadow
// ray, which could only ever produce TAPS+1 discrete levels and paid a BVH
// traversal for each one.
// Taps per 1D pass. Separability is what makes a wide radius affordable: this
// many per axis reaches SHADOW_SOFTEN_MAX_PX at a density a 2D disc would need
// its square to match.
constant uint SHADOW_SOFTEN_TAPS = 61u;

// TAPS and MAX_PX are a matched pair, and matching them is what removes the need
// to jitter. One more than twice MAX_PX means the comb steps at most one pixel
// at the widest radius, so it never skips a pixel and has nothing to alias
// against. An earlier version jittered the offsets per pixel to break up ridges,
// which was treating the symptom: neighbouring pixels then averaged different
// tap sets, and every penumbra carried noise at three times the dither floor —
// worst on grazing surfaces, where a shadow edge crosses the most geometry per
// pixel. Removing the jitter dropped that to the floor exactly.
//
// If MAX_PX is ever raised, raise TAPS with it or the comb starts skipping.
// Below MAX_PX the gathers take one tap per pixel instead (2r + 1): the comb
// would land several taps on each, -0.3 ms on office-sunset's sphere view
// (2026-10-29), image unchanged.

// SHADOW_SOFTEN_MAX_PX bounds the gather radius so a huge penumbra cannot turn
// this into a full-screen blur. It is a *shoulder*, not a clip — see
// shadow_radius().
constant float SHADOW_SOFTEN_MAX_PX = 30.0;

// Below this width the geometric penumbra is drawn exactly, with no compression
// at all. This is the range contact hardening lives in: an occluder touching a
// surface gives pen_px near zero and has to stay a hard edge, and anything that
// inflates small widths would soften every contact in the scene.
constant float SHADOW_SOFTEN_KNEE_PX = 4.0;

// The borrow that finds each pixel's radius samples the pen_px field, which is a
// smooth geometric quantity — it does not need one tap per pixel the way the
// fraction gather does. Every other pixel over the full reach is plenty.
constant uint SHADOW_RADIUS_TAPS = 31u;

// After the max, the radius field is blurred over a reach proportional to the
// radius being smoothed, capped here. Proportional is load-bearing: a fixed reach
// wider than the plateau it is smoothing averages that plateau with the zeros
// around it and shrinks it. At a fixed 9 px every small penumbra in the contact
// test fell under the 1 px cutoff and the scene came back with hard shadows.
// Smoothing each feature at its own scale leaves small radii intact and still
// spreads the large steps that cause seams.
//
// The max is a
// dilation: it produces a plateau at the full width across a shadow's footprint
// and drops to the local value in one pixel at the rim. That cliff is invisible
// on the shadow that *produced* it, because the gather's parabola weight is
// already zero there — but any *other* shadow crossing the rim gets blurred at
// two different widths on either side of an invisible line, which is exactly
// the seam that shows up wherever a soft and a hard shadow share a surface.
//
// Blurring after the max is what fixes it without the erosion a distance taper
// causes: a blur leaves the interior of a plateau untouched, so pixels beside a
// shadow keep the full radius and the exchange stays symmetric. Only the rim
// becomes a gradient.
// How far past its own width a shadow keeps handing its radius outward, as a
// fraction of that width, tapering linearly to nothing.
//
// The dilation's reach test used to be a step: a tap within `tp` of this pixel
// contributed its *entire* width, and one pixel further contributed none. The
// first tap to satisfy it therefore moved the radius the whole way at once. On
// the atrium ceiling the raw penumbra field ramps 0.3 -> 11 px over six pixels,
// which is a perfectly smooth boundary; the dilation turned that into a plateau
// extending sixteen pixels further out and ending in a *four*-pixel cliff, at a
// position set by nothing in the scene -- just where distance-to-the-wide-region
// first fell below that region's own width. That cliff is an iso-line of the
// penumbra field, so it draws a clean curve across the ceiling, and a coherent
// curve is visible far below the contrast at which a scattered pixel would be.
//
// Tapering past `tp` only *adds* radius where there was none, so the plateau
// inside `tp` -- which is what keeps the light exchange symmetric and the umbra
// from eroding -- is untouched.
constant float SHADOW_DILATE_FEATHER = 1.0;

// The widest radius a shadow will hand to a *lit* neighbour, as opposed to the
// widest it will gather at itself.
//
// The dilation's taper is the thing that has to fit: a tap contributes its full
// width out to `tp` and tapers to nothing at tp*(1+FEATHER), but the tap grid
// only reaches SHADOW_SOFTEN_MAX_PX. Above tp = MAX/(1+FEATHER) the taper lands
// off the end of the grid, so every tap in range sits inside the plateau and the
// borrowed radius is full width out to exactly MAX_PX and zero one pixel
// further. The feather exists to stop precisely that cliff; it had simply stopped
// applying to the widest shadows, where the drop is nearly the whole cap.
//
// What it drew: a soft-edged blob with a visible rim, 30 px around any patch
// whose width saturates the cap. The uplight on the office-sunset wall is the
// case that found it — the shade sits inside the lamp's authored 2 m emitter
// radius, so `gap` clamps to that radius, `pen` becomes the entire throw
// distance (1500-3000 px), and the compressed width pins at 29.7 across a patch
// of wall. Dilation then painted a 30 px halo of cap-width gather around the
// patch, ending in a cliff, and the gather pulled the shadow arc up into the lit
// wall inside it. That is a closed contour drawn on a flat wall by nothing in
// the scene, which is exactly the class of artifact the radius field is supposed
// not to have.
//
// Capping the *offer* rather than the taper keeps the fix in one place: a pixel
// still gathers at its own full width, and every borrowed width now has room for
// its whole taper inside the grid. Below the cap nothing changes at all, so the
// shadows that already looked right are untouched.
//
// A penumbra this wide has no edge the filter can draw in any case — 3000 px
// against a 30 px reach — so the 15 px it still hands out is already a token.
// The requirement is only that it not invent a boundary of its own.
//
// Written out rather than derived, because naga will not fold a const built from
// two other consts across the linked file. It is
// SHADOW_SOFTEN_MAX_PX / (1 + SHADOW_DILATE_FEATHER) = 30 / 2, and moves with
// either of them.
constant float SHADOW_DILATE_OFFER_PX = 15.0;

constant float SHADOW_RADIUS_SMOOTH_FRAC = 0.5;

constant float SHADOW_RADIUS_SMOOTH_MAX_PX = 9.0;

constant uint SHADOW_RADIUS_SMOOTH_TAPS = 9u;

// The blur fades in across this range of radii instead of switching on, so a
// penumbra narrowing toward sub-pixel does not pop as the camera moves.
constant float SHADOW_SOFTEN_FADE_LO = 1.0;

constant float SHADOW_SOFTEN_FADE_HI = 2.5;

constant float PENUMBRA_FILTER_EPS = 1e-4;

// Surface-continuity thresholds for the gather. MIN_DOT rejects a corner,
// DEPTH_REL is the slack added to the plane-consistent depth allowance, and
// MIN_NDV caps how much that allowance can grow at grazing angles before it
// would start accepting anything.
constant float SHADOW_SOFTEN_MIN_DOT = 0.85;

constant float SHADOW_SOFTEN_DEPTH_REL = 0.01;
// Below this the tap's view ray is nearly parallel to the surface and the plane
// prediction is unusable, so the tap is rejected rather than guessed at.
constant float SHADOW_SOFTEN_MIN_DENOM = 0.02;
