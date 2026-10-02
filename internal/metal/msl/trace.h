// trace.h -- ported from internal/webgpu/shaders/modules/trace.wesl.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// Channel switches, packed into params.refl_filter alongside the enable and
// half-res bits because 348 is the last u32 before light_grid_min's alignment.
// Bit 2 leaves the reflection inline and jittered, bit 3 the refraction.
bool refl_chan_on() {
    return (params.refl_filter & 1u) != 0u && (params.refl_filter & 4u) == 0u;
}

bool refr_chan_on() {
    return (params.refl_filter & 1u) != 0u && (params.refl_filter & 8u) == 0u;
}

// True when this lobe should not be traced at this pixel: an AA tap never traces
// one, and a non-lead pixel skips it wherever the blur is wide enough to fill in.
bool lobe_skip(uint gloss_mode, float rough) {
    if (gloss_mode == GLOSS_NEVER) {
        return true;
    }
    return gloss_mode == GLOSS_IF_SHARP && (params.refl_filter & 2u) != 0u && refl_half_ok(rough);
}

bool refl_half_ok(float rough) {
    const auto focal_px = 0.5 * float(params.width) / max(params.aspect * params.fov_scale, 1e-6);
    return 0.25 * rough * focal_px >= REFL_HALF_MIN_PX;
}

// Fixed horizontal axis on the glass (world-up × normal). Used to pin slide direction
// so the ghost offset cannot spin around the normal when rd changes up close.
float3 thin_glass_ghost_axis(float3 n) {
    auto axis = cross(float3(0.0, 1.0, 0.0), n);
    if (length(axis) < 0.001) {
        axis = cross(float3(0.0, 0.0, 1.0), n);
    }
    return normalize(axis);
}

// Slide direction in the plane of incidence (n, rd), sign pinned to ghost_axis.
float3 thin_glass_ghost_slide(float3 n, float3 rd) {
    const auto axis = thin_glass_ghost_axis(n);
    auto slide = cross(cross(n, rd), n);
    if (length(slide) < 0.001) {
        return axis;
    }
    slide = normalize(slide);
    if (dot(slide, axis) < 0.0) {
        slide = -slide;
    }
    return slide;
}

float thin_glass_ghost_surface_shift(float cosi) {
    return THIN_GLASS_PANE_GAP * (1.0 + 4.0 * (1.0 - cosi));
}

// Everything needed to shade a hit, and nothing about what to do next.
//
// Factored out of ray_color so the probe pass can reach it without the segment
// stack, the glossy lobes and the reflection bookkeeping that a probe ray can
// never use. The alternative — a second dispatch written for probes — is the
// same shape as the bug that dropped campfires from an earlier probe shader:
// one more place for a surface type to go quietly missing. There is one
// implementation and both callers use it.
Surface surface_at(Hit hit, float3 ro, float3 rd, float3 hp) {
    auto mat = MAT_DIFFUSE;
    auto surf = float4(0.0, 1.5, 0.0, 0.0);
    // reflect_blur, transmit_blur. Zero on both is every scene that has not
    // asked for the effect, and leaves the lobes exactly where they were.
    auto blur = float2(0.0, 0.0);
    auto alb = float3(1.0, 1.0, 1.0);
    auto n = float3(0.0, 1.0, 0.0);
    auto spec_strength = 0.0;
    auto shininess = 32.0;

    if (hit.kind == 0u) {
        const auto p = S.prims[hit.idx];
        mat = p.info.y;
        surf = p.surf;
        blur = p.surf2.xy;
        spec_strength = p.albedo.w;
        shininess = p.albedo2.w;
        if (shininess <= 0.0) {
            shininess = 32.0;
        }
        // For a transformed primitive evaluate the normal and procedural
        // texture in template/local space, then rotate back to world.
        auto tpl_hp = hp;
        if (hit.inst_idx != HIT_NO_INSTANCE) {
            tpl_hp = inst_local_point(hit.inst_idx, hp);
        }
        auto tex_p = tpl_hp;
        auto tex_n = n;
        auto lrd = rd;
        if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
            lrd = xf_to_local_dir(p, rd);
        }
        auto lhp = tpl_hp;
        if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
            lhp = xf_to_local_point(p, tpl_hp);
        }
        const auto cone_cap = p.info.x == PRIM_CONE && p.geo_b.y > 0.5 && abs(lhp.y - p.geo_a.w) < 0.02;
        const auto to_cam = params.cam_pos.xyz - hp;
        if (cone_cap) {
            n = cone_cap_normal_world(p, ro, hp);
            tex_n = normal_at(p, lhp, lrd);
            const auto grazing = surface_grazing_weight(n, to_cam);
            tex_n = prim_texture_bump_normal(p, lhp, tex_n, grazing);
            tex_p = lhp;
        } else if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
            tex_n = normal_at(p, lhp, lrd);
            auto world_geo_n = xf_to_world_normal(p, tex_n);
            if (hit.inst_idx != HIT_NO_INSTANCE) {
                world_geo_n = inst_world_normal(hit.inst_idx, world_geo_n);
            }
            const auto grazing = surface_grazing_weight(world_geo_n, to_cam);
            tex_n = prim_texture_bump_normal(p, lhp, tex_n, grazing);
            auto ln = xf_to_world_normal(p, tex_n);
            if (hit.inst_idx != HIT_NO_INSTANCE) {
                ln = inst_world_normal(hit.inst_idx, ln);
            }
            n = normalize(ln);
            tex_p = lhp;
        } else {
            tex_n = normal_at(p, tpl_hp, lrd);
            auto world_geo_n = tex_n;
            if (hit.inst_idx != HIT_NO_INSTANCE) {
                world_geo_n = inst_world_normal(hit.inst_idx, tex_n);
            }
            const auto grazing = surface_grazing_weight(world_geo_n, to_cam);
            tex_n = prim_texture_bump_normal(p, lhp, tex_n, grazing);
            n = tex_n;
            if (hit.inst_idx != HIT_NO_INSTANCE) {
                n = inst_world_normal(hit.inst_idx, n);
            }
        }
        if (dot(n, rd) > 0.0) {
            n = -n;
            tex_n = -tex_n;
        }
        if (p.info.x == PRIM_BOX) {
            alb = texture_eval_box(hit.idx, tex_p, tex_n, p.geo_a.xyz, p.geo_b.xyz, p.info.z, plane_albedo(p, hp));
        } else {
            alb = texture_eval_surface(p, tex_p, tex_n, plane_albedo(p, hp));
        }
    } else if (hit.kind == 1u) {
        mat = MAT_DIFFUSE;
        n = terrain_normal(hit.idx, hp);
        n = terrain_zone_shade_normal(hit.idx, hp, n);
        alb = terrain_albedo(hit.idx, hp, n);
        const auto zs = terrain_zone_surface(hit.idx, hp.xz);
        surf.x = zs.rough;
        surf.z = zs.reflect;
        blur.x = zs.reflect_blur;
        spec_strength = zs.specular;
        shininess = zs.shininess;
        if (shininess <= 0.0) {
            shininess = 32.0;
        }
    } else {
        const auto wp = S.waters[hit.idx];
        mat = wp.info.x;
        surf = wp.surf;
        n = water_normal(hit.idx, hp);
        alb = texture_eval(wp.info.y, hp, n, wp.albedo.xyz);
    }

    if (hit.kind != 0u && dot(n, rd) > 0.0) {
        n = -n;
    }

    return Surface{mat, surf, blur, alb, n, spec_strength, shininess};
}

uint bounce_hash(uint v) {
    const auto state = v * 747796405u + 2891336453u;
    const auto word = ((state >> ((state >> 28u) + 4u)) ^ state) * 277803737u;
    return (word >> 22u) ^ word;
}

float bounce_u01(uint seed) {
    return float(bounce_hash(seed)) * (1.0 / 4294967296.0);
}

// The bounce takes over its own per-frame sampling and adaptive rays only when
// MetalFX's denoiser has replaced its temporal filter -- that mode, and the
// bypass that builds ground truths from the same configuration. In temporal-AA
// mode the bounce filter is still on and none of this applies.
bool fx_own_sampling() {
    return FX_MODE && (S.fx_on == 1u || S.fx_on == 2u);
}

// The animation clock: campfire sub-lights, sky clouds, water, flames. Read
// through here so fxq_grad can replay a sample at the time it was traced.
float scene_time() {
    return time_replay_on ? time_replay : params.time;
}

uint bounce_frame() {
    if (bounce_frame_replay != 0xffffffffu) {
        return bounce_frame_replay;
    }
    if (fx_own_sampling()) {
        return S.fx_frame;
    }
    return params.bounce_temporal >> BOUNCE_TEMPORAL_FRAME_SHIFT;
}

// BOUNCE_FLAG_HALF: this pixel gathers a hemisphere this frame.
//
// A checkerboard that inverts every frame, rather than a fixed half. A fixed
// one would leave the other half permanently dependent on its neighbours, which
// is a static spatial bias -- the thing most likely to read as a pattern. This
// way every pixel is sampled every other frame and the temporal filter, which
// is already reprojecting and averaging, closes the gap. The pixels that skip a
// frame keep last frame's estimate rather than a neighbour's.
bool bounce_traced(uint2 gid) {
    // Quarter-resolution MetalFX bounce (fx_on == 5): the gather moves out of
    // trace_main into bounce_quarter, one thread per 2x2 block. Gathering one
    // pixel in four here instead would leave every SIMD group waiting on its
    // gathering lanes -- per-pixel half rate saved 13% where per-tile saved 37%
    // for the same rays (docs/diffuse-bounce.md).
    // SVGF's quarter-resolution gather (Scene.svgf_quarter) likewise moves it
    // into svgf_quarter.
    if (S.fx_on == 5u || S.svgf_quarter != 0u) {
        return false;
    }
    if ((params.bounce_flags & BOUNCE_FLAG_HALF) == 0u) {
        return true;
    }
    if ((params.bounce_flags & BOUNCE_FLAG_HALF_TILE) != 0u) {
        // Workgroup granularity: @workgroup_size is 8x8, so this is constant
        // across every SIMD group and the skip is a real branch rather than a
        // lane mask.
        return (((gid.x >> 3u) + (gid.y >> 3u) + bounce_frame()) & 1u) == 0u;
    }
    return ((gid.x + gid.y + bounce_frame()) & 1u) == 0u;
}

float bounce_ign(float2 p) {
    return fract(52.9829189 * fract(dot(p, float2(0.06711056, 0.00583715))));
}

float2 bounce_sample_2d(uint i, uint rays) {
    // One index through frames and samples together, so a pixel's rays never
    // repeat a direction across the temporal window.
    const auto n = float(bounce_frame() * rays + i);
    const auto r2 = float2(fract(n * BOUNCE_R2_A1), fract(n * BOUNCE_R2_A2));
    // The second offset swaps the pixel's components rather than translating
    // it. IGN is fract(c * fract(dot(p, k))), so ign(p + d) shares all of p's
    // structure with a constant inner shift: measured correlation +0.29, and
    // the pair covers 12.5% of the unit square -- it collapses onto diagonals,
    // making a 2D rotation effectively 1D. ign(p.yx + d) is a different linear
    // form: correlation +0.0001, full occupancy.
    // The per-pixel rotation: what full decorrelation looks like.
    const auto pix = float2(
        bounce_ign(bounce_pixel),
        bounce_ign(bounce_pixel.yx + float2(11.0, 23.0))
    );
    auto off = pix;
    if ((params.bounce_flags & BOUNCE_FLAG_COHERENT) != 0u) {
        auto tile = params.bounce_tile;
        if (tile < 1.0) {
            tile = BOUNCE_COHERENT_TILE;
        }
        // The tile grid is deliberately *not* jittered per frame. Offsetting it
        // so a pixel shares with a different set each frame sounds like free
        // decorrelation and is neither: the win needs the tile aligned to the
        // dispatch, so an offset grid makes a workgroup span several tiles and
        // brings the divergence back (98.3 -> 117.9 ms), while neighbouring
        // pixels still share most of their tiles over a 32-frame window and
        // their histories stay just as correlated (tile spread 0.857 -> 0.849).
        const auto rot = floor(bounce_pixel / tile);
        const auto base = float2(
            bounce_ign(rot),
            bounce_ign(rot.yx + float2(11.0, 23.0))
        );
        // One rotation for the tile, plus a fraction of each pixel's own.
        //
        // At spread 0 a tile is sixteen copies of one sample, so the a-trous
        // averaging over it has nothing to average and the tile's effective
        // sample count is one -- which is the cloud, and it is a count problem
        // rather than a sampling one. At 1 the sum of two uniforms is uniform
        // again and this is exactly the per-pixel sampler, coherence and all.
        // In between the tile's rays span a cone: near enough to walk the same
        // part of the tree, far enough apart that averaging them means
        // something.
        off = base + params.bounce_spread * pix;
    }
    return fract(r2 + off);
}

uint bounce_seed(float3 hp) {
    const auto q = to_i32(floor(hp * BOUNCE_SEED_SCALE));
    auto h = (to_u32(q.x) * 73856093u) ^ (to_u32(q.y) * 19349663u) ^ (to_u32(q.z) * 83492791u);
    // Each frame draws new directions whenever something downstream averages
    // frames: the bounce's own temporal filter, or MetalFX.
    if ((params.bounce_temporal & BOUNCE_TEMPORAL_ON) != 0u || fx_own_sampling()) {
        h = h ^ (bounce_frame() * 2654435761u);
    }
    return bounce_hash(h);
}

// bounce_new_to_view reports that a world point was outside the previous
// frame's frustum, so no amount of waiting will give it a history.
//
// Deliberately only the frustum test, not the full validity check the temporal
// pass does: that one needs the stored record at the reprojected pixel, and
// this runs in the megakernel's hot path where a dependent storage read costs
// more than the rays it would save. Disocclusion behind a silhouette is missed
// and keeps the ordinary ray count; the border band, which is 12.1% of the
// frame backing away against 0.2% walking forwards, is caught exactly.
bool bounce_new_to_view(float3 wp) {
    if (fx_own_sampling()) {
        // MetalFX mode has no bounce history but the same blind spot: a
        // newly revealed pixel has nothing for MetalFX to accumulate either.
        const auto pr = fx_reproject(wp);
        return pr.z <= 0.0 || pr.x < 0.0 || pr.y < 0.0 ||
               pr.x >= float(params.width) || pr.y >= float(params.height);
    }
    if ((params.bounce_temporal & BOUNCE_TEMPORAL_ON) == 0u) {
        return false;
    }
    if ((params.bounce_temporal & BOUNCE_TEMPORAL_RESET) != 0u) {
        return true;
    }
    const auto pr = bounce_reproject(wp);
    if (pr.z <= 0.0) {
        return true;
    }
    return pr.x < 0.0 || pr.y < 0.0 || pr.x >= float(params.width) || pr.y >= float(params.height);
}

// Cosine-weighted direction about n, by Malley's method: sample the unit disc
// uniformly and lift it to the hemisphere. The frame is Duff et al.'s
// branchless orthonormal basis, which has no singularity at either pole --
// worth the four extra multiplies here, because a degenerate frame at n.z = -1
// would put a seam of black pixels across every downward-facing surface.
float3 bounce_dir(float3 n, float u1, float u2) {
    const auto r = sqrt(u1);
    const auto phi = 6.2831853 * u2;
    const auto dx = r * cos(phi);
    const auto dy = r * sin(phi);
    const auto dz = sqrt(max(0.0, 1.0 - u1));

    const auto sgn = select(-1.0, 1.0, n.z >= 0.0);
    const auto a = -1.0 / (sgn + n.z);
    const auto b = n.x * n.y * a;
    const auto t0 = float3(1.0 + sgn * n.x * n.x * a, sgn * b, -sgn * n.x);
    const auto t1 = float3(b, sgn + n.y * n.y * a, -n.y);
    return normalize(t0 * dx + t1 * dy + n * dz);
}

// bounce_gather returns the indirect radiance leaving this hit, already
// weighted by albedo. `tw` is the throughput the *primary* segment carries;
// each ray is handed its own share of it so shade_diffuse's display-space
// shadow gate can tell how little a bounce-lit shadow is worth and skip the
// ray. That gate is the reason this is affordable at all.
float3 bounce_gather(float3 hp, float3 ep, float3 n, float3 alb, float3 tw, uint rays) {
    if (rays == 0u) {
        return float3(0.0);
    }
    const auto seed = bounce_seed(hp);
    const auto inv = 1.0 / float(rays);
    const auto sub_tw = tw * alb * inv;
    auto sum = float3(0.0, 0.0, 0.0);
    const auto blue = (params.bounce_flags & BOUNCE_FLAG_BLUE) != 0u;
    for (auto i = 0u; i < rays; i = i + 1u) {
        const auto s = seed + i * 0x9e3779b9u;
        auto u = float2(bounce_u01(s), bounce_u01(s ^ 0x85ebca6bu));
        if (blue) {
            u = bounce_sample_2d(i, rays);
        }
        const auto rd = bounce_dir(n, u.x, u.y);
        prof_inc(PROF_BOUNCE_RAYS, 1u);
        const auto hit = nearest_hit(ep, rd);
        if (hit.idx == 0xffffffffu) {
            // The sky is indirect light like any other. Note this is the same
            // sky() the primary miss uses, so a bounce off a floor picks up
            // the real gradient rather than the ambient constant's average.
            sum = sum + sky(rd);
            continue;
        }
        const auto bhp = ep + rd * hit.t;
        const auto sf = surface_at(hit, ep, rd, bhp);
        if (sf.mat == MAT_EMIT) {
            sum = sum + sf.alb;
            continue;
        }
        // record = false: the primary hit's shadow record was snapshotted
        // before this ran, and shade_diffuse resets those accumulators on
        // entry, so a bounce can never be mistaken for the pixel's own shadow.
        //
        // spec/shine 0: a bounce stands in for a broad patch of wall, and a
        // point light standing in for something broad draws a small bright dot
        // where the thing it represents would spread a wide dim sheen. Same
        // reason [[light]] carries `specular = false`.
        // The roulette seed is this ray's own, decorrelated from the direction
        // draw and forced nonzero (zero means "trace every shadow ray"). It
        // already carries the frame counter through bounce_seed, so successive
        // frames roulette differently and the temporal mean converges.
        sum = sum + shade_diffuse(bhp, sf.alb, sf.n, bhp + sf.n * SURFACE_EPSILON, sub_tw, rd, 0.0, 0.0, false, (s ^ 0xb5297a4du) | 1u);
    }
    // Irradiance, with the primary albedo deliberately *not* applied: see
    // bounce_alb in types.wesl. bounce_resolve multiplies it back in after the
    // filters have run. The albedo is still in sub_tw above, which is the true
    // throughput the shadow gate needs.
    if ((params.bounce_flags & BOUNCE_FLAG_NO_DEMOD) != 0u) {
        return alb * sum * inv;
    }
    return sum * inv;
}

// The albedo bounce_resolve remodulates by: the surface's, or white when the
// A/B flag has already folded it into the filtered term.
float3 bounce_demod_alb(float3 alb) {
    if ((params.bounce_flags & BOUNCE_FLAG_NO_DEMOD) != 0u) {
        return float3(1.0, 1.0, 1.0);
    }
    return alb;
}

uint bounce_rays_wanted() {
    return min(params.bounce_rays, BOUNCE_MAX_RAYS);
}

// True when the indirect term is held out of the pixel for the reconstruction
// passes rather than added inline at the hit. With neither filter enabled there
// is nothing downstream to add it back, so it goes straight into `lit`.
bool bounce_held_out() {
    return params.bounce_rays != 0u &&
        (params.bounce_atrous != 0u || (params.bounce_temporal & BOUNCE_TEMPORAL_ON) != 0u);
}

