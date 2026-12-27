// scene.h -- what every kernel is handed: the scene argument buffer, the
// ray-tracing handles, and the handful of helpers that pin down the WGSL
// semantics this code was ported from.
//
// Bindless. The WGSL backend binds 30 buffers per kernel and the Metal limit is
// 31, which is the "binding wall" the docs keep running into. Here a kernel
// takes one argument buffer of device pointers, so adding a buffer is a field,
// not a bind slot. See docs/metal-transition.md.

#pragma once

#include <metal_stdlib>
#include <metal_raytracing>
using namespace metal;

// --- WGSL semantics -----------------------------------------------------------
//
// Matched to naga's lowering rather than to MSL's defaults, because parity is
// measured against the naga-generated backend and these are exactly the places
// the two languages disagree.

// WGSL float -> integer conversion saturates. A plain MSL cast of an
// out-of-range float (a negative value to uint, say) is undefined, and on this
// hardware silently differs. The bounds are naga's.
inline uint to_u32(float v) { return uint(clamp(v, 0.0f, 4294967000.0f)); }
inline uint to_u32(int v) { return uint(v); }
inline uint to_u32(uint v) { return v; }
inline uint to_u32(bool v) { return v ? 1u : 0u; }
inline int to_i32(float v) { return int(clamp(v, -2147483600.0f, 2147483500.0f)); }
inline int to_i32(int v) { return v; }
inline int to_i32(uint v) { return int(v); }
inline int to_i32(bool v) { return v ? 1 : 0; }
inline int2 to_i32(float2 v) { return int2(clamp(v, float2(-2147483600.0f), float2(2147483500.0f))); }
inline int3 to_i32(float3 v) { return int3(clamp(v, float3(-2147483600.0f), float3(2147483500.0f))); }
inline uint2 to_u32(float2 v) { return uint2(clamp(v, float2(0.0f), float2(4294967000.0f))); }

// WGSL integer division and remainder by zero are defined (the divisor is
// treated as 1). Used where the divisor is not a nonzero constant.
inline uint udiv(uint a, uint b) { return a / select(b, 1u, b == 0u); }
inline uint umod(uint a, uint b) { return a % select(b, 1u, b == 0u); }

#include "types.h"

// --- the scene argument buffer --------------------------------------------------

// One quarter-resolution texel of fxq_stab's history, margin included: the
// stabilised irradiance and its history length, the texel's surface (normal,
// view depth; w <= 0 for none), and where that surface was last frame in
// quarter-resolution texel coordinates (xy), at what view depth (z), and
// whether it was in view at all (w > 0). Two sets, by frame parity.
struct FxqTexel {
    float4 col;
    float4 geo;
    float4 prev;
};
static_assert(sizeof(FxqTexel) == 48, "host allocates 48 bytes per texel");

// One pixel's occlusion fractions for both soft-shadow channels: local lights
// (a) and the muted ones (m).
struct ShadowFracPair {
    packed_float3 a;
    packed_float3 m;
};
static_assert(sizeof(ShadowFracPair) == 24, "host allocates 24 bytes per pixel");

// ReSTIR GI (docs/restir-gi.md). A reservoir: its sample -- the bounce hit
// x2 (a direction for sky), its normal (zero for sky), the radiance leaving
// it -- the unbiased contribution weight W, the confidence c, and the id of the
// initial candidate it was shifted from (duplication map).
struct GiRes {
    float4 a;   // x2 or sky direction, W
    float4 b;   // Lo, c
    float4 n;   // n2 (0 for sky), id as float bits
};
static_assert(sizeof(GiRes) == 48, "host allocates 48 bytes per reservoir");
// A texel's receiver: the primary hit x1 (w: 1 if ReSTIR runs here), its normal,
// and the footprint criterion's right-hand side.
struct GiSurf {
    float4 x;
    float4 n;
};
static_assert(sizeof(GiSurf) == 32, "host allocates 32 bytes per receiver");

