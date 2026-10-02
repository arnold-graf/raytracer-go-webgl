// tracer.metal -- the megakernel and its filter passes, in Metal.
//
// Ported from internal/webgpu/shaders/modules/*.wesl. Each module is two
// headers: <module>_decl.h (structs, constants; namespace scope) and <module>.h
// (functions). The functions are included *inside* struct Tracer, which is how
// this port handles the one thing WGSL has and MSL does not: program-scope
// state. WGSL's 30 buffer globals are reached through the scene argument buffer
// S, its var<private> globals are members (tracer_state.h), and every function
// is a member, so bodies read almost exactly as they did in WGSL and call each
// other in any order.
//
// Each kernel below constructs one Tracer and calls the member of the same
// name. After inlining the Tracer is a set of locals; nothing about it lives in
// memory.

#include "scene.h"

#include "profile_decl.h"
#include "math_decl.h"
#include "bvh_decl.h"
#include "texture_decl.h"
#include "terrain_decl.h"
#include "terrain_zone_decl.h"
#include "flame_decl.h"
#include "shade_decl.h"
#include "trace_decl.h"

struct Tracer {
    constant Scene& S;
    constant Params& params;
    // Only the two tracing kernels have tables; see RTTables.
    constant RTTables* rt;

#include "tracer_state.h"

    Tracer(constant Scene& s, constant RTTables* r = nullptr)
        : S(s), params(*s.params), rt(r) {}

#include "profile.h"
#include "math.h"
#include "instance.h"
#include "intersect.h"
#include "bvh.h"
#include "texture.h"
#include "terrain.h"
#include "terrain_zone.h"
#include "sky.h"
#include "flame.h"
#include "shade.h"
#include "trace.h"
};

// --- kernels --------------------------------------------------------------------
//
// Dispatch order and gating live in internal/metal (chainPure); these are thin.

#define KERNEL_8x8(name)                                                        \
    kernel void name(constant Scene& S [[buffer(0)]],                           \
                     uint3 gid [[thread_position_in_grid]]) {                   \
        Tracer t(S);                                                            \
        t.name(gid);                                                            \
    }

kernel void trace_main(constant Scene& S [[buffer(0)]],
                       constant RTTables& rt [[buffer(1)]],
                       uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.trace_main(gid);
}

KERNEL_8x8(refl_fill)
KERNEL_8x8(refl_blur_h)
KERNEL_8x8(refl_blur_v)
KERNEL_8x8(bounce_temporal)
KERNEL_8x8(bounce_atrous_0)
KERNEL_8x8(bounce_atrous_1)
KERNEL_8x8(bounce_atrous_2)
KERNEL_8x8(bounce_atrous_3)
KERNEL_8x8(fx_bounce_in)

// Traces (the quarter-resolution bounce gather), so like trace_main it needs
// its intersection function tables; without them rt is null and every bounce
// ray silently misses -- which rendered the whole bounce as sky.
kernel void fxq_grad(constant Scene& S [[buffer(0)]],
                     constant RTTables& rt [[buffer(1)]],
                     uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.fxq_grad(gid);
}
// fxq_grad again, ahead of trace_main, for SVGF's temporal gradients
// (Scene.svgf_grad): it replays what last frame's trace_main kept.
kernel void bounce_grad(constant Scene& S [[buffer(0)]],
                        constant RTTables& rt [[buffer(1)]],
                        uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.fxq_grad(gid);
}
// SVGF's quarter-resolution gather traces; its upsample does not.
kernel void svgf_quarter(constant Scene& S [[buffer(0)]],
                         constant RTTables& rt [[buffer(1)]],
                         uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.svgf_quarter(gid);
}
KERNEL_8x8(svgf_qup)
// Traces the margin's own primary and bounce rays.
kernel void svgf_guard(constant Scene& S [[buffer(0)]],
                       constant RTTables& rt [[buffer(1)]],
                       uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.svgf_guard(gid);
}
kernel void bounce_quarter(constant Scene& S [[buffer(0)]],
                           constant RTTables& rt [[buffer(1)]],
                           uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.bounce_quarter(gid);
}
KERNEL_8x8(fxq_stab)
KERNEL_8x8(fxq_cache_mark)
KERNEL_8x8(fxq_cache_update)
KERNEL_8x8(fxq_cache_resolve)
KERNEL_8x8(bounce_resolve)
// Traces the primary ray again for its depth, so it needs its tables too.
kernel void fi_gbuffer(constant Scene& S [[buffer(0)]],
                       constant RTTables& rt [[buffer(1)]],
                       uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.fi_gbuffer(gid);
}
KERNEL_8x8(shadow_radius_h)
KERNEL_8x8(shadow_radius_v)
KERNEL_8x8(shadow_soften_h)
KERNEL_8x8(shadow_soften_v)