TraceResult ray_color(float3 origin, float3 dir0, uint gloss_mode) {
    auto accum = float3(0.0, 0.0, 0.0);
    // Everything reached through the primary glossy lobe, accumulated alongside
    // rather than instead: each site adds its contribution to accum as before
    // and, masked, to gloss. color is then accum - gloss. One extra multiply-add
    // per site and no branch, which is the trade this kernel rewards.
    auto refl_acc = float3(0.0, 0.0, 0.0);
    auto refr_acc = float3(0.0, 0.0, 0.0);
    auto refl_t = -1.0;
    auto refr_t = -1.0;
    auto refl_blur = 0.0;
    auto refr_blur = 0.0;
    auto refl_seen = false;
    auto refr_seen = false;
    auto lobe_n = float3(0.0, 0.0, 0.0);
    auto lobe_d = 0.0;
    // The held-out indirect term, and the ambient constant an AA tap kept in
    // place of one. Only the primary hit contributes to either.
    auto bounce_out = float3(0.0, 0.0, 0.0);
    // The albedo bounce_out was demodulated by, carried out alongside it.
    auto bounce_alb_out = float3(1.0, 1.0, 1.0);
    auto ambient_out = float3(0.0, 0.0, 0.0);
    array<RaySeg, MAX_SEGS> stack = {};
    stack[0] = RaySeg{origin, dir0, float3(1.0, 1.0, 1.0), 0u,
                      select(0u, RAYSEG_THRU, (params.bounce_flags & BOUNCE_FLAG_GLASS) != 0u)};
    auto sp = 1u;
    auto primary = Hit{0.0, 0xffffffffu, 0u, HIT_NO_INSTANCE};
    auto got_primary = false;
    auto max_sp = 1u;
    auto sh_out = ShadowAux{float3(0.0, 0.0, 0.0), 0.0, float3(0.0, 1.0, 0.0), 0.0, float3(0.0, 0.0, 0.0), 0.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), 0.0, float3(0.0, 0.0, 0.0), 0.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), -1.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), -1.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), 0.0,
        // Bounce filter slots: ping, pong, history, history-write, prev
        // geometry, held-out albedo.
        float3(0.0, 0.0, 0.0), 0.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), 0.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), 0.0, float3(1.0, 1.0, 1.0), 0.0};
    // sh_out.soft_applied / soft_applied_m stay 0 here; only shadow_soften_v sets them.

    while (true) {
        // Sampled before the pop, so this is the stack's high-water mark.
        // Guarded: normal frames must not pay for the diagnostic.
        if (params.profile_enabled != 0u) {
            max_sp = max(max_sp, sp);
        }
        if (sp == 0u) {
            break;
        }
        sp = sp - 1u;
        const auto seg = stack[sp];
        const auto ro = seg.ro;
        const auto tw = seg.w;
        const auto depth = seg.depth;
        const auto seg_tag = seg.tag;
        const auto rmask = select(0.0, 1.0, (seg_tag & RAYSEG_REFL) != 0u);
        const auto tmask = select(0.0, 1.0, (seg_tag & RAYSEG_REFR) != 0u);
        // A held-out lobe is added back by the reflection filter, so only the
        // sharp part of the overlay subtree is counted here.
        const auto omask = select(0.0, 1.0, (seg_tag & RAYSEG_FXOVER) != 0u && (seg_tag & RAYSEG_LOBE) == 0u);
        const auto inherit = seg_tag & (FX_MODE ? (RAYSEG_LOBE | RAYSEG_FXOVER) : RAYSEG_LOBE);
        auto rd = seg.rd;
        Hit hit = {};
        if (depth == 0u) {
            const auto pre = nearest_hit(ro, rd);
            const auto occluded = pre.idx != 0xffffffffu;
            const auto rd_new = heat_shimmer_dir(ro, rd, scene_time(), pre.t, occluded);
            if (dot(rd_new, rd) < 0.99999) {
                rd = rd_new;
                hit = nearest_hit(ro, rd);
            } else {
                hit = pre;
            }
        } else {
            hit = nearest_hit(ro, rd);
        }
        prof_inc(PROF_PATH_SEGS, 1u);
        if (rmask > 0.0 && !refl_seen) {
            refl_seen = true;
            refl_t = hit.t;
        }
        if (tmask > 0.0 && !refr_seen) {
            refr_seen = true;
            refr_t = hit.t;
        }
        if (!got_primary) {
            primary = hit;
            got_primary = true;
        }
        if (seg_tag != RAYSEG_GHOST) {
            const auto c_flame = tw * accumulate_flame(ro, rd, hit.t, scene_time());
            accum = accum + c_flame;
            refl_acc = refl_acc + c_flame * rmask;
            if (FX_MODE) { fx_over = fx_over + c_flame * omask; }
            refr_acc = refr_acc + c_flame * tmask;
        }
        if (hit.idx == 0xffffffffu) {
            prof_inc(PROF_SKY, 1u);
            if (depth == 0u) {
                prof_inc(PROF_PRI_SKY, 1u);
            }
            if (FX_MODE && depth >= 1u && fx_specular_primary && seg_tag != RAYSEG_GHOST &&
                (seg_tag & RAYSEG_FXOVER) == 0u && tw_peak(tw) > fx_repl_tw) {
                // Sky through the pane, or in the mirror.
                fx_repl = true;
                fx_repl_sky = true;
                fx_repl_tw = tw_peak(tw);
            }
            const auto c_sky = tw * sky(rd);
            accum = accum + c_sky;
            refl_acc = refl_acc + c_sky * rmask;
            if (FX_MODE) { fx_over = fx_over + c_sky * omask; }
            refr_acc = refr_acc + c_sky * tmask;
            continue;
        }

        if (hit.kind == 0u) {
            prof_inc(PROF_HIT_PRIM, 1u);
            if (hit.inst_idx != HIT_NO_INSTANCE) {
                prof_inc(PROF_HIT_INST, 1u);
            }
            if (depth == 0u) {
                prof_inc(PROF_PRI_HIT_PRIM, 1u);
                if (hit.inst_idx != HIT_NO_INSTANCE) {
                    prof_inc(PROF_PRI_HIT_INST, 1u);
                }
            }
        } else if (hit.kind == 1u) {
            prof_inc(PROF_HIT_TERRAIN, 1u);
            if (depth == 0u) {
                prof_inc(PROF_PRI_HIT_TERRAIN, 1u);
            }
        } else if (hit.kind == 2u) {
            prof_inc(PROF_HIT_WATER, 1u);
            if (depth == 0u) {
                prof_inc(PROF_PRI_HIT_WATER, 1u);
            }
        }

        const auto hp = ro + rd * hit.t;
        const auto sf = surface_at(hit, ro, rd, hp);
        const auto mat = sf.mat;
        const auto surf = sf.surf;
        const auto blur = sf.blur;
        const auto alb = sf.alb;
        const auto n = sf.n;
        const auto spec_strength = sf.spec_strength;
        const auto shininess = sf.shininess;
        const auto surf_eps = SURFACE_EPSILON;

        if (FX_MODE && depth == 0u && fx_t < 0.0f) {
            fx_t = hit.t;
            fx_n = n;
            fx_alb = alb;
            fx_surf = surf;
            fx_mat = mat;
            fx_specular_primary = mat == MAT_GLASS || mat == MAT_MIRROR || mat == MAT_METAL;
            fx_p0 = hp;
        } else if (FX_MODE && depth >= 1u && fx_specular_primary && seg_tag != RAYSEG_GHOST &&
                   (seg_tag & RAYSEG_FXOVER) == 0u &&
                   (mat == MAT_DIFFUSE || mat == MAT_CHECKER || mat == MAT_EMIT) &&
                   tw_peak(tw) > fx_repl_tw) {
            fx_repl = true;
            fx_repl_sky = false;
            fx_repl_tw = tw_peak(tw);
            // Virtual distance: along the chain for a mirror, straight
            // through for glass (a thin pane barely bends the ray).
            fx_repl_t = select(distance(origin, hp), fx_t + distance(fx_p0, hp), depth == 1u && fx_mat != MAT_GLASS);
            fx_repl_n = n;
            // Throughput-weighted, so demodulating by it also takes out the
            // glass tint the colour carries.
            fx_repl_alb = tw * alb;
            fx_repl_surf = surf;
            fx_repl_mat = mat;
        }

        if (mat == MAT_EMIT) {
            const auto c_emit = tw * alb;
            accum = accum + c_emit;
            refl_acc = refl_acc + c_emit * rmask;
            if (FX_MODE) { fx_over = fx_over + c_emit * omask; }
            refr_acc = refr_acc + c_emit * tmask;
            continue;
        }

        const auto ep = hp + n * surf_eps;
        if (seg_tag == RAYSEG_GHOST) {
            const auto c_ghost = tw * shade_ghost(hp, alb, n, ep);
            accum = accum + c_ghost;
            refl_acc = refl_acc + c_ghost * rmask;
            if (FX_MODE) { fx_over = fx_over + c_ghost * omask; }
            refr_acc = refr_acc + c_ghost * tmask;
            continue;
        }

        const auto rough = surf.x;
        auto ior = surf.y;
        if (ior == 0.0) {
            ior = 1.5;
        }
        auto transmit = surf.w;
        if (transmit == 0.0) {
            transmit = 0.9;
        }
        // reflective = depth < max_bounce_depth && mirror enabled.
        auto max_depth = params.max_bounce_depth;
        if (max_depth == 0u) {
            max_depth = 2u;
        }

        const auto reflective = depth < max_depth && params.mirror != 0u;
        // Throughput this segment carries, and the albedo-weighted brightness a
        // child spawned here could still contribute. Child lobes below
        // SEG_MIN_CONTRIB are dropped: see the constant in types.wesl.
        const auto twm = tw_peak(tw);
        const auto twm_alb = twm * tw_peak(alb);

        if ((mat == MAT_MIRROR || mat == MAT_METAL) && reflective) {
            prof_inc(PROF_MIRROR_BOUNCES, 1u);
            if (twm_alb * 0.96 > SEG_MIN_CONTRIB && sp < MAX_SEGS) {
                stack[sp] = RaySeg{ep, jitter_dir(reflect(rd, n), hp, rough), tw * alb * 0.96, depth + 1u, inherit};
                sp = sp + 1u;
            }
            continue;
        }

        if (mat == MAT_GLASS && reflective) {
            prof_inc(PROF_GLASS_BOUNCES, 1u);
            const auto cosi = max(0.0, -dot(rd, n));
            auto r0 = (1.0 - ior) / (1.0 + ior);
            r0 = r0 * r0;
            const auto fres = r0 + (1.0 - r0) * pow(1.0 - cosi, 5.0);
            const auto reflectance = fres + (1.0 - fres) * (1.0 - transmit);
            const auto thin = hit.kind == 0u && (S.prims[hit.idx].info.w & PRIM_FLAG_GLASS_THIN) != 0u;
            const auto eta = 1.0 / ior;
            const auto k = 1.0 - eta * eta * (1.0 - cosi * cosi);
            const auto tir = k < 0.0;
            auto w_refl = reflectance;
            if (tir) {
                w_refl = 1.0;
            }

            const auto w_trans = twm_alb * (1.0 - reflectance);

            if (thin) {
                // Single-sheet glass: enter + exit refraction in one hop (ior
                // controls bend strength). Skips a separate back-face trace hit
                // and its Fresnel lobes, so it stays cheaper than thick glass.
                if (!tir && w_refl < 0.98 && w_trans > SEG_MIN_CONTRIB && sp < MAX_SEGS) {
                    const auto cost = sqrt(k);
                    const auto rd_in = normalize(rd * eta + n * (eta * cosi - cost));
                    const auto enter_hp = hp - n * surf_eps;
                    const auto t_span = thin_glass_exit_t(S.prims[hit.idx], enter_hp, rd_in, 0.0);
                    const auto exit_hp = enter_hp + rd_in * t_span;
                    const auto exit_n = -n;
                    const auto eta_out = ior;
                    const auto cosi_out = max(0.0, dot(rd_in, exit_n));
                    const auto k_out = 1.0 - eta_out * eta_out * (1.0 - cosi_out * cosi_out);
                    if (k_out >= 0.0) {
                        const auto cost_out = sqrt(k_out);
                        auto rd_out = jitter_dir(normalize(rd_in * eta_out + exit_n * (eta_out * cosi_out - cost_out)), exit_hp, rough * 0.35);
                        auto ttag = inherit;
                        auto t_skip = false;
                        if (depth == 0u && blur.y > 0.0 && refr_chan_on()) {
                            refr_blur = blur.y;
                            lobe_n = n;
                            lobe_d = hit.t;
                            if (lobe_skip(gloss_mode, blur.y)) {
                                refr_t = -2.0;
                                t_skip = true;
                            } else {
                                ttag = RAYSEG_REFR | (FX_MODE ? (inherit & RAYSEG_FXOVER) : 0u);
                            }
                        }
                        if (!t_skip) {
                            if ((seg_tag & RAYSEG_THRU) != 0u && (ttag & RAYSEG_LOBE) == 0u) {
                                ttag = ttag | RAYSEG_THRU;
                            }
                            stack[sp] = RaySeg{exit_hp + exit_n * surf_eps, rd_out, tw * alb * (1.0 - reflectance), depth + 1u, ttag};
                            sp = sp + 1u;
                        }
                    }
                }
            } else {
                // Thick glass: refract at this interface; the back face is a
                // separate hit with its own Fresnel/refraction lobes.
                if (!tir && w_refl < 0.98 && w_trans > SEG_MIN_CONTRIB && sp < MAX_SEGS) {
                    const auto cost = sqrt(k);
                    auto rr = jitter_dir(normalize(rd * eta + n * (eta * cosi - cost)), hp, rough * 0.35);
                    auto ttag = inherit;
                    auto t_skip = false;
                    if (depth == 0u && blur.y > 0.0 && refr_chan_on()) {
                        refr_blur = blur.y;
                        lobe_n = n;
                        lobe_d = hit.t;
                        if (lobe_skip(gloss_mode, blur.y)) {
                            refr_t = -2.0;
                            t_skip = true;
                        } else {
                            ttag = RAYSEG_REFR | (FX_MODE ? (inherit & RAYSEG_FXOVER) : 0u);
                        }
                    }
                    if (!t_skip) {
                        if ((seg_tag & RAYSEG_THRU) != 0u && (ttag & RAYSEG_LOBE) == 0u) {
                            ttag = ttag | RAYSEG_THRU;
                        }
                        stack[sp] = RaySeg{hp - n * surf_eps, rr, tw * alb * (1.0 - reflectance), depth + 1u, ttag};
                        sp = sp + 1u;
                    }
                }
            }

            // Reflected lobe (the world in front of the pane). Its weight is the
            // Fresnel reflectance, so even a head-on clear window keeps a ~4%
            // floor. reflMin keeps deep, faint bounces bounded.
            auto refl_min = 0.02;
            if (depth > 0u) {
                refl_min = 0.2;
            }
            if (w_refl > refl_min && twm * w_refl > SEG_MIN_CONTRIB && sp < MAX_SEGS) {
                auto rd_refl = jitter_dir(reflect(rd, n), hp, rough);
                auto rtag = inherit;
                // The main chain is the primary ray and whatever it passes
                // through; a pane anywhere along it sends its reflection to
                // the overlay, so glass behind glass keeps its reflections too.
                if (FX_MODE && S.fx_on != 0u && (seg_tag & RAYSEG_FXOVER) == 0u && seg_tag != RAYSEG_GHOST) {
                    rtag = rtag | RAYSEG_FXOVER;
                }
                auto r_skip = false;
                if (depth == 0u && blur.x > 0.0 && refl_chan_on()) {
                    refl_blur = blur.x;
                    lobe_n = n;
                    lobe_d = hit.t;
                    if (lobe_skip(gloss_mode, blur.x)) {
                        refl_t = -2.0;
                        r_skip = true;
                    } else {
                        rtag = RAYSEG_REFL | (FX_MODE ? (inherit & RAYSEG_FXOVER) : 0u);
                    }
                }
                if (!r_skip) {
                    stack[sp] = RaySeg{ep, rd_refl, tw * w_refl, depth + 1u, rtag};
                    sp = sp + 1u;
                }

                // The thin-glass ghost stays inline and unfiltered for now: it
                // is a second-pane reflection at a different angle, so it is not
                // the lobe either channel is holding out, and at 0.42 of an
                // already-Fresnel weight it is faint enough to leave sharp.

                if (thin && depth == 0u && params.thin_glass_ghost != 0u && sp < MAX_SEGS) {
                    const auto slide = thin_glass_ghost_slide(n, rd);
                    const auto surf_shift = thin_glass_ghost_surface_shift(cosi);
                    const auto ang = min(surf_shift / max(hit.t, 0.35), THIN_GLASS_GHOST_ANG_MAX);
                    const auto rd_pane2 = normalize(rd + slide * ang);
                    const auto ghost_w = w_refl * THIN_GLASS_GHOST_WEIGHT;
                    auto ghost_rd = reflect(rd_pane2, n);
                    if (rough > 0.001) {
                        ghost_rd = jitter_dir(ghost_rd, hp, rough * 1.5);
                    }
                    if (ghost_w > refl_min && twm * ghost_w > SEG_MIN_CONTRIB) {
                        stack[sp] = RaySeg{ep, ghost_rd, tw * ghost_w, max_depth, RAYSEG_GHOST};
                        sp = sp + 1u;
                    }
                }
            }
            if (spec_strength > 0.0) {
                const auto c_spec = tw * shade_specular(hp, n, ep, tw, rd, spec_strength, shininess);
                accum = accum + c_spec;
                refl_acc = refl_acc + c_spec * rmask;
                if (FX_MODE) { fx_over = fx_over + c_spec * omask; }
                refr_acc = refr_acc + c_spec * tmask;
            }
            continue;
        }

        // Diffuse / checker, plus mirror/metal/glass falling through here at the
        // depth cap (or when reflections are disabled): shaded as diffuse.
        // The pixel's own surface: the primary hit, or with BOUNCE_FLAG_GLASS
        // the first diffuse hit behind clear glass (RAYSEG_THRU).
        const auto thru = depth > 0u && (seg_tag & RAYSEG_THRU) != 0u;
        const auto own = depth == 0u || thru;
        auto lit = shade_diffuse(hp, alb, n, ep, tw, rd, spec_strength, shininess, own, 0u);
        if (own) {
            // Snapshot before any deeper segment shades and resets these.
            // Weighted by tw so a shadow seen through glass is softened by the
            // same amount its light was attenuated.
            // Behind a flat pane the ray is parallel to the camera ray but
            // shifted, so the depth is where the camera ray meets this
            // surface's plane: the rebuilt point stays on the surface.
            auto rec_t = hit.t;
            if (depth > 0u) {
                const auto ndd = dot(n, dir0);
                rec_t = abs(ndd) > 0.05 ? dot(n, hp - origin) / ndd : distance(origin, hp);
            }
            sh_out = shadow_aux_snapshot(tw, n, rec_t);
        }
        // Traced indirect light, primary hits only: one extra bounce and no
        // more. It runs after the snapshot above because bounce_gather calls
        // shade_diffuse again and resets every shadow accumulator it reads.
        //
        // Depth 0 only is what keeps this bounded. A bounce spawned at every
        // depth would multiply with the reflection tree -- a glossy floor
        // reflecting a wall would gather a hemisphere at both ends -- and the
        // segment stack has no room for it (MAX_SEGS is measured, not spare).
        auto seg_bounce = float3(0.0, 0.0, 0.0);
        auto seg_ambient = float3(0.0, 0.0, 0.0);
        const auto brays = bounce_rays_wanted();
        if (brays != 0u && own && (mat == MAT_DIFFUSE || mat == MAT_CHECKER)) {
            // At half rate the ambient swap still happens on every pixel -- it
            // is the shading rule, not the sampling rate, and a pixel shaded by
            // a different rule than its neighbours is the halo bug again.
            // Take the ambient constant back out first. It is a stand-in for
            // exactly the quantity the bounce now measures, so keeping both
            // counts indirect light twice and reads as "GI made the scene
            // brighter" rather than "GI moved the light around". Captured into
            // a local because bounce_gather overwrites sh_ambient.
            //
            // params.bounce_ambient puts a share of it back, for scenes tuned
            // so hard against the constant that removing it leaves them black.
            const auto amb = sh_ambient;
            // Swapping that constant for a traced estimate is a *shading*
            // decision; gathering a hemisphere is a *sampling* one. They were
            // one branch, and an AA tap -- which skips the sampling -- skipped
            // the shading with it. The tap then carried an ambient term the
            // centre had removed, was handed the centre's indirect on top, and
            // came out brighter than its own pixel by exactly that constant. At
            // AA_TAP_WEIGHT on the pixels AA flags, that is a bright outline
            // around every silhouette in the frame. Measured on the server-room
            // view: 93% of AA pixels brightened, mean +5.9 levels, peak +96,
            // against an even 50/50 at +0.5 with the bounce off.
            if (bounce_allowed) {
                lit = max(lit - amb * (1.0 - params.bounce_ambient), float3(0.0, 0.0, 0.0));
                // Set here and nowhere else. The accumulation below runs for
                // every segment at every depth, so assigning the albedo there
                // left it holding whatever the *last* segment of the ray tree
                // hit -- the far side of a glass pane, a mirror's subject --
                // and remodulating by that drew hard vertical bars down the
                // atrium columns. Same shape as the bug where bounce_out was
                // assigned rather than accumulated.
                // Times the throughput: 1 for a primary hit, the panes'
                // transmission behind glass. The held-out bounce is remodulated
                // by this alone (bounce_resolve), so it has to carry both.
                bounce_alb_out = bounce_demod_alb(alb) * tw;
                // The quarter-resolution modes gather in their own kernels,
                // at a point rebuilt as camera + ray * depth. Behind glass
                // that turns the ray -- the office's slatted partition, rough
                // panes -- that point is somewhere else, and gathering there
                // put the light behind the partition in the wrong places, as
                // streaks. So a block's sample pixel behind glass gathers here,
                // at the true hit, and the quarter kernel takes this value.
                const auto quarter = S.fx_on == 5u || S.svgf_quarter != 0u;
                const auto thru_here = quarter && thru && all((int2(bounce_gid) % fxq_k()) == 0);
                if (bounce_traced(bounce_gid) || thru_here) {
                    thru_gathered = thru_here;
                    auto rays = brays;
                    if ((params.bounce_flags & BOUNCE_FLAG_ADAPT) != 0u && bounce_new_to_view(hp)) {
                        // Nothing to accumulate here and nothing to borrow, so
                        // spend the budget instead. Arithmetic only: the test is
                        // whether this point was inside the previous frustum,
                        // which needs no storage read in the hot path.
                        rays = min(rays * BOUNCE_ADAPT_BOOST, BOUNCE_MAX_RAYS);
                    }
                    seg_bounce = bounce_gather(hp, ep, n, alb, tw, rays);
                    if (!FX_MODE && depth == 0u && S.svgf_grad != 0u) {
                        svgf_grad_keep(hp, n, alb, seg_bounce, rays);
                    }
                }
                // Inline when nothing downstream will add it back, but reported
                // either way: an AA tap landing on this surface wants it. tw is
                // 1 at depth 0, so the glossy split below is the one weight
                // these still owe.
                if (!bounce_held_out()) {
                    // Nothing downstream will remodulate, so do it here.
                    lit = lit + alb * seg_bounce;
                }
            } else {
                // An AA tap gathers nothing, so the constant stays in and is
                // reported instead. supersample_edge swaps it for the centre's
                // estimate where the tap shares the centre's surface, and keeps
                // it where it does not: a tap on different geometry has no
                // indirect estimate of its own, and this constant is precisely
                // what stood in for one before the bounce existed.
                seg_ambient = amb;
            }
        }
        const auto refl = surf.z;
        // A glossy lobe on a *primary* hit is the sheen the scene author asked
        // for, however faint, so it only has to clear the generic
        // SEG_MIN_CONTRIB floor. Only reflections seen inside another
        // reflection are pruned by GLOSSY_MIN_CONTRIB.
        auto glossy_min = GLOSSY_MIN_CONTRIB;
        if (depth == 0u) {
            glossy_min = SEG_MIN_CONTRIB;
        }
        if (refl > 0.0 && reflective && twm * refl > glossy_min && (mat == MAT_DIFFUSE || mat == MAT_CHECKER) && sp < MAX_SEGS) {
            const auto c_lit_r = tw * lit * (1.0 - refl);
            // Accumulated, not assigned: the loop keeps popping segments after
            // the primary hit, and every one of them carries seg_bounce = 0.
            bounce_out = bounce_out + seg_bounce * (1.0 - refl);
            ambient_out = ambient_out + seg_ambient * (1.0 - refl);
            accum = accum + c_lit_r;
            refl_acc = refl_acc + c_lit_r * rmask;
            if (FX_MODE) { fx_over = fx_over + c_lit_r * omask; }
            refr_acc = refr_acc + c_lit_r * tmask;
            if (own) {
                // A glossy surface keeps only (1 - refl) of its direct lighting;
                // the rest is the reflected lobe. The record has to match, or
                // the filter adds back light this pixel never had.
                sh_out.full = sh_out.full * (1.0 - refl);
                sh_out.full_m = sh_out.full_m * (1.0 - refl);
            }
            // The filter wants a *mirror* ray: the blur is applied afterwards,
            // from the roughness and the reflected distance, so perturbing the
            // ray here would only sample that blur once and call it noise.
            auto grd = jitter_dir(reflect(rd, n), hp, rough);
            auto gtag = inherit;
            // The ray keeps its jitter: `rough` is world-space roughness and
            // stays exactly what it was. reflect_blur only decides whether this
            // lobe is held out and widened afterwards.
            if (depth == 0u && blur.x > 0.0 && refl_chan_on()) {
                refl_blur = blur.x;
                lobe_n = n;
                lobe_d = hit.t;
                if (lobe_skip(gloss_mode, blur.x)) {
                    // -2 marks the lobe as owed rather than absent, which is
                    // what refl_fill looks for; -1 stays "no lobe at all".
                    refl_t = -2.0;
                    continue;
                }
                gtag = RAYSEG_REFL | (FX_MODE ? (inherit & RAYSEG_FXOVER) : 0u);
            }
            prof_inc(PROF_DIFFUSE_REFL, 1u);
            stack[sp] = RaySeg{ep, grd, tw * refl, depth + 1u, gtag};
            sp = sp + 1u;
            continue;
        }
        const auto c_lit = tw * lit;
        bounce_out = bounce_out + seg_bounce;
        ambient_out = ambient_out + seg_ambient;
        accum = accum + c_lit;
        refl_acc = refl_acc + c_lit * rmask;
        if (FX_MODE) { fx_over = fx_over + c_lit * omask; }
        refr_acc = refr_acc + c_lit * tmask;
    }
    prof_max(PROF_MAX_SEGS, max_sp);
    return TraceResult{max(accum - refl_acc - refr_acc, float3(0.0, 0.0, 0.0)),
        refl_acc, refl_t, refl_blur, refr_acc, refr_t, refr_blur, lobe_n, lobe_d, primary, sh_out, bounce_alb_out, bounce_out, ambient_out};
}

