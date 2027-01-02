// aa.h -- adaptive anti-aliasing.
// Member functions of struct Tracer: included inside its body by tracer.metal.

// display_luma is the Rec.709 luminance of the tonemapped color in 0..255, the
// space the eye judges an edge in. Pass 1 stashes it in hdr_pixels[].w so the
// resolve pass compares a scalar per neighbor instead of retonemapping four.
float display_luma(float3 c) {
    const auto t = tonemap(c);
    return (0.2126 * t.x + 0.7152 * t.y + 0.0722 * t.z) * 255.0;
}

AANeighbor aa_neighbor(uint fp, float center_luma, uint x, uint y, bool inside) {
    if (!inside) {
        return AANeighbor{center_luma, false, false};
    }
    const auto idx = pixel_index(x, y);
    return AANeighbor{S.hdr_pixels[idx].w, hits_edge_packed(fp, S.aa_hits[idx]), true};
}

// aa_axis_tap picks the sub-pixel tap along one axis: 0.25 toward the low
// neighbor, 0.75 toward the high one, or 0.5 for "no edge on this axis".
//
// The tap always aims at the stronger of the two sides. Aiming matters because
// the resolve pass averages the center sample with this single extra ray, so a
// tap at 0.5 would just re-trace the center and change nothing.
// Returns vec2(tap, kind), kind being 0 for no edge, 1 for a silhouette and 2
// for same-surface curvature. The kind is only read by the profile counters.
float2 aa_axis_tap(float center, AANeighbor lo, AANeighbor hi) {
    const auto d_lo = abs(center - lo.luma);
    const auto d_hi = abs(center - hi.luma);

    auto kind = 0.0;
    auto edge = (lo.surface_edge && d_lo >= AA_GEOM_MIN_LEVELS) || (hi.surface_edge && d_hi >= AA_GEOM_MIN_LEVELS);
    if (edge) {
        kind = 1.0;
    }
    if (!edge && lo.inside && hi.inside) {
        edge = abs(lo.luma + hi.luma - 2.0 * center) >= AA_SHADE_MIN_CURVE;
        if (edge) {
            kind = 2.0;
        }
    }
    if (!edge) {
        return float2(0.5, 0.0);
    }
    if (d_lo >= d_hi) {
        return float2(0.25, kind);
    }
    return float2(0.75, kind);
}

// hits_edge is true when two packed primary hits belong to different surfaces.
bool hits_edge_packed(uint a, uint b) {
    if (a == b) {
        return false;
    }
    if (a == 0xffffffffu && b == 0xffffffffu) {
        return false;
    }
    return true;
}

// A surface's number: kind and prims[] index. One placed as an instance has the
// top bit set and a hash of both its numbers, which only tell it from others.
uint pack_hit(Hit h) {
    if (h.idx == 0xffffffffu) {
        return 0xffffffffu;
    }
    if (h.inst_idx != HIT_NO_INSTANCE) {
        return 0x80000000u | h.kind | (((h.idx * 0x9e3779b1u) ^ (h.inst_idx * 0x85ebca6bu)) >> 5u) << 4u;
    }
    return h.kind | (h.idx << 4u);
}

// analyze_edge finds which neighbors differ and picks a sub-pixel tap toward them
// (corner when two axes disagree, edge midpoint when only one does).
// Returns vec4(tap.x, tap.y, _, active) with active = 1 when supersampling is needed.
float4 analyze_edge(uint2 gid, uint fp, float luma) {
    const auto left = aa_neighbor(fp, luma, max(gid.x, 1u) - 1u, gid.y, gid.x > 0u);
    const auto right = aa_neighbor(fp, luma, gid.x + 1u, gid.y, gid.x + 1u < params.width);
    const auto down = aa_neighbor(fp, luma, gid.x, max(gid.y, 1u) - 1u, gid.y > 0u);
    const auto up = aa_neighbor(fp, luma, gid.x, gid.y + 1u, gid.y + 1u < params.height);

    const auto sx = aa_axis_tap(luma, left, right);
    const auto sy = aa_axis_tap(luma, down, up);
    if (sx.x == 0.5 && sy.x == 0.5) {
        return float4(0.5, 0.5, 0.0, 0.0);
    }
    prof_inc(PROF_AA_TASKS, 1u);
    const auto kinds = to_u32(sx.y) | to_u32(sy.y);
    if ((kinds & 1u) != 0u) {
        prof_inc(PROF_AA_GEOM, 1u);
    }
    if ((kinds & 2u) != 0u) {
        prof_inc(PROF_AA_SHADE, 1u);
    }
    return float4(sx.x, sy.x, 0.0, 1.0);
}

