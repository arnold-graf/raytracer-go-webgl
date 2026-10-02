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

// One cell of the quarter-resolution bounce's world-space irradiance cache
// (fxq_cache_*): a hash-grid entry keyed by position, normal direction and size
// level. The atomics are this frame's splats; the rest is the cell's history.
struct FxqCell {
    atomic_uint key;         // 0 = empty
    uint life;               // frames left without a splat before it is freed
    atomic_float acc_r, acc_g, acc_b;
    atomic_uint acc_n;       // raw samples splatted this frame
    atomic_float fx_r, fx_g, fx_b;
    atomic_uint fx_n;        // MetalFX answers splatted this frame
    atomic_uint chg;         // largest measured change this frame, float bits
    float mean_r, mean_g, mean_b, n;   // running mean of the raw samples
    float cur_r, cur_g, cur_b;         // this frame's MetalFX average
    // A new cell's seed: the slot and key of the same sample's cell at the
    // other level (fxq_cache_update), ~0u for none.
    uint seed, seed_key;
};
static_assert(sizeof(FxqCell) == 80, "host allocates 80 bytes per cell");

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

struct Scene {
#include "scene_bindings.h"

    // Shared by every tracing kernel. Written as MTLResourceIDs, refreshed
    // whenever a rebuild replaces the structures.
    raytracing::instance_acceleration_structure geom_accel;    // offset 240
    raytracing::instance_acceleration_structure blocker_accel; // offset 248

    // What arrayLength(&aa_list) returned. An argument buffer pointer carries
    // no length, and aa_classify's bound on this one is semantic: past it,
    // threads read uninitialised task entries and write them to the frame.
    uint aa_list_len;                                          // offset 256

    // --- MetalFX (metal-transition.md milestone 0) ---------------------------
    // Nonzero when MetalFX reconstructs this frame: 1 the denoised scaler (in
    // place of the bounce filters), 2 the diagnostic bypass, 3 the plain
    // temporal scaler (temporal AA; the bounce keeps its filters), 4 the
    // denoised scaler on the bounce alone (in place of its filters, with no
    // jitter, so everything else is today's frame; see fx_bounce_in), 5 the
    // same at quarter resolution, upscaled 2x (see bounce_quarter). Then
    // trace_main jitters its primary ray by fx_jitter (pixels, [-0.5, 0.5]) and
    // writes the G-buffer below, and fx_present replaces the frame's own
    // tonemap with one applied to MetalFX's output.
    uint fx_on;                                                // offset 260
    float2 fx_jitter;                                          // offset 264
    texture2d<float, access::write> fx_color;                  // offset 272
    texture2d<float, access::write> fx_depth;                  // offset 280
    texture2d<float, access::write> fx_motion;                 // offset 288
    texture2d<float, access::write> fx_normal;                 // offset 296
    texture2d<float, access::write> fx_diffuse;                // offset 304
    texture2d<float, access::write> fx_specular;               // offset 312
    texture2d<float, access::write> fx_rough;                  // offset 320
    texture2d<float, access::read> fx_out;                     // offset 328