// Tried and rejected: blue noise for the static pattern.
//
// The reasoning was sound and the result was not. Frozen white noise keeps its
// low-frequency energy, which no longer averages across frames and can show as
// blotching, and blue noise is what dither masks use to avoid exactly that. But
// a texture would have cost a binding (31 of 32 are in use), so the generator
// had to be analytic -- Jimenez's interleaved gradient noise -- and an analytic
// function is *periodic*, which is the one thing this filter must not be.
//
// It shows up in the measurement before the eye finds it: autocorrelation along
// a scanline went -0.655 at lag 1, correctly negative for blue noise, but then
// oscillated -- +0.577, -0.356, -0.395, +0.630 at lags 2, 3, 6, 16. That is a
// repeating pattern, not noise with a shaped spectrum. On screen it is a fine
// diagonal crosshatch: the ordered-dither look this mode exists to replace.
//
// The heavy-tail selector makes it worse than it would otherwise be. Thresholding
// a smooth deterministic function picks a periodic *subset* of pixels, so the
// sparse speckle that carries the whole character lands on a lattice.
//
// White noise it is. At this amplitude the speckle is sparse enough that
// clumping never becomes visible, which is what the worry was about.

uint grain_pcg(uint v) {
    const auto state = v * 747796405u + 2891336453u;
    const auto word = ((state >> ((state >> 28u) + 4u)) ^ state) * 277803737u;
    return (word >> 22u) ^ word;
}

float grain_u01(uint seed) {
    // Nudged off zero so the log in the Box-Muller transform stays finite.
    return max(float(grain_pcg(seed)) * (1.0 / 4294967296.0), 1e-7);
}

// Two independent standard normals from one seed.
float2 grain_gauss2(uint seed) {
    const auto u1 = grain_u01(seed);
    const auto u2 = grain_u01(seed ^ 0x9e3779b9u);
    const auto r = sqrt(-2.0 * log(u1));
    const auto a = 6.2831853 * u2;
    return float2(r * cos(a), r * sin(a));
}

// Unit-variance triangular noise, from two uniforms. Used only for the chroma
// terms: they carry a small share of the variance and sit under a common-mode
// term that is a true gaussian, so the shape of the sum is set by that one. It
// saves a second Box-Muller -- a log, a sqrt and a sincos -- per pixel.
float grain_tri(uint seed) {
    return (grain_u01(seed) + grain_u01(seed ^ 0x27d4eb2fu) - 1.0) * 2.4494897;
}

// pt_grain returns the grain to add to a pixel's *linear* radiance, before the
// tonemap. That is where Monte Carlo noise actually lives, and it is why a
// firefly here gets compressed by the highlight rolloff exactly as one from the
// path tracer would.
float3 pt_grain(uint2 gid, float3 col) {
    auto frame = 0u;
    if (GRAIN_ANIMATE) {
        frame = to_u32(params.time * 60.0);
    }
    const auto seed = (gid.y * 1973u + gid.x * 9277u) ^ (frame * 26699u);

    const auto u_a = grain_u01(seed);
    const auto u_b = grain_u01(seed ^ 0x9e3779b9u);
    const auto u_h = grain_u01(seed ^ 0xc2b2ae35u);

    const auto bm_r = sqrt(-2.0 * log(u_a));
    const auto bm_a = 6.2831853 * u_b;
    // `common` is a WGSL reserved word.
    const auto base_n = bm_r * cos(bm_a);
    const auto chroma_a = bm_r * sin(bm_a);

    // One draw decides whether this pixel is in the wide component, so a firefly
    // lands on all three channels at once, as a bright path would.
    auto scale = 1.0;
    if (u_h < GRAIN_HEAVY_FRAC) {
        scale = GRAIN_HEAVY_SCALE;
    }
    // Unit variance across the mixture, so GRAIN_STRENGTH means the same thing
    // whatever the tail settings are.
    const auto norm = rsqrt(mix(1.0, GRAIN_HEAVY_SCALE * GRAIN_HEAVY_SCALE, GRAIN_HEAVY_FRAC));

    const auto cw_rg = sqrt(max(1.0 - GRAIN_CHROMA_RG * GRAIN_CHROMA_RG, 0.0));
    const auto cw_b = sqrt(max(1.0 - GRAIN_CHROMA_B * GRAIN_CHROMA_B, 0.0));
    const auto chroma_b = grain_tri(seed ^ 0x165667b1u);
    const auto chroma_c = grain_tri(seed ^ 0xd3a2646cu);
    const auto unit = float3(
        cw_rg * base_n + GRAIN_CHROMA_RG * chroma_a,
        cw_rg * base_n + GRAIN_CHROMA_RG * chroma_b,
        cw_b * base_n + GRAIN_CHROMA_B * chroma_c
    );

    const auto pix_lum = dot(col, float3(0.2126, 0.7152, 0.0722));
    const auto sigma = GRAIN_STRENGTH * pow(max(pix_lum, 0.0), GRAIN_EXP);
    return unit * (sigma * scale * norm);
}

// quantize_rgb reduces dithered 0..255 RGB to a retro color depth. mode 1 is
// classic 15-bit (5-5-5); mode 2 is crush — 24 levels per channel with heavy dither.
float3 quantize_rgb(float3 rgb, uint mode) {
    if (mode == 3u || mode == COLOR_QUANT_GRAIN) {
        return rgb;
    }
    if (mode == 0u) {
        return rgb;
    }
    if (mode == 1u) {
        const auto q = floor(rgb * 31.0 / 255.0 + 0.5);
        return q * (255.0 / 31.0);
    }
    const auto q = floor(rgb * 23.0 / 255.0 + 0.5);
    return q * (255.0 / 23.0);
}

// bayer_offset returns a per-pixel dither nudge in 0..255 space before quantize.
float bayer_offset(uint2 gid, uint quant_mode) {
    auto bayer = array<uint, 16>{
        0u, 8u, 2u, 10u,
        12u, 4u, 14u, 6u,
        3u, 11u, 1u, 9u,
        15u, 7u, 13u, 5u
    };
    if (quant_mode == COLOR_QUANT_GRAIN) {
        // The grain is the dither: it already breaks up the quantization banding
        // the bayer pattern exists to hide.
        return 0.0;
    }
    const auto bayer_idx = (gid.y & 3u) * 4u + (gid.x & 3u);
    const auto n = float(bayer[bayer_idx]) / 16.0 - 0.5;
    if (quant_mode == 2u) {
        return n * (255.0 / 23.0) * 1.5;
    }
    return n * 6.0;
}

// pixel_ray_dir builds a normalized camera ray through fractional pixel coords
// (gx, gy) plus a sub-pixel offset (sx, sy) in 0..1.
float3 pixel_ray_dir(float gx, float gy, float sx, float sy) {
    const auto u = (gx + sx) / float(params.width) * 2.0 - 1.0;
    const auto v = 1.0 - (gy + sy) / float(params.height) * 2.0;
    return normalize(
        params.fwd.xyz +
        params.right.xyz * (u * params.aspect * params.fov_scale) +
        params.up.xyz * (v * params.fov_scale)
    );
}

uint pixel_index(uint x, uint y) {
    return y * params.width + x;
}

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