// Shadow visibility reuse (plans/shadow-visibility-reuse.md): one pixel's own
// diffuse hit last frame -- its world position, and in meta its normal
// (octahedral, 10 bits per axis in bits 0-19), how many slots it filled
// (bits 20-23; SV_NO_SURFACE for none) and which of them sv_edges found to
// disagree with a neighbour (bits 24-31).
struct SvGeo {
    packed_float3 pos;
    uint meta;
};
static_assert(sizeof(SvGeo) == 16, "host allocates 16 bytes per pixel");
// One AA tap's traced result, kept per pixel so a static frame can reuse it
// (supersample_edge): exactly the TraceResult fields supersample_edge reads.
// a.w is the task + 1 (0: nothing kept, or the tap touched something
// animated), b.w the frame it was traced in.
struct AaTapRec {
    float4 a;  // color, task + 1 (as_type)
    float4 b;  // refl, frame (as_type)
    float4 c;  // refr, lobe_d
    float4 d;  // lobe_n, sh.depth
    float4 e;  // ambient, -
    float4 f;  // sh.normal, -
    float4 g;  // sh.frac, -
    float4 h;  // sh.full, -
    float4 i;  // sh.frac_m, -
    float4 j;  // sh.full_m, -
};
static_assert(sizeof(AaTapRec) == 160, "host allocates 160 bytes per pixel");
// One fog texel's history: the accumulated in-scatter and transmittance, with
// the history length in geo.x (col.w is the transmittance); the ray's hit
// distance in geo.w (1e5 for sky), which is the history's sky-versus-surface
// gate. geo.yz are unused.
struct FogTexel {
    float4 col;
    float4 geo;
};
static_assert(sizeof(FogTexel) == 32, "host allocates 32 bytes per fog texel");
constant float FOG_STAB = 16.0f;       // history length standing still
constant float FOG_STAB_MOVE = 6.0f;   // ... and while the view moves
// The most lights the fog shadows per texel (Scene.fog_light_n picks how many
// of them are used). Kept here, not in trace.h: that file is included inside
// struct Tracer, where a constant would be a field.
constant uint FOG_MAX_LIGHTS = 4u;
// The most glass panes the fog's camera ray continues through before it treats
// the path as opaque (fog_path_end).
constant uint FOG_GLASS_MAX = 4u;
// How many points along its ray the march samples when picking the lights it
// shadows, so a light the camera is outside of but the ray crosses still
// counts.
constant uint FOG_PICK_PROBES = 3u;
// Boxes swept by blockers that moved since last frame, the most the host
// hands over (it merges the rest).
constant uint SV_DYN_MAX = 16u;

#include "clay_decl.h"

// --- live portals (plans/portals.md; sceneio/portal.go, metal/portal.go) -----
// One portal's link: the rigid transform that carries a point or direction
// through its opening to the other end's, as three rows (rotation in xyz,
// translation in w).
struct PortalRec {
    float4 r0;
    float4 r1;
    float4 r2;
};
static_assert(sizeof(PortalRec) == 48, "host packs 48 bytes per portal");
// One cell's environment: the levels portals join each keep their own sky and
// ambient light. Cells are laid out along X: slab.xy is the cell's [min, max)
// in X. misc: sky variant, body enabled, as_type body cos radius, body glow --
// the same values Params carries for a scene without cells.
struct CellEnv {
    float4 slab;
    float4 amb_sky;
    float4 amb_ground;
    float4 body_dir;
    float4 body_color;
    uint4 misc;
};
static_assert(sizeof(CellEnv) == 96, "host packs 96 bytes per cell");
constant uint PORTAL_MAX = 8u;   // scene.PortalMaxCount
constant uint CELL_MAX = 4u;     // scene.CellMaxCount
constant uint PORTAL_DEPTH = 3u; // scene.PortalMaxDepth
// How far past the far opening a ray restarts: clear of that opening's own
// (4 mm) box, so it does not go straight back through.
constant float PORTAL_STEP = 0.01f;

// A shadow ray trace_main put off (q_push in shade.h): shadow_rays traces it,
// shadow_apply adds its light to the pixel. Once traced, d.xy holds the answer
// (blocker distance, transmittance).
struct ShadowRay {
    packed_float3 o;
    float tmax;                  // the light's distance
    packed_float3 d;
    uint slot;                   // sv_slot entry to answer into, ~0u: none
};
static_assert(sizeof(ShadowRay) == 32, "ShadowRay");

struct ShadowRayLight {
    packed_float3 total;         // light it brings if clear: raw for SQ_OWN, else weighted for the pixel
    float light_r;
    float vote;                  // shadow_aux_note's weight_scale
    uint key;                    // sv_light_key for slot
    uint next;                   // the pixel's next listed ray, ~0u: last
    uint flags;                  // SQ_*, SHR_* source in the low bits
};
static_assert(sizeof(ShadowRayLight) == 32, "ShadowRayLight");

// The pixel's own hit's shadow accumulators (tracer_state.h sh_*) as trace_main
// left them, for shadow_apply to finish.
struct ShadowRayOwn {
    float4 weight_px;            // the hit's weight in the pixel; pixel_world_size there
    float4 full_sum;
    float4 deficit_w;
    float4 full_sum_m;
    float4 deficit_w_m;
};
// sv_shadow's "not known yet": no blocker distance is below -1.
constant float SQ_POSTPONE = -2.0f;
constant uint SQ_SRC_MASK = 15u;
constant uint SQ_OWN = 16u;      // recorded for the penumbra filter
constant uint SQ_REFL = 32u;     // in the held-out reflection
constant uint SQ_REFR = 64u;     // in the held-out refraction

struct Scene {
#include "scene_bindings.h"

    // Shared by every tracing kernel. Written as MTLResourceIDs, refreshed
    // whenever a rebuild replaces the structures.
    raytracing::primitive_acceleration_structure geom_accel;    // offset 240
    raytracing::primitive_acceleration_structure blocker_accel; // offset 248

    // What arrayLength(&aa_list) returned. An argument buffer pointer carries
    // no length, and aa_classify's bound on this one is semantic: past it,
    // threads read uninitialised task entries and write them to the frame.
    uint aa_list_len;                                          // offset 256