kernel void aa_classify(constant Scene& S [[buffer(0)]],
                        uint3 gid [[thread_position_in_grid]],
                        uint lidx [[thread_index_in_threadgroup]]) {
    // WGSL's var<workgroup> pair. Declared here, where MSL allows threadgroup
    // storage, and handed to the Tracer by address.
    threadgroup atomic_uint aa_wg_count;
    threadgroup uint aa_wg_base;
    Tracer t(S);
    t.aa_wg_count = &aa_wg_count;
    t.aa_wg_base = &aa_wg_base;
    t.aa_classify(gid, lidx);
}

kernel void fx_color(constant Scene& S [[buffer(0)]],
                     uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S);
    t.fx_color_pass(gid);
}

kernel void fx_present(constant Scene& S [[buffer(0)]],
                       uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S);
    t.fx_present_pass(gid);
}

kernel void aa_resolve(constant Scene& S [[buffer(0)]],
                       constant RTTables& rt [[buffer(1)]],
                       uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.aa_resolve(gid);
}

// --- intersection functions -----------------------------------------------------
//
// Called by the intersector for each bounding box a ray enters. They construct
// a Tracer from the scene the table was handed (see mtl_pure_kernel) and call
// the same intersect() / intersect_blocker() the software BVH called at a leaf.
//
// The global index into prims[] / blockers[] rides in the structure as
// primitive data: primitive_id is local to its geometry, and a bounding-box
// intersection function may not read instance_id.
//
// The instancing tag is load-bearing and silent when wrong: an intersection
// function whose tags do not match the intersector calling it is never called,
// every ray misses, and the frame gets faster. These are reached through
// instance structures, so they are tagged.

struct PrimIsect {
    bool accept [[accept_intersection]];
    float distance [[distance]];
};

[[intersection(bounding_box, raytracing::instancing)]]
PrimIsect prim_isect(float3 origin [[origin]],
                     float3 direction [[direction]],
                     float tmin [[min_distance]],
                     float tmax [[max_distance]],
                     const device uint* gidx [[primitive_data]],
                     constant Scene& S [[buffer(0)]]) {
    Tracer t(S);
    const float d = t.intersect(gidx[0], origin, direction);
    PrimIsect r;
    r.accept = d > tmin && d < tmax;
    r.distance = d;
    return r;
}

// The shadow half. Glass is recorded and passed through, so a pane dims a
// shadow instead of filling it in; only an opaque blocker is accepted, which
// with accept_any_intersection ends the walk.
//
// It keeps the *nearest* candidate distance, exactly as the naga backend's
// blocker_isect does -- which is not what the WGSL walk does: with
// SHADOW_WIDEST_BLOCKER it keeps the farthest, and returns the first opaque hit
// in far-first order. Kept as-is for parity with the current Metal backend; see
// docs/metal-pure.md.
[[intersection(bounding_box, raytracing::instancing)]]
PrimIsect blocker_isect(float3 origin [[origin]],
                        float3 direction [[direction]],
                        float tmin [[min_distance]],
                        float tmax [[max_distance]],
                        const device uint* gidx [[primitive_data]],
                        ray_data ShadowPayload& pl [[payload]],
                        constant Scene& S [[buffer(0)]]) {
    Tracer t(S);
    const float d = t.intersect_blocker(gidx[0], origin, direction);
    PrimIsect r;
    r.accept = false;
    r.distance = d;
    if (d > 1e-4f && d < tmax) {
        if (pl.nearest < 0.0f || d < pl.nearest) {
            pl.nearest = d;
        }
        if (S.blockers[gidx[0]].info.y == MAT_GLASS) {
            pl.trans = pl.trans * GLASS_SHADOW_TRANSMIT;
        } else {
            pl.trans = 0.0f;
            r.accept = true;
        }
    }
    return r;
}