uint pack_hit(Hit h) {
    if (h.idx == 0xffffffffu) {
        return 0xffffffffu;
    }
    return h.kind | (h.idx << 4u) | (h.inst_idx << 20u);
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

float3 supersample_edge(float gx, float gy, float3 center, float2 tap, uint idx) {
    const auto ro = params.cam_pos.xyz;
    const auto aux = S.shadow_aux[idx];
    auto sum = float3(0.0, 0.0, 0.0);
    for (auto i = 0u; i < AA_TAPS; i = i + 1u) {
        // With MetalFX on, the centre sample was jittered; shifting the taps by
        // the same amount keeps the supersample centred on it. fx_jitter is zero
        // otherwise, so this is exact without MetalFX.
        const auto off = aa_tap_offset(i, tap) + S.fx_jitter;
        const auto res = ray_color(ro, pixel_ray_dir(gx, gy, off.x, off.y), GLOSS_ALWAYS);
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
            if (!aa_tap_same_surface(aux, res.sh)) {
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

void write_pixel(uint2 gid, float3 col) {
    auto lit = col;
    if (params.color_quant == COLOR_QUANT_GRAIN) {
        lit = max(col + pt_grain(gid, col), float3(0.0, 0.0, 0.0));
    }
    const auto toned = tonemap(lit);
    float3 rgb = {};
    if (params.color_quant == 3u) {
        rgb = clamp(toned * 255.0, float3(0.0), float3(255.0));
    } else {
        const auto bdt = bayer_offset(gid, params.color_quant);
        rgb = clamp(toned * 255.0 + float3(bdt), float3(0.0), float3(255.0));
    }
    rgb = quantize_rgb(rgb, params.color_quant);
    const auto r = to_u32(floor(rgb.x));
    const auto g = to_u32(floor(rgb.y));
    const auto b = to_u32(floor(rgb.z));
    S.pixels[pixel_index(gid.x, gid.y)] = r | (g << 8u) | (b << 16u) | (255u << 24u);
}

// The blur a lobe wants, in pixels. `spread` converts the surface's `rough` into
// the half-angle the lobe is scattered through; the reflection and the
// refraction keep their own, so a pane can later be frosted in transmission
// while still reflecting sharply.
float lobe_radius_px(float spread, float rough, float t_lobe, float depth) {
    if (rough <= 0.0 || t_lobe <= 0.0 || depth <= 0.0) {
        return 0.0;
    }
    // Pixels per unit of lateral offset at unit forward distance.
    const auto focal_px = 0.5 * float(params.width) / max(params.aspect * params.fov_scale, 1e-6);
    // The lobe's image sits behind the surface, so it is (depth + t) away from
    // the camera however near the surface itself is.
    const auto apparent = depth + t_lobe;
    return min(spread * rough * t_lobe * focal_px / max(apparent, 1e-3), REFL_MAX_PX);
}

float refl_radius_px(float rough, float t_lobe, float depth) {
    return lobe_radius_px(REFL_SPREAD, rough, t_lobe, depth);
}

float refr_radius_px(float rough, float t_lobe, float depth) {
    return lobe_radius_px(REFR_SPREAD, rough, t_lobe, depth);
}

int refl_clamp_x(int x) {
    return clamp(x, 0, to_i32(params.width) - 1);
}

int refl_clamp_y(int y) {
    return clamp(y, 0, to_i32(params.height) - 1);
}

// The tap has to sit on the same *reflecting* surface: extended as a plane and
// predicted along the tap's own view ray, so the tolerance stays tight at
// grazing incidence where a floor's depth changes fast between neighbours.
//
// It deliberately does *not* ask what the two taps are reflecting. That gate was
// written first, on the theory that a reflected silhouette would otherwise
// smear, and it is exactly backwards: a rough surface gathers over a cone that
// straddles the silhouette, so mixing the bar with the sky behind it is the
// blur, not an artifact of it. With the gate in, the reflection came back
// pin-sharp — every tap across the only edges in the frame was rejected, which
// is the one place the filter had anything to do.
//
// The reflected distance still sizes the radius. It just does not veto.
bool lobe_compatible(ShadowAux me, ShadowAux t, int tx, int ty, float ndv0) {
    if (t.lobe_depth <= 0.0) {
        return false;
    }
    if (dot(me.lobe_normal, t.lobe_normal) < REFL_MIN_DOT) {
        return false;
    }
    const auto v_tap = pixel_ray_dir(float(tx), float(ty), 0.5, 0.5);
    const auto denom = dot(me.lobe_normal, v_tap);
    if (abs(denom) < REFL_MIN_DENOM) {
        return false;
    }
    const auto d_pred = me.lobe_depth * ndv0 / denom;
    return abs(t.lobe_depth - d_pred) <= me.lobe_depth * REFL_DEPTH_REL;
}

float refl_ndv0(ShadowAux me, uint2 gid) {
    return dot(me.lobe_normal, pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5));
}

void trace_main(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }

    const auto ro = params.cam_pos.xyz;
    const auto gx = float(gid.x);
    const auto gy = float(gid.y);
    const auto g2 = uint2(gid.xy);

    prof_inc(PROF_PIXELS, 1u);
    // One pixel of each 2x2 block leads: it traces the glossy lobe, and the
    // other three fill from it wherever the blur is wide enough to hide the
    // difference. refl_half_ok inside ray_color makes that call per surface,
    // because only it knows the roughness at the hit.
    const auto lead = (gid.x & 1u) == 0u && (gid.y & 1u) == 0u;
    bounce_pixel = float2(gx, gy);
    bounce_gid = g2;
    // MetalFX reconstructs from sub-pixel jitter; S.fx_jitter is zero otherwise.
    const auto jit = FX_MODE ? S.fx_jitter : float2(0.0f);
    const auto dir0 = pixel_ray_dir(gx, gy, 0.5 + jit.x, 0.5 + jit.y);
    const auto tr = ray_color(ro, dir0, select(GLOSS_IF_SHARP, GLOSS_ALWAYS, lead));
    if (FX_MODE && S.fx_on != 0u) {
        fx_gbuffer(g2, ro, dir0);
    }

    prof_inc(PROF_BVH_STEPS, bvh_steps_acc);
    prof_inc(PROF_PRIM_TESTS, prim_tests_acc);

    const auto idx = pixel_index(gid.x, gid.y);
    const auto soft = params.soft_shadows != 0u;
    const auto filt = (params.refl_filter & 1u) != 0u;

    // With the filter on the glossy lobe is left out of the pixel until
    // refl_blur_v has widened it and adds it back; with it off the lobe was
    // never held out in the first place and folds straight in here.
    auto col = tr.color;
    auto aux = tr.sh;
    if (filt) {
        // Distances are passed through, not clamped: -1 is "no lobe here", -2 is
        // "lobe owed to refl_fill", and a real distance is a real distance. Only
        // a pixel with no reflecting surface under it is forced to -1.
        aux.refl_color = tr.refl;
        aux.refl_color_h = tr.refl;
        aux.refl_radius_px = refl_radius_px(tr.refl_blur, max(tr.refl_t, 0.0), tr.lobe_d);
        aux.refl_t = select(-1.0, tr.refl_t, tr.lobe_d > 0.0);
        aux.refr_color = tr.refr;
        aux.refr_color_h = tr.refr;
        aux.refr_radius_px = refr_radius_px(tr.refr_blur, max(tr.refr_t, 0.0), tr.lobe_d);
        aux.refr_t = select(-1.0, tr.refr_t, tr.lobe_d > 0.0);
        aux.lobe_normal = tr.lobe_n;
        aux.lobe_depth = tr.lobe_d;
    } else {
        col = col + tr.refl + tr.refr;
    }

    // The indirect term starts its reconstruction here: raw estimate into the
    // a-trous ping, history length zero until bounce_temporal says otherwise.
    //
    // The four carried-over fields are the whole reason this reads the record
    // before writing it. `aux` is tr.sh, built fresh by shadow_aux_snapshot
    // with every bounce slot zeroed, and the assignment at the end of main
    // stores the entire struct -- so without this the history and last frame's
    // geometry are erased at the top of every frame and the temporal pass finds
    // nothing to reproject into, every frame, forever. The filter then runs in
    // full and changes nothing, which is exactly what it did until this read
    // was added.
    const auto bfilt = bounce_held_out();
    const auto bon = params.bounce_rays != 0u;
    if (bon) {
        // Stored whether or not the reconstruction runs. With it off the term
        // is already inside `col`, and this copy exists only so an AA tap can
        // be handed the same estimate the centre used instead of the ambient
        // constant it is still carrying.
        //
        // The length is this frame's sample count: 0 for a pixel that gathered,
        // -1 for one that half rate skipped. Written into the pong slot as well
        // because bounce_temporal's fill reads neighbours, and the pong is the
        // one slot no invocation of that dispatch writes -- so the fill cannot
        // race a neighbour that has already updated itself.
        aux.bounce = tr.bounce;
        aux.bounce_h = tr.bounce;
        aux.bounce_alb = tr.bounce_alb;
        auto n_samp = 0.0;
        if (!bounce_traced(g2) && !thru_gathered) {
            n_samp = -1.0;
        }
        aux.bounce_len = n_samp;
        aux.bounce_len_h = n_samp;
    }
    if (bfilt) {
        const auto keep = S.shadow_aux[idx];
        aux.bounce_hist = keep.bounce_hist;
        aux.bounce_hist_len = keep.bounce_hist_len;
        aux.bounce_prev_n = keep.bounce_prev_n;
        aux.bounce_prev_z = keep.bounce_prev_z;
    }

    // The soften pass needs the linear colour to add light back into, so the
    // scratch is written whenever it runs even if adaptive AA is off. It carries
    // its own normal and depth for surface continuity and does not read aa_hits.
    // MetalFX reads the frame from here too, after every later pass has added
    // its share (see fx_color).
    if (params.adaptive_aa != 0u || soft || filt || bfilt || (FX_MODE && S.fx_on != 0u)) {
        // In MetalFX mode the overlay leaves here and rejoins after the
        // denoiser; everything the later passes add stays in.
        if (FX_MODE && S.fx_on == 1u) {
            col = max(col - fx_over, float3(0.0, 0.0, 0.0));
        }
        S.hdr_pixels[idx] = float4(col, display_luma(col));
    }
    if (params.adaptive_aa != 0u) {
        S.aa_hits[idx] = pack_hit(tr.primary);
    }
    if (soft || filt || bfilt || bon) {
        S.shadow_aux[idx] = aux;
    }
    write_pixel(g2, col);
}

// refl_fill hands a skipped pixel the lobe its block's lead traced. Only pixels
// marked -2 are touched, so a pixel with no glossy surface under it stays empty.
//
// The lead can be on the far side of a silhouette, in which case the four
// neighbouring blocks' leads are tried before giving up. Giving up leaves the
// lobe at zero, which reads as a missing reflection on a one-pixel rim; that is
// the cost of the scheme and it is why the radius gate exists — at a wide blur
// the rim is inside the gather of every pixel around it anyway.
void refl_fill(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    const auto want_refl = me.refl_t < -1.5;
    const auto want_refr = me.refr_t < -1.5;
    if (!want_refl && !want_refr) {
        return;
    }
    const auto ix = to_i32(gid.x);
    const auto iy = to_i32(gid.y);
    const auto ndv0 = refl_ndv0(me, gid.xy);
    const auto bx = ix & ~1;
    const auto by = iy & ~1;
    auto cand = array<int2, 5>{
        int2(bx, by),
        int2(bx - 2, by),
        int2(bx + 2, by),
        int2(bx, by - 2),
        int2(bx, by + 2)
    };
    auto got_refl = !want_refl;
    auto got_refr = !want_refr;
    for (auto k = 0u; k < 5u; k = k + 1u) {
        if (got_refl && got_refr) {
            break;
        }
        const auto cx = refl_clamp_x(cand[k].x);
        const auto cy = refl_clamp_y(cand[k].y);
        const auto t = S.shadow_aux[pixel_index(to_u32(cx), to_u32(cy))];
        if (!lobe_compatible(me, t, cx, cy, ndv0)) {
            continue;
        }
        if (!got_refl && t.refl_t >= 0.0) {
            S.shadow_aux[idx].refl_color = t.refl_color;
            S.shadow_aux[idx].refl_color_h = t.refl_color;
            S.shadow_aux[idx].refl_t = t.refl_t;
            S.shadow_aux[idx].refl_radius_px = t.refl_radius_px;
            got_refl = true;
        }
        if (!got_refr && t.refr_t >= 0.0) {
            S.shadow_aux[idx].refr_color = t.refr_color;
            S.shadow_aux[idx].refr_color_h = t.refr_color;
            S.shadow_aux[idx].refr_t = t.refr_t;
            S.shadow_aux[idx].refr_radius_px = t.refr_radius_px;
            got_refr = true;
        }
    }
    // Nothing usable nearby: leave it empty rather than borrow across a
    // silhouette, and mark it absent so the blur skips it.
    if (!got_refl) {
        S.shadow_aux[idx].refl_t = -1.0;
    }
    if (!got_refr) {
        S.shadow_aux[idx].refr_t = -1.0;
    }
}

// refl_blur_h / refl_blur_v widen the glossy lobe into the blur its roughness
// implies. Separable, for the same reason the penumbra filter is: 2N taps
// instead of N^2 for the same reach.
void refl_blur_h(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    const auto do_refl = me.refl_t >= 0.0 && me.refl_radius_px >= 1.0;
    const auto do_refr = me.refr_t >= 0.0 && me.refr_radius_px >= 1.0;
    if (!do_refl) {
        S.shadow_aux[idx].refl_color_h = me.refl_color;
    }
    if (!do_refr) {
        S.shadow_aux[idx].refr_color_h = me.refr_color;
    }
    if (!do_refl && !do_refr) {
        return;
    }
    const auto ix = to_i32(gid.x);
    const auto iy = to_i32(gid.y);
    const auto ndv0 = refl_ndv0(me, gid.xy);
    // Both channels walk the same comb, each weighting it against its own
    // radius, so the neighbour records are read once rather than twice.
    const auto r_max = max(me.refl_radius_px, me.refr_radius_px);
    auto acc_r = me.refl_color;
    auto wsum_r = 1.0;
    auto acc_t = me.refr_color;
    auto wsum_t = 1.0;
    for (auto i = 0u; i < REFL_TAPS; i = i + 1u) {
        const auto o = (float(i) / float(REFL_TAPS - 1u) * 2.0 - 1.0) * r_max;
        const auto tx = refl_clamp_x(ix + to_i32(rint(o)));
        const auto t = S.shadow_aux[pixel_index(to_u32(tx), to_u32(iy))];
        if (!lobe_compatible(me, t, tx, iy, ndv0)) {
            continue;
        }
        const auto d = abs(o);
        if (do_refl && t.refl_t >= 0.0 && d <= me.refl_radius_px) {
            const auto u = d / me.refl_radius_px;
            const auto w = 1.0 - u * u;
            acc_r = acc_r + t.refl_color * w;
            wsum_r = wsum_r + w;
        }
        if (do_refr && t.refr_t >= 0.0 && d <= me.refr_radius_px) {
            const auto u = d / me.refr_radius_px;
            const auto w = 1.0 - u * u;
            acc_t = acc_t + t.refr_color * w;
            wsum_t = wsum_t + w;
        }
    }
    if (do_refl) {
        S.shadow_aux[idx].refl_color_h = acc_r / max(wsum_r, 1e-4);
    }
    if (do_refr) {
        S.shadow_aux[idx].refr_color_h = acc_t / max(wsum_t, 1e-4);
    }
}

void refl_blur_v(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    const auto do_refl = me.refl_t >= 0.0 && me.refl_radius_px >= 1.0;
    const auto do_refr = me.refr_t >= 0.0 && me.refr_radius_px >= 1.0;
    auto lobe_r = me.refl_color_h;
    auto lobe_t = me.refr_color_h;
    if (do_refl || do_refr) {
        const auto ix = to_i32(gid.x);
        const auto iy = to_i32(gid.y);
        const auto ndv0 = refl_ndv0(me, gid.xy);
        const auto r_max = max(me.refl_radius_px, me.refr_radius_px);
        auto acc_r = me.refl_color_h;
        auto wsum_r = 1.0;
        auto acc_t = me.refr_color_h;
        auto wsum_t = 1.0;
        for (auto i = 0u; i < REFL_TAPS; i = i + 1u) {
            const auto o = (float(i) / float(REFL_TAPS - 1u) * 2.0 - 1.0) * r_max;
            const auto ty = refl_clamp_y(iy + to_i32(rint(o)));
            const auto t = S.shadow_aux[pixel_index(to_u32(ix), to_u32(ty))];
            if (!lobe_compatible(me, t, ix, ty, ndv0)) {
                continue;
            }
            const auto d = abs(o);
            if (do_refl && t.refl_t >= 0.0 && d <= me.refl_radius_px) {
                const auto u = d / me.refl_radius_px;
                const auto w = 1.0 - u * u;
                acc_r = acc_r + t.refl_color_h * w;
                wsum_r = wsum_r + w;
            }
            if (do_refr && t.refr_t >= 0.0 && d <= me.refr_radius_px) {
                const auto u = d / me.refr_radius_px;
                const auto w = 1.0 - u * u;
                acc_t = acc_t + t.refr_color_h * w;
                wsum_t = wsum_t + w;
            }
        }
        if (do_refl) {
            lobe_r = acc_r / max(wsum_r, 1e-4);
        }
        if (do_refr) {
            lobe_t = acc_t / max(wsum_t, 1e-4);
        }
    }
    // Parked back in colour so aa_resolve can hand a tap the neighbourhood's
    // conclusion instead of the tap's own unfiltered lobes. Safe to overwrite:
    // every invocation reads neighbours' *_color_h, never their *_color.
    S.shadow_aux[idx].refl_color = lobe_r;
    S.shadow_aux[idx].refr_color = lobe_t;
    const auto col = max(S.hdr_pixels[idx].xyz + lobe_r + lobe_t, float3(0.0, 0.0, 0.0));
    S.hdr_pixels[idx] = float4(col, display_luma(col));
    write_pixel(uint2(gid.xy), col);
}

float bounce_luma(float3 c) {
    return dot(c, float3(0.2126, 0.7152, 0.0722));
}

// bounce_reproject returns the pixel the given world point occupied in the
// previous frame, and whether it landed on screen at all.
float3 bounce_reproject(float3 wp) {
    const auto d = wp - params.prev_cam_pos.xyz;
    const auto pz = dot(d, params.prev_fwd.xyz);
    if (pz <= 1e-4) {
        return float3(0.0, 0.0, -1.0);
    }
    const auto a = dot(d, params.prev_right.xyz) / pz;
    const auto b = dot(d, params.prev_up.xyz) / pz;
    const auto u = a / (params.aspect * params.fov_scale);
    const auto v = b / params.fov_scale;
    const auto px = (u * 0.5 + 0.5) * float(params.width);
    const auto py = (0.5 - v * 0.5) * float(params.height);
    return float3(px, py, length(d));
}

// bounce_fill averages the four orthogonal neighbours that gathered this frame
// and sit on the same surface. Reads the pong slot, which main() wrote and
// nothing in the temporal dispatch touches, so it cannot see a neighbour
// half-updated.
float3 bounce_fill(uint2 gid, ShadowAux me) {
    auto acc = float3(0.0, 0.0, 0.0);
    auto w = 0.0;
    for (auto k = 0u; k < 4u; k = k + 1u) {
        auto d = int2(-1, 0);
        if (k == 1u) {
            d = int2(1, 0);
        } else if (k == 2u) {
            d = int2(0, -1);
        } else if (k == 3u) {
            d = int2(0, 1);
        }
        const auto tx = to_i32(gid.x) + d.x;
        const auto ty = to_i32(gid.y) + d.y;
        if (tx < 0 || ty < 0 || tx >= to_i32(params.width) || ty >= to_i32(params.height)) {
            continue;
        }
        const auto t = S.shadow_aux[pixel_index(to_u32(tx), to_u32(ty))];
        if (t.depth <= 0.0 || t.bounce_len_h < 0.0) {
            continue;
        }
        if (dot(t.normal, me.normal) < BOUNCE_REPROJ_MIN_DOT) {
            continue;
        }
        if (abs(t.depth - me.depth) > BOUNCE_REPROJ_DEPTH_REL * max(me.depth, 1.0)) {
            continue;
        }
        acc = acc + t.bounce_h;
        w = w + 1.0;
    }
    if (w > 0.0) {
        return acc / w;
    }
    return float3(0.0, 0.0, 0.0);
}

BounceHistory bounce_history(float3 pr, ShadowAux me) {
    // pr is a continuous pixel coordinate where pixel i spans [i, i+1), so
    // centres sit at i + 0.5 and the bilinear base is half a pixel back.
    auto fx = pr.x - 0.5;
    auto fy = pr.y - 0.5;
    if ((params.bounce_flags & BOUNCE_FLAG_HIST_NEAREST) != 0u) {
        // Snap to the nearest tap: the three off-centre weights go to zero and
        // the gather below collapses to the single read this used to do.
        fx = floor(pr.x);
        fy = floor(pr.y);
    }
    const auto ix = to_i32(floor(fx));
    const auto iy = to_i32(floor(fy));
    const auto tx = fx - float(ix);
    const auto ty = fy - float(iy);

    auto acc = float3(0.0, 0.0, 0.0);
    auto acc_len = 0.0;
    auto wsum = 0.0;
    for (auto k = 0u; k < 4u; k = k + 1u) {
        auto dx = 0;
        auto dy = 0;
        auto w = (1.0 - tx) * (1.0 - ty);
        if (k == 1u) {
            dx = 1;
            w = tx * (1.0 - ty);
        } else if (k == 2u) {
            dy = 1;
            w = (1.0 - tx) * ty;
        } else if (k == 3u) {
            dx = 1;
            dy = 1;
            w = tx * ty;
        }
        if (w <= 0.0) {
            continue;
        }
        const auto px = ix + dx;
        const auto py = iy + dy;
        // Out of frame is a rejection, not a clamp. Taking the nearest edge
        // pixel's history instead was tried and is monotonically harmful; see
        // the note on spatially borrowed estimates in docs/diffuse-bounce.md.
        if (px < 0 || py < 0 || px >= to_i32(params.width) || py >= to_i32(params.height)) {
            continue;
        }
        const auto t = S.shadow_aux[pixel_index(to_u32(px), to_u32(py))];
        if (t.bounce_prev_z <= 0.0) {
            continue;
        }
        if (abs(t.bounce_prev_z - pr.z) > BOUNCE_REPROJ_DEPTH_REL * max(pr.z, 1.0)) {
            continue;
        }
        if (dot(t.bounce_prev_n, me.normal) <= BOUNCE_REPROJ_MIN_DOT) {
            continue;
        }
        acc = acc + t.bounce_hist * w;
        acc_len = acc_len + t.bounce_hist_len * w;
        wsum = wsum + w;
    }
    if (wsum <= 0.0) {
        return BounceHistory{float3(0.0, 0.0, 0.0), 0.0, 0.0};
    }
    return BounceHistory{acc / wsum, acc_len / wsum, wsum};
}

// Whether a neighbour is close enough to the borrower's surface plane to speak
// for it. Distance *along* the surface is fine and expected; distance *off* it
// is not. Comparing depths directly would reject almost every tap on a floor
// seen at a grazing angle, which is the case this exists to serve.
bool bounce_reuse_ok(ShadowAux me, float3 wp_me, int tx, int ty, ShadowAux t) {
    if (t.depth <= 0.0 || t.bounce_hist_len < BOUNCE_REUSE_MIN_LEN) {
        return false;
    }
    if (dot(t.normal, me.normal) < BOUNCE_REPROJ_MIN_DOT) {
        return false;
    }
    const auto dir = pixel_ray_dir(float(tx), float(ty), 0.5, 0.5);
    const auto wp = params.cam_pos.xyz + dir * t.depth;
    return abs(dot(wp - wp_me, me.normal)) <= BOUNCE_REUSE_PLANE_REL * max(me.depth, 1.0);
}

BounceReuse bounce_reuse(uint2 gid, ShadowAux me, float3 wp_me) {
    // Rings outward, taking the first that yields anything. Radius 1 is skipped:
    // a disoccluded pixel's immediate neighbours were disoccluded in the same
    // frame and have no more history than it does. The band this walks out of
    // is a few pixels deep, so 16 is reach enough without turning into a search.
    for (auto ring = 0u; ring < 4u; ring = ring + 1u) {
        const auto r = to_i32(2u << ring);
        auto acc = float3(0.0, 0.0, 0.0);
        auto n = 0.0;
        for (auto k = 0u; k < 8u; k = k + 1u) {
            auto d = int2(r, 0);
            if (k == 1u) {
                d = int2(-r, 0);
            } else if (k == 2u) {
                d = int2(0, r);
            } else if (k == 3u) {
                d = int2(0, -r);
            } else if (k == 4u) {
                d = int2(r, r);
            } else if (k == 5u) {
                d = int2(-r, r);
            } else if (k == 6u) {
                d = int2(r, -r);
            } else if (k == 7u) {
                d = int2(-r, -r);
            }
            const auto tx = to_i32(gid.x) + d.x;
            const auto ty = to_i32(gid.y) + d.y;
            if (tx < 0 || ty < 0 || tx >= to_i32(params.width) || ty >= to_i32(params.height)) {
                continue;
            }
            const auto t = S.shadow_aux[pixel_index(to_u32(tx), to_u32(ty))];
            if (!bounce_reuse_ok(me, wp_me, tx, ty, t)) {
                continue;
            }
            acc = acc + t.bounce_hist;
            n = n + 1.0;
        }
        if (n > 0.0) {
            return BounceReuse{acc / n, true};
        }
    }
    return BounceReuse{float3(0.0, 0.0, 0.0), false};
}

// Inside a skipped 8x8 tile nothing within a 3x3 gathered this frame, so the
// neighbourhood has to reach far enough to land in the tiles that did.
int bounce_box_stride(bool traced) {
    if (traced || (params.bounce_flags & BOUNCE_FLAG_HALF_TILE) == 0u) {
        return 1;
    }
    return 4;
}

BounceBox bounce_box(uint2 gid, ShadowAux me, int stride) {
    auto m1 = float3(0.0, 0.0, 0.0);
    auto m2 = float3(0.0, 0.0, 0.0);
    auto n = 0.0;
    for (auto dy = -1; dy <= 1; dy = dy + 1) {
        for (auto dx = -1; dx <= 1; dx = dx + 1) {
            const auto tx = to_i32(gid.x) + dx * stride;
            const auto ty = to_i32(gid.y) + dy * stride;
            if (tx < 0 || ty < 0 || tx >= to_i32(params.width) || ty >= to_i32(params.height)) {
                continue;
            }
            const auto t = S.shadow_aux[pixel_index(to_u32(tx), to_u32(ty))];
            // bounce_len_h < 0 marks a pixel half rate skipped: it carries no
            // sample from this frame and says nothing about what is there now.
            if (t.depth <= 0.0 || t.bounce_len_h < 0.0) {
                continue;
            }
            if (dot(t.normal, me.normal) < BOUNCE_REPROJ_MIN_DOT) {
                continue;
            }
            if (abs(t.depth - me.depth) > BOUNCE_REPROJ_DEPTH_REL * max(me.depth, 1.0)) {
                continue;
            }
            const auto c = t.bounce_h;
            m1 = m1 + c;
            m2 = m2 + c * c;
            n = n + 1.0;
        }
    }
    if (n < 2.0) {
        return BounceBox{float3(0.0, 0.0, 0.0), float3(0.0, 0.0, 0.0), 0.0};
    }
    const auto mean = m1 / n;
    const auto sd = sqrt(max(m2 / n - mean * mean, float3(0.0, 0.0, 0.0)));
    return BounceBox{mean, sd, n};
}

void bounce_temporal(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    auto aux = S.shadow_aux[idx];
    const auto cur = aux.bounce;

    // main() wrote -1 where half rate skipped the gather, so `cur` is not a
    // sample and must not be averaged into anything.
    const auto traced = aux.bounce_len >= 0.0;
    // History length is counted in full-resolution samples; a quarter-
    // resolution one is worth svgf_q_len of one.
    const auto step = S.svgf_quarter != 0u ? S.svgf_q_len : 1.0f;
    auto hist = cur;
    auto len = 0.0;
    auto have_hist = false;
    const auto reset = (params.bounce_temporal & BOUNCE_TEMPORAL_RESET) != 0u;
    // depth 0 marks a pixel with no diffuse surface under it -- sky, or a
    // primary hit the bounce never ran on. Nothing to reproject.
    const auto dir = pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5);
    const auto wp = params.cam_pos.xyz + dir * aux.depth;
    if (!reset && (params.bounce_temporal & BOUNCE_TEMPORAL_ON) != 0u && aux.depth > 0.0) {
        const auto pr = bounce_reproject(wp);
        if (pr.z > 0.0) {
            // Reads prev_* and hist; writes bounce, bounce_len and hist_w. The
            // two sets are disjoint, so neighbours racing inside this dispatch
            // cannot see a half-updated record and the reprojection needs no
            // frame-parity ping-pong of the whole struct.
            auto h = bounce_history(pr, aux);
            if (h.w <= 0.0 && S.svgf_guard != 0u &&
                (pr.x < 0.0 || pr.y < 0.0 || pr.x >= float(params.width) || pr.y >= float(params.height))) {
                // New to view: last frame it was beyond the screen, in
                // svgf_guard's margin, which has been averaging it since.
                h = svgf_guard_fetch(pr, aux.normal);
            }
            if (h.w > 0.0) {
                have_hist = true;
                auto cap = max(params.bounce_filt.y, 1.0);
                if ((params.bounce_flags & BOUNCE_FLAG_VEL_HISTORY) != 0u) {
                    // A 32-frame window is 32 successive resamples of the same
                    // data. While the camera moves, that is a long time to keep
                    // trusting, so shorten it in proportion to how fast.
                    cap = max(cap / (1.0 + BOUNCE_MOTION_K * params.bounce_motion), 1.0);
                }
                len = min(h.len, cap);
                if (S.svgf_grad != 0u) {
                    // A measured change of the light itself (svgf_grad_keep,
                    // fxq_grad): drop that share of the history, here only.
                    // Everywhere else the long, energy-keeping mean stands.
                    const auto tile = (gid.xy / uint2(fxq_k())) / FXQ_GRAD_TILE;
                    if (tile.x < fxq_grad_tiles_x() && tile.y < fxq_grad_tiles_y()) {
                        len = len * (1.0 - fxq_grad_change(tile));
                    }
                }
                if ((params.bounce_flags & BOUNCE_FLAG_MINIFY) != 0u) {
                    // Discount by how badly this fetch undersampled the history.
                    // depth / prev_depth above 1 means the camera was closer
                    // before, so the previous frame was magnified and the four
                    // taps are point-sampling a wider footprint than they cover.
                    const auto minify = clamp(aux.depth / max(pr.z, 1e-4), 1.0, BOUNCE_MINIFY_MAX);
                    len = len / minify;
                }
                // The 1/(len+1) floor makes the first frames a true running
                // mean -- frame two is a straight average of two samples, not
                // alpha-weighted -- so a freshly disoccluded pixel converges at
                // the fastest rate an unbiased estimator allows before the
                // exponential tail takes over.
                auto blended = h.color;
                if (traced) {
                    const auto alpha = max(params.bounce_filt.x * step, step / (len + step));
                    blended = mix(h.color, cur, alpha);
                }
                // Not traced: no new sample, so the history carries forward.
                // Half rate costs this pixel a frame of latency, not an
                // estimate -- which is why the checkerboard inverts rather than
                // staying put.
                //
                // Clamped either way. A clamp needs a neighbourhood, not a new
                // sample, so a tile half rate skipped corrects at the same speed
                // as one it traced. Without that the two halves disagree
                // whenever reprojection is unreliable, and the disagreement is
                // an 8x8 checkerboard.
                if (params.bounce_clamp > 0.0) {
                    const auto box = bounce_box(gid.xy, aux, bounce_box_stride(traced));
                    if (box.n > 0.0) {
                        const auto lo = box.mean - box.sd * params.bounce_clamp;
                        const auto hi = box.mean + box.sd * params.bounce_clamp;
                        const auto clamped = clamp(blended, lo, hi);
                        const auto bite = length(clamped - blended) / max(length(box.sd), 1e-4);
                        if (bite > BOUNCE_CLAMP_BITE) {
                            // The reprojection got this one wrong, so it is not
                            // worth 32 frames of trust any more. Dropping the
                            // length raises alpha, which is what lets the pixel
                            // snap back instead of easing out of the error over
                            // the ~20 frames the alpha floor would take.
                            len = len * BOUNCE_CLAMP_TRUST;
                        }
                        blended = clamped;
                    }
                }
                hist = blended;
            }
        }
    }
    auto new_len = len + step;
    if (!have_hist && aux.depth > 0.0) {
        prof_inc(PROF_BOUNCE_NOHIST, 1u);
    }
    if (!have_hist && aux.depth > 0.0 && (params.bounce_flags & BOUNCE_FLAG_REUSE) != 0u) {
        // Reprojection found nothing, so this pixel is about to show whatever a
        // couple of samples happened to say. Start it from a neighbour that has
        // been averaging the same surface for a while instead.
        const auto r = bounce_reuse(gid.xy, aux, wp);
        if (r.ok) {
            prof_inc(PROF_BOUNCE_REUSE, 1u);
            if (traced) {
                // Blend this frame's own sample in at the weight
                // BOUNCE_REUSE_LEN implies, so the borrowed value is a starting
                // point rather than an answer.
                const auto a = 1.0 / (BOUNCE_REUSE_LEN + 1.0);
                hist = mix(r.color, cur, a);
            } else {
                hist = r.color;
            }
            new_len = BOUNCE_REUSE_LEN;
            have_hist = true;
        }
    }
    if (!traced) {
        // A skipped pixel gained no confidence this frame.
        new_len = min(new_len, max(len, 0.0));
        if (!have_hist) {
            // Skipped *and* freshly disoccluded, with no neighbour worth
            // borrowing. Its neighbours in the checkerboard all gathered this
            // frame, so take theirs rather than leave a zero for the a-trous to
            // spread.
            hist = bounce_fill(gid.xy, aux);
            new_len = 0.0;
        }
    }
    aux.bounce = hist;
    aux.bounce_len = new_len;
    aux.bounce_hist_w = hist;
    aux.bounce_hist_len_w = new_len;
    S.shadow_aux[idx] = aux;
}

// 5x5 separable-in-spirit B3 spline row, applied as a full 2D gather so one
// pass is one dispatch. 25 taps is cheap next to a bounce ray.
float bounce_kernel(int i) {
    if (i == 0) {
        return 0.375;
    }
    if (i == 1 || i == -1) {
        return 0.25;
    }
    return 0.0625;
}

// One a-trous level. `step` is the hole size; `flip` says the source is the
// pong slot rather than the ping.
void bounce_atrous_level(uint3 gid, int step, bool flip) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    auto aux = S.shadow_aux[idx];
    auto centre = aux.bounce;
    auto len = aux.bounce_len;
    if (flip) {
        centre = aux.bounce_h;
        len = aux.bounce_len_h;
    }
    // Sky and non-diffuse pixels carry no estimate; leave them alone rather
    // than letting a neighbour's indirect bleed onto a wall seen through glass.
    if (aux.depth <= 0.0) {
        if (flip) {
            aux.bounce = centre;
            aux.bounce_len = len;
        } else {
            aux.bounce_h = centre;
            aux.bounce_len_h = len;
        }
        S.shadow_aux[idx] = aux;
        return;
    }

    // A long history is already an average of many samples, so the luminance
    // edge-stop can be tight and keep indirect detail; a young one has nothing
    // worth preserving and wants the stop wide open. This is the variance term
    // SVGF would compute from stored moments, read off the sample count
    // instead.
    const auto phi_lum = 4.0 / sqrt(len + 1.0);
    const auto n_c = aux.normal;
    const auto z_c = aux.depth;
    const auto l_c = bounce_luma(centre);

    auto acc = centre * bounce_kernel(0) * bounce_kernel(0);
    auto wsum = bounce_kernel(0) * bounce_kernel(0);
    for (auto dy = -2; dy <= 2; dy = dy + 1) {
        for (auto dx = -2; dx <= 2; dx = dx + 1) {
            if (dx == 0 && dy == 0) {
                continue;
            }
            const auto tx = to_i32(gid.x) + dx * step;
            const auto ty = to_i32(gid.y) + dy * step;
            if (tx < 0 || ty < 0 || tx >= to_i32(params.width) || ty >= to_i32(params.height)) {
                continue;
            }
            const auto t = S.shadow_aux[pixel_index(to_u32(tx), to_u32(ty))];
            if (t.depth <= 0.0) {
                continue;
            }
            auto tc = t.bounce;
            if (flip) {
                tc = t.bounce_h;
            }
            // Normal, depth and luminance edge-stops (Dammertz et al.). Depth
            // is compared in relative terms so the tolerance stays meaningful
            // at both ends of a scene that spans 200 world units.
            const auto w_n = pow(max(dot(n_c, t.normal), 0.0), params.bounce_filt.z);
            const auto dz = abs(z_c - t.depth) / max(params.bounce_filt.w * z_c, 1e-4);
            const auto w_z = exp(-dz);
            const auto dl = abs(l_c - bounce_luma(tc)) / max(phi_lum * (l_c + 0.05), 1e-4);
            const auto w_l = exp(-dl);
            const auto w = bounce_kernel(dx) * bounce_kernel(dy) * w_n * w_z * w_l;
            acc = acc + tc * w;
            wsum = wsum + w;
        }
    }
    const auto outc = acc / max(wsum, 1e-6);
    if (flip) {
        aux.bounce = outc;
        aux.bounce_len = len;
    } else {
        aux.bounce_h = outc;
        aux.bounce_len_h = len;
    }
    S.shadow_aux[idx] = aux;
}