// van der Corput radical inverse, base 2 — the second dimension of a Hammersley
// set. Only used to place reference taps.
float aa_radical_inverse(uint bits_in) {
    auto bits = bits_in;
    bits = (bits << 16u) | (bits >> 16u);
    bits = ((bits & 0x55555555u) << 1u) | ((bits & 0xAAAAAAAAu) >> 1u);
    bits = ((bits & 0x33333333u) << 2u) | ((bits & 0xCCCCCCCCu) >> 2u);
    bits = ((bits & 0x0F0F0F0Fu) << 4u) | ((bits & 0xF0F0F0F0u) >> 4u);
    bits = ((bits & 0x00FF00FFu) << 8u) | ((bits & 0xFF00FF00u) >> 8u);
    return float(bits) * 2.3283064365386963e-10;
}

// aa_tap_offset places tap i inside the pixel. One tap uses the aimed offset the
// classifier chose, because a single sample averaged with the centre has to be
// put where it will actually disagree. Above one the aim is dropped for a
// Hammersley set, which covers the pixel evenly and so converges on the box
// average this is all trying to estimate.
float2 aa_tap_offset(uint i, float2 aimed) {
    if (AA_TAPS == 1u) {
        return aimed;
    }
    return float2((float(i) + 0.5) / float(AA_TAPS), aa_radical_inverse(i));
}

// True when an AA tap's glossy lobe left from the same surface as the centre's,
// so the filtered lobe refl_blur_v parked in the centre's record describes the
// tap as well.
//
// This is lobe_compatible's test with the tap's sub-pixel offset taken into
// account, which is to say without it: the tap shares the centre's pixel, so its
// view ray is the centre's to well within REFL_DEPTH_REL and the depth
// prediction collapses to the centre's own depth. The constants are the filter's
// on purpose — if the filter would have let these two lobes mix, the tap may
// take the result of mixing them.
//
// Both lobes are held out of colour only when the surface asked for a blur
// (`blur.x > 0.0` at the hit), so on a mirror both sides of the branch add zero
// and this changes nothing.
bool aa_tap_same_lobe(ShadowAux aux, TraceResult res) {
    if (aux.lobe_depth <= 0.0 || res.lobe_d <= 0.0) {
        return false;
    }
    if (dot(aux.lobe_normal, res.lobe_n) < REFL_MIN_DOT) {
        return false;
    }
    return abs(res.lobe_d - aux.lobe_depth) <= aux.lobe_depth * REFL_DEPTH_REL;
}

// True when an AA tap landed on the same surface as the centre, so the centre's
// reconstructed indirect describes it too. Indirect light is low-frequency and
// the reconstruction has already blurred it across exactly this neighbourhood,
// so the bar is the filter's own: same orientation, same distance.
bool aa_tap_same_surface(ShadowAux aux, ShadowAux tapsh) {
    if (aux.depth <= 0.0 || tapsh.depth <= 0.0) {
        return false;
    }
    if (dot(aux.normal, tapsh.normal) < BOUNCE_REPROJ_MIN_DOT) {
        return false;
    }
    return abs(tapsh.depth - aux.depth) <= BOUNCE_REPROJ_DEPTH_REL * max(aux.depth, 1.0);
}

// The reconstructed indirect belonging to the geometry an AA tap landed on.
//
// The tap was aimed at a neighbour by analyze_edge -- that is what the 0.25 /
// 0.75 offsets mean -- so when it leaves the centre's surface it has almost
// certainly landed on whatever that neighbour is looking at, and that pixel
// holds a filtered estimate for exactly that geometry. It is one storage read,
// against a whole second hemisphere gather for the alternative.
float3 aa_tap_neighbor_bounce(float gx, float gy, float2 tap) {
    const auto dx = to_i32(sign(tap.x - 0.5));
    const auto dy = to_i32(sign(tap.y - 0.5));
    const auto nx = clamp(to_i32(gx) + dx, 0, to_i32(params.width) - 1);
    const auto ny = clamp(to_i32(gy) + dy, 0, to_i32(params.height) - 1);
    return S.shadow_aux[pixel_index(to_u32(nx), to_u32(ny))].bounce;
}

