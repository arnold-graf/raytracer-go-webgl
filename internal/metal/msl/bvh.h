// bvh.h -- ported from internal/webgpu/shaders/modules/bvh.wesl.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// rt_nearest is the finite-geometry half of nearest_hit: the static geometry
// and the instances, both in the acceleration structures, and nothing else.
// nearest_hit adds infinite planes, terrain and water, none of which live in
// them -- the split that let the naga backend splice traversal without losing
// those three, kept because it is still the right seam.
//
// In the WGSL this walks a software BVH. Here, as in the naga backend, it is
// Apple's intersector; the per-primitive test is still intersect(), called from
// prim_isect in tracer.metal, so both backends test primitives with one code
// path.
Hit rt_nearest(float3 ro, float3 rd, Hit h_in) {
    // Apple's intersector over the instance structure built from the same packed
    // BVH (internal/webgpu/accelpack.go). The result is folded into the incoming
    // hit rather than replacing it, as the software walk did.
    Hit out = h_in;
    heat_cast(false);
    raytracing::ray r;
    r.origin = ro;
    r.direction = rd;
    r.min_distance = 1e-4f;
    r.max_distance = out.t;
    raytracing::intersector<raytracing::instancing, raytracing::world_space_data> isect;
    isect.assume_geometry_type(raytracing::geometry_type::bounding_box);
    NearPayload pl;
    pl.skip_u = ray_skip_u;
    auto res = isect.intersect(r, S.geom_accel, ray_mask, rt->geom_table, pl);
    if (res.type != raytracing::intersection_type::none && res.distance < out.t) {
        out.t = res.distance;
        out.idx = *(const device uint*)res.primitive_data & ~ACCEL_WORLD_RAY;
        out.kind = 0u;
        // Instance 0 is the static geometry at identity; instance k is
        // placement k-1, the numbering inst_records uses. One past the last
        // placement is the dynamic bodies' structure, also at identity
        // (webgpu.AccelPackSplit).
        out.inst_idx = (res.instance_id == 0u || res.instance_id > params.inst_count)
            ? HIT_NO_INSTANCE : res.instance_id - 1u;
    }
    return out;
}

Hit nearest_hit(float3 ro, float3 rd) {
    return nearest_hit_max(ro, rd, T_MISS);
}

// --- live portals (plans/portals.md) -------------------------------------------
// cell_of is the cell a point is in: cells are slabs along X (Scene.cells).
// 0 for a scene without cells.
uint cell_of(float3 p) {
    for (auto i = 0u; i < S.cell_n; i = i + 1u) {
        if (p.x >= S.cells[i].slab.x && p.x < S.cells[i].slab.y) {
            return i;
        }
    }
    return 0u;
}

// portal_slot is the portal table slot of the opening a hit landed on, or
// -1 when the hit is not on a portal's opening (PRIM_FLAG_PORTAL). Only
// static primitives can be openings.
int portal_slot(Hit hit) {
    if (S.portal_n == 0u || hit.idx == 0xffffffffu || hit.kind != 0u || hit.inst_idx != HIT_NO_INSTANCE) {
        return -1;
    }
    const auto fl = S.prims[hit.idx].info.w;
    if ((fl & PRIM_FLAG_PORTAL) == 0u) {
        return -1;
    }
    return int(min((fl >> 16) & 0xffu, PORTAL_MAX - 1u));
}

// nearest_hit with a distance cut: anything past t_max counts as no hit. Fog
// uses it to stop secondary rays at the medium's visibility distance, where
// their light has been attenuated to under 5% (fog_atten). The cut also
// shortens the accelerated traversal and the plane/terrain/water walks below.
Hit nearest_hit_max(float3 ro, float3 rd, float t_max) {
    Hit h = {};
    h.t = t_max;
    h.idx = 0xffffffffu;
    h.kind = 0u;
    h.inst_idx = HIT_NO_INSTANCE;

    h = rt_nearest(ro, rd, h);

    // Infinite planes are not part of the finite BVH; walk the precomputed plane
    // index list instead of scanning every primitive.
    for (auto i = 0u; i < params.plane_count; i = i + 1u) {
        const auto pi = S.idx_tables[i];
        const auto t = intersect(pi, ro, rd);
        if (t < h.t) {
            h.t = t;
            h.idx = pi;
            h.kind = 0u;
        }
    }

    for (auto i = 0u; i < params.terrain_count; i = i + 1u) {
        const auto t = hit_terrain(i, ro, rd, h.t, true, false);
        if (t < h.t) {
            h.t = t;
            h.idx = i;
            h.kind = 1u;
        }
    }

    for (auto i = 0u; i < params.water_count; i = i + 1u) {
        const auto t = hit_water(i, ro, rd);
        if (t < h.t) {
            h.t = t;
            h.idx = i;
            h.kind = 2u;
        }
    }

    if (FEAT_CLAY) {
        const auto t = hit_clay(ro, rd, h.t);
        if (t < h.t) {
            h.t = t;
            h.idx = 0u;
            h.kind = HIT_KIND_CLAY;
            h.inst_idx = HIT_NO_INSTANCE;
        }
    }
    return h;
}

// Returns (t_block, transmittance). t_block is the blocker distance the penumbra
// width is built from, negative when nothing is in the way; transmittance is the
// share of the light that still gets through, 1 when clear and 0 behind anything
// opaque.
//
// Transmittance exists for glass that opts into casting (`shadow = true`). A
// blocker is otherwise binary, so such a pane threw the same solid shadow a wall
// would; GLASS_SHADOW_TRANSMIT lets it through at a fraction instead.
//
// **A glass hit does not end the search.** Any-hit may stop at the first blocker
// because one blocker is as opaque as ten, and that stops being true the moment
// a blocker is partly transparent: returning at a pane would report "half lit"
// for a point that also has a wall in the way. So glass accumulates and the loop
// carries on looking for something opaque, and only an opaque hit takes the
// early exit. Rays that meet no glass — every ray in a scene that never sets the
// key — traverse and cost exactly what they did before.
float2 blocker_bvh_any_hit(float3 ro, float3 rd, float max_t) {
    if (params.blocker_bvh_node_count == 0u && params.blocker_inst_count == 0u) {
        return float2(-1.0, 1.0);
    }
    heat_cast(true);
    raytracing::ray r;
    r.origin = ro;
    r.direction = rd;
    r.min_distance = 1e-4f;
    r.max_distance = max_t - 0.05f;
    ShadowPayload pl;
    pl.trans = 1.0f;
    pl.nearest = -1.0f;
    raytracing::intersector<raytracing::instancing, raytracing::world_space_data> isect;
    isect.assume_geometry_type(raytracing::geometry_type::bounding_box);
    // Glass does not end the walk, so blocker_isect decides what terminates:
    // it accepts only an opaque blocker, and accept_any_intersection makes that
    // acceptance stop traversal at once -- the early-out the software walk took.
    isect.accept_any_intersection(true);
    isect.intersect(r, S.blocker_accel, rt->blocker_table, pl);
    return float2(pl.nearest, pl.trans);
}