// Four entry points rather than one with a uniform: every dispatch in a compute
// pass shares one params buffer, so the hole size cannot be re-uploaded between
// them. Baking it per level is what lets all four run in the same pass.
void bounce_atrous_0(uint3 gid) {
    bounce_atrous_level(gid, 1, false);
}

void bounce_atrous_1(uint3 gid) {
    bounce_atrous_level(gid, 2, true);
}

void bounce_atrous_2(uint3 gid) {
    bounce_atrous_level(gid, 4, false);
}

void bounce_atrous_3(uint3 gid) {
    bounce_atrous_level(gid, 8, true);
}

// The bounce image's block (Scene.fxq_kx, fxq_ky): full-resolution pixels per
// sample on each axis, 2x2 by default, and the on-screen image's size in
// samples. Every sample is the block's top-left pixel.
int2 fxq_k() {
    return int2(to_i32(max(S.fxq_kx, 1u)), to_i32(max(S.fxq_ky, 1u)));
}

uint2 fxq_dims() {
    const auto k = uint2(fxq_k());
    return (uint2(params.width, params.height) + k - 1u) / k;
}

// fx_quarter_upsample is quarter-resolution mode's 2x upsample: a tent over the
// 3x3 nearest block samples, each admitted only if it lies on this pixel's
// surface. Every block sample is a real full-resolution pixel (the top-left of
// its block, see bounce_quarter), so its ShadowAux record is its geometry
// exactly, and shadow_same_surface can judge it the way the penumbra filter
// judges a tap.
//
// This is the reason MetalFX no longer upscales. Its upscaler had no notion of
// "surface" beyond its own heuristics: across a contact edge it blended the
// plinth's irradiance into the floor's and back, and with the sample rotating
// through the block it never settled -- the fuzz. Here a floor pixel only ever
// takes floor samples.
//
// Where no sample qualifies -- a sliver of geometry narrower than a block --
// the plain tent is the fallback: wrong-surface light beats a black hole.
float3 fx_quarter_upsample(uint3 gid, ShadowAux me) {
    const auto qw = to_i32(fxq_dims().x);
    const auto qh = to_i32(fxq_dims().y);
    const auto k = fxq_k();
    const auto c = int2(gid.xy) / k;
    const auto v0 = pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5);
    const auto ndv0 = dot(me.normal, v0);
    auto sum = float3(0.0);
    auto wsum = 0.0f;
    auto any_sum = float3(0.0);
    auto any_w = 0.0f;
    for (auto dy = -1; dy <= 1; dy = dy + 1) {
        for (auto dx = -1; dx <= 1; dx = dx + 1) {
            const auto b = clamp(c + int2(dx, dy), int2(0), int2(qw - 1, qh - 1));
            const auto tp = min(b * k, int2(to_i32(params.width) - 1, to_i32(params.height) - 1));
            // Tent in full-resolution pixels: 1 at the sample, 0 two pixels
            // out, so the inner ring interpolates and the outer ring only
            // weighs in as the fallback below. On an axis with a sample per
            // pixel (Scene.fxq_kx, fxq_ky) nothing is interpolated: only the
            // pixel's own column or row counts.
            const auto d = abs(float2(tp) - float2(gid.xy));
            const auto wx = k.x == 1 ? select(0.0f, 1.0f, d.x < 0.5f) : max(2.5f - d.x, 0.0f);
            const auto wy = k.y == 1 ? select(0.0f, 1.0f, d.y < 0.5f) : max(2.5f - d.y, 0.0f);
            const auto w = wx * wy;
            if (w <= 0.0f) {
                continue;
            }
            const auto bq = uint2(b + to_i32(S.fx_guard));
            auto irr = S.fx_out.read(bq).xyz;
            if (S.fxq_stab > 0.0f) {
                // fxq_stab's answer, where it runs.
                irr = S.fxq_hist[fxq_stab_slot(bq.y * uint(qw + 2 * to_i32(S.fx_guard)) + bq.x,
                                               bounce_frame())].col.xyz;
            }
            any_sum = any_sum + irr * w;
            any_w = any_w + w;
            const auto t = S.shadow_aux[pixel_index(uint(tp.x), uint(tp.y))];
            if (t.depth > 0.0 && shadow_same_surface(me, t, tp.x, tp.y, ndv0)) {
                // fxq_cache_resolve's result, where it ran.
                if (S.fxq_cache > 0.0f) {
                    irr = float3(t.bounce_h);
                }
                sum = sum + irr * w;
                wsum = wsum + w;
            }
        }
    }
    if (wsum > 0.0f) {
        return sum / wsum;
    }
    return any_sum / max(any_w, 1e-6f);
}

void bounce_resolve(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    auto aux = S.shadow_aux[idx];
    // An odd number of a-trous passes leaves the result in the pong slot.
    auto lit = aux.bounce;
    if ((params.bounce_atrous & 1u) != 0u) {
        lit = aux.bounce_h;
    }

    // Everything above this point carried irradiance; the albedo goes back on
    // here, after the filters can no longer smear it across texels.
    auto radiance = lit * aux.bounce_alb;
    // Bounce-only MetalFX (fx_on == 4): MetalFX's denoiser replaced the filters
    // above and hands back remodulated radiance. Only where this pixel had a
    // bounce at all -- a diffuse primary hit -- so nothing the denoiser spreads
    // spatially lands on glass or sky.
    if (S.fx_on == 4u) {
        radiance = select(float3(0.0), S.fx_out.read(gid.xy).xyz, aux.depth > 0.0);
    }
    // Quarter-resolution mode (fx_on == 5) hands back denoised quarter-
    // resolution *irradiance*, upsampled here onto this pixel's own surface;
    // the albedo goes back on at full resolution, so texture detail never went
    // through the quarter-resolution image.
    if (S.fx_on == 5u) {
        radiance = select(float3(0.0), fx_quarter_upsample(gid, aux) * aux.bounce_alb, aux.depth > 0.0);
    }

    // Parked back in bounce so an AA tap can be handed the neighbourhood's
    // conclusion instead of gathering a hemisphere of its own. Remodulated,
    // because that is what the tap adds to its own colour.
    aux.bounce = radiance;
    // Roll the history forward and stamp this frame's geometry as next frame's
    // reprojection target. Both are own-pixel reads, so no other invocation can
    // observe them half-written.
    aux.bounce_hist = aux.bounce_hist_w;
    aux.bounce_hist_len = aux.bounce_hist_len_w;
    aux.bounce_prev_n = aux.normal;
    aux.bounce_prev_z = aux.depth;
    S.shadow_aux[idx] = aux;

    const auto col = max(S.hdr_pixels[idx].xyz + radiance, float3(0.0, 0.0, 0.0));
    S.hdr_pixels[idx] = float4(col, display_luma(col));
    write_pixel(uint2(gid.xy), col);
}

// Same surface? Normal agreement rejects corners; a plane test rejects
// silhouettes. Neither cares where one primitive ends and the next begins, which
// is the point: the AA fingerprint is per primitive, and a wall of panels is
// covered in primitive boundaries that are not surface boundaries.
//
// The depth test predicts, rather than tolerates. Extend this pixel's surface as
// a plane and ask where the *tap's* view ray would cross it: for a plane through
// P0 = cam + v0*depth0 with normal n, that is depth0 * (n·v0) / (n·v_tap). A tap
// on the same surface matches within a hair; one on a silhouette does not.
//
// The previous form allowed a slop of px_world * rad * slope, with slope growing
// as 1/(n·v) at grazing angles. On a long obliquely-viewed floor that reached
// ~43% of the depth — tens of world units — so it accepted almost anything and
// shadows bled straight through walls. Predicting the plane removes the
// dependence on obliquity entirely, so the tolerance can stay tight at any angle.
bool shadow_same_surface(ShadowAux me, ShadowAux t, int tx, int ty, float ndv0) {
    if (dot(t.normal, me.normal) < SHADOW_SOFTEN_MIN_DOT) {
        return false;
    }
    const auto v_tap = pixel_ray_dir(float(tx), float(ty), 0.5, 0.5);
    const auto denom = dot(me.normal, v_tap);
    if (abs(denom) < SHADOW_SOFTEN_MIN_DENOM) {
        return false;
    }
    const auto t_pred = me.depth * ndv0 / denom;
    return abs(t.depth - t_pred) <= me.depth * SHADOW_SOFTEN_DEPTH_REL;
}

// Clamped tap coordinate, so the plane prediction is evaluated at the pixel the
// gather actually reads.
int shadow_clamp_x(int x) {
    return clamp(x, 0, to_i32(params.width) - 1);
}

int shadow_clamp_y(int y) {
    return clamp(y, 0, to_i32(params.height) - 1);
}

// The geometric penumbra width, compressed into the width the filter can afford
// to gather.
//
// `min(pen, MAX)` was the obvious way to bound this and it destroys the effect it
// is bounding. Real penumbrae far exceed the cap: measured across one office
// frame, the median blocked pixel wants 164 px and 85% want more than the 10 px
// cap that used to be here, so nearly every shadow in the frame clamped to the
// *same* radius. Contact hardening was still computed correctly and then thrown
// away — a cone lamp whose shadow genuinely runs from ~20 px of penumbra near the
// shade to ~250 px across the room was drawn with one uniform blur end to end.
//
// This is the same problem as tonemapping radiance, and it takes the same answer:
// identity in the range you care about, then a shoulder that compresses instead
// of clipping. The hyperbola has slope 1 at the knee, so the join is smooth, and
// approaches MAX without ever reaching it, so two very wide penumbrae still order
// correctly instead of collapsing onto one value.
//
// Widening MAX is nearly free — the filter is memory-bound, and 10 -> 30 px with
// the tap count tripled to match measured identically on the server room (8.8 ms)
// and the villa (23.3) — so the shoulder only has to absorb the tail.
// Full width out to `tp`, then a linear taper to nothing at tp*(1+FEATHER).
// Constant inside the plateau, so this changes only the rim.
float shadow_dilate_weight(float d, float tp) {
    const auto feather = max(tp * SHADOW_DILATE_FEATHER, 1e-3);
    return clamp((tp + feather - d) / feather, 0.0, 1.0);
}

float shadow_radius(float pen) {
    if (pen <= SHADOW_SOFTEN_KNEE_PX) {
        return pen;
    }
    const auto e = pen - SHADOW_SOFTEN_KNEE_PX;
    const auto s = SHADOW_SOFTEN_MAX_PX - SHADOW_SOFTEN_KNEE_PX;
    return SHADOW_SOFTEN_KNEE_PX + s * e / (e + s);
}

ShadowAux shadow_tap(int x, int y) {
    const auto cx = to_u32(clamp(x, 0, to_i32(params.width) - 1));
    const auto cy = to_u32(clamp(y, 0, to_i32(params.height) - 1));
    return S.shadow_aux[pixel_index(cx, cy)];
}

// n·v for this pixel's own view ray, the numerator of the plane prediction.
float shadow_ndv0(ShadowAux me, uint2 gid) {
    return dot(me.normal, pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5));
}

// shadow_soften_h and shadow_soften_v widen each pixel's hard shadow into a
// penumbra of the width its blocker distance implies, by averaging the exact
// occlusions around it.
//
// Split into two 1D passes because the radius has to be large. A disc needs four
// times the taps for twice the radius, so a single 2D pass could only afford
// about 14 px — and a penumbra that should span 40 px, blurred over 14, still
// reads as a hard edge with a faint gradient, at a tap density low enough to be
// visibly noisy. Separating costs 2N taps instead of N² for the same reach.
// The filter runs as four dispatches, not two, because the gather radius has to
// be a *smooth* field and has to exist before any fraction is blurred.
//
// radius_h and radius_v establish it: a separable maximum of each pixel's own
// penumbra width over the neighbours that can reach it. soften_h and soften_v
// then smooth that field and gather the fraction with it. Splitting them also
// fixes a smaller inconsistency in the old two-pass form, where the row gather
// used a row-only radius while the column gather used the full 2D one.
//
// Field reuse is per channel: pen_px / pen_m are dead once radius_h has read
// them, so radius_v parks the 2D maxima there; r_h / r_h_m are dead once
// radius_v has read them, so soften_h parks the smoothed radii there for
// soften_v. Each pass only ever writes a field no *other* invocation of that
// same pass reads.

// radius_h: row maximum of the penumbra width, over the neighbours that can
// actually reach this pixel.
//
// A *shadowed* pixel already knows its own blocker, so it uses its own width and
// borrows nothing. Only a lit pixel has no penumbra of its own and must take one
// from the shadow beside it, so the gradient can spread outward across the hard
// edge as well as inward.
//
// Letting shadowed pixels borrow too was the bug behind overlapping shadows
// washing out. Two occluders of the *same* light at different distances — a far
// wall and a near server rack — give very different widths, and letting the
// wall's 15 px win inside the rack's shadow blurred the rack's crisp edge three
// times too wide, which read as brighter.
//
// A borrowed width is taken whole, gated by whether the source is within its own
// reach, rather than scaled down by distance. Scaling looks like the gentler
// choice and is the one that erodes the umbra: a lit pixel d away that shrinks
// its radius to p-d then gathers over p-d, so it reaches the shadow only while
// d < p/2. The shadowed side meanwhile keeps its full p and reaches p into the
// light; the two sides exchange unequal amounts and the shadow visibly shrinks.
void shadow_radius_h(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    const auto ix = to_i32(gid.x);
    const auto iy = to_i32(gid.y);
    const auto ndv0 = shadow_ndv0(me, gid.xy);

    // A pixel with nothing blocked has an exactly zero fraction — no epsilon,
    // and nothing that depends on how bright the scene happens to be.
    // Both channels share one tap grid (offsets scale with MAX_PX, not with
    // either width), so one neighbour load serves both. A channel that is
    // already shadowed keeps its own width and skips the max; one whose
    // geometric width is sub-pixel still writes that width and does not
    // start a second loop.
    // Dilation is only for pixels that still have unoccluded light in that
    // channel to lose. A channel with full = 0 cannot apply a correction, and
    // searching for a neighbour's width would only spend bandwidth.
    const auto lit = tw_peak(me.frac) <= 0.0 && tw_peak(me.full) > 0.0;
    const auto lit_m = tw_peak(me.frac_m) <= 0.0 && tw_peak(me.full_m) > 0.0;
    auto r = shadow_radius(me.pen_px);
    auto r_m = shadow_radius(me.pen_m);
    for (auto i = 0u; i < SHADOW_RADIUS_TAPS && (lit || lit_m); i = i + 1u) {
        const auto o = (float(i) / float(SHADOW_RADIUS_TAPS - 1u) * 2.0 - 1.0) * SHADOW_SOFTEN_MAX_PX;
        const auto tx = shadow_clamp_x(ix + to_i32(rint(o)));
        const auto t = shadow_tap(tx, iy);
        if (!shadow_same_surface(me, t, tx, iy, ndv0)) {
            continue;
        }
        // Compressed *before* the reach test. pen_px is stored raw and can
        // run to hundreds of pixels when an occluder sits near the light, so
        // an untamed value reaches everywhere and wins the maximum over the
        // whole row. Compressing first lets distance actually decide.
        if (lit) {
            const auto tp = min(shadow_radius(t.pen_px), SHADOW_DILATE_OFFER_PX);
            r = max(r, tp * shadow_dilate_weight(abs(o), tp));
        }
        if (lit_m) {
            const auto tp_m = min(shadow_radius(t.pen_m), SHADOW_DILATE_OFFER_PX);
            r_m = max(r_m, tp_m * shadow_dilate_weight(abs(o), tp_m));
        }
    }
    S.shadow_aux[idx].r_h = min(r, SHADOW_SOFTEN_MAX_PX);
    S.shadow_aux[idx].r_h_m = min(r_m, SHADOW_SOFTEN_MAX_PX);
}

// radius_v completes the separable maximum down each column and parks the result
// in pen_px / pen_m, which nothing reads from here on.
void shadow_radius_v(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    const auto ix = to_i32(gid.x);
    const auto iy = to_i32(gid.y);
    const auto ndv0 = shadow_ndv0(me, gid.xy);

    // Dilation is only for pixels that still have unoccluded light in that
    // channel to lose. A channel with full = 0 cannot apply a correction, and
    // searching for a neighbour's width would only spend bandwidth.
    const auto lit = tw_peak(me.frac) <= 0.0 && tw_peak(me.full) > 0.0;
    const auto lit_m = tw_peak(me.frac_m) <= 0.0 && tw_peak(me.full_m) > 0.0;
    auto r = me.r_h;
    auto r_m = me.r_h_m;
    for (auto i = 0u; i < SHADOW_RADIUS_TAPS && (lit || lit_m); i = i + 1u) {
        const auto o = (float(i) / float(SHADOW_RADIUS_TAPS - 1u) * 2.0 - 1.0) * SHADOW_SOFTEN_MAX_PX;
        const auto ty = shadow_clamp_y(iy + to_i32(rint(o)));
        const auto t = shadow_tap(ix, ty);
        if (!shadow_same_surface(me, t, ix, ty, ndv0)) {
            continue;
        }
        if (lit) {
            const auto tp = min(t.r_h, SHADOW_DILATE_OFFER_PX);
            r = max(r, tp * shadow_dilate_weight(abs(o), tp));
        }
        if (lit_m) {
            const auto tp_m = min(t.r_h_m, SHADOW_DILATE_OFFER_PX);
            r_m = max(r_m, tp_m * shadow_dilate_weight(abs(o), tp_m));
        }
    }
    S.shadow_aux[idx].pen_px = min(r, SHADOW_SOFTEN_MAX_PX);
    S.shadow_aux[idx].pen_m = min(r_m, SHADOW_SOFTEN_MAX_PX);
}

// shadow_radius_blur averages the dilated radius over a small reach. Same-surface
// only, so the field does not bleed across a silhouette and reintroduce the leak
// the plane test exists to prevent.
//
// Reach is proportional to this channel's own width, so the two channels cannot
// share tap positions the way radius_h/v can. Nine taps; cheap next to the
// 61-tap fraction gather.
float shadow_radius_blur(ShadowAux me, int ix, int iy, float ndv0, float own, bool vertical, bool muted) {
    const auto reach = clamp(own * SHADOW_RADIUS_SMOOTH_FRAC, 1.0, SHADOW_RADIUS_SMOOTH_MAX_PX);
    auto acc = own;
    auto wsum = 1.0;
    for (auto i = 0u; i < SHADOW_RADIUS_SMOOTH_TAPS; i = i + 1u) {
        const auto o = (float(i) / float(SHADOW_RADIUS_SMOOTH_TAPS - 1u) * 2.0 - 1.0) * reach;
        auto tx = ix;
        auto ty = iy;
        if (vertical) {
            ty = shadow_clamp_y(iy + to_i32(rint(o)));
        } else {
            tx = shadow_clamp_x(ix + to_i32(rint(o)));
        }
        const auto t = shadow_tap(tx, ty);
        if (!shadow_same_surface(me, t, tx, ty, ndv0)) {
            continue;
        }
        const auto u = abs(o) / reach;
        const auto w = 1.0 - u * u;
        auto tv = t.pen_px;
        if (muted) {
            tv = t.pen_m;
        }
        if (vertical) {
            tv = t.r_h;
            if (muted) {
                tv = t.r_h_m;
            }
        }
        acc = acc + tv * w;
        wsum = wsum + w;
    }
    return acc / max(wsum, PENUMBRA_FILTER_EPS);
}

void shadow_soften_h(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    const auto ix = to_i32(gid.x);
    const auto iy = to_i32(gid.y);
    const auto ndv0 = shadow_ndv0(me, gid.xy);

    // Smooth the dilated radius across the row, and park it in r_h for soften_v.
    // Each channel keeps its own kernel: tap offsets scale with that channel's
    // radius, so sharing a gather would undersample the narrower shadow.
    // A sub-pixel channel copies frac through and does not start the 61-tap loop.
    const auto r = shadow_radius_blur(me, ix, iy, ndv0, me.pen_px, false, false);
    const auto r_m = shadow_radius_blur(me, ix, iy, ndv0, me.pen_m, false, true);
    S.shadow_aux[idx].r_h = r;
    S.shadow_aux[idx].r_h_m = r_m;
    if (r < 1.0) {
        S.shadow_aux[idx].frac_h = me.frac;
    } else {
        S.shadow_aux[idx].frac_h = shadow_soften_gather_h(me, ix, iy, ndv0, r, false);
    }
    if (r_m < 1.0) {
        S.shadow_aux[idx].frac_h_m = me.frac_m;
    } else {
        S.shadow_aux[idx].frac_h_m = shadow_soften_gather_h(me, ix, iy, ndv0, r_m, true);
    }
}

