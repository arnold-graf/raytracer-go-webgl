// terrain.h -- terrain functions.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

float terrain_height_baked(uint i, float x, float z) {
    const auto tr = S.terrains[i];
    const auto gnx = tr.grid.x;
    const auto gnz = tr.grid.y;
    const auto off = tr.grid.z;
    const auto fx0 = clamp((x - tr.bounds0.x) / tr.bounds0.z * float(gnx - 1u), 0.0, float(gnx - 1u));
    const auto fz0 = clamp((z - tr.bounds0.y) / tr.bounds0.w * float(gnz - 1u), 0.0, float(gnz - 1u));
    auto ix = to_u32(floor(fx0));
    auto iz = to_u32(floor(fz0));
    if (ix >= gnx - 1u) { ix = gnx - 2u; }
    if (iz >= gnz - 1u) { iz = gnz - 2u; }
    const auto tx = fx0 - float(ix);
    const auto tz = fz0 - float(iz);
    const auto base = off + iz * gnx + ix;
    const auto h00 = S.terrain_samples[base];
    const auto h10 = S.terrain_samples[base + 1u];
    const auto h01 = S.terrain_samples[base + gnx];
    const auto h11 = S.terrain_samples[base + gnx + 1u];
    return mix(mix(h00, h10, tx), mix(h01, h11, tx), tz);
}

float terrain_apply_pads(uint i, float x, float z, float h) {
    const auto tr = S.terrains[i];
    const auto padBase = tr.offsets.y;
    const auto padCount = tr.offsets.w;
    auto out = h;
    for (auto pi = 0u; pi < padCount; pi = pi + 1u) {
        const auto p = S.terrain_pads[padBase + pi];
        auto dx = x - p.center.x;
        auto dz = z - p.center.y;
        if (p.params.z != 0.0) {
            const auto c = cos(p.params.z);
            const auto s = sin(p.params.z);
            const auto rdx = dx * c + dz * s;
            const auto rdz = -dx * s + dz * c;
            dx = rdx;
            dz = rdz;
        }
        auto lx = abs(dx) - p.center.z;
        auto lz = abs(dz) - p.center.w;
        if (lx < 0.0) { lx = 0.0; }
        if (lz < 0.0) { lz = 0.0; }
        auto w = 0.0;
        if (p.params.y <= 0.0) {
            if (lx == 0.0 && lz == 0.0) {
                w = 1.0;
            }
        } else {
            w = 1.0 - smoothstepf(0.0, p.params.y, length(float2(lx, lz)));
        }
        out = out + (p.params.x - out) * w;
    }
    return out;
}

float terrain_natural_analytic(uint i, float x, float z, float detail_w) {
    const auto tr = S.terrains[i];
    auto h = tr.analytic.x;
    const auto featBase = tr.offsets.x;
    const auto featCount = tr.offsets.z;
    for (auto fi = 0u; fi < featCount; fi = fi + 1u) {
        const auto f = S.terrain_features[featBase + fi];
        auto dx = x - f.pos.x;
        auto dz = z - f.pos.y;
        if (dx * dx + dz * dz > f.cull.x) {
            continue;
        }
        if (f.shape.w != 0.0) {
            const auto c = cos(f.shape.w);
            const auto s = sin(f.shape.w);
            const auto rdx = dx * c + dz * s;
            const auto rdz = -dx * s + dz * c;
            dx = rdx;
            dz = rdz;
        }
        auto ex = f.shape.y;
        auto ez = f.shape.z;
        auto w = f.pos.w;
        if (ex == 0.0) { ex = TERRAIN_FEATURE_DEFAULT_EXTEND; }
        if (ez == 0.0) { ez = TERRAIN_FEATURE_DEFAULT_EXTEND; }
        if (w == 0.0) { w = TERRAIN_FEATURE_DEFAULT_EXTEND; }
        auto st = f.shape.x;
        if (st == 0.0) { st = TERRAIN_FEATURE_DEFAULT_STEEPNESS; }
        const auto ax = dx / (w * ex);
        const auto az = dz / (w * ez);
        const auto d = length(float2(ax, az));
        h = h + f.pos.z * exp(-pow(d, st));
    }
    if (detail_w > 0.0 && tr.analytic.y != 0.0) {
        const auto scale = tr.analytic.z;
        h = h + tr.analytic.y * detail_w * fbm_xz(x * scale, z * scale, TERRAIN_FBM_OCTAVES);
    }
    const auto isl = tr.island0;
    if (isl.z > 0.0) {
        const auto dist = length(float2(x - isl.x, z - isl.y));
        auto margin = isl.w;
        if (margin <= 0.0) {
            margin = isl.z * TERRAIN_ISLAND_DEFAULT_MARGIN_FRAC;
        }
        const auto land = 1.0 - smoothstepf(isl.z, isl.z + margin, dist);
        h = tr.island1.x + (h - tr.island1.x) * land;
    }
    return h;
}