    // MetalFX mode's own frame index and previous camera. It cannot borrow the
    // bounce filter's (params.bounce_temporal, params.prev_*): the packer only
    // writes those while that filter is on, and MetalFX mode turns it off.
    // Borrowing them froze the bounce sampler -- the same samples every frame,
    // which a temporal accumulator cannot average away -- and zeroed the
    // previous camera the motion vectors reproject through.
    uint fx_frame;                                             // offset 336
    float4 fx_prev_pos;                                        // offset 352
    float4 fx_prev_fwd;                                        // offset 368
    float4 fx_prev_right;                                      // offset 384
    float4 fx_prev_up;                                         // offset 400
    texture2d<float, access::write> fx_overlay;                // offset 416
    // Quarter-resolution bounce's reactive mask: 1 where a pixel is new to
    // view, so MetalFX discards history it does not have instead of sampling
    // it off-screen. See bounce_quarter.
    texture2d<float, access::write> fx_reactive;               // offset 424
    // Frame interpolation's guides (fi_gbuffer): the primary hit's reversed-Z
    // depth and its motion to the previous frame, full resolution, every mode.
    texture2d<float, access::write> fi_depth;                  // offset 432
    texture2d<float, access::write> fi_motion;                 // offset 440
    // Quarter-resolution bounce's world-space cache on (> 0) or off, which
    // leaves MetalFX's answer alone. RT_FXQ_CACHE on the host.
    float fxq_cache;                                           // offset 448
    // Quarter-resolution bounce's margin beyond the screen, in quarter-
    // resolution pixels per side (bounce_quarter). The host sizes the quarter
    // textures from it.
    uint fx_guard;                                             // offset 452
    // Quarter-resolution bounce's temporal gradients (fxq_grad): FXQ_GRAD_SLOT
    // float4s per 4x4 tile of samples.
    device float4* fxq_grad;                                   // offset 456
    // The cache (FXQ_CACHE_SIZE cells), and each quarter texel's two cells
    // this frame (the levels either side of its ideal size), margin included
    // (~0u for none).
    device FxqCell* fxq_cells;                                 // offset 464
    device uint* fxq_cell;                                     // offset 472
    // How much of MetalFX's sub-cell detail the output keeps, 0..1.
    float fxq_detail;                                          // offset 480
    // Non-zero: fxq_cache_resolve tallies what it shows into the census
    // slot, fxq_cells[FXQ_CACHE_SIZE]. RT_FXQ_STATS on the host.
    uint fxq_stats;                                            // offset 484
    // How many samples a new cell's seed from its other level counts for (0:
    // no seeding). RT_FXQ_SEED.
    float fxq_seed_n;                                          // offset 488
    // Frames an unused cell lives. RT_FXQ_LIFE.
    uint fxq_life;                                             // offset 492
    // fxq_stab: its history, two sets of every quarter-resolution texel
    // (margin included), and the history lengths it keeps standing still and
    // while a texel moves a quarter-resolution pixel a frame or more (16 and 8
    // by default). 0 turns it off. RT_FXQ_STAB and RT_FXQ_STAB_MOVE on the
    // host.
    device FxqTexel* fxq_hist;                                 // offset 496
    float fxq_stab;                                            // offset 504
    float fxq_stab_move;                                       // offset 508
    // fxq_stab's clamp radius standing still, in texels: history is held to
    // the (2r+1)^2 range of MetalFX's answer around it. 0 clamps only in
    // motion (3x3). RT_FXQ_STAB_CLAMP on the host.
    uint fxq_stab_clamp;                                       // offset 512
    // The bounce image's block, in full-resolution pixels per sample on each
    // axis (1 or 2): 2x2 is quarter resolution, the default. RT_FXQ_RES on
    // the host (4, 2 or 1: pixels per sample).
    uint fxq_kx;                                               // offset 516
    uint fxq_ky;                                               // offset 520
    // fxq_stab: 1 clamps history to MetalFX's neighbourhood while a texel
    // moves too (RT_FXQ_STAB_MCLAMP=1); 0, the default, does not.
    uint fxq_stab_mclamp;                                      // offset 524
    // SVGF's temporal gradients (RT_SVGF_GRAD=1): trace_main keeps one
    // bounce sample whole per 8x8-pixel tile in fxq_grad's slots, bounce_grad
    // replays it next frame, and bounce_temporal cuts history only where the
    // light measurably changed. Non-zero: on.
    uint svgf_grad;                                            // offset 528
    // SVGF's guard band (RT_SVGF_GUARD=1): svgf_guard keeps a quarter-
    // resolution history of SVGF's temporal result over the screen and
    // fx_guard texels beyond it, in fxq_hist (unused outside quarter mode), so
    // what turns or backs into view arrives with history. Non-zero: on.
    uint svgf_guard;                                           // offset 532
    // SVGF's quarter-resolution gather (RT_SVGF_QUARTER=1): svgf_quarter
    // gathers one sample per 2x2 block into svgf_q (quarter-resolution
    // irradiance, guard-band layout), svgf_qup upsamples it per surface into
    // the ShadowAux records, and trace_main gathers nothing. 1: each block's
    // top-left pixel; 2: the pixel rotates through the block by frame.
    uint svgf_quarter;                                         // offset 536
    // What one frame of svgf_qup's upsampled bounce adds to bounce_temporal's
    // history length, in full-resolution SVGF samples (RT_SVGF_Q_LEN): each
    // pixel's value is a quarter of a block's rays, gathered every frame.
    float svgf_q_len;                                          // offset 540
    device float4* svgf_q;                                     // offset 544
    uint svgf_pad2[2];
};

// The world-space cache (fxq_cache_*): its size in cells (a power of two),
// how far a lookup probes, a cell's edge in full-resolution pixels at its
// distance, and the most samples its mean remembers. (How long an unused cell
// lives is Scene.fxq_life.) One more slot past the table is the census
// (Scene.fxq_stats).
constant uint FXQ_CACHE_SIZE = 1u << 17;
constant uint FXQ_CACHE_PROBES = 8u;
constant float FXQ_CELL_PX = 8.0f;
constant float FXQ_CACHE_MAX_N = 512.0f;
// The census's (Scene.fxq_stats) young cell: fewer samples than this.
constant float FXQ_YOUNG_N = 64.0f;
// Irradiance floor for ratios and relative changes (linear).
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