float3 shadow_soften_gather_h(ShadowAux me, int ix, int iy, float ndv0, float r, bool muted) {
    // Every same-surface neighbour counts, lit ones included. Giving each tap a
    // reach of its own silently drops lit taps (their width is zero), and a lit
    // pixel then averages nothing but shadow, whose 1/(1+k) steps draw bands
    // parallel to every shadow.
    auto acc = me.frac;
    if (muted) {
        acc = me.frac_m;
    }
    auto wsum = 1.0;
    for (auto i = 0u; i < SHADOW_SOFTEN_TAPS; i = i + 1u) {
        const auto o = (float(i) / float(SHADOW_SOFTEN_TAPS - 1u) * 2.0 - 1.0) * r;
        const auto tx = shadow_clamp_x(ix + to_i32(rint(o)));
        const auto t = shadow_tap(tx, iy);
        if (!shadow_same_surface(me, t, tx, iy, ndv0)) {
            continue;
        }
        const auto u = abs(o) / r;
        const auto w = 1.0 - u * u;
        auto tf = t.frac;
        if (muted) {
            tf = t.frac_m;
        }
        acc = acc + tf * w;
        wsum = wsum + w;
    }
    return acc / max(wsum, PENUMBRA_FILTER_EPS);
}

void shadow_soften_v(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    // Cleared on every path that leaves the pixel alone, so supersample_edge
    // never applies a correction to a pixel this pass did not touch.
    S.shadow_aux[idx].soft_applied = 0.0;
    S.shadow_aux[idx].soft_applied_m = 0.0;
    // depth is zero only where the primary ray found no diffuse surface — sky,
    // or a mirror seen head-on. There is no shadow there to widen.
    if (me.depth <= 0.0) {
        return;
    }
    const auto ix = to_i32(gid.x);
    const auto iy = to_i32(gid.y);
    const auto ndv0 = shadow_ndv0(me, gid.xy);
    const auto r = shadow_radius_blur(me, ix, iy, ndv0, me.r_h, true, false);
    const auto r_m = shadow_radius_blur(me, ix, iy, ndv0, me.r_h_m, true, true);
    auto delta = float3(0.0, 0.0, 0.0);
    if (r >= SHADOW_SOFTEN_FADE_LO) {
        delta = delta + shadow_soften_apply_v(idx, me, ix, iy, ndv0, r, false);
    }
    if (r_m >= SHADOW_SOFTEN_FADE_LO) {
        delta = delta + shadow_soften_apply_v(idx, me, ix, iy, ndv0, r_m, true);
    }
    if (S.shadow_aux[idx].soft_applied <= 0.0 && S.shadow_aux[idx].soft_applied_m <= 0.0) {
        return;
    }
    const auto col = max(S.hdr_pixels[idx].xyz + delta, float3(0.0, 0.0, 0.0));
    S.hdr_pixels[idx] = float4(col, display_luma(col));
    write_pixel(uint2(gid.xy), col);
}

float3 shadow_soften_apply_v(uint idx, ShadowAux me, int ix, int iy, float ndv0, float r, bool muted) {
    auto own_frac = me.frac;
    auto own_frac_h = me.frac_h;
    auto own_full = me.full;
    if (muted) {
        own_frac = me.frac_m;
        own_frac_h = me.frac_h_m;
        own_full = me.full_m;
    }
    auto acc = own_frac_h;
    auto wsum = 1.0;
    for (auto i = 0u; i < SHADOW_SOFTEN_TAPS; i = i + 1u) {
        const auto o = (float(i) / float(SHADOW_SOFTEN_TAPS - 1u) * 2.0 - 1.0) * r;
        const auto ty = shadow_clamp_y(iy + to_i32(rint(o)));
        const auto t = shadow_tap(ix, ty);
        if (!shadow_same_surface(me, t, ix, ty, ndv0)) {
            continue;
        }
        const auto u = abs(o) / r;
        const auto w = 1.0 - u * u;
        auto tf = t.frac_h;
        if (muted) {
            tf = t.frac_h_m;
        }
        acc = acc + tf * w;
        wsum = wsum + w;
    }
    const auto frac_soft = acc / max(wsum, PENUMBRA_FILTER_EPS);

    // Faded in rather than switched on. A sub-pixel penumbra is a hard edge and
    // must stay one, but crossing that threshold abruptly makes the blur pop in
    // as the camera approaches a shadow.
    const auto fade = smoothstep(SHADOW_SOFTEN_FADE_LO, SHADOW_SOFTEN_FADE_HI, r);

    // The whole correction, both directions at once: this pixel should be
    // blocking the neighbourhood-average fraction of its light rather than its
    // own hard-edged one. Shadowed pixels block more than the average and get
    // some light back; lit pixels block none and give some up.
    //
    // Both sides are the same quantity, so this cannot manufacture light. The
    // fraction is bounded by 1 and multiplied by the light the pixel would have
    // had unoccluded, so a brightened pixel lands at most on fully lit and a
    // darkened one at least on fully shadowed.
    //
    // Multiplying by *this* pixel's full light is equally load-bearing. It keeps
    // the correction textured like the surface it lands on, and it is the
    // difference between softening a shadow and running an unsharp mask over the
    // albedo underneath it.
    //
    // Expressed as a target fraction so supersample_edge can reproduce it for a
    // different sub-pixel. Identical to (own_frac - frac_soft) * own_full * fade.
    const auto frac_target = mix(own_frac, frac_soft, fade);
    if (muted) {
        S.shadow_aux[idx].frac_m = frac_target;
        S.shadow_aux[idx].soft_applied_m = 1.0;
    } else {
        S.shadow_aux[idx].frac = frac_target;
        S.shadow_aux[idx].soft_applied = 1.0;
    }
    return (own_frac - frac_target) * own_full;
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
    const auto col = supersample_edge(float(px.x), float(px.y), S.hdr_pixels[idx].xyz, aa_task_tap(task), idx);
    write_pixel(px, col);
    // MetalFX reads the frame from hdr_pixels (fx_color), so with both AA modes
    // on the supersampled edge has to land there or it is silently discarded.
    // Race-free: each task is its own pixel, and supersample_edge reads only its
    // own pixel's hdr_pixels (neighbours come from shadow_aux).
    if (S.fx_on != 0u) {
        S.hdr_pixels[idx] = float4(col, display_luma(col));
    }
}

// --- MetalFX --------------------------------------------------------------------
//
// Milestone 0 of docs/metal-transition.md: the cheapest G-buffer that lets
// MTLFXTemporalDenoisedScaler run on this frame, so it can be judged in motion
// against the hand-written bounce filters and adaptive AA it replaces. Glass and
// mirrors get no surface replacement yet (milestone 1): they are described as a
// white specular surface, which tells MetalFX not to demodulate them.

// bounce_reproject, through MetalFX mode's own previous camera.
float3 fx_reproject(float3 wp) {
    const auto d = wp - S.fx_prev_pos.xyz;
    const auto pz = dot(d, S.fx_prev_fwd.xyz);
    if (pz <= 1e-4) {
        return float3(0.0, 0.0, -1.0);
    }
    const auto u = dot(d, S.fx_prev_right.xyz) / pz / (params.aspect * params.fov_scale);
    const auto v = dot(d, S.fx_prev_up.xyz) / pz / params.fov_scale;
    return float3((u * 0.5 + 0.5) * float(params.width), (0.5 - v * 0.5) * float(params.height), pz);
}

void fx_gbuffer(uint2 gid, float3 ro, float3 dir) {
    const auto fwd = params.fwd.xyz;
    // Alpha 0: added over the result, not blended with it.
    S.fx_overlay.write(float4(fx_over, 0.0f), gid);
    if (fx_repl) {
        if (fx_repl_sky) {
            fx_t = -1.0f;
        } else {
            fx_t = fx_repl_t;
            fx_n = fx_repl_n;
            fx_alb = fx_repl_alb;
            fx_surf = fx_repl_surf;
            fx_mat = fx_repl_mat;
        }
    }
    if (fx_t < 0.0f) {
        // Sky. Farthest depth; motion from rotation alone, by reprojecting a
        // point far enough away that translation does not register.
        const auto prev = fx_reproject(ro + dir * 1.0e5f);
        auto mv = float2(0.0f);
        if (prev.z > 0.0f) {
            mv = prev.xy - (float2(gid) + 0.5f + S.fx_jitter);
        }
        S.fx_depth.write(float4(0.0f), gid);
        S.fx_motion.write(float4(mv, 0.0f, 0.0f), gid);
        S.fx_normal.write(float4(0.0f, 0.0f, 0.0f, 0.0f), gid);
        S.fx_diffuse.write(float4(1.0f), gid);
        S.fx_specular.write(float4(0.0f), gid);
        S.fx_rough.write(float4(1.0f), gid);
        return;
    }
    const auto hp = ro + dir * fx_t;
    // Reversed-Z from view depth, matching fxMatrices' projection.
    const auto z = max(dot(hp - ro, fwd), FX_NEAR);
    const auto a = -FX_NEAR / (FX_FAR - FX_NEAR);
    const auto b = FX_NEAR * FX_FAR / (FX_FAR - FX_NEAR);
    S.fx_depth.write(float4(clamp(a + b / z, 0.0f, 1.0f)), gid);

    // Camera motion only: where this surface point sat in the previous frame,
    // minus where it sits now. The ray went through the jittered sample, so
    // "now" is the jittered position and a static view gives exactly zero.
    const auto prev = fx_reproject(hp);
    auto mv = float2(0.0f);
    if (prev.z > 0.0f) {
        mv = prev.xy - (float2(gid) + 0.5f + S.fx_jitter);
    }
    S.fx_motion.write(float4(mv, 0.0f, 0.0f), gid);
    S.fx_normal.write(float4(fx_n, 0.0f), gid);

    const auto rough = fx_surf.x;
    const auto reflect = fx_surf.z;
    auto diff = fx_alb;
    auto spec = float3(0.0f);
    auto r = 1.0f;
    if (fx_mat == MAT_DIFFUSE || fx_mat == MAT_CHECKER) {
        diff = fx_alb * (1.0f - reflect);
        spec = float3(reflect);
        r = select(1.0f, rough, reflect > 0.0f);
    } else if (fx_mat == MAT_EMIT) {
        diff = float3(1.0f);
    } else {
        // Metal, mirror, glass: what the pixel shows is a reflected or
        // refracted image, not this surface lit.
        diff = float3(0.0f);
        spec = select(float3(1.0f), fx_alb, fx_mat == MAT_METAL);
        r = rough;
    }
    S.fx_diffuse.write(float4(diff, 1.0f), gid);
    S.fx_specular.write(float4(spec, 1.0f), gid);
    S.fx_rough.write(float4(r), gid);
}

// fx_bounce_in feeds bounce-only MetalFX (fx_on == 4): the raw bounce as the
// colour, and its own guides. It runs where the SVGF kernels would have, after
// trace_main held the bounce out and before bounce_resolve adds it back, so the
// penumbra filter and AA downstream see the denoised result exactly as they see
// the filtered one today.
//
// Colour is remodulated radiance with the primary albedo alongside, so MetalFX
// demodulates -- the same split the SVGF filters work in.
//
// The whole G-buffer is built here, from ShadowAux, so this mode runs the
// ordinary trace_main rather than its MetalFX variant: no jitter, no surface
// replacement, no per-segment bookkeeping in ray_color. The bounce only exists
// on diffuse primary hits, and for those the hit is cam + dir * depth exactly,
// since the ray went through the pixel centre.
void fx_bounce_in(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto aux = S.shadow_aux[pixel_index(gid.x, gid.y)];
    const auto has = aux.depth > 0.0;
    const auto alb = select(float3(0.0), aux.bounce_alb, has);
    const auto irr = select(float3(0.0), aux.bounce, has);

    const auto ro = params.cam_pos.xyz;
    const auto dir = pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5);
    // Sky and non-diffuse pixels carry no bounce; give them far depth and the
    // rotation-only motion of a distant point, as fx_gbuffer does for sky.
    const auto hp = ro + dir * select(1.0e5f, aux.depth, has);
    const auto z = max(dot(hp - ro, params.fwd.xyz), FX_NEAR);
    const auto a = -FX_NEAR / (FX_FAR - FX_NEAR);
    const auto b = FX_NEAR * FX_FAR / (FX_FAR - FX_NEAR);
    S.fx_depth.write(float4(select(0.0f, clamp(a + b / z, 0.0f, 1.0f), has)), gid.xy);
    const auto prev = fx_reproject(hp);
    auto mv = float2(0.0f);
    if (prev.z > 0.0f) {
        mv = prev.xy - (float2(gid.xy) + 0.5f);
    }
    S.fx_motion.write(float4(mv, 0.0f, 0.0f), gid.xy);

    S.fx_color.write(float4(irr * alb, 1.0f), gid.xy);
    S.fx_diffuse.write(float4(alb, 1.0f), gid.xy);
    S.fx_specular.write(float4(0.0f), gid.xy);
    S.fx_rough.write(float4(1.0f), gid.xy);
    S.fx_normal.write(float4(select(float3(0.0), aux.normal, has), 0.0f), gid.xy);
}

// bounce_quarter is the quarter-resolution MetalFX bounce (fx_on == 5): one
// thread per 2x2 block gathers the bounce for that block's top-left pixel, and
// writes the low-resolution G-buffer MetalFX denoises, 1:1. Every lane gathers,
// so there is no divergence between gathering and skipping lanes.
//
// The sampled pixel is fixed, not rotated through the block. Rotating let
// MetalFX upscale temporally, but every output pixel then saw a fresh sample
// only one frame in four: at a contact edge the sample alternated between
// surfaces and the accumulator never settled, and where parallax is fast
// (floor and ceiling close by, walking) three quarters of every pixel had to
// come from history that was not there. A fixed sample gives each denoised
// pixel one surface and a fresh sample every frame; fx_quarter_upsample does
// the 2x, per surface.
//
// The hit is rebuilt from the pixel's ShadowAux record -- the ray went through
// the pixel centre, so it is cam + dir * depth, with the shading normal the
// primary gather would have used.
//
// Colour is *irradiance* and the albedo handed to MetalFX is white: the
// upscaled result is remodulated in bounce_resolve with full-resolution
// albedo, so texture detail never passes through the low-resolution image.
//
// The sample sits a quarter of a low-resolution pixel up and left of its
// pixel's centre; that is the jitter MetalFX is told (pure.go). Motion is in
// low-resolution pixels, from the sample's own position.
//
// The quarter image is wider than the screen by S.fx_guard blocks on every
// side: texel q holds block q - fx_guard. Without that margin, whatever walked
// or turned into view arrived with no MetalFX history at all, and the edges
// nearest the camera -- the floor at the bottom, a close wall at the side,
// where parallax is fastest -- showed raw samples in a band along the frame
// while moving. With it, what enters the screen has been accumulating in the
// margin for as many frames as it took to cross it. Guard blocks have no
// ShadowAux record, so they trace their own primary ray, as stand-ins do.
void bounce_quarter(uint3 gid) {
    const auto guard = to_i32(S.fx_guard);
    const auto qw = to_i32(fxq_dims().x);
    const auto qh = to_i32(fxq_dims().y);
    const auto k = fxq_k();
    if (to_i32(gid.x) >= qw + 2 * guard || to_i32(gid.y) >= qh + 2 * guard) {
        return;
    }
    const auto blk = int2(gid.xy) - guard;
    const auto in_screen = blk.x >= 0 && blk.y >= 0 && blk.x < qw && blk.y < qh;
    // On screen, clamped as before; in the margin, wherever the lattice falls.
    auto p = blk * k;
    if (in_screen) {
        p = min(p, int2(to_i32(params.width) - 1, to_i32(params.height) - 1));
    }
    ShadowAux aux = {};
    if (in_screen) {
        aux = S.shadow_aux[pixel_index(uint(p.x), uint(p.y))];
    }
    const auto ro = params.cam_pos.xyz;
    const auto dir = pixel_ray_dir(float(p.x), float(p.y), 0.5, 0.5);
    auto has = aux.depth > 0.0;
    auto depth = aux.depth;
    auto n = aux.normal;
    auto alb = aux.bounce_alb;
    // A stand-in surface where the pixel has no bounce of its own -- an
    // emissive panel, glass, a mirror. Left as a hole (zero colour, far
    // depth), MetalFX's history resampling bled the zeros into the surface
    // around it whenever the camera moved: a dark rim round every ceiling
    // light, which is what lit up the top of the frame walking through the
    // office. Given its real geometry and the irradiance there, the hole is
    // just more ceiling. Nothing reads it back: bounce_resolve adds no bounce
    // to these pixels, and fx_quarter_upsample only takes samples that have
    // their own record. Only sky stays a hole; it is at infinity anyway.
    auto stand_in = false;
    if (!has) {
        const auto hit = nearest_hit(ro, dir);
        if (hit.idx != 0xffffffffu) {
            const auto shp = ro + dir * hit.t;
            const auto sf = surface_at(hit, ro, dir, shp);
            n = float3(sf.n);
            n = select(n, -n, dot(n, dir) > 0.0f);
            depth = hit.t;
            alb = float3(1.0f);
            has = true;
            stand_in = true;
        }
    }
    const auto hp = ro + dir * select(1.0e5f, depth, has);

    auto irr = float3(0.0f);
    auto cell = 0xffffffffu;
    auto cell1 = 0xffffffffu;
    // New to view: outside the previous frame's quarter image, margin
    // included, so MetalFX has no history for it. Said so through the reactive
    // mask -- left unsaid, its motion vector points off the image and the
    // history lookup there drew a bright seam that slid along the frame edge
    // while walking.
    auto fresh = false;
    if (has) {
        const auto pr = bounce_reproject(hp);
        const auto m = float2(k * guard);
        fresh = (params.bounce_temporal & BOUNCE_TEMPORAL_RESET) != 0u || pr.z <= 0.0 ||
                pr.x < -m.x || pr.y < -m.y || pr.x >= float(params.width) + m.x ||
                pr.y >= float(params.height) + m.y;
    }
    if (has) {
        // The sampler's coherence tiles and seed key off these, as in
        // trace_main. Margin coordinates are negative or past the edge; as
        // uints they wrap, which the hashes take as just more pixels.
        bounce_pixel = float2(p);
        bounce_gid = uint2(p);
        auto rays = bounce_rays_wanted();
        if ((params.bounce_flags & BOUNCE_FLAG_ADAPT) != 0u && fresh && !stand_in && in_screen) {
            // Four times SVGF's boost: one quarter-resolution sample stands
            // for four pixels, so this matches its rays per area.
            rays = min(rays * BOUNCE_ADAPT_BOOST * 4u, BOUNCE_MAX_RAYS);
        }
        if (!in_screen) {
            // The margin is never shown; it only has to have been averaging
            // for a while by the time it arrives, so one ray and no boost.
            rays = 1u;
        }

        if (in_screen && aux.bounce_len >= 0.0) {
            // Behind glass: trace_main gathered at the true hit (ray_color's
            // thru_here); this point is only rebuilt along the camera ray.
            irr = float3(aux.bounce);
        } else {
            irr = bounce_gather(hp, hp + n * SURFACE_EPSILON, n, alb, float3(1.0f), rays);
        }
        // Into the world-space cache. Every sample with a surface, margin and
        // stand-ins included: a cell in the margin is warm by the time it
        // scrolls into view.
        if (S.fxq_cache > 0.0f) {
            const auto l0 = to_i32(floor(fxq_cache_lod(length(hp - ro))));
            const auto key0 = fxq_cache_key(hp, n, l0);
            const auto key1 = fxq_cache_key(hp, n, l0 + 1);
            auto new0 = false;
            auto new1 = false;
            cell = fxq_cache_find_key_new(key0, true, new0);
            cell1 = fxq_cache_find_key_new(key1, true, new1);
            // A new cell starts from what the same spot has at the other
            // level (fxq_cache_update). Walking changes a surface's level --
            // its distance does -- and without this the level coming in
            // started from nothing while the one going out was converged.
            if (new0) {
                S.fxq_cells[cell].seed = cell1;
                S.fxq_cells[cell].seed_key = key1;
            }
            if (new1) {
                S.fxq_cells[cell1].seed = cell;
                S.fxq_cells[cell1].seed_key = key0;
            }
            if (S.fxq_stats != 0u) {
                device FxqCell& st = S.fxq_cells[FXQ_CACHE_SIZE];
                atomic_fetch_add_explicit(&st.fx_n, uint(new0) + uint(new1), memory_order_relaxed);
                atomic_fetch_add_explicit(&st.chg, uint(cell == 0xffffffffu) + uint(cell1 == 0xffffffffu),
                                          memory_order_relaxed);
            }
            fxq_cache_splat(cell, irr);
            fxq_cache_splat(cell1, irr);
        }
        if (in_screen && aux.depth > 0.0) {
            // One sample per tile is kept whole, so fxq_grad can replay it
            // next frame; which one rotates by frame.
            const auto tile = uint2(blk) / FXQ_GRAD_TILE;
            const auto local = uint2(blk) % FXQ_GRAD_TILE;
            if (fxq_grad_pick(tile) == local.y * FXQ_GRAD_TILE + local.x) {
                const auto t = fxq_grad_slot(tile, bounce_frame());
                S.fxq_grad[t + 0u] = float4(hp, dot(irr, float3(0.2126, 0.7152, 0.0722)));
                S.fxq_grad[t + 1u] = float4(n, as_type<float>(bounce_frame()));
                S.fxq_grad[t + 2u] = float4(alb, as_type<float>(uint(p.x) | (uint(p.y) << 16u)));
                S.fxq_grad[t + 3u] = float4(0.0f, 1.0f, as_type<float>(rays), scene_time());
            }
        }
    }

    const auto z = max(dot(hp - ro, params.fwd.xyz), FX_NEAR);
    const auto a = -FX_NEAR / (FX_FAR - FX_NEAR);
    const auto b = FX_NEAR * FX_FAR / (FX_FAR - FX_NEAR);
    const auto q = gid.xy;
    S.fx_depth.write(float4(select(0.0f, clamp(a + b / z, 0.0f, 1.0f), has)), q);
    const auto prev = fx_reproject(hp);
    auto mv = float2(0.0f);
    if (prev.z > 0.0f) {
        mv = prev.xy / float2(k) - (float2(p) + 0.5f) / float2(k);
    }
    S.fx_motion.write(float4(mv, 0.0f, 0.0f), q);
    S.fx_color.write(float4(irr, 1.0f), q);
    S.fx_diffuse.write(float4(select(float3(0.0f), float3(1.0f), has), 1.0f), q);
    S.fx_specular.write(float4(0.0f), q);
    S.fx_rough.write(float4(1.0f), q);
    S.fx_normal.write(float4(select(float3(0.0), n, has), 0.0f), q);
    S.fx_reactive.write(float4(select(0.0f, 1.0f, fresh)), q);
    if (S.fxq_cache > 0.0f) {
        const auto ti = 2u * (q.y * uint(qw + 2 * guard) + q.x);
        S.fxq_cell[ti] = cell;
        S.fxq_cell[ti + 1u] = cell1;
    }
    if (S.fxq_stab > 0.0f) {
        // fxq_stab's geometry for this texel: its surface, and where it was
        // last frame in quarter-resolution texel coordinates. A texel's own
        // sample sits at +0.5/k of it (the top-left pixel of its block).
        auto pq = float4(0.0f);
        if (has && prev.z > 0.0f) {
            pq = float4(prev.xy / float2(k) + float(guard), prev.z, 1.0f);
        }
        const auto ti = fxq_stab_slot(q.y * uint(qw + 2 * guard) + q.x, bounce_frame());
        S.fxq_hist[ti].geo = select(float4(0.0f), float4(n, z), has);
        S.fxq_hist[ti].prev = pq;
    }
}

