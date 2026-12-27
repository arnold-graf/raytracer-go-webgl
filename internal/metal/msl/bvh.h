// bvh.h -- bvh functions.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// rt_nearest is the finite-geometry half of nearest_hit: the static geometry
// and the instances, both in the acceleration structures, and nothing else.
// nearest_hit adds infinite planes, terrain and water, none of which live in
// them. The walk is Apple's intersector; the per-primitive test is our own
// intersect(), called from prim_isect in tracer.metal.
// accel_dir turns a world direction, or a point (the frame shares the world's
// origin), into the frame the structures are built in; accel_world undoes it.
float3 accel_dir(float3 v) {
    if (S.accel_rot[0].w == 0.0f) {
        return v;
    }
    return float3(dot(S.accel_rot[0].xyz, v), dot(S.accel_rot[1].xyz, v), dot(S.accel_rot[2].xyz, v));
}
float3 accel_world(float3 v) {
    if (S.accel_rot[0].w == 0.0f) {
        return v;
    }
    return S.accel_rot[0].xyz * v.x + S.accel_rot[1].xyz * v.y + S.accel_rot[2].xyz * v.z;
}

NOINLINE Hit rt_nearest(float3 ro, float3 rd, Hit h_in) {
    // Apple's intersector over one structure holding the whole scene:
    // placements flattened into it, moving bodies refit in it (scenepack
    // AccelPack). There is no top level. The result is folded into the
    // incoming hit rather than replacing it, as the software walk did.
    Hit out = h_in;
    heat_cast(false);
    raytracing::ray r;
    r.origin = accel_dir(ro);
    r.direction = accel_dir(rd);
    r.min_distance = 1e-4f;
    r.max_distance = out.t;
    raytracing::intersector<> isect;
    isect.assume_geometry_type(raytracing::geometry_type::bounding_box);
    NearPayload pl;
    pl.skip_u = ray_skip_u;
    pl.mask = ray_mask;
    auto res = isect.intersect(r, S.geom_accel, rt->geom_table, pl);
    if (res.type != raytracing::intersection_type::none && res.distance < out.t) {
        const auto pd = (const device uint*)res.primitive_data;
        out.t = res.distance;
        out.idx = pd[0];
        out.kind = 0u;
        out.inst_idx = accel_placed(pd[1]) ? pd[1] : HIT_NO_INSTANCE;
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

// cell_reach is how far a ray may go before it leaves its own cell. The cells
// stand 2 km apart along X in one scene, and from high up, over the edge of the
// terrain, one can be seen from another; nothing past the slab's end counts.
float cell_reach(float3 ro, float3 rd, float t_max) {
    if (!FEAT_PORTAL || S.cell_n == 0u || abs(rd.x) < 1e-6f) {
        return t_max;
    }
    const auto slab = S.cells[cell_of(ro)].slab;
    return min(t_max, max(((rd.x > 0.0f ? slab.y : slab.x) - ro.x) / rd.x, 0.0f));
}

// portal_near maps a far-side point and normal back to the side the primary
// ray started on, undoing the links in hops (RaySeg's portal path), latest
// first. A link is rigid: its inverse is the transpose.
void portal_near(uint hops, thread float3& p, thread float3& n) {
    for (; hops != 0u; hops = hops >> 4u) {
        constant auto& L = S.portals[(hops & 15u) - 1u];
        const auto q = p - float3(L.r0.w, L.r1.w, L.r2.w);
        p = L.r0.xyz * q.x + L.r1.xyz * q.y + L.r2.xyz * q.z;
        n = L.r0.xyz * n.x + L.r1.xyz * n.y + L.r2.xyz * n.z;
    }
}

// portal_far carries a near-side point through the links in hops, oldest
// first: the camera, to where it stands as seen from the far side.
float3 portal_far(uint hops, float3 p) {
    for (auto i = 0u; i < 4u; i = i + 1u) {
        const auto s = (hops >> (12u - 4u * i)) & 15u;
        if (s != 0u) {
            constant auto& L = S.portals[s - 1u];
            p = float3(dot(L.r0.xyz, p) + L.r0.w, dot(L.r1.xyz, p) + L.r1.w, dot(L.r2.xyz, p) + L.r2.w);
        }
    }
    return p;
}

// eye_pos is the camera as the current segment's side sees it. Whatever
// depends on the distance or angle to the viewer (bump fading, penumbra
// widths in pixels) asks this, not params.cam_pos: a far cell is kilometres
// from the real camera. Terrain's height LOD is the exception -- the shadow
// and bounce kernels march the same heights without knowing the path, and
// the two must agree, so a terrain beyond a portal is the baked one.
float3 eye_pos() {
    return FEAT_PORTAL && eye_path != 0u ? eye : params.cam_pos.xyz;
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
    const auto reach = cell_reach(ro, rd, t_max);
    h.t = reach;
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
    if (h.idx == 0xffffffffu) {
        h.t = t_max; // a miss reads the same wherever the ray was cut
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
NOINLINE float2 blocker_bvh_any_hit(float3 ro, float3 rd, float max_t) {
    if (params.blocker_bvh_node_count == 0u && params.blocker_inst_count == 0u) {
        return float2(-1.0, 1.0);
    }
    heat_cast(true);
    raytracing::ray r;
    r.origin = accel_dir(ro);
    r.direction = accel_dir(rd);
    r.min_distance = 1e-4f;
    r.max_distance = max_t - 0.05f;
    ShadowPayload pl;
    pl.trans = 1.0f;
    pl.nearest = -1.0f;
    raytracing::intersector<> isect;
    isect.assume_geometry_type(raytracing::geometry_type::bounding_box);
    // Glass does not end the walk, so blocker_isect decides what terminates:
    // it accepts only an opaque blocker, and accept_any_intersection makes that
    // acceptance stop traversal at once -- the early-out the software walk took.
    isect.accept_any_intersection(true);
    isect.intersect(r, S.blocker_accel, rt->blocker_table, pl);
    return float2(pl.nearest, pl.trans);
}