// aa_rec_store packs the TraceResult fields supersample_edge reads, with the
// task + 1 (0 for "do not reuse") and the frame it was traced in.
AaTapRec aa_rec_store(TraceResult r, uint key, uint frame) {
    return AaTapRec{
        float4(r.color, as_type<float>(key)),
        float4(float3(r.refl), as_type<float>(frame)),
        float4(float3(r.refr), r.lobe_d),
        float4(float3(r.lobe_n), r.sh.depth),
        float4(r.ambient, 0.0),
        float4(float3(r.sh.normal), 0.0),
        float4(float3(r.sh.frac), 0.0),
        float4(float3(r.sh.full), 0.0),
        float4(float3(r.sh.frac_m), 0.0),
        float4(float3(r.sh.full_m), 0.0)};
}

// aa_rec_load rebuilds a TraceResult from a record: every field
// supersample_edge reads, the rest zero.
TraceResult aa_rec_load(AaTapRec k) {
    TraceResult r = {};
    r.color = k.a.xyz;
    r.refl = k.b.xyz;
    r.refr = k.c.xyz;
    r.lobe_d = k.c.w;
    r.lobe_n = k.d.xyz;
    r.sh.depth = k.d.w;
    r.ambient = k.e.xyz;
    r.sh.normal = k.f.xyz;
    r.sh.frac = k.g.xyz;
    r.sh.full = k.h.xyz;
    r.sh.frac_m = k.i.xyz;
    r.sh.full_m = k.j.xyz;
    return r;
}

// aa_reuse_refresh: this pixel re-traces this frame regardless, one frame in
// AA_REUSE_REFRESH, staggered by 8x8 tile.
bool aa_reuse_refresh(uint x, uint y) {
    const auto h = (x / 8u) * 7u + (y / 8u) * 13u;
    return (h + S.aa_frame) % AA_REUSE_REFRESH == 0u;
}