// --- temporal gradients -------------------------------------------------------
//
// The long-term averages (now the world-space cache) lagged whenever the light itself changed -- a
// door opening, the torch -- because nothing told them it had: a band around
// MetalFX's answer only trips on a large change, and a noise-based test cannot
// tell a small real change from two rays' worth of noise. So measure it.
// A-SVGF's temporal gradient: each 4x4 tile of samples keeps one sample whole
// (point, normal, albedo, the pixel and frame that seeded its directions, its
// value), and next frame fxq_grad traces exactly that sample again -- same
// point, same random numbers. With nothing changed the result is bit for bit
// the same, whatever the camera did in between; any difference is the light.

// SVGF's half of the temporal gradients (Scene.svgf_grad): trace_main keeps
// one primary gather per 8x8-pixel tile whole, in the slot layout
// bounce_quarter uses -- a tile is the same 4x4 quarter-resolution samples,
// and only pixels on even coordinates (a block's top-left) are candidates --
// so fxq_grad (as bounce_grad, before trace_main) replays it next frame with
// the same point, seed and clock. ep is hp + n * SURFACE_EPSILON in both, so
// unchanged light replays bit for bit.
void svgf_grad_keep(float3 hp, float3 n, float3 alb, float3 irr, uint rays) {
    const auto p = bounce_gid;
    // trace_main: only a block's top-left pixel is a candidate. svgf_quarter
    // gathers one pixel per block anyway, wherever it rotates to.
    if (S.svgf_quarter == 0u && ((p.x & 1u) != 0u || (p.y & 1u) != 0u)) {
        return;
    }
    const auto blk = p / uint2(fxq_k());
    const auto tile = blk / FXQ_GRAD_TILE;
    const auto local = blk % FXQ_GRAD_TILE;
    if (tile.x >= fxq_grad_tiles_x() || tile.y >= fxq_grad_tiles_y() ||
        fxq_grad_pick(tile) != local.y * FXQ_GRAD_TILE + local.x) {
        return;
    }
    const auto t = fxq_grad_slot(tile, bounce_frame());
    S.fxq_grad[t + 0u] = float4(hp, dot(irr, float3(0.2126, 0.7152, 0.0722)));
    S.fxq_grad[t + 1u] = float4(n, as_type<float>(bounce_frame()));
    S.fxq_grad[t + 2u] = float4(alb, as_type<float>(p.x | (p.y << 16u)));
    S.fxq_grad[t + 3u] = float4(0.0f, 1.0f, as_type<float>(rays), scene_time());
}

uint fxq_grad_tiles_x() {
    return (fxq_dims().x + FXQ_GRAD_TILE - 1u) / FXQ_GRAD_TILE;
}

uint fxq_grad_tiles_y() {
    return (fxq_dims().y + FXQ_GRAD_TILE - 1u) / FXQ_GRAD_TILE;
}

// Slot of a tile in the set for frame f: two sets, by frame parity, so this
// frame's kept samples and last frame's replay never touch the same slot.
uint fxq_grad_slot(uint2 tile, uint f) {
    return ((f & 1u) * fxq_grad_tiles_x() * fxq_grad_tiles_y() + tile.y * fxq_grad_tiles_x() + tile.x) *
           FXQ_GRAD_SLOT;
}

// Which sample of the tile is kept this frame, in 0..15.
uint fxq_grad_pick(uint2 tile) {
    return bounce_hash((tile.x * 73856093u) ^ (tile.y * 19349663u) ^ (bounce_frame() * 83492791u)) &
           (FXQ_GRAD_TILE * FXQ_GRAD_TILE - 1u);
}

// How much of the history to replace, 0..1: the largest measured change in
// this tile and its eight neighbours, ramped from FXQ_GRAD_LO to FXQ_GRAD_HI.
// The neighbours, because a tile's one sample can miss a change beside it.
float fxq_grad_change(uint2 tile) {
    const auto tx = to_i32(fxq_grad_tiles_x());
    const auto ty = to_i32(fxq_grad_tiles_y());
    auto m = 0.0f;
    for (auto dy = -1; dy <= 1; dy = dy + 1) {
        for (auto dx = -1; dx <= 1; dx = dx + 1) {
            const auto t = int2(tile) + int2(dx, dy);
            if (t.x < 0 || t.y < 0 || t.x >= tx || t.y >= ty) {
                continue;
            }
            // fxq_grad left last frame's set holding this frame's measurement.
            m = max(m, S.fxq_grad[fxq_grad_slot(uint2(t), bounce_frame() + 1u) + 3u].x);
        }
    }
    return saturate((m - FXQ_GRAD_LO) / (FXQ_GRAD_HI - FXQ_GRAD_LO));
}

// fxq_grad replays last frame's kept sample of each tile and records the
// relative change. Before bounce_quarter, which then keeps this frame's.
void fxq_grad(uint3 gid) {
    if ((S.fxq_cache <= 0.0f && S.fxq_stab <= 0.0f && S.svgf_grad == 0u) || gid.x >= fxq_grad_tiles_x() ||
        gid.y >= fxq_grad_tiles_y()) {
        return;
    }
    // Last frame's set; bounce_quarter is filling this frame's alongside.
    const auto t = fxq_grad_slot(gid.xy, bounce_frame() + 1u);
    const auto meta = S.fxq_grad[t + 3u];
    auto chg = 0.0f;
    if (meta.y > 0.0f && (params.bounce_temporal & BOUNCE_TEMPORAL_RESET) == 0u) {
        const auto a = S.fxq_grad[t + 0u];
        const auto b = S.fxq_grad[t + 1u];
        const auto c = S.fxq_grad[t + 2u];
        const auto pix = as_type<uint>(c.w);
        const auto p = uint2(pix & 0xffffu, pix >> 16u);
        bounce_pixel = float2(p);
        bounce_gid = p;
        bounce_frame_replay = as_type<uint>(b.w);
        // At the clock it was traced at: the fire's flicker and the clouds'
        // drift are the animation, not a change to respond to -- replayed at
        // the new time, the fire read as change every frame, history was cut
        // beside every hearth, and the raw samples sparkled through. A door,
        // the torch, a light switched on are changes to the scene itself and
        // still show.
        time_replay_on = true;
        time_replay = meta.w;
        const auto hp = a.xyz;
        const auto n = b.xyz;
        const auto irr = bounce_gather(hp, hp + n * SURFACE_EPSILON, n, c.xyz, float3(1.0f), as_type<uint>(meta.z));
        const auto l = dot(irr, float3(0.2126, 0.7152, 0.0722));
        chg = abs(l - a.w) / max(max(l, a.w), FXQ_FLOOR);
        // Unmeasurable counts as a full change: history is dropped, not poisoned.
        chg = fxq_finite(float3(chg)) ? chg : 1.0f;
    }
    S.fxq_grad[t + 3u] = float4(chg, 0.0f, meta.z, meta.w);
}

// --- world-space irradiance cache ------------------------------------------------
//
// Quarter-resolution mode's long-term memory, after Solari (Bevy 0.17): a hash
// grid over world space, keyed by position, normal direction and a size level.
// Samples are splatted into the cell they land in and averaged there, so the
// average never follows the camera -- nothing is reprojected, nothing is
// resampled, and panning cannot smear it. The screen-space running means this
// replaces did smear: under rotation their bilinear history fetch left
// diagonal streaks, the panning ghost.
//
// A cell is about FXQ_CELL_PX pixels wide at its distance, snapped to powers of
// two so it only changes level when the distance doubles, and so holds a dozen
// or more quarter-resolution samples a frame. That is what makes a hard reset
// safe: a cell whose light changed starts again from this frame's average of
// those, never from a single two-ray sample.

// The cell size a surface at this distance wants, as a continuous log2. A
// sample goes into the two levels either side of it, and the resolve blends
// them by the fraction. Snapping to one level put a line across the floor
// where the size doubles; the cells just inside it were young and dark, and
// the line kept its distance from the camera, so it walked with you.
float fxq_cache_lod(float dist) {
    const auto px = dist * 2.0 * params.fov_scale / float(params.height);
    return log2(max(FXQ_CELL_PX * px, 1e-4));
}

// Six normal directions (the dominant axis and its sign): enough to keep a
// wall's light off the floor it meets.
uint fxq_cache_normal_bin(float3 n) {
    const auto a = abs(n);
    if (a.x >= a.y && a.x >= a.z) {
        return select(1u, 0u, n.x >= 0.0);
    }
    if (a.y >= a.z) {
        return select(3u, 2u, n.y >= 0.0);
    }
    return select(5u, 4u, n.z >= 0.0);
}

uint fxq_cache_key_cell(int3 c, uint nbin, int level) {
    auto h = bounce_hash(as_type<uint>(c.x) * 73856093u);
    h = bounce_hash(h ^ (as_type<uint>(c.y) * 19349663u));
    h = bounce_hash(h ^ (as_type<uint>(c.z) * 83492791u));
    h = bounce_hash(h ^ (as_type<uint>(level + 128) << 3u) ^ nbin);
    return h | 1u;
}

uint fxq_cache_key(float3 pos, float3 n, int level) {
    return fxq_cache_key_cell(int3(floor(pos / exp2(float(level)))), fxq_cache_normal_bin(n), level);
}

// The cell for a surface point, or ~0u. With insert, an empty slot on the
// probe path is claimed; otherwise a missing cell is just missing.
uint fxq_cache_find_key(uint key, bool insert) {
    auto created = false;
    return fxq_cache_find_key_new(key, insert, created);
}

// fxq_cache_find_key, and whether this call created the cell.
uint fxq_cache_find_key_new(uint key, bool insert, thread bool& created) {
    created = false;
    for (auto i = 0u; i < FXQ_CACHE_PROBES; i = i + 1u) {
        const auto slot = (key + i) & (FXQ_CACHE_SIZE - 1u);
        auto cur = atomic_load_explicit(&S.fxq_cells[slot].key, memory_order_relaxed);
        if (cur == key) {
            return slot;
        }
        if (cur == 0u) {
            if (!insert) {
                return 0xffffffffu;
            }
            auto expected = 0u;
            if (atomic_compare_exchange_weak_explicit(&S.fxq_cells[slot].key, &expected, key,
                                                      memory_order_relaxed, memory_order_relaxed)) {
                created = true;
                return slot;
            }
            if (expected == key) {
                return slot;
            }
        }
    }
    return 0xffffffffu;
}

uint fxq_cache_find(float3 pos, float3 n, int level, bool insert) {
    return fxq_cache_find_key(fxq_cache_key(pos, n, level), insert);
}

// Finite by the bits: fast math may fold isfinite() to true.
bool fxq_finite(float3 v) {
    const auto e = as_type<uint3>(v) & 0x7f800000u;
    return all(e != 0x7f800000u);
}

// A NaN or inf splatted into a cell is there for good -- its running mean
// never recovers, and a cell still being splatted is never freed -- so none
// gets in.
void fxq_cache_splat(uint cell, float3 v) {
    if (cell == 0xffffffffu || !fxq_finite(v)) {
        return;
    }
    atomic_fetch_add_explicit(&S.fxq_cells[cell].acc_r, v.x, memory_order_relaxed);
    atomic_fetch_add_explicit(&S.fxq_cells[cell].acc_g, v.y, memory_order_relaxed);
    atomic_fetch_add_explicit(&S.fxq_cells[cell].acc_b, v.z, memory_order_relaxed);
    atomic_fetch_add_explicit(&S.fxq_cells[cell].acc_n, 1u, memory_order_relaxed);
}

// fxq_cache_mark runs after MetalFX, per quarter texel, margin included: adds
// MetalFX's answer to the texel's cell, and the largest measured change
// (fxq_grad) of its tile, so the update can reset what really changed.
void fxq_cache_mark(uint3 gid) {
    const auto guard = S.fx_guard;
    const auto qw = fxq_dims().x;
    const auto qh = fxq_dims().y;
    if (S.fxq_cache <= 0.0f || gid.x >= qw + 2u * guard || gid.y >= qh + 2u * guard) {
        return;
    }
    const auto ti = 2u * (gid.y * (qw + 2u * guard) + gid.x);
    const auto fx = max(S.fx_out.read(gid.xy).xyz, float3(0.0f));
    if (!fxq_finite(fx)) {
        return;
    }
    const auto blk = int2(gid.xy) - to_i32(guard);
    auto chg = 0.0f;
    if (blk.x >= 0 && blk.y >= 0 && blk.x < to_i32(qw) && blk.y < to_i32(qh)) {
        chg = fxq_grad_change(uint2(blk) / FXQ_GRAD_TILE);
    }
    // Both levels the sample went into.
    for (auto j = 0u; j < 2u; j = j + 1u) {
        const auto cell = S.fxq_cell[ti + j];
        if (cell == 0xffffffffu) {
            continue;
        }
        atomic_fetch_add_explicit(&S.fxq_cells[cell].fx_r, fx.x, memory_order_relaxed);
        atomic_fetch_add_explicit(&S.fxq_cells[cell].fx_g, fx.y, memory_order_relaxed);
        atomic_fetch_add_explicit(&S.fxq_cells[cell].fx_b, fx.z, memory_order_relaxed);
        atomic_fetch_add_explicit(&S.fxq_cells[cell].fx_n, 1u, memory_order_relaxed);
        if (chg > 0.0f) {
            atomic_fetch_max_explicit(&S.fxq_cells[cell].chg, as_type<uint>(chg), memory_order_relaxed);
        }
    }
}

// fxq_cache_update folds each cell's splats into its history: a running mean
// of the raw samples, at most FXQ_CACHE_MAX_N deep, cut by the measured change
// (a full change starts it again from this frame's average), and this frame's
// MetalFX average alongside. A cell nothing touched for Scene.fxq_life frames
// is freed.
void fxq_cache_update(uint3 gid) {
    if (S.fxq_cache <= 0.0f) {
        return;
    }
    const auto gw = ((params.width + 7u) / 8u) * 8u;
    const auto gh = ((params.height + 7u) / 8u) * 8u;
    for (auto i = gid.y * gw + gid.x; i < FXQ_CACHE_SIZE; i = i + gw * gh) {
        device FxqCell& c = S.fxq_cells[i];
        if (atomic_load_explicit(&c.key, memory_order_relaxed) == 0u) {
            continue;
        }
        const auto cnt = atomic_load_explicit(&c.acc_n, memory_order_relaxed);
        const auto fxn = atomic_load_explicit(&c.fx_n, memory_order_relaxed);
        if (cnt == 0u && fxn == 0u) {
            c.life = c.life > 0u ? c.life - 1u : 0u;
            if (c.life == 0u) {
                c.n = 0.0f;
                atomic_store_explicit(&c.key, 0u, memory_order_relaxed);
            }
            continue;
        }
        c.life = S.fxq_life;
        // A new cell's seed (see bounce_quarter), once: the other level's mean
        // at this spot, worth up to fxq_seed_n samples, if that cell is still
        // the one it was and has any.
        if (c.seed != 0xffffffffu) {
            const auto src = c.seed;
            c.seed = 0xffffffffu;
            if (c.n <= 0.0f && S.fxq_seed_n > 0.0f &&
                atomic_load_explicit(&S.fxq_cells[src].key, memory_order_relaxed) == c.seed_key &&
                S.fxq_cells[src].n > 0.0f) {
                c.mean_r = S.fxq_cells[src].mean_r;
                c.mean_g = S.fxq_cells[src].mean_g;
                c.mean_b = S.fxq_cells[src].mean_b;
                c.n = min(S.fxq_cells[src].n, S.fxq_seed_n);
            }
        }
        const auto chg = as_type<float>(atomic_load_explicit(&c.chg, memory_order_relaxed));
        if (cnt > 0u) {
            const auto sum = float3(atomic_load_explicit(&c.acc_r, memory_order_relaxed),
                                    atomic_load_explicit(&c.acc_g, memory_order_relaxed),
                                    atomic_load_explicit(&c.acc_b, memory_order_relaxed));
            const auto k = float(cnt);
            const auto n = c.n * (1.0f - saturate(chg));
            const auto n2 = min(n + k, FXQ_CACHE_MAX_N);
            // The new samples' share, at least their count's worth: a full
            // cell keeps FXQ_CACHE_MAX_N, and a fresh one is this frame alone.
            const auto w = max(k / (n + k), k / FXQ_CACHE_MAX_N);
            const auto m = mix(float3(c.mean_r, c.mean_g, c.mean_b), sum / k, n > 0.0f ? w : 1.0f);
            c.mean_r = m.x; c.mean_g = m.y; c.mean_b = m.z;
            c.n = n2;
        }
        if (fxn > 0u) {
            const auto fs = float3(atomic_load_explicit(&c.fx_r, memory_order_relaxed),
                                   atomic_load_explicit(&c.fx_g, memory_order_relaxed),
                                   atomic_load_explicit(&c.fx_b, memory_order_relaxed)) / float(fxn);
            c.cur_r = fs.x; c.cur_g = fs.y; c.cur_b = fs.z;
        }
        atomic_store_explicit(&c.acc_r, 0.0f, memory_order_relaxed);
        atomic_store_explicit(&c.acc_g, 0.0f, memory_order_relaxed);
        atomic_store_explicit(&c.acc_b, 0.0f, memory_order_relaxed);
        atomic_store_explicit(&c.acc_n, 0u, memory_order_relaxed);
        atomic_store_explicit(&c.fx_r, 0.0f, memory_order_relaxed);
        atomic_store_explicit(&c.fx_g, 0.0f, memory_order_relaxed);
        atomic_store_explicit(&c.fx_b, 0.0f, memory_order_relaxed);
        atomic_store_explicit(&c.fx_n, 0u, memory_order_relaxed);
        atomic_store_explicit(&c.chg, 0u, memory_order_relaxed);
    }
}

// The cache at one level for a surface point: bilinear between the four
// nearest cell centres in the surface's plane -- the grid's two axes other
// than the normal's dominant one. Point lookups left the cell grid in the
// picture, and a cell's mean moving as one crawled through the dither in
// blocks. w.x is the weight of the cells found, 0..1; w.y and w.z are the
// census's (see FxqLookup).
FxqLookup fxq_cache_bilinear(float3 hp, float3 n, int level) {
    const auto nbin = fxq_cache_normal_bin(n);
    const auto g = hp / exp2(float(level));
    const auto dom = nbin / 2u;
    const auto ax = select(0u, 1u, dom == 0u);
    const auto bx = select(2u, 1u, dom == 2u);
    const auto u = g[ax] - 0.5;
    const auto v = g[bx] - 0.5;
    const auto cu = floor(u);
    const auto cv = floor(v);
    const auto fu = u - cu;
    const auto fv = v - cv;
    const auto base = int3(floor(g));
    FxqLookup r = {};
    auto found = 0.0;
    auto mature = 0.0;
    auto young = 0.0;
    for (auto k = 0u; k < 4u; k = k + 1u) {
        auto c = base;
        c[ax] = to_i32(cu) + to_i32(k & 1u);
        c[bx] = to_i32(cv) + to_i32(k >> 1u);
        const auto w = select(1.0 - fu, fu, (k & 1u) != 0u) * select(1.0 - fv, fv, (k >> 1u) != 0u);
        if (w <= 0.0) {
            continue;
        }
        const auto ci = fxq_cache_find_key(fxq_cache_key_cell(c, nbin, level), false);
        if (ci == 0xffffffffu || S.fxq_cells[ci].n <= 0.0f) {
            continue;
        }
        const auto cn = S.fxq_cells[ci].n;
        r.raw = r.raw + w * float3(S.fxq_cells[ci].mean_r, S.fxq_cells[ci].mean_g, S.fxq_cells[ci].mean_b);
        r.fx = r.fx + w * float3(S.fxq_cells[ci].cur_r, S.fxq_cells[ci].cur_g, S.fxq_cells[ci].cur_b);
        found = found + w;
        mature = mature + w * min(cn / FXQ_CACHE_MAX_N, 1.0f);
        young = young + select(0.0, w, cn < FXQ_YOUNG_N);
    }
    if (found > 0.0) {
        r.raw = r.raw / found;
        r.fx = r.fx / found;
        mature = mature / found;
        young = young / found;
    }
    r.w = float4(found, mature, young, 0.0);
    return r;
}

