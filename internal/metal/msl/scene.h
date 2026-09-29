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
    // Quarter-resolution bounce's anchored accumulation (fxq_blend): how far,
    // as a factor, the long mean may sit from MetalFX's answer. 0 turns the
    // accumulation off. RT_FXQ_BAND on the host.
    float fxq_band;                                            // offset 448
    // Quarter-resolution bounce's margin beyond the screen, in quarter-
    // resolution pixels per side (bounce_quarter). The host sizes the quarter
    // textures from it.
    uint fx_guard;                                             // offset 452
    // Quarter-resolution bounce's temporal gradients (fxq_grad): FXQ_GRAD_SLOT
    // float4s per 4x4 tile of samples.
    device float4* fxq_grad;                                   // offset 456
};

// fxq_blend: the running mean's longest history, the history length at which
// it has fully taken over from MetalFX, the factor its length is cut by when
// the band clamps it, and the band's absolute floor (linear irradiance).
constant float FXQ_BLEND_HISTORY = 64.0f;
constant float FXQ_BLEND_RAMP = 8.0f;
constant float FXQ_BLEND_BITE = 0.25f;
constant float FXQ_BLEND_FLOOR = 0.01f;
// Temporal gradients (fxq_grad): the tile edge in quarter-resolution samples,
// float4s per tile, and the relative change below which nothing is done and
// above which history is dropped entirely (linear ramp between).
constant uint FXQ_GRAD_TILE = 4u;
constant uint FXQ_GRAD_SLOT = 4u;
constant float FXQ_GRAD_LO = 0.02f;
constant float FXQ_GRAD_HI = 0.1f;
// The history length a measured change never cuts below (fxq_blend).
constant float FXQ_GRAD_MIN_LEN = 8.0f;
// fxq_split's neighbourhood radius, in quarter-resolution samples.
constant int FXQ_SPLIT_R = 3;
// ... and what counts as the same surface there: normals within ~35 degrees,
// camera distance within 10%.
constant float FXQ_SPLIT_MIN_DOT = 0.82f;
constant float FXQ_SPLIT_DEPTH_REL = 0.1f;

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
static_assert(__builtin_offsetof(Scene, fxq_band) == 448, "host writes fxq_band at 448");
static_assert(__builtin_offsetof(Scene, fx_guard) == 452, "host writes fx_guard at 452");
static_assert(__builtin_offsetof(Scene, fxq_grad) == 456, "host writes fxq_grad at 456");
static_assert(sizeof(Scene) == 464, "host allocates 464 bytes");