float terrain_height_analytic(uint i, float x, float z, float detail_w) {
    return terrain_apply_pads(i, x, z, terrain_natural_analytic(i, x, z, detail_w));
}

float terrain_height(uint i, float x, float z) {
    return terrain_height_sample(i, x, z, false);
}

float terrain_height_sample(uint i, float x, float z, bool baked_only) {
    if (baked_only) {
        return terrain_height_baked(i, x, z);
    }
    const auto tr = S.terrains[i];
    if (tr.island1.z < HYBRID_LOD_THRESHOLD) {
        return terrain_height_baked(i, x, z);
    }
    const auto cam = params.cam_pos.xz;
    const auto dist = length(float2(x, z) - cam);
    const auto nearStart = tr.analytic.w;
    const auto nearEnd = tr.island1.y;
    if (dist >= nearEnd) {
        return terrain_height_baked(i, x, z);
    }
    const auto detailW = 1.0 - smoothstepf(nearStart, nearEnd, dist);
    const auto analytic = terrain_height_analytic(i, x, z, detailW);
    if (dist <= nearStart) {
        return analytic;
    }
    const auto t = smoothstepf(nearStart, nearEnd, dist);
    return mix(analytic, terrain_height_baked(i, x, z), t);
}

float3 terrain_sample_normal(uint idx) {
    return float3(S.terrain_samples[idx], S.terrain_samples[idx + 1u], S.terrain_samples[idx + 2u]);
}

float3 terrain_normal_baked(uint i, float3 p) {
    const auto tr = S.terrains[i];
    const auto gnx = tr.grid.x;
    const auto gnz = tr.grid.y;
    const auto off = tr.grid.w;
    const auto fx0 = clamp((p.x - tr.bounds0.x) / tr.bounds0.z * float(gnx - 1u), 0.0, float(gnx - 1u));
    const auto fz0 = clamp((p.z - tr.bounds0.y) / tr.bounds0.w * float(gnz - 1u), 0.0, float(gnz - 1u));
    auto ix = to_u32(floor(fx0));
    auto iz = to_u32(floor(fz0));
    if (ix >= gnx - 1u) { ix = gnx - 2u; }
    if (iz >= gnz - 1u) { iz = gnz - 2u; }
    const auto tx = fx0 - float(ix);
    const auto tz = fz0 - float(iz);
    const auto base = off + TERRAIN_NORMAL_STRIDE * (iz * gnx + ix);
    const auto n00 = terrain_sample_normal(base);
    const auto n10 = terrain_sample_normal(base + TERRAIN_NORMAL_STRIDE);
    const auto n01 = terrain_sample_normal(base + TERRAIN_NORMAL_STRIDE * gnx);
    const auto n11 = terrain_sample_normal(base + TERRAIN_NORMAL_STRIDE * gnx + TERRAIN_NORMAL_STRIDE);
    return normalize(mix3(mix3(n00, n10, tx), mix3(n01, n11, tx), tz));
}

float3 terrain_normal(uint i, float3 p) {
    if (!FEAT_TERRAIN) { return float3(0.0, 1.0, 0.0); }
    const auto tr = S.terrains[i];
    const auto cam = params.cam_pos.xz;
    const auto dist = length(float2(p.x, p.z) - cam);
    if (dist >= tr.island1.y || tr.island1.z < HYBRID_LOD_THRESHOLD) {
        return terrain_normal_baked(i, p);
    }
    const auto e = TERRAIN_NORMAL_FINITE_DIFF_EPS;
    const auto hl = terrain_height(i, p.x - e, p.z);
    const auto hr = terrain_height(i, p.x + e, p.z);
    const auto hd = terrain_height(i, p.x, p.z - e);
    const auto hu = terrain_height(i, p.x, p.z + e);
    return normalize(float3(hl - hr, 2.0 * e, hd - hu));
}