    // --- MetalFX quarter-resolution bounce (bounce_quarter) ---------------------
    // Nonzero when MetalFX denoises the bounce this frame: bounce_quarter
    // gathers one sample per 2x2 block into the low-resolution G-buffer below,
    // MetalFX denoises it 1:1, and bounce_resolve upsamples fx_out per surface.
    uint fx_on;                                                // offset 260
    texture2d<float, access::write> fx_color;                  // offset 264
    texture2d<float, access::write> fx_depth;                  // offset 272
    texture2d<float, access::write> fx_motion;                 // offset 280
    texture2d<float, access::write> fx_normal;                 // offset 288
    texture2d<float, access::write> fx_diffuse;                // offset 296
    texture2d<float, access::write> fx_specular;               // offset 304
    texture2d<float, access::write> fx_rough;                  // offset 312
    texture2d<float, access::read> fx_out;                     // offset 320
    // The reactive mask: 1 where a texel is new to view, so MetalFX discards
    // history it does not have instead of sampling it off-screen.
    texture2d<float, access::write> fx_reactive;               // offset 328
    // Frame interpolation's guides (fi_gbuffer): the primary hit's reversed-Z
    // depth and its motion to the previous frame, full resolution.
    texture2d<float, access::write> fi_depth;                  // offset 336
    texture2d<float, access::write> fi_motion;                 // offset 344
    // The previous camera, for motion vectors (fx_reproject). Written every
    // frame: the packer's prev_* only while the bounce's temporal flag is on.
    float4 fx_prev_pos;                                        // offset 352
    float4 fx_prev_fwd;                                        // offset 368
    float4 fx_prev_right;                                      // offset 384
    float4 fx_prev_up;                                         // offset 400
    // Temporal gradients (fxq_grad): FXQ_GRAD_SLOT float4s per 4x4 tile of
    // samples, two sets by frame parity.
    device float4* fxq_grad;                                   // offset 416
    // fxq_stab's history: two sets of every quarter-resolution texel, margin
    // included.
    device FxqTexel* fxq_hist;                                 // offset 424
    // The quarter image's margin beyond the screen, in quarter-resolution
    // pixels per side. The host sizes the quarter textures from it.
    uint fx_guard;                                             // offset 432
    // fxq_stab's history lengths standing still and while a texel moves a
    // quarter-resolution pixel a frame or more (16 and 8 by default); 0 turns
    // it off. RT_FXQ_STAB and RT_FXQ_STAB_MOVE on the host.
    float fxq_stab;                                            // offset 436
    float fxq_stab_move;                                       // offset 440
    // fxq_stab's clamp radius standing still, in texels: history is held to
    // the (2r+1)^2 range of MetalFX's answer around it. 0 clamps only in
    // motion (3x3). RT_FXQ_STAB_CLAMP on the host.
    uint fxq_stab_clamp;                                       // offset 444
    // The bounce image's block, in full-resolution pixels per sample on each
    // axis (1 or 2): 2x2 is quarter resolution, the default. RT_FXQ_RES on
    // the host (4, 2 or 1: pixels per sample).
    uint fxq_kx;                                               // offset 448
    uint fxq_ky;                                               // offset 452
    // fxq_stab: 1 clamps history to MetalFX's neighbourhood while a texel
    // moves too (RT_FXQ_STAB_MCLAMP=1); 0, the default, does not.
    uint fxq_stab_mclamp;                                      // offset 456
    // ReSTIR GI: 0 off, 1 initial RIS + temporal reuse, 2 + paired spatial
    // reuse, 3 + duplication map. RT_GI on the host.
    uint gi_mode;                                              // offset 460
    // Reservoirs and receivers, two sets by frame parity (the final ones, which
    // next frame's temporal pass reads); this frame's working reservoirs; the
    // paired shifts (GI_PAIRS float4s per texel); the duplication map; the
    // pairing textures, packed (GI_PTEX_*), as int16 dx, dy.
    device GiRes* gi_res;                                      // offset 464
    device GiSurf* gi_surf;                                    // offset 472
    device GiRes* gi_tmp;                                      // offset 480
    device float4* gi_pair;                                    // offset 488
    device float* gi_dup;                                      // offset 496
    device uint* gi_ptex;                                      // offset 504
    // This frame's transform of each pairing texture: offset x (bits 0-11),
    // offset y (12-23), flip x (24), flip y (25), transpose (26).
    uint gi_xf[3];                                             // offset 512
    float gi_ccap;                                             // offset 524
    // Spatial partners used (1..GI_PAIRS; RT_GI_K), and where visibility is
    // tested (RT_GI_VIS): 1 in every shift (unbiased), 0 only for the sample
    // spatial reuse selects (one ray, or none when the texel keeps its own).
    uint gi_k;                                                 // offset 528
    uint gi_vis;                                               // offset 532
    // Spatial reuse only below this confidence after temporal reuse
    // (RT_GI_SP_C): a texel with history has little to gain from its
    // neighbours (no still-frame gain was measured), one without -- new to
    // view, disoccluded, correlated (the duplication map lowers its cap) --
    // has everything to gain. 0 runs it everywhere.
    float gi_sp_c;                                             // offset 536
    // Adaptive AA switches (AA_MODE_*, msl/trace_decl.h).
    uint aa_mode;                                              // offset 540
    // The soft-shadow filter's neighbour reads, packed per pixel by
    // shadow_pack so a tap does not pull a 288-byte ShadowAux record for the
    // few floats it uses: normal + depth (the same-surface test), the penumbra
    // widths, the radius passes' row result, and the occlusion fractions before
    // and after the row gather. Each pass writes only buffers its own
    // neighbours do not read.
    device float4* sf_geo;                                     // offset 544
    device float2* sf_pen;                                     // offset 552
    device float2* sf_r;                                       // offset 560
    device ShadowFracPair* sf_frac;                            // offset 568
    device ShadowFracPair* sf_frac_h;                          // offset 576
    // Shadow visibility reuse: each pixel's shadow-ray answers, carried to the
    // next frame (plans/shadow-visibility-reuse.md). Two sets by sv_frame's
    // parity for the pixel's own hit (0, 1), two for its first secondary
    // diffuse hit (2, 3; sv_layer). sv_slot holds SV_SLOTS planes of sv_px entries per set: a light
    // key (0 empty) and the nearest-blocker distance's bits (negative for
    // unblocked). sv_geo is the surface each pixel's slots belong to.
    device uint2* sv_slot;                                     // offset 584
    device SvGeo* sv_geo;                                      // offset 592
    // sv_write: trace_main fills this frame's set. sv_read: last frame's set
    // holds this scene and this grid, so it may be read. One bit each per
    // record: bit 0 the own hit, bit 1 the secondary hit.
    uint sv_write;                                             // offset 600
    uint sv_read;                                              // offset 604
    uint sv_frame;                                             // offset 608
    uint sv_px;                                                // offset 612
    // Every 8x8 tile re-traces all its lights one frame in sv_refresh (0 never).
    uint sv_refresh;                                           // offset 616
    // Boxes in sv_dyn (min, max pairs).
    uint sv_dyn_n;                                             // offset 620
    // Last frame's camera, for reprojecting a hit into last frame's pixels.
    float4 sv_prev_pos;                                        // offset 624
    float4 sv_prev_fwd;                                        // offset 640
    float4 sv_prev_right;                                      // offset 656
    float4 sv_prev_up;                                         // offset 672
    float4 sv_dyn[2 * SV_DYN_MAX];                             // offset 688
    // AA tap reuse (aa_mode & AA_MODE_REUSE): one record per pixel, the frame
    // counter, and the first frame since anything changed -- a record traced
    // before it is stale.
    device AaTapRec* aa_cache;                                 // offset 1200
    uint aa_frame;                                             // offset 1208
    uint aa_since;                                             // offset 1212
    // MetalFX AA (View.MetalFXAA): this frame's primary-ray offset from the
    // pixel centre, in pixels, and whether it applies. trace_main and
    // fi_gbuffer shoot through it; MetalFX's temporal scaler is told it.
    float2 taa_jitter;                                         // offset 1216
    uint taa_on;                                               // offset 1224
    // What MetalFX AA's jitter may change (RT_TAA_STABLE): 0 everything;
    // 1 not the glossy lobes' seed (lobe_seed); 2 nor the shading of a pixel
    // whose centre and jittered rays meet the same surface (trace_main).
    // The low two bits are that level; bit 4 also traces a blurred primary
    // glossy lobe from the pixel centre (lobe_from_centre).
    uint taa_stable;                                           // offset 1228
    // write_pixel stores the linear colour into taa_in, and taa_post reads
    // MetalFX's linear result from taa_res.
    texture2d<float, access::write> taa_in;                    // offset 1232
    texture2d<float, access::read> taa_res;                    // offset 1240
    // MetalFX's reactive mask, written by fi_gbuffer, and each pixel's
    // motion again for taa_post's motion-adaptive sharpening (taa_sharp,
    // RT_TAA_SHARP).
    texture2d<float, access::write> taa_react;                 // offset 1248
    texture2d<float, access::read> taa_mv;                     // offset 1256
    // taa_post's quantization hysteresis, in quantization steps (RT_TAA_HYST;
    // 0 off): see taa_hold.
    float taa_hyst;                                            // offset 1264
    float taa_sharp;                                           // offset 1268
    // taa_res is this many times the frame's size (2 by default;
    // RT_TAA_2X=0 gives 1), and taa_post box-filters it back down.
    uint taa_scale;                                            // offset 1272
    // Reactivity inside the boxes moved objects swept this frame (sv_dyn),
    // for pixels that see the static background there, where the object's
    // old image lingers in history (RT_TAA_DYN_BG). On the object itself its
    // motion vectors already find its history.
    float taa_dyn_bg;                                          // offset 1276
    // Object motion. Last frame's prims and instance records (the host copies
    // both at the end of every frame; indices are stable while the scene is
    // not rebuilt), valid this frame when mot_ok; and each pixel's world-space
    // motion, written by trace_main: where its primary hit point was last
    // frame, minus where it is. Zero for static geometry and the sky. Every
    // temporal pass reprojects hp + motion through the previous camera.
    device const Prim* prev_prims;                             // offset 1280
    device const InstanceRecord* prev_inst;                    // offset 1288
    device float4* motion_ws;                                  // offset 1296
    uint mot_ok;                                               // offset 1304
    // gbuf_show's channel (View.GBufferView): 0 off, 1 albedo, 2 normal,
    // 3 depth, 4 motion.
    uint gbuf_view;                                            // offset 1308
    // Paired change measurement (RT_FXQ_PAIR): every on-screen quarter
    // texel's bounce sample kept whole (fxq_rep: 4 float4s, two sets by frame
    // parity, as fxq_grad's), and on a frame where something moved
    // (fxq_pair_live) replayed against the new scene by fxq_pairs into
    // fxq_pair (new luminance, old luminance). Same rays and clock, so new
    // equals old where nothing changed; where a moving object changed the
    // light, the measured ratio (FXQ_PAIR_R, FXQ_PAIR_REACT) makes the quarter
    // denoiser drop its history there -- the trail lived in that history --
    // and rescales fxq_stab's.
    device float4* fxq_rep;                                    // offset 1312
    device float2* fxq_pair;                                   // offset 1320
    uint fxq_pair_on;                                          // offset 1328
    uint fxq_pair_live;                                        // offset 1332
    // Each pixel's last dithered colour before quantization (w > 0: set).
    // MetalFX's result moves a little with the jitter phase even where the
    // input does not, and the 15-bit quantization turned that into whole-
    // level flips -- a speckle on dark walls. taa_post keeps the held colour
    // until the new one is taa_hyst steps away from it.
    device float4* taa_hold;                                   // offset 1336
    // Bounce-trail diagnosis (RT_TRAIL_AB), bits: 1 primary rays skip the
    // dynamic bodies' structure (disocclusion test), 2 bounce rays skip it
    // (occlusion change test). See docs/metal-pure.md.
    uint trail_ab;                                             // offset 1344
    // Moving bodies (RT_DYN_SKIP). dyn_fade holds, per prims[] index, how
    // much a primitive counts as moving: 1 while it moves, falling to 0 over
    // DYN_FADE_FRAMES after it stops, 0 for everything static. A bounce ray
    // skips a primitive with that probability, so the bounce behind a moving
    // body never changes and the denoiser has nothing to lag behind; a body
    // that stops fades back in as an occluder. dyn_proxy lists the moving
    // primitives (x: prims[] index, y: the fade's bits) whose occlusion
    // bounce_resolve puts back analytically, every frame and without
    // history (dyn_proxy_blocked). Null / 0 when nothing moves.
    device const float* dyn_fade;                              // offset 1352
    device const uint2* dyn_proxy;                             // offset 1360
    uint dyn_proxy_n;                                          // offset 1368
    // What each proxy blocks: the light arriving at its centre, as an
    // octahedral map of DYN_PROBE_RES^2 float4 bins (rgb sum, ray count).
    // bounce_quarter traces it (dyn_probe_ray), bounce_resolve reads it
    // (dyn_probe_at); the host zeroes it before every frame.
    device atomic_float* dyn_probe;                            // offset 1376
    // Moving bodies get a denoiser of their own (RT_FXQ_BEHIND=0 turns this
    // off). Where a quarter texel is on a moving body, bounce_quarter hands
    // fx_* the static surface behind it, so that history never holds the body
    // and has nothing of it to leave behind; fxm_* gets the full G-buffer,
    // bodies included (fxq_mov_only: the bodies alone, empty texels
    // elsewhere), and fx_quarter_upsample reads fxm_out for the bodies' pixels.
    uint fxq_behind;                                           // offset 1384
    uint fxq_mov_only;                                         // offset 1388
    texture2d<float, access::write> fxm_color;                 // offset 1392
    texture2d<float, access::write> fxm_depth;                 // offset 1400
    texture2d<float, access::write> fxm_motion;                // offset 1408
    texture2d<float, access::write> fxm_normal;                // offset 1416
    texture2d<float, access::write> fxm_diffuse;               // offset 1424
    texture2d<float, access::write> fxm_specular;              // offset 1432
    texture2d<float, access::write> fxm_rough;                 // offset 1440
    texture2d<float, access::read> fxm_out;                    // offset 1448
    texture2d<float, access::write> fxm_reactive;              // offset 1456
    // A bounce ray shades its hit with the surface's albedo capped at 1
    // (bounce_ray_hit): a lamp shade made to glow with albedo > 1 (8 on
    // art-deco-sphere-lamp) reflects 8x its own light into the bounce, a
    // tiny source sampled by one ray in thousands -- speckles on distant
    // thin geometry. RT_BOUNCE_ALB_CAP=0 turns it off.
    uint bounce_alb_cap;                                       // offset 1464
    uint bounce_alb_cap_pad;                                   // offset 1468 (alignment)
    // --- volumetric fog (msl/trace.h's fog_march, 2026-10-19) ----------------
    // A homogeneous participating medium along camera rays. fog_tex is the
    // quarter-resolution result, one float4 a texel: rgb in-scattered radiance,
    // w the transmittance to the integration end (so a surface beyond the
    // visibility distance is fully fogged). fog_scatter is the scattering
    // coefficient's colour (sigma_s, per unit length) with the
    // Henyey-Greenstein g in w; fog_density is sigma_t; fog_t_vis the distance
    // the march and secondary rays are cut at (max_tau / sigma_t);
    // fog_vis_every how many march steps share one shadow ray. fog_attenuate
    // also attenuates direct light and bounce rays by the medium, which is what
    // makes the truncations exact rather than a look change.
    device float4* fog_tex;                                    // offset 1472
    uint fog_w;                                                // offset 1480
    uint fog_h;                                                // offset 1484
    float4 fog_scatter;                                        // offset 1488
    float fog_density;                                         // offset 1504
    float fog_t_vis;                                           // offset 1508
    uint fog_steps;                                            // offset 1512
    uint fog_vis_every;                                        // offset 1516
    uint fog_on;                                               // offset 1520
    uint fog_attenuate;                                        // offset 1524
    // Full-resolution pixels per fog texel (1 or 2; RT_FOG_RES).
    uint fog_res;                                              // offset 1528
    // History invalid this frame: the scene was rebuilt or the medium's
    // parameters changed. Deliberately not a moving body or an animated light.
    uint fog_reset;                                            // offset 1532
    // Two parity sets of every fog texel's history, for the reprojected EMA.
    device FogTexel* fog_hist;                                 // offset 1536
    // Frames since that history was reset. The march's jitter and the parity of
    // the two history sets come from this, not from bounce_frame(): that counter
    // only advances while the bounce is on (bounceHistory.apply), and the bounce
    // is off by default, so the fog would jitter identically every frame and
    // read a parity set nothing ever wrote.
    uint fog_frame;                                            // offset 1544
    // How many lights the fog shadows per texel, 1..FOG_MAX_LIGHTS (2 by
    // default; RT_FOG_LIGHTS). The others are left out of the in-scatter
    // entirely rather than summed unshadowed, which is what leaked light
    // through walls.
    uint fog_light_n;                                          // offset 1548
    // --- claymation face (msl/clay.h, clayface; 2026-11-15) -------------------
    // The SDF face and its ClayFrame, written whole by the host every frame
    // (mtl_clay). clay.on is 0 for every scene without [clay_face].
    ClayFace clay;                                             // offset 1552
    // --- live portals (trace.h ray_color's portal continuation). portal_n 0: no portals, and
    // cell_n 0: one environment, Params'. Written whole by the host (mtl_portals).
    uint portal_n;                                             // offset 6288
    uint cell_n;                                               // offset 6292
    uint portal_pad0;                                          // offset 6296
    uint portal_pad1;                                          // offset 6300
    PortalRec portals[PORTAL_MAX];                             // offset 6304
    CellEnv cells[CELL_MAX];                                   // offset 6688
    // The frame both acceleration structures are built in
    // (webgpu.AccelPack.GroupRotations): rows world -> structure, a pure
    // rotation, used only if accel_rot[0].w is nonzero.
    float4 accel_rot[3];                                       // offset 7072
    // The postponed shadow rays (ShadowRay): the rays and their lights, how
    // many were asked for, each pixel's list head and own-hit record, and room.
    device ShadowRay* sq_ray;
    device ShadowRayLight* sq_light;
    device atomic_uint* sq_n;
    device uint* sq_head;
    device ShadowRayOwn* sq_own;
    uint sq_cap;
    uint sq_pad;
    // The floral wallpaper's tile (internal/texture/floral.go), if a scene
    // names it: coverage of vine, leaf and petal, and a tone.
    texture2d<float, access::sample> floral;                   // offset 7168
    ulong floral_pad;
};
// What a nearest-hit ray may meet (NearPayload.mask): the dynamic bodies are
// RT_MASK_DYN, everything else RT_MASK_STATIC.
constant uint RT_MASK_STATIC = 1u;
constant uint RT_MASK_DYN = 2u;

