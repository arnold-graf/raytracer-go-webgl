// tracer.metal -- the megakernel and its filter passes, in Metal.
//
// Each module is two headers: <module>_decl.h (structs, constants; namespace
// scope) and <module>.h (functions). The functions are included *inside* struct
// Tracer, because MSL has no program-scope state: the buffers are reached
// through the scene argument buffer S, per-invocation state is members
// (tracer_state.h), and every function is a member, so they call each other in
// any order.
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
#include "light_sample_decl.h"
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
#include "clay.h"
#include "sky.h"
#include "flame.h"
#include "light_sample.h"
#include "shade.h"
#include "trace.h"
#include "motion.h"
#include "trace_main.h"
#include "shadow_filter.h"
#include "lobe_blur.h"
#include "bounce.h"
#include "fog.h"
#include "aa.h"
#include "metalfx.h"
#include "thin.h"
#include "restir.h"
#include "post.h"
};

// --- kernels --------------------------------------------------------------------
//
// Dispatch order and gating live in internal/metal (chain); these are thin.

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

kernel void shadow_rays(constant Scene& S [[buffer(0)]],
                        constant RTTables& rt [[buffer(1)]],
                        uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.shadow_rays(gid);
}

kernel void shadow_apply(constant Scene& S [[buffer(0)]],
                         uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S);
    t.shadow_apply(gid);
}

KERNEL_8x8(sv_edges)
KERNEL_8x8(refl_fill)
KERNEL_8x8(refl_blur_h)
KERNEL_8x8(refl_blur_v)
KERNEL_8x8(bounce_temporal)
KERNEL_8x8(bounce_atrous_0)
KERNEL_8x8(bounce_atrous_1)
KERNEL_8x8(bounce_atrous_2)
KERNEL_8x8(bounce_atrous_3)

// Traces (the quarter-resolution bounce gather), so like trace_main it needs
// its intersection function tables; without them rt is null and every bounce
// ray silently misses -- which rendered the whole bounce as sky.
kernel void fxq_pairs(constant Scene& S [[buffer(0)]],
                      constant RTTables& rt [[buffer(1)]],
                      uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.fxq_pairs(gid);
}
kernel void fxq_grad(constant Scene& S [[buffer(0)]],
                     constant RTTables& rt [[buffer(1)]],
                     uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.fxq_grad(gid);
}
kernel void bounce_quarter(constant Scene& S [[buffer(0)]],
                           constant RTTables& rt [[buffer(1)]],
                           uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.bounce_quarter(gid);
}
KERNEL_8x8(gi_temporal)
// Traces its visibility rays.
kernel void gi_pair(constant Scene& S [[buffer(0)]],
                    constant RTTables& rt [[buffer(1)]],
                    uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.gi_pair(gid);
}
KERNEL_8x8(gi_spatial)
KERNEL_8x8(gi_dup)
KERNEL_8x8(fxq_stab)
KERNEL_8x8(bounce_resolve)
// Traces the haze's shadow rays, so it needs its tables too.
kernel void fog_fill(constant Scene& S [[buffer(0)]],
                     constant RTTables& rt [[buffer(1)]],
                     uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.fog_fill(gid);
}
KERNEL_8x8(fog_blur_h)
KERNEL_8x8(fog_blur_v)
kernel void fog_march(constant Scene& S [[buffer(0)]],
                      constant RTTables& rt [[buffer(1)]],
                      uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.fog_march(gid);
}
// Traces the primary ray again for its depth, so it needs its tables too.
kernel void fi_gbuffer(constant Scene& S [[buffer(0)]],
                       constant RTTables& rt [[buffer(1)]],
                       uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.fi_gbuffer(gid);
}
KERNEL_8x8(thin_find)
kernel void thin_fix(constant Scene& S [[buffer(0)]],
                     constant RTTables& rt [[buffer(1)]],
                     uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.thin_fix(gid);
}
KERNEL_8x8(taa_post)
// The G-buffer debug view traces the pixel centre's primary ray itself.
kernel void gbuf_show(constant Scene& S [[buffer(0)]],
                      constant RTTables& rt [[buffer(1)]],
                      uint3 gid [[thread_position_in_grid]]) {
    Tracer t(S, &rt);
    t.gbuf_show(gid);
}
KERNEL_8x8(shadow_pack)
KERNEL_8x8(shadow_radius_h)
KERNEL_8x8(shadow_radius_v)
KERNEL_8x8(shadow_soften_h)
KERNEL_8x8(shadow_soften_v)