float2 terrain_slab(uint i, float3 ro, float3 rd) {
    const auto tr = S.terrains[i];
    const auto bmin = float3(tr.bounds0.x, tr.bounds1.x, tr.bounds0.y);
    const auto bmax = float3(tr.bounds0.x + tr.bounds0.z, tr.bounds1.y, tr.bounds0.y + tr.bounds0.w);
    const auto inv = float3(1.0) / rd;
    const auto t0 = (bmin - ro) * inv;
    const auto t1 = (bmax - ro) * inv;
    const auto lo = min(t0, t1);
    const auto hi = max(t0, t1);
    const auto enter = max(max(lo.x, lo.y), lo.z);
    const auto exit = min(min(hi.x, hi.y), hi.z);
    if (exit < enter || exit < RAY_EPSILON) {
        return float2(T_MISS, T_MISS);
    }
    return float2(max(enter, RAY_EPSILON), exit);
}

// terrain_shadow_skip reports whether a shadow ray cannot hit terrain before max_t.
bool terrain_shadow_skip(uint i, float3 origin, float3 dir, float max_t) {
    if (!FEAT_TERRAIN) { return true; }
    const auto tr = S.terrains[i];
    if (dir.y >= -TERRAIN_SHADOW_UPWARD_EPS) {
        return true;
    }
    if (origin.y > tr.bounds1.y && dir.y >= 0.0) {
        return true;
    }
    const auto te = terrain_slab(i, origin, dir);
    const auto t_lim = min(te.y, max_t);
    if (te.x >= t_lim || te.x >= T_MISS) {
        return true;
    }
    return false;
}

uint2 mip_level_dims(uint l0nx, uint l0nz, uint level) {
    auto nx = l0nx;
    auto nz = l0nz;
    for (auto l = 0u; l < level; l = l + 1u) {
        nx = max(1u, (nx + 1u) / 2u);
        nz = max(1u, (nz + 1u) / 2u);
    }
    return uint2(nx, nz);
}

uint mip_level_off(uint base, uint l0nx, uint l0nz, uint level) {
    auto off = base;
    auto nx = l0nx;
    auto nz = l0nz;
    for (auto l = 0u; l < level; l = l + 1u) {
        off += nx * nz;
        nx = max(1u, (nx + 1u) / 2u);
        nz = max(1u, (nz + 1u) / 2u);
    }
    return off;
}

// terrain_seg_near reports whether any point of the ray segment [t0,t1] passes
// within nearEnd of the camera in XZ — i.e. whether hybrid heights can differ
// from the baked grid anywhere on the segment.
bool terrain_seg_near(float3 ro, float3 rd, float t0, float t1, float near_end) {
    const auto a = ro.xz + rd.xz * t0;
    const auto ab = rd.xz * (t1 - t0);
    const auto toc = params.cam_pos.xz - a;
    const auto tt = clamp(dot(toc, ab) / max(dot(ab, ab), TERRAIN_SEG_NEAR_DOT_EPS), 0.0, 1.0);
    const auto d = a + ab * tt - params.cam_pos.xz;
    return dot(d, d) < near_end * near_end;
}

// Height used while marching toward an intersection. Primary rays use the full
// hybrid height within the near band; shadow rays march baked then refine.
float terrain_height_march(uint i, float x, float z, bool hybrid) {
    if (hybrid) {
        return terrain_height(i, x, z);
    }
    return terrain_height_baked(i, x, z);
}