// Irradiance floor for relative changes (linear).
constant float FXQ_FLOOR = 0.01f;
// fxq_stab: what counts as the same surface in last frame's history (normals
// within ~25 degrees, view depth within 5%), and the motion, in quarter-
// resolution pixels a frame, at which a texel is fully "moving": its history
// is the short one and clamped to MetalFX's neighbourhood.
constant float FXQ_STAB_MIN_DOT = 0.9f;
constant float FXQ_STAB_DEPTH_REL = 0.05f;
constant float FXQ_STAB_MOVE_PX = 1.0f;
// Temporal gradients (fxq_grad): the tile edge in quarter-resolution samples,
// float4s per tile, and the relative change below which nothing is done and
// above which history is dropped entirely (linear ramp between).
constant uint FXQ_GRAD_TILE = 4u;
constant uint FXQ_GRAD_SLOT = 4u;
constant float FXQ_GRAD_LO = 0.02f;
constant float FXQ_GRAD_HI = 0.1f;
// ReSTIR GI: spatial partners per texel, and the pairing textures' sizes (each
// different, so their repeats do not line up) and offsets into gi_ptex.
constant uint GI_PAIRS = 3u;
constant uint GI_PTEX_W0 = 254u;
constant uint GI_PTEX_W1 = 230u;
constant uint GI_PTEX_W2 = 210u;
// The footprint criterion's c / 100 (Lin et al. 2026, c = 0.02), and the
// duplication map's lower confidence cap and sensitivity.
constant float GI_FOOTPRINT_C = 0.0002f;
constant float GI_CCAP_MIN = 1.0f;
constant float GI_DUP_ALPHA = 0.1f;
// The duplication map's window, per side, in quarter-resolution texels (9x9,
// the paper's 17x17 at full resolution).
constant int GI_DUP_R = 4;