// MetalFX mode is compiled in only when the pipeline asks for it (function
// constant 0, set for trace_main's FX variant; see mtl_pure_kernel). Gating on
// fx_on alone removes the work but not the cost: the overlay accumulator and
// the replacement state stay live across ray_color's segment loop, and that
// took the ordinary frame from 14.7 to 15.2 ms with MetalFX off.
constant bool FX_MODE_SET [[function_constant(0)]];
constant bool FX_MODE = is_function_constant_defined(FX_MODE_SET) && FX_MODE_SET;

// The projection MetalFX is handed (renderer.go's fxMatrices builds the same
// one). Reversed-Z, MetalFX's default: 1 at the near plane, 0 at the far one.
constant float FX_NEAR = 0.05f;
constant float FX_FAR = 4000.0f;

// Intersection function tables are created from a pipeline and valid only for
// it, so each tracing kernel is handed its own. Everything else is shared.
struct RTTables {
    raytracing::intersection_function_table<raytracing::instancing> geom_table;
    raytracing::intersection_function_table<raytracing::instancing> blocker_table;
};

// The blocker walk's running state. The intersection function is the only
// place that sees every occluder along a shadow ray, so glass accumulation
// happens there rather than at the call site.
struct ShadowPayload {
    float trans;
    float nearest;
};

static_assert(__builtin_offsetof(Scene, aa_list_len) == 256, "host writes aa_list_len at 256");
static_assert(__builtin_offsetof(Scene, fx_on) == 260, "host writes fx_on at 260");
static_assert(__builtin_offsetof(Scene, fx_color) == 272, "host writes fx texture IDs from 272");
static_assert(__builtin_offsetof(Scene, fx_out) == 328, "host writes fx_out at 328");
static_assert(__builtin_offsetof(Scene, fx_frame) == 336, "host writes fx_frame at 336");
static_assert(__builtin_offsetof(Scene, fx_prev_pos) == 352, "host writes the previous camera from 352");
static_assert(__builtin_offsetof(Scene, fx_overlay) == 416, "host writes fx_overlay at 416");
static_assert(__builtin_offsetof(Scene, fx_reactive) == 424, "host writes fx_reactive at 424");
static_assert(__builtin_offsetof(Scene, fi_depth) == 432, "host writes fi_depth at 432");
static_assert(__builtin_offsetof(Scene, fxq_cache) == 448, "host writes fxq_cache at 448");
static_assert(__builtin_offsetof(Scene, fxq_cells) == 464, "host writes fxq_cells at 464");
static_assert(__builtin_offsetof(Scene, fxq_detail) == 480, "host writes fxq_detail at 480");
static_assert(__builtin_offsetof(Scene, fxq_stats) == 484, "host writes fxq_stats at 484");
static_assert(__builtin_offsetof(Scene, fxq_seed_n) == 488, "host writes fxq_seed_n at 488");
static_assert(__builtin_offsetof(Scene, fxq_life) == 492, "host writes fxq_life at 492");
static_assert(__builtin_offsetof(Scene, fx_guard) == 452, "host writes fx_guard at 452");
static_assert(__builtin_offsetof(Scene, fxq_grad) == 456, "host writes fxq_grad at 456");
static_assert(__builtin_offsetof(Scene, fxq_hist) == 496, "host writes fxq_hist at 496");
static_assert(__builtin_offsetof(Scene, fxq_stab) == 504, "host writes fxq_stab at 504");
static_assert(__builtin_offsetof(Scene, fxq_stab_clamp) == 512, "host writes fxq_stab_clamp at 512");
static_assert(__builtin_offsetof(Scene, fxq_kx) == 516, "host writes fxq_kx at 516");
static_assert(__builtin_offsetof(Scene, fxq_stab_mclamp) == 524, "host writes fxq_stab_mclamp at 524");
static_assert(__builtin_offsetof(Scene, svgf_grad) == 528, "host writes svgf_grad at 528");
static_assert(__builtin_offsetof(Scene, svgf_guard) == 532, "host writes svgf_guard at 532");
static_assert(__builtin_offsetof(Scene, svgf_quarter) == 536, "host writes svgf_quarter at 536");
static_assert(__builtin_offsetof(Scene, svgf_q) == 544, "host writes svgf_q at 544");
static_assert(sizeof(Scene) == 560, "host allocates 560 bytes");