float hit_terrain_fine(uint i, float3 ro, float3 rd, float t_enter, float t_exit, bool refine, bool shadow_ray) {
    const auto tr = S.terrains[i];
    const auto base = tr.bounds1.z;
    // Hoisted per-segment: only segments passing through the near band ever
    // see hybrid heights, so far segments march (and refine) baked-only.
    auto seg_hybrid = false;
    if (tr.island1.z >= HYBRID_LOD_THRESHOLD) {
        seg_hybrid = terrain_seg_near(ro, rd, t_enter, t_exit, tr.island1.y);
    }
    const auto march_hybrid = seg_hybrid && !shadow_ray;
    auto tc = t_enter;
    auto p = ro + rd * tc;
    auto fc = p.y - terrain_height_march(i, p.x, p.z, march_hybrid);
    for (auto iter = 0u; iter < TERRAIN_MARCH_MAX_ITER; iter = iter + 1u) {
        prof_inc(PROF_TERRAIN_STEPS, 1u);
        if (tc >= t_exit) {
            break;
        }
        auto step = base;
        if (shadow_ray) {
            step = base * TERRAIN_MARCH_SHADOW_STEP_SCALE;
        }
        if (fc > 0.0) {
            step = max(step, fc * TERRAIN_MARCH_STEP_ABOVE_FRAC);
            step = min(step, base * TERRAIN_MARCH_STEP_MAX_MULT);
        }
        auto tn = min(tc + step, t_exit);
        const auto pn = ro + rd * tn;
        const auto f_next = pn.y - terrain_height_march(i, pn.x, pn.z, march_hybrid);
        if (f_next <= 0.0 && fc > 0.0) {
            if (!refine) {
                return tn;
            }
            auto lo = tc;
            auto hi = tn;
            for (auto j = 0u; j < TERRAIN_MARCH_REFINE_ITERS; j = j + 1u) {
                const auto m = (lo + hi) * 0.5;
                const auto pm = ro + rd * m;
                if (pm.y - terrain_height_march(i, pm.x, pm.z, seg_hybrid) <= 0.0) {
                    hi = m;
                } else {
                    lo = m;
                }
            }
            const auto th = (lo + hi) * 0.5;
            const auto ph = ro + rd * th;
            if (ph.y - terrain_height_march(i, ph.x, ph.z, seg_hybrid) > TERRAIN_REFINE_REMAIN_ABOVE) {
                tc = th;
                fc = ph.y - terrain_height_march(i, ph.x, ph.z, march_hybrid);
            } else {
                return th;
            }
        } else {
            tc = tn;
            p = pn;
            fc = f_next;
        }
    }
    return T_MISS;
}

// hit_terrain_mip walks the min/max pyramid without a stack: a cell the ray
// misses is crossed in one go, and leaving its parent goes one level up; a cell
// the ray may touch is opened one level down, until the march takes over at
// TERRAIN_MIP_LEAF.
float hit_terrain_mip(uint i, float3 ro, float3 rd, float t_enter, float t_exit, bool refine, bool shadow_ray) {
    const auto tr = S.terrains[i];
    const auto org = tr.bounds0.xy;
    const auto o = ro.xz - org;
    const auto d = rd.xz;
    const auto moves = abs(d) > TERRAIN_MIP_DDA_RD_EPS;
    const auto inv = select(float2(0.0), 1.0 / d, moves);
    const auto dir = select(int2(-1), int2(1), d > 0.0);
    const auto hybrid = tr.island1.z >= HYBRID_LOD_THRESHOLD;
    const auto top = tr.mip.w - 1u;
    const auto leaf = min(top, TERRAIN_MIP_LEAF);
    auto level = min(top, TERRAIN_MIP_START);
    auto tc = t_enter;
    for (auto guard = 0u; guard < TERRAIN_MIP_WALK_GUARD_MAX; guard = guard + 1u) {
        if (tc >= t_exit) {
            return T_MISS;
        }
        const auto cw = tr.coarse.xy * float(1u << level);
        const auto dims = int2(mip_level_dims(tr.mip.y, tr.mip.z, level));
        auto cell = clamp(int2(floor((o + d * tc) / cw)), int2(0), dims - 1);
        auto tx = select(float2(TERRAIN_MIP_DDA_HUGE_T), (float2(cell + max(dir, 0)) * cw - o) * inv, moves);
        // On a border the position may round into the cell just left: step on
        // by the index, or the walk would stand still.
        const auto behind = tx <= tc;
        cell = select(cell, cell + dir, behind);
        tx = select(tx, (float2(cell + max(dir, 0)) * cw - o) * inv, behind);
        if (any(cell < 0) || any(cell >= dims)) {
            return T_MISS;
        }
        const auto tn = max(min(min(tx.x, tx.y), t_exit), tc);

        const auto mm = S.terrain_mip[mip_level_off(tr.mip.x, tr.mip.y, tr.mip.z, level) + uint(cell.y * dims.x + cell.x)];
        const auto y0 = ro.y + rd.y * tc;
        const auto y1 = ro.y + rd.y * tn;
        const auto seg_min = min(y0, y1);
        const auto seg_max = max(y0, y1);
        // Hybrid near-band heights can exceed the baked mip bounds by the fBm
        // amplitude; only borderline cells whose segment passes near the
        // camera need that padding (far cells march baked, bounded by mm).
        auto overlap = seg_max >= mm.x && seg_min <= mm.y;
        if (!overlap && hybrid) {
            const auto mm_pad = tr.analytic.y * TERRAIN_MIP_HYBRID_BOUNDS_PAD_FRAC;
            overlap = seg_max >= mm.x - mm_pad && seg_min <= mm.y + mm_pad
                && terrain_seg_near(ro, rd, tc, tn, tr.island1.y);
        }
        if (overlap) {
            // Started a hair early, so a crossing exactly on a cell border is
            // not lost between two cells.
            const auto t0 = max(tc - TERRAIN_MIP_SEGMENT_EPS, t_enter);
            if (!hybrid && mm.y - mm.x <= TERRAIN_FLAT_RANGE) {
                // Flat ground (a pad): the plane is the surface. Only a
                // crossing from above counts, as in the march.
                const auto tf = ((mm.x + mm.y) * 0.5 - ro.y) / rd.y;
                if (rd.y < 0.0 && tf >= t0 && tf <= tn) {
                    return tf;
                }
            } else if (level > leaf) {
                level = level - 1u;
                continue;
            } else {
                const auto hit = hit_terrain_fine(i, ro, rd, t0, tn, refine, shadow_ray);
                if (hit < T_MISS) {
                    return hit;
                }
            }
        }
        const auto next = select(cell, cell + dir, tx <= tn);
        if (level < top && any((next >> 1) != (cell >> 1))) {
            level = level + 1u;
        }
        tc = tn;
    }
    return T_MISS;
}