// Shadow visibility reuse. Slots per pixel: a light past the eighth one a hit
// traces is traced every frame. SV_NO_SURFACE in SvGeo's count field: the pixel
// had no diffuse hit of its own.
constant uint SV_SLOTS = 8u;
constant uint SV_NO_SURFACE = 15u;
constant uint SV_COUNT_SHIFT = 20u;
constant uint SV_EDGE_SHIFT = 24u;
// What counts as last frame's record of this surface point, once the camera
// moved: normals within ~8 degrees, the old point within a quarter pixel of
// this surface's plane and within 1.5 pixels of the new point along it.
constant float SV_MIN_DOT = 0.99f;
constant float SV_PLANE_PX = 0.25f;
constant float SV_LATERAL_PX = 1.5f;
constant float SV_SAME_PX = 0.05f; // nearer than this is the same point
// 4x4 Bayer order: the tiles refreshing together on a frame are spread out.
constant uint SV_BAYER[16] = {0u, 8u, 2u, 10u, 12u, 4u, 14u, 6u, 3u, 11u, 1u, 9u, 15u, 7u, 13u, 5u};

// The projection MetalFX is handed (renderer.go's fxMatrices builds the same
// one). Reversed-Z, MetalFX's default: 1 at the near plane, 0 at the far one.
constant float FX_NEAR = 0.05f;
constant float FX_FAR = 4000.0f;