float3 supersample_edge(float gx, float gy, float3 center, float2 tap, uint idx, uint task) {
    const auto ro = params.cam_pos.xyz;
    const auto aux = S.shadow_aux[idx];
    auto sum = float3(0.0, 0.0, 0.0);
    for (auto i = 0u; i < AA_TAPS; i = i + 1u) {
        const auto off = aa_tap_offset(i, tap);
        // AA tap reuse: on a frame where nothing changed, a pixel holding a
        // record of this same task traced since the last change gets its
        // TraceResult back instead of tracing it again. Only for the single
        // aimed tap, whose position the task fixes.
        const auto keep = AA_TAPS == 1u && S.aa_cache != nullptr;
        TraceResult res = {};
        auto reused = false;
        if (keep && (S.aa_mode & AA_MODE_REUSE) != 0u && !aa_reuse_refresh(uint(gx), uint(gy))) {
            const auto rec = S.aa_cache[idx];
            if (as_type<uint>(rec.a.w) == task + 1u && as_type<uint>(rec.b.w) >= S.aa_since) {
                res = aa_rec_load(rec);
                reused = true;
            }
        }
        if (!reused) {
            tap_volatile = false;
            res = ray_color(ro, pixel_ray_dir(gx, gy, off.x, off.y), GLOSS_ALWAYS);
            if (keep) {
                S.aa_cache[idx] = aa_rec_store(res, select(task + 1u, 0u, tap_volatile), S.aa_frame);
            }
        }
        auto e = aa_tap_correct(res, aux);
        // Whose lobes the tap adds depends on where the tap landed.
        //
        // Handing it the centre's filtered lobes unconditionally is cheaper —
        // the tap need not trace them at all — and it is what the penumbra
        // correction does with its target visibility. It is not safe in
        // general. AA fires precisely where the tap lands on different
        // geometry, a glass pixel's transmitted lobe can be most of its
        // radiance, and pushing the centre's through a tap that is looking at
        // something else put 236 isolated pixels up to 190 levels out on
        // office-sunset's glass silhouettes.
        //
        // Always taking the tap's own lobes is not safe either, and a blurred
        // surface is where that shows. The centre's lobe has been through
        // refl_blur_h/v; the tap's is a single point sample of the same lobe,
        // and on a curved surface a sub-pixel shift swings the reflected ray
        // far enough to land somewhere much brighter. Blending that in at
        // AA_TAP_WEIGHT draws the unfiltered reflection back over the filtered
        // one at 30% — sharp streaks down the metal posts of the front office's
        // bookshelf (reflect_blur 0.3), where AA fires all along the highlight.
        //
        // So the tap is asked the question the filter already asks of a
        // neighbour: same reflecting surface or not. Same surface and the
        // filtered lobe describes the tap too; different geometry and only the
        // tap's own lobe does.
        if (aa_tap_same_lobe(aux, res)) {
            e = e + aux.refl_color + aux.refr_color;
        } else {
            e = e + res.refl + res.refr;
        }
        // The tap traced no hemisphere of its own (bounce_allowed is off in
        // aa_resolve), so it is still carrying the ambient constant. On the
        // centre's surface, swap that constant for the centre's own estimate:
        // the two model the same quantity, the reconstruction has already
        // blurred it across exactly this neighbourhood, and the tap then sits
        // on identical footing to the pixel it is being averaged into.
        //
        // Off the centre's surface -- which is where AA fires most -- it takes
        // the aimed-at neighbour's estimate instead. Leaving the constant in
        // was the first attempt and is wrong for the same reason as adding the
        // indirect on top of it: every other pixel in the frame has had that
        // constant replaced, so a tap that keeps it is shaded by different
        // rules than everything it is averaged into. In a dim room the constant
        // is the larger of the two, so keeping it drew the halo right back --
        // 79% of AA pixels still brightening, against 50% with the bounce off.
        if (params.bounce_rays != 0u) {
            auto ind = aux.bounce;
            if (res.sh.depth <= 0.0) {
                // The tap found no diffuse surface -- sky, or sky through
                // glass -- so it has no indirect light to stand in for. Handing
                // it a neighbour's drew a bright rim along every object seen
                // against glass.
                ind = float3(0.0);
            } else if (!aa_tap_same_surface(aux, res.sh)) {
                ind = aa_tap_neighbor_bounce(gx, gy, tap);
            }
            e = max(e - res.ambient, float3(0.0, 0.0, 0.0)) + ind;
        }
        sum = sum + e;
    }
    if (AA_TAPS == 1u) {
        return center * (1.0 - AA_TAP_WEIGHT) + sum * AA_TAP_WEIGHT;
    }
    return (center + sum) / float(AA_TAPS + 1u);
}

float3 aa_tap_correct(TraceResult res, ShadowAux aux) {
    auto extra = res.color;
    if (params.soft_shadows != 0u) {
        // Scaled by the *lesser* of the two unoccluded lights, not the tap's own.
        //
        // The target fraction is a statement about the centre's neighbourhood, so
        // the correction it licenses is bounded by the light the centre actually
        // has. Using the tap's own light unbounded is what put bright specks
        // along every high-contrast silhouette: AA fires exactly where the tap
        // lands on different geometry, and a tap that is fully blocked (frac 1)
        // beside a centre that is lit (target 0) then gets +1 x *its* full light
        // added back — un-shadowing a bright surface in a single pixel. Against
        // an open fire that is a visible white dot on the edge of the geometry.
        //
        // Measured on that frame: isolated bright pixels 63 -> 40, which is below
        // the 41 the previous correction produced, while keeping most of the
        // stair-shadow improvement this correction exists for (deviation from the
        // no-AA reference 0.57 -> 0.78, against 0.93 before).
        if (aux.soft_applied > 0.0) {
            const auto lit_bound = min(res.sh.full, aux.full);
            extra = max(extra + (res.sh.frac - aux.frac) * lit_bound, float3(0.0, 0.0, 0.0));
        }
        if (aux.soft_applied_m > 0.0) {
            const auto lit_bound_m = min(res.sh.full_m, aux.full_m);
            extra = max(extra + (res.sh.frac_m - aux.frac_m) * lit_bound_m, float3(0.0, 0.0, 0.0));
        }
    }
    return extra;
}