float hit_terrain(uint i, float3 ro, float3 rd, float max_t, bool refine, bool shadow_ray) {
    if (!FEAT_TERRAIN) { return T_MISS; }
    const auto te = terrain_slab(i, ro, rd);
    auto t_exit = min(te.y, max_t);
    if (te.x >= t_exit || te.x >= T_MISS) {
        return T_MISS;
    }
    const auto tr = S.terrains[i];
    if (tr.mip.w > 0u) {
        return hit_terrain_mip(i, ro, rd, te.x, t_exit, refine, shadow_ray);
    }
    return hit_terrain_fine(i, ro, rd, te.x, t_exit, refine, shadow_ray);
}

float hit_water(uint i, float3 ro, float3 rd) {
    if (!FEAT_WATER) { return T_MISS; }
    const auto w = S.waters[i];
    if (abs(rd.y) < WATER_RAY_HORIZON_EPS) {
        return T_MISS;
    }
    const auto t = (w.geom.w - ro.y) / rd.y;
    if (t < RAY_EPSILON) {
        return T_MISS;
    }
    const auto p = ro + rd * t;
    if (w.geom.z > 0.0) {
        const auto d = p.xz - w.geom.xy;
        if (dot(d, d) > w.geom.z * w.geom.z) {
            return T_MISS;
        }
    }
    if (w.info.z != 0u) {
        auto th = WATER_SHORELINE_HEIGHT_FLOOR;
        for (auto ti = 0u; ti < params.terrain_count; ti = ti + 1u) {
            th = max(th, terrain_height(ti, p.x, p.z));
        }
        if (th >= w.geom.w) {
            return T_MISS;
        }
    }
    return t;
}

float3 water_normal(uint i, float3 p) {
    if (!FEAT_WATER) { return float3(0.0, 1.0, 0.0); }
    const auto w = S.waters[i];
    if (w.params.x <= 0.0) {
        return float3(0.0, 1.0, 0.0);
    }
    tap_volatile = true;
    const auto phase = scene_time() * w.params.y;
    const auto dx = phase * w.params.z;
    const auto dz = phase * w.params.w;

    // Fade ripples with horizontal distance from camera (see WATER_LOD_*).
    const auto cam_dist = length(eye_pos().xz - p.xz);
    const auto lod = smoothstepf(WATER_LOD_NEAR_M, WATER_LOD_FAR_M, cam_dist);
    const auto amp = w.params.x * (1.0 - lod);
    const auto freq = mix(WATER_RIPPLE_FREQ_NEAR, WATER_RIPPLE_FREQ_FAR, lod);

    // Grazing views stretch reflections; soften micro-ripples at shallow angles.
    const auto grazing = surface_grazing_weight(float3(0.0, 1.0, 0.0), eye_pos() - p);
    const auto ripple_w = amp * grazing;
    if (ripple_w <= WATER_FLAT_NORMAL_RIPPLE_EPS) {
        return float3(0.0, 1.0, 0.0);
    }

    return normalize(float3(
        ripple_w * perlin_xz(p.x * freq + dx, p.z * freq + dz),
        1.0,
        ripple_w * perlin_xz(p.x * freq + dx + WATER_PERLIN_U_OFFSET, p.z * freq + dz + WATER_PERLIN_V_OFFSET)
    ));
}