// Intersection function tables are created from a pipeline and valid only for
// it, so each tracing kernel is handed its own. Everything else is shared.
struct RTTables {
    raytracing::intersection_function_table<> geom_table;
    raytracing::intersection_function_table<> blocker_table;
};

// The blocker walk's running state. The intersection function is the only
// place that sees every occluder along a shadow ray, so glass accumulation
// happens there rather than at the call site.
struct ShadowPayload {
    float trans;
    float nearest;
};

// rt_nearest's payload: skip_u >= 0 makes prim_isect skip a primitive whose
// dyn_fade exceeds it (a bounce ray past a moving body); < 0 skips nothing.
struct NearPayload {
    float skip_u;
    uint mask; // RT_MASK_*
};

// The most moving primitives whose occlusion is put back (host: dynProxyMax),
// and how each is shaped: a box or cylinder becomes the ellipsoid with the
// same silhouette area (2 / sqrt(pi) times the half extents).
constant uint DYN_PROXY_MAX = 64u;
constant float DYN_PROXY_SCALE = 1.128f;
// Rays per proxy probe, along the same spherical Fibonacci set every frame,
// so a still scene gives a still probe, and the probe's octahedral map edge.
// A bin is about 0.2 sr: a body hides light from a cone that narrow, and an
// ambient cube (tried first) smeared the bright wall into every direction.
constant uint DYN_PROBE_RAYS = 512u;
constant uint DYN_PROBE_RES = 8u;
// dyn_proxy_blocked: the share below which a proxy is too far to matter, and
// how far out along each semi-axis it looks up the probe.
constant float DYN_PROXY_MIN_SHARE = 1e-3f;
constant float DYN_PROXY_SPREAD = 0.6f;
// The world motion a frame (m) from which fxq_on_mover counts a surface as
// moving.
constant float FXQ_MOVER_MIN = 1e-4f;