// aa_pack_task encodes a supersample task: pixel coordinate plus which of the
// three sub-pixel taps (0.25 / 0.5 / 0.75) to use on each axis.
uint aa_pack_task(uint x, uint y, float2 tap) {
    const auto sxi = to_u32(tap.x * 4.0) - 1u; // 0.25|0.5|0.75 -> 0|1|2
    const auto syi = to_u32(tap.y * 4.0) - 1u;
    return (x & 0xfffu) | ((y & 0xfffu) << 12u) | (sxi << 24u) | (syi << 26u);
}

uint2 aa_task_pixel(uint task) {
    return uint2(task & 0xfffu, (task >> 12u) & 0xfffu);
}

// The two packed bits per axis are a *direction* — low, centre, high — not a
// literal offset, so the reach can be tuned without touching the packing.
float2 aa_task_tap(uint task) {
    const auto sxi = (task >> 24u) & 3u;
    const auto syi = (task >> 26u) & 3u;
    const auto dx = float(sxi) - 1.0;
    const auto dy = float(syi) - 1.0;
    return float2(0.5, 0.5) + AA_TAP_REACH * float2(dx, dy);
}

void aa_classify(uint3 gid, uint lidx) {
    if (lidx == 0u) {
        atomic_store_explicit(&(*aa_wg_count), 0u, memory_order_relaxed);
    }
    threadgroup_barrier(mem_flags::mem_threadgroup);

    // No early return: every lane has to reach the barriers below, so an
    // out-of-range lane participates as simply "not flagged".
    auto flagged = false;
    auto task = 0u;
    if (gid.x < params.width && gid.y < params.height) {
        const auto idx = pixel_index(gid.x, gid.y);
        const auto edge = analyze_edge(uint2(gid.xy), S.aa_hits[idx], S.hdr_pixels[idx].w);
        if (edge.w >= 0.5) {
            flagged = true;
            task = aa_pack_task(gid.x, gid.y, edge.xy);
        }
    }

    // One atomic per tile instead of one per edge pixel. The point is not the
    // reduced contention, it is that a tile's tasks come out *contiguous*: the
    // resolve pass then fills each of its workgroups from a few adjacent tiles
    // rather than from 64 unrelated points on the screen, and 64 neighbouring
    // camera rays are near-parallel where 64 scattered ones are not.
    auto slot = 0u;
    if (flagged) {
        slot = atomic_fetch_add_explicit(&(*aa_wg_count), 1u, memory_order_relaxed);
    }
    threadgroup_barrier(mem_flags::mem_threadgroup);
    if (lidx == 0u) {
        (*aa_wg_base) = atomic_fetch_add_explicit(&S.aa_dispatch[3], atomic_load_explicit(&(*aa_wg_count), memory_order_relaxed), memory_order_relaxed);
    }
    threadgroup_barrier(mem_flags::mem_threadgroup);

    if (!flagged) {
        return;
    }
    const auto g = (*aa_wg_base) + slot;
    if (g >= S.aa_list_len) {
        return;
    }
    S.aa_list[g] = task;
    atomic_fetch_max_explicit(&S.aa_dispatch[0], (g + AA_RESOLVE_WG) / AA_RESOLVE_WG, memory_order_relaxed);
}

// aa_resolve is AA pass 3 of 3: supersample the compacted task list. Dispatched
// indirectly from aa_dispatch, so its thread count tracks the number of edge
// pixels rather than the screen size.
void aa_resolve(uint3 gid) {
    if (gid.x >= atomic_load_explicit(&S.aa_dispatch[3], memory_order_relaxed)) {
        return;
    }
    // Taps re-enter ray_color; none of them gathers a hemisphere. See
    // bounce_allowed.
    bounce_allowed = false;
    const auto task = S.aa_list[gid.x];
    const auto px = aa_task_pixel(task);
    const auto idx = pixel_index(px.x, px.y);
    const auto col = supersample_edge(float(px.x), float(px.y), S.hdr_pixels[idx].xyz, aa_task_tap(task), idx, task);
    write_pixel(px, col);
    heat_flush(idx, PROF_HEAT_AA);
}
