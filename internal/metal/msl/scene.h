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
};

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
static_assert(sizeof(Scene) == 464, "host allocates 464 bytes");