kernel void aa_classify(constant Scene& S [[buffer(0)]],
                        uint3 gid [[thread_position_in_grid]],
                        uint lidx [[thread_index_in_threadgroup]]) {
    // Threadgroup state. Declared here, where MSL allows threadgroup
    // storage, and handed to the Tracer by address.
    threadgroup atomic_uint aa_wg_count;
    threadgroup uint aa_wg_base;
    Tracer t(S);
    t.aa_wg_count = &aa_wg_count;
    t.aa_wg_base = &aa_wg_base;
    t.aa_classify(gid, lidx);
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
// The global index into prims[] / blockers[] and the placement ride in the
// structure as primitive data (bvh_decl.h): primitive_id is local to its
// geometry.
//
// The tags are load-bearing and silent when wrong: an intersection function
// whose tags do not match the intersector calling it is never called, every
// ray misses, and the frame gets faster. The structures have no top level, so
// neither these, the intersectors in bvh.h nor the tables in scene.h carry any.

struct PrimIsect {
    bool accept [[accept_intersection]];
    float distance [[distance]];
};

[[intersection(bounding_box)]]
PrimIsect prim_isect(float3 origin [[origin]],
                     float3 direction [[direction]],
                     float tmin [[min_distance]],
                     float tmax [[max_distance]],
                     const device uint* gidx [[primitive_data]],
                     ray_data NearPayload& pl [[payload]],
                     constant Scene& S [[buffer(0)]]) {
    PrimIsect r;
    const uint gi = gidx[0];
    // A ray for the static scene only (RT_MASK_STATIC), or a bounce ray past a
    // moving body (Scene.dyn_fade).
    if ((gidx[1] == ACCEL_DYNAMIC && (pl.mask & RT_MASK_DYN) == 0u) ||
        (pl.skip_u >= 0.0f && S.dyn_fade != nullptr && S.dyn_fade[gi] > pl.skip_u)) {
        r.accept = false;
        r.distance = 0.0f;
        return r;
    }
    Tracer t(S);
    // One intersection-function call, in the counter the software BVH used
    // for leaf tests (gpuprof -profile prints it as "isect calls").
    t.prof_inc(PROF_PRIM_TESTS, 1u);
    float3 ro = t.accel_world(origin), rd = t.accel_world(direction);
    if (accel_placed(gidx[1])) {
        ro = t.inst_local_origin(gidx[1], ro);
        rd = t.inst_local_dir(gidx[1], rd);
    }
    const float d = t.intersect(gi, ro, rd);
    r.accept = d > tmin && d < tmax;
    r.distance = d;
    return r;
}

// The shadow half. Glass is recorded and passed through, so a pane dims a
// shadow instead of filling it in; only an opaque blocker is accepted, which
// with accept_any_intersection ends the walk.
//
// It keeps the *nearest* candidate distance; see docs/metal-pure.md.
[[intersection(bounding_box)]]
PrimIsect blocker_isect(float3 origin [[origin]],
                        float3 direction [[direction]],
                        float tmin [[min_distance]],
                        float tmax [[max_distance]],
                        const device uint* gidx [[primitive_data]],
                        ray_data ShadowPayload& pl [[payload]],
                        constant Scene& S [[buffer(0)]]) {
    Tracer t(S);
    // One shadow intersection-function call, in the software BVH's node-visit
    // counter, which nothing else on this backend writes.
    t.prof_inc(PROF_BVH_STEPS, 1u);
    const uint gi = gidx[0];
    float3 ro = t.accel_world(origin), rd = t.accel_world(direction);
    if (accel_placed(gidx[1])) {
        ro = t.inst_local_origin(gidx[1], ro);
        rd = t.inst_local_dir(gidx[1], rd);
    }
    const float d = t.intersect_blocker(gi, ro, rd);
    PrimIsect r;
    r.accept = false;
    r.distance = d;
    if (d > 1e-4f && d < tmax) {
        if (pl.nearest < 0.0f || d < pl.nearest) {
            pl.nearest = d;
        }
        if (S.blockers[gi].info.y == MAT_GLASS) {
            pl.trans = pl.trans * GLASS_SHADOW_TRANSMIT;
        } else {
            pl.trans = 0.0f;
            r.accept = true;
        }
    }
    return r;
}