// fxq_cache_resolve is what each on-screen sample shows:
//
//     cache * clamp(MetalFX / MetalFX's cell average)
//
// The cache gives the long-term level -- steady, and holding the energy
// MetalFX's outlier rejection drops -- and MetalFX only the detail finer than
// a cell, from this frame, relative to its own average over the same cells. So
// MetalFX's swim, a wobble at cell scale, cancels, and no history of it is kept
// anywhere to smear. Four lookups half a cell apart along the surface blend
// neighbouring cells, so their edges do not show.
void fxq_cache_resolve(uint3 gid) {
    const auto qw = fxq_dims().x;
    const auto qh = fxq_dims().y;
    if (S.fxq_cache <= 0.0f || gid.x >= qw || gid.y >= qh) {
        return;
    }
    const auto p = min(gid.xy * uint2(fxq_k()), uint2(params.width - 1u, params.height - 1u));
    const auto idx = pixel_index(p.x, p.y);
    const auto aux = S.shadow_aux[idx];
    if (aux.depth <= 0.0) {
        return;
    }
    const auto ro = params.cam_pos.xyz;
    const auto hp = ro + pixel_ray_dir(float(p.x), float(p.y), 0.5, 0.5) * aux.depth;
    const auto n = aux.normal;
    const auto anchor = max(S.fx_out.read(gid.xy + S.fx_guard).xyz, float3(0.0f));
    // Both levels either side of this surface's ideal cell size, blended by
    // where it falls between them (see fxq_cache_lod).
    const auto lod = fxq_cache_lod(aux.depth);
    const auto l0 = to_i32(floor(lod));
    const auto t = lod - float(l0);
    const auto a = fxq_cache_bilinear(hp, n, l0);
    const auto b = fxq_cache_bilinear(hp, n, l0 + 1);
    const auto wa = a.w.x * (1.0 - t);
    const auto wb = b.w.x * t;
    const auto found = wa + wb;
    auto out = anchor;
    if (found > 0.0) {
        const auto raw = (a.raw * wa + b.raw * wb) / found;
        const auto fx = (a.fx * wa + b.fx * wb) / found;
        const auto detail = clamp((anchor + FXQ_FLOOR) / (fx + FXQ_FLOOR), float3(0.5f), float3(2.0f));
        out = raw * (1.0f + S.fxq_detail * (detail - 1.0f));
    }
    if (S.fxq_stats != 0u && ((gid.x | gid.y) & 1u) == 0u) {
        // Census, one sample in four: what the shown cache is made of.
        device FxqCell& st = S.fxq_cells[FXQ_CACHE_SIZE];
        const auto cov = saturate(found);
        const auto mat = found > 0.0 ? (a.w.y * wa + b.w.y * wb) / found : 0.0;
        const auto yng = found > 0.0 ? (a.w.z * wa + b.w.z * wb) / found : 0.0;
        atomic_fetch_add_explicit(&st.acc_n, 1u, memory_order_relaxed);
        atomic_fetch_add_explicit(&st.acc_r, float(cov), memory_order_relaxed);
        atomic_fetch_add_explicit(&st.acc_g, float(mat * cov), memory_order_relaxed);
        atomic_fetch_add_explicit(&st.acc_b, float(yng * cov), memory_order_relaxed);
    }
    // What fx_quarter_upsample shows.
    S.shadow_aux[idx].bounce_h = out;
}

// --- svgf_quarter: SVGF fed from a quarter-resolution gather ----------------------
//
// MetalFX's quarter mode is fast mostly because it gathers half the rays:
// two per 2x2 block every frame, against SVGF's two on half the pixels. This
// gives SVGF the same input -- svgf_quarter gathers at each block's top-left
// pixel from its ShadowAux record, svgf_qup upsamples per surface (the test
// fx_quarter_upsample uses) into every pixel's record -- and leaves SVGF's
// temporal and a-trous passes exactly as they were, at full resolution.

// The pixel of its block svgf_quarter samples this frame: the top-left, or at
// Scene.svgf_quarter == 2 the diagonals first, then the other two.
int2 svgf_q_offset() {
    if (S.svgf_quarter != 2u) {
        return int2(0);
    }
    const auto f = bounce_frame() & 3u;
    const auto o = int2(select(0, 1, f == 1u || f == 2u), select(0, 1, f == 1u || f == 3u));
    return o * (fxq_k() - 1);
}

uint svgf_q_index(int2 blk) {
    const auto guard = to_i32(S.fx_guard);
    const auto qw = to_i32(fxq_dims().x) + 2 * guard;
    return uint((blk.y + guard) * qw + blk.x + guard);
}

void svgf_quarter(uint3 gid) {
    const auto sq = int2(fxq_dims());
    if (S.svgf_quarter == 0u || to_i32(gid.x) >= sq.x || to_i32(gid.y) >= sq.y) {
        return;
    }
    const auto blk = int2(gid.xy);
    const auto p = min(blk * fxq_k() + svgf_q_offset(), int2(to_i32(params.width) - 1, to_i32(params.height) - 1));
    const auto aux = S.shadow_aux[pixel_index(uint(p.x), uint(p.y))];
    auto irr = float4(0.0f);
    if (aux.depth > 0.0) {
        const auto ro = params.cam_pos.xyz;
        const auto hp = ro + pixel_ray_dir(float(p.x), float(p.y), 0.5, 0.5) * aux.depth;
        const auto n = float3(aux.normal);
        bounce_pixel = float2(p);
        bounce_gid = uint2(p);
        auto rays = bounce_rays_wanted();
        if ((params.bounce_flags & BOUNCE_FLAG_ADAPT) != 0u && bounce_new_to_view(hp)) {
            // One sample stands for four pixels: four times trace_main's boost.
            rays = min(rays * BOUNCE_ADAPT_BOOST * 4u, BOUNCE_MAX_RAYS);
        }
        // Behind glass trace_main gathered at the true hit already (ray_color's
        // thru_here): this point is only rebuilt along the camera ray.
        const auto g = aux.bounce_len >= 0.0 ? float3(aux.bounce)
                                              : bounce_gather(hp, hp + n * SURFACE_EPSILON, n, float3(aux.bounce_alb),
                                                              float3(1.0f), rays);
        if (fxq_finite(g)) {
            irr = float4(g, 1.0f);
            if (S.svgf_grad != 0u) {
                svgf_grad_keep(hp, n, float3(aux.bounce_alb), g, rays);
            }
        }
    }
    S.svgf_q[svgf_q_index(blk)] = irr;
}

// Every pixel's raw bounce for this frame from the quarter-resolution gather:
// a tent over the nearest block samples on this pixel's own surface, as
// fx_quarter_upsample. A pixel no sample qualifies for -- a sliver narrower
// than a block -- takes the plain tent; with no sample at all it is left
// untraced (bounce_len -1), so bounce_temporal carries its history forward.
void svgf_qup(uint3 gid) {
    if (S.svgf_quarter == 0u || gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    if (me.depth <= 0.0) {
        return;
    }
    const auto k = fxq_k();
    const auto sq = to_i32(fxq_dims().x);
    const auto sh = to_i32(fxq_dims().y);
    const auto c = int2(gid.xy) / k;
    const auto v0 = pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5);
    const auto ndv0 = dot(me.normal, v0);
    auto sum = float3(0.0);
    auto wsum = 0.0f;
    auto any_sum = float3(0.0);
    auto any_w = 0.0f;
    for (auto dy = -1; dy <= 1; dy = dy + 1) {
        for (auto dx = -1; dx <= 1; dx = dx + 1) {
            const auto b = clamp(c + int2(dx, dy), int2(0), int2(sq - 1, sh - 1));
            const auto tp = min(b * k + svgf_q_offset(), int2(to_i32(params.width) - 1, to_i32(params.height) - 1));
            const auto d = abs(float2(tp) - float2(gid.xy));
            const auto wx = k.x == 1 ? select(0.0f, 1.0f, d.x < 0.5f) : max(2.5f - d.x, 0.0f);
            const auto wy = k.y == 1 ? select(0.0f, 1.0f, d.y < 0.5f) : max(2.5f - d.y, 0.0f);
            const auto w = wx * wy;
            if (w <= 0.0f) {
                continue;
            }
            const auto s = S.svgf_q[svgf_q_index(b)];
            if (s.w <= 0.0f) {
                continue;
            }
            any_sum = any_sum + s.xyz * w;
            any_w = any_w + w;
            const auto t = S.shadow_aux[pixel_index(uint(tp.x), uint(tp.y))];
            if (t.depth > 0.0 && shadow_same_surface(me, t, tp.x, tp.y, ndv0)) {
                sum = sum + s.xyz * w;
                wsum = wsum + w;
            }
        }
    }
    auto out = float3(0.0);
    auto len = -1.0;
    if (wsum > 0.0f) {
        out = sum / wsum;
        len = 0.0;
    } else if (any_w > 0.0f) {
        out = any_sum / any_w;
        len = 0.0;
    }
    S.shadow_aux[idx].bounce = out;
    S.shadow_aux[idx].bounce_h = out;
    S.shadow_aux[idx].bounce_len = len;
    S.shadow_aux[idx].bounce_len_h = len;
}

// --- svgf_guard: SVGF's history beyond the screen --------------------------------
//
// What turns or backs into view had no history under SVGF: it started from a
// couple of samples and took the whole window to settle, in a band along the
// frame edge -- where MetalFX's quarter mode, with its margin, was calm. This
// keeps a quarter-resolution history of SVGF's temporal result over the screen
// and Scene.fx_guard texels beyond it (fxq_hist, FxqTexel; two sets by frame
// parity). On screen it is copied from the pass that just ran; in the margin a
// texel traces its own primary ray and one bounce ray a frame, and averages
// them into last frame's history at that point. bounce_temporal falls back to
// it where reprojection leaves the previous screen.

// Last frame's guard history at previous-frame pixel coordinate pr (pr.z its
// distance from that camera, as bounce_reproject gives it), bilinear over the
// taps on this surface. w is the weight found, 0 for none.
BounceHistory svgf_guard_fetch(float3 pr, float3 n) {
    BounceHistory r = {};
    const auto guard = to_i32(S.fx_guard);
    const auto qw = to_i32(fxq_dims().x) + 2 * guard;
    const auto qh = to_i32(fxq_dims().y) + 2 * guard;
    const auto k = float2(fxq_k());
    // Texel t samples full-resolution pixel (t - guard) * k, centred at +0.5.
    const auto u = (pr.xy - 0.5f) / k + float(guard);
    const auto c0 = floor(u);
    const auto fr = u - c0;
    auto col = float3(0.0f);
    auto len = 0.0f;
    auto wsum = 0.0f;
    for (auto i = 0u; i < 4u; i = i + 1u) {
        const auto t = int2(c0) + int2(to_i32(i & 1u), to_i32(i >> 1u));
        if (t.x < 0 || t.y < 0 || t.x >= qw || t.y >= qh) {
            continue;
        }
        const auto w = select(1.0f - fr.x, fr.x, (i & 1u) != 0u) * select(1.0f - fr.y, fr.y, (i >> 1u) != 0u);
        if (w <= 0.0f) {
            continue;
        }
        const auto o = S.fxq_hist[fxq_stab_slot(uint(t.y * qw + t.x), bounce_frame() + 1u)];
        if (o.col.w <= 0.0f || o.geo.w <= 0.0f || dot(o.geo.xyz, n) < FXQ_STAB_MIN_DOT ||
            abs(o.geo.w - pr.z) > FXQ_STAB_DEPTH_REL * pr.z || !fxq_finite(o.col.xyz)) {
            continue;
        }
        col = col + w * o.col.xyz;
        len = len + w * o.col.w;
        wsum = wsum + w;
    }
    if (wsum > 0.5f) {
        r.color = packed_float3(col / wsum);
        r.len = len / wsum;
        r.w = 1.0f;
    }
    return r;
}

void svgf_guard(uint3 gid) {
    const auto guard = to_i32(S.fx_guard);
    const auto sq = int2(fxq_dims());
    const auto qw = sq.x + 2 * guard;
    const auto qh = sq.y + 2 * guard;
    if (S.svgf_guard == 0u || to_i32(gid.x) >= qw || to_i32(gid.y) >= qh) {
        return;
    }
    const auto k = fxq_k();
    const auto blk = int2(gid.xy) - guard;
    const auto p = blk * k;
    const auto me = fxq_stab_slot(gid.y * uint(qw) + gid.x, bounce_frame());
    const auto ro = params.cam_pos.xyz;
    if (blk.x >= 0 && blk.y >= 0 && blk.x < sq.x && blk.y < sq.y) {
        // On screen: SVGF's temporal result for the block's top-left pixel.
        const auto q = min(p, int2(to_i32(params.width) - 1, to_i32(params.height) - 1));
        const auto aux = S.shadow_aux[pixel_index(uint(q.x), uint(q.y))];
        if (aux.depth > 0.0 && aux.bounce_len >= 0.0) {
            // geo.w is the distance from the camera, the depth
            // bounce_reproject reports, not the view depth fxq_stab keeps.
            S.fxq_hist[me].col = float4(float3(aux.bounce), max(float(aux.bounce_len), 1.0f));
            S.fxq_hist[me].geo = float4(float3(aux.normal), aux.depth);
        } else {
            S.fxq_hist[me].col = float4(0.0f);
            S.fxq_hist[me].geo = float4(0.0f);
        }
        return;
    }
    // Beyond the screen: a primary ray of its own, as bounce_quarter's margin.
    const auto dir = pixel_ray_dir(float(p.x), float(p.y), 0.5, 0.5);
    const auto hit = nearest_hit(ro, dir);
    if (hit.idx == 0xffffffffu) {
        S.fxq_hist[me].col = float4(0.0f);
        S.fxq_hist[me].geo = float4(0.0f);
        return;
    }
    const auto hp = ro + dir * hit.t;
    const auto sf = surface_at(hit, ro, dir, hp);
    auto n = float3(sf.n);
    n = select(n, -n, dot(n, dir) > 0.0f);
    bounce_pixel = float2(p);
    bounce_gid = uint2(p);
    const auto irr = bounce_gather(hp, hp + n * SURFACE_EPSILON, n, float3(sf.alb), float3(1.0f), 1u);
    auto hist = irr;
    auto len = 0.0f;
    const auto pr = bounce_reproject(hp);
    if ((params.bounce_temporal & BOUNCE_TEMPORAL_RESET) == 0u && pr.z > 0.0) {
        const auto h = svgf_guard_fetch(pr, n);
        if (h.w > 0.0) {
            hist = float3(h.color);
            auto cap = max(params.bounce_filt.y, 1.0);
            if ((params.bounce_flags & BOUNCE_FLAG_VEL_HISTORY) != 0u) {
                cap = max(cap / (1.0 + BOUNCE_MOTION_K * params.bounce_motion), 1.0);
            }
            len = min(h.len, cap);
        }
    }
    if (!fxq_finite(irr)) {
        len = max(len, 1.0f);
    } else {
        hist = mix(hist, irr, 1.0f / (len + 1.0f));
    }
    S.fxq_hist[me].col = float4(hist, len + 1.0f);
    S.fxq_hist[me].geo = float4(n, hit.t);
}

// --- fxq_stab: a longer memory after MetalFX ------------------------------------
//
// MetalFX's own history is short and cannot be lengthened. Where a sample's
// irradiance is very uncertain -- a sunlit column whose bounce rays land on
// sunlit floor or in its shadow -- what it shows wanders by a few texels at a
// time (the swim), and walking, it jumps a little every frame (the flicker).
// This keeps a running mean of MetalFX's answer per quarter-resolution texel:
// long (Scene.fxq_stab frames) standing still, short (fxq_stab_move) while the
// texel moves, reprojected bilinearly through last frame's texels that were
// the same surface. A measured change of the light itself (fxq_grad) cuts it,
// and in motion it is clamped to MetalFX's 3x3 neighbourhood, so what the
// reprojection gets wrong cannot ghost.

uint fxq_stab_texels() {
    const auto guard = S.fx_guard;
    return (fxq_dims().x + 2u * guard) * (fxq_dims().y + 2u * guard);
}

// Texel i's record in the set for frame f.
uint fxq_stab_slot(uint i, uint f) {
    return (f & 1u) * fxq_stab_texels() + i;
}

void fxq_stab(uint3 gid) {
    const auto guard = S.fx_guard;
    const auto qw = fxq_dims().x + 2u * guard;
    const auto qh = fxq_dims().y + 2u * guard;
    if (S.fxq_stab <= 0.0f || gid.x >= qw || gid.y >= qh) {
        return;
    }
    const auto f = bounce_frame();
    const auto me = fxq_stab_slot(gid.y * qw + gid.x, f);
    auto col = max(S.fx_out.read(gid.xy).xyz, float3(0.0f));
    if (!fxq_finite(col)) {
        col = float3(0.0f);
    }
    const auto geo = S.fxq_hist[me].geo;
    const auto pq = S.fxq_hist[me].prev;
    auto hist = float3(0.0f);
    auto len = 0.0f;
    auto moved = 0.0f;
    if (geo.w > 0.0f && pq.w > 0.0f) {
        const auto own = 0.5f / float2(fxq_k());
        moved = length(pq.xy - (float2(gid.xy) + own));
        const auto u = pq.xy - own;
        const auto c0 = floor(u);
        const auto fr = u - c0;
        auto wsum = 0.0f;
        for (auto k = 0u; k < 4u; k = k + 1u) {
            const auto t = int2(c0) + int2(to_i32(k & 1u), to_i32(k >> 1u));
            if (t.x < 0 || t.y < 0 || t.x >= to_i32(qw) || t.y >= to_i32(qh)) {
                continue;
            }
            const auto w = select(1.0f - fr.x, fr.x, (k & 1u) != 0u) * select(1.0f - fr.y, fr.y, (k >> 1u) != 0u);
            if (w <= 0.0f) {
                continue;
            }
            const auto o = S.fxq_hist[fxq_stab_slot(uint(t.y) * qw + uint(t.x), f + 1u)];
            if (o.col.w <= 0.0f || o.geo.w <= 0.0f || dot(o.geo.xyz, geo.xyz) < FXQ_STAB_MIN_DOT ||
                abs(o.geo.w - pq.z) > FXQ_STAB_DEPTH_REL * pq.z || !fxq_finite(o.col.xyz)) {
                continue;
            }
            hist = hist + w * o.col.xyz;
            len = len + w * o.col.w;
            wsum = wsum + w;
        }
        // Mostly other surfaces behind it: start again rather than trust a
        // corner of history.
        if (wsum > 0.5f) {
            hist = hist / wsum;
            len = len / wsum;
        } else {
            len = 0.0f;
        }
    }
    const auto mv = saturate(moved / FXQ_STAB_MOVE_PX);
    if (len > 0.0f) {
        const auto blk = int2(gid.xy) - to_i32(guard);
        const auto sq = to_i32(fxq_dims().x);
        const auto sh = to_i32(fxq_dims().y);
        if (blk.x >= 0 && blk.y >= 0 && blk.x < sq && blk.y < sh) {
            len = len * (1.0f - fxq_grad_change(uint2(blk) / FXQ_GRAD_TILE));
        }
        // Held to the range of MetalFX's answer around it: a change in the
        // light moves the whole neighbourhood and drags history along within
        // a frame, where the gradient's one-frame measurement only cut it
        // once. Standing still over (2r+1)^2 texels (Scene.fxq_stab_clamp;
        // wide enough that the swim, a blob of two or three texels, stays
        // inside it), in motion over 3x3 and fully.
        auto r = select(to_i32(S.fxq_stab_clamp), 1, mv > 0.0f && S.fxq_stab_clamp == 0u);
        auto amt = select(1.0f, mv, S.fxq_stab_clamp == 0u);
        if (S.fxq_stab_mclamp == 0u) {
            // No clamp while moving (the default; RT_FXQ_STAB_MCLAMP=1 puts
            // it back): MetalFX's 2-ray neighbourhood is a different range
            // every frame, and history clamped to it jumped with it -- the
            // forward-walking flicker. Standing still, Scene.fxq_stab_clamp
            // still applies.
            amt = amt * (1.0f - mv);
        }
        if (r > 0 && amt > 0.0f) {
            auto mn = col;
            auto mx = col;
            for (auto dy = -r; dy <= r; dy = dy + 1) {
                for (auto dx = -r; dx <= r; dx = dx + 1) {
                    const auto t = clamp(int2(gid.xy) + int2(dx, dy), int2(0), int2(to_i32(qw) - 1, to_i32(qh) - 1));
                    const auto v = max(S.fx_out.read(uint2(t)).xyz, float3(0.0f));
                    mn = min(mn, v);
                    mx = max(mx, v);
                }
            }
            hist = mix(hist, clamp(hist, mn, mx), amt);
        }
    }
    const auto nmax = max(mix(S.fxq_stab, S.fxq_stab_move, mv), 1.0f);
    len = min(len + 1.0f, nmax);
    S.fxq_hist[me].col = float4(mix(hist, col, 1.0f / len), len);
}

// fi_gbuffer feeds MetalFX frame interpolation: depth and motion for every
// pixel of the finished frame. Nothing else in the chain has them for all
// pixels -- ShadowAux records only diffuse hits, and the MetalFX G-buffer only
// exists in the modes that run trace_main's FX variant -- so it traces the
// primary ray once more, through the pixel centre, for its nearest hit. Glass
// and mirrors therefore move with their surface, not with what they show; the
// interpolator has no second layer to put that in anyway.
//
// Motion is current to previous in pixels, through fx_reproject: the host
// hands over the previous camera every frame whatever the MetalFX mode.
void fi_gbuffer(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto ro = params.cam_pos.xyz;
    const auto dir = pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5);
    const auto hit = nearest_hit(ro, dir);
    const auto has = hit.idx != 0xffffffffu;
    // Sky: far depth and the rotation-only motion of a distant point.
    const auto hp = ro + dir * select(1.0e5f, hit.t, has);
    const auto z = max(dot(hp - ro, params.fwd.xyz), FX_NEAR);
    const auto a = -FX_NEAR / (FX_FAR - FX_NEAR);
    const auto b = FX_NEAR * FX_FAR / (FX_FAR - FX_NEAR);
    S.fi_depth.write(float4(select(0.0f, clamp(a + b / z, 0.0f, 1.0f), has)), gid.xy);
    const auto prev = fx_reproject(hp);
    auto mv = float2(0.0f);
    if (prev.z > 0.0f) {
        mv = prev.xy - (float2(gid.xy) + 0.5f);
    }
    S.fi_motion.write(float4(mv, 0.0f, 0.0f), gid.xy);
}

// fx_color hands MetalFX the finished linear frame: everything trace_main and
// the filter passes after it (penumbra, reflection blur) have put in
// hdr_pixels. Runs after the last of them.
void fx_color_pass(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto c = S.hdr_pixels[pixel_index(gid.x, gid.y)].xyz;
    S.fx_color.write(float4(c, 1.0f), gid.xy);
}

// fx_present is the frame's own tonemap, dither and colour quantisation, moved
// after MetalFX so the retro look is applied to the reconstructed image rather
// than reconstructed from.
void fx_present_pass(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    // fx_on == 2 is a diagnostic bypass (RT_FX_BYPASS=1): the jittered,
    // unfiltered frame with nothing held out. Averaged over many frames it is
    // a supersampled ground truth that favours no reconstruction method.
    auto c = S.fx_out.read(gid.xy).xyz;
    if (S.fx_on == 2u) {
        c = S.hdr_pixels[pixel_index(gid.x, gid.y)].xyz;
    }
    write_pixel(gid.xy, max(c, float3(0.0f)));
}