static_assert(__builtin_offsetof(Scene, aa_list_len) == 256, "host writes aa_list_len at 256");
static_assert(__builtin_offsetof(Scene, fx_on) == 260, "host writes fx_on at 260");
static_assert(__builtin_offsetof(Scene, fx_color) == 264, "host writes fx texture IDs from 264");
static_assert(__builtin_offsetof(Scene, fx_reactive) == 328, "host writes fx_reactive at 328");
static_assert(__builtin_offsetof(Scene, fi_depth) == 336, "host writes fi_depth at 336");
static_assert(__builtin_offsetof(Scene, fx_prev_pos) == 352, "host writes the previous camera from 352");
static_assert(__builtin_offsetof(Scene, fxq_grad) == 416, "host writes fxq_grad at 416");
static_assert(__builtin_offsetof(Scene, fxq_hist) == 424, "host writes fxq_hist at 424");
static_assert(__builtin_offsetof(Scene, fx_guard) == 432, "host writes fx_guard at 432");
static_assert(__builtin_offsetof(Scene, fxq_stab) == 436, "host writes fxq_stab at 436");
static_assert(__builtin_offsetof(Scene, fxq_stab_clamp) == 444, "host writes fxq_stab_clamp at 444");
static_assert(__builtin_offsetof(Scene, fxq_kx) == 448, "host writes fxq_kx at 448");
static_assert(__builtin_offsetof(Scene, fxq_stab_mclamp) == 456, "host writes fxq_stab_mclamp at 456");
static_assert(__builtin_offsetof(Scene, gi_mode) == 460, "host writes gi_mode at 460");
static_assert(__builtin_offsetof(Scene, gi_res) == 464, "host writes gi pointers from 464");
static_assert(__builtin_offsetof(Scene, gi_xf) == 512, "host writes gi_xf at 512");
static_assert(__builtin_offsetof(Scene, gi_ccap) == 524, "host writes gi_ccap at 524");
static_assert(__builtin_offsetof(Scene, gi_k) == 528, "host writes gi_k at 528");
static_assert(__builtin_offsetof(Scene, aa_mode) == 540, "host writes aa_mode at 540");
static_assert(__builtin_offsetof(Scene, sf_geo) == 544, "host writes the soft-shadow tap buffers from 544");
static_assert(__builtin_offsetof(Scene, sv_slot) == 584, "host writes the shadow reuse buffers from 584");
static_assert(__builtin_offsetof(Scene, sv_write) == 600, "host writes the shadow reuse flags from 600");
static_assert(__builtin_offsetof(Scene, sv_prev_pos) == 624, "host writes the shadow reuse camera from 624");
static_assert(__builtin_offsetof(Scene, sv_dyn) == 688, "host writes the moved blocker boxes from 688");
static_assert(__builtin_offsetof(Scene, aa_cache) == 1200, "host writes the AA tap cache from 1200");
static_assert(__builtin_offsetof(Scene, taa_jitter) == 1216, "host writes taa_jitter at 1216");
static_assert(__builtin_offsetof(Scene, taa_in) == 1232, "host writes taa_in at 1232");
static_assert(__builtin_offsetof(Scene, taa_react) == 1248, "host writes taa_react at 1248");
static_assert(__builtin_offsetof(Scene, prev_prims) == 1280, "host writes prev_prims at 1280");
static_assert(__builtin_offsetof(Scene, fxq_rep) == 1312, "host writes fxq_rep at 1312");
static_assert(__builtin_offsetof(Scene, taa_hold) == 1336, "host writes taa_hold at 1336");
static_assert(__builtin_offsetof(Scene, trail_ab) == 1344, "host writes trail_ab at 1344");
static_assert(__builtin_offsetof(Scene, dyn_fade) == 1352, "host writes dyn_fade at 1352");
static_assert(__builtin_offsetof(Scene, dyn_probe) == 1376, "host writes dyn_probe at 1376");
static_assert(__builtin_offsetof(Scene, fxq_behind) == 1384, "host writes fxq_behind at 1384");
static_assert(__builtin_offsetof(Scene, fxm_color) == 1392, "host writes the fxm texture IDs from 1392");
static_assert(__builtin_offsetof(Scene, fxm_reactive) == 1456, "host writes fxm_reactive at 1456");
static_assert(__builtin_offsetof(Scene, bounce_alb_cap) == 1464, "host writes bounce_alb_cap at 1464");
static_assert(__builtin_offsetof(Scene, fog_tex) == 1472, "host writes fog_tex at 1472");
static_assert(__builtin_offsetof(Scene, fog_w) == 1480, "host writes fog_w at 1480");
static_assert(__builtin_offsetof(Scene, fog_scatter) == 1488, "host writes fog_scatter at 1488");
static_assert(__builtin_offsetof(Scene, fog_density) == 1504, "host writes fog_density at 1504");
static_assert(__builtin_offsetof(Scene, fog_steps) == 1512, "host writes fog_steps at 1512");
static_assert(__builtin_offsetof(Scene, fog_on) == 1520, "host writes fog_on at 1520");
static_assert(__builtin_offsetof(Scene, fog_hist) == 1536, "host writes fog_hist at 1536");
static_assert(__builtin_offsetof(Scene, fog_frame) == 1544, "host writes fog_frame at 1544");
static_assert(__builtin_offsetof(Scene, fog_light_n) == 1548, "host writes fog_light_n at 1548");
static_assert(__builtin_offsetof(Scene, clay) == 1552, "host writes the clay face at 1552");
static_assert(__builtin_offsetof(Scene, accel_rot) == 7072, "host writes accel_rot at 7072");
static_assert(__builtin_offsetof(Scene, sq_ray) == 7120, "sq_ray");
static_assert(__builtin_offsetof(Scene, floral) == 7168, "host writes floral at 7168");
static_assert(sizeof(Scene) == 7184, "host allocates 7184 bytes");
