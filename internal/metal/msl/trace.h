// trace.h -- trace functions.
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
    tex_px = pixel_world_size(hp);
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
        auto p = S.prims[hit.idx];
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
        auto flat_n = n;
        auto lrd = rd;
        if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
            lrd = xf_to_local_dir(p, rd);
        }
        auto lhp = tpl_hp;
        if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
            lhp = xf_to_local_point(p, tpl_hp);
        }
        if (FEAT_BROKEN && p.info.x == PRIM_BOX && p.geo_b.w > 0.0f) {
            broken_material(p, lhp);
        }
        const auto cone_cap = p.info.x == PRIM_CONE && p.geo_b.y > 0.5 && abs(lhp.y - p.geo_a.w) < 0.02;
        const auto to_cam = eye_pos() - hp;
        if (cone_cap) {
            n = cone_cap_normal_world(p, ro, hp);
            surf_geo_n = n;
            tex_n = normal_at(p, lhp, lrd);
            const auto grazing = surface_grazing_weight(n, to_cam);
            flat_n = tex_n;
            tex_n = prim_texture_bump_normal(p, lhp, tex_n, grazing);
            tex_p = lhp;
        } else if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
            tex_n = normal_at(p, lhp, lrd);
            auto world_geo_n = xf_to_world_normal(p, tex_n);
            if (hit.inst_idx != HIT_NO_INSTANCE) {
                world_geo_n = inst_world_normal(hit.inst_idx, world_geo_n);
            }
            surf_geo_n = world_geo_n;
            const auto grazing = surface_grazing_weight(world_geo_n, to_cam);
            flat_n = tex_n;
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
            surf_geo_n = world_geo_n;
            const auto grazing = surface_grazing_weight(world_geo_n, to_cam);
            flat_n = tex_n;
            tex_n = prim_texture_bump_normal(p, lhp, tex_n, grazing);
            n = tex_n;
            if (hit.inst_idx != HIT_NO_INSTANCE) {
                n = inst_world_normal(hit.inst_idx, n);
            }
        }
        if (dot(n, rd) > 0.0) {
            if (p.info.z == TEX_WOOD && dot(surf_geo_n, rd) < 0.0) {
                // The grain tilted n past the viewer, on a surface that faces
                // them. Flipping would light it from below: black specks.
                n = normalize(n - rd * (dot(n, rd) + 0.01));
            } else {
                n = -n;
                tex_n = -tex_n;
            }
        }
        if (p.info.z == TEX_BRICK) {
            tex_n = flat_n; // the courses follow the shape, not its relief
        }
        if (p.info.x == PRIM_BOX) {
            alb = texture_eval_box(hit.idx, tex_p, tex_n, p.geo_a.xyz, p.geo_b.xyz, p.info.z, plane_albedo(p, hp));
        } else {
            alb = texture_eval_surface(p, tex_p, tex_n, plane_albedo(p, hp));
        }
    } else if (hit.kind == 1u) {
        mat = MAT_DIFFUSE;
        n = terrain_normal(hit.idx, hp);
        surf_geo_n = n;
        n = terrain_zone_shade_normal(hit.idx, hp, n);
        alb = terrain_albedo(hit.idx, hp, n);
        n = terrain_paving_normal(hit.idx, hp, surf_geo_n, n);
        const auto zs = terrain_zone_surface(hit.idx, hp.xz);
        surf.x = zs.rough;
        surf.z = zs.reflect;
        blur.x = zs.reflect_blur;
        spec_strength = zs.specular;
        shininess = zs.shininess;
        if (shininess <= 0.0) {
            shininess = 32.0;
        }
    } else if (FEAT_CLAY && hit.kind == HIT_KIND_CLAY) {
        // Diffuse per part, with each material's own reflection and
        // highlight (M4; the eyes are glossy). The plasticine material is M6.
        mat = MAT_DIFFUSE;
        n = clay_normal(hp);
        surf_geo_n = n;
        const auto cm = clay_material(clay_to_head_point(hp));
        alb = S.clay.palette[cm].xyz;
        const auto ms = S.clay.surface[cm];
        surf.x = ms.w;
        surf.z = ms.x;
        spec_strength = ms.y;
        shininess = ms.z;
        if (shininess <= 0.0) {
            shininess = 32.0;
        }
    } else {
        const auto wp = S.waters[hit.idx];
        mat = wp.info.x;
        surf = wp.surf;
        n = water_normal(hit.idx, hp);
        surf_geo_n = float3(0.0, 1.0, 0.0);
        alb = texture_eval(wp.info.y, hp, n, wp.albedo.xyz);
    }

    if (hit.kind != 0u && dot(n, rd) > 0.0) {
        n = -n;
    }

    if (dot(surf_geo_n, rd) > 0.0) {
        surf_geo_n = -surf_geo_n;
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

// The animation clock: campfire sub-lights, sky clouds, water, flames. Read
// through here so fxq_grad can replay a sample at the time it was traced.
float scene_time() {
    return time_replay_on ? time_replay : params.time;
}

uint bounce_frame() {
    if (bounce_frame_replay != 0xffffffffu) {
        return bounce_frame_replay;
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
    // Quarter-resolution MetalFX bounce (fx_on): the gather moves out of
    // trace_main into bounce_quarter, one thread per 2x2 block. Gathering one
    // pixel in four here instead would leave every SIMD group waiting on its
    // gathering lanes -- per-pixel half rate saved 13% where per-tile saved 37%
    // for the same rays (docs/diffuse-bounce.md).
    if (S.fx_on != 0u) {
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
    // frames: the bounce's own temporal filter, or MetalFX (which keeps that
    // flag on).
    if ((params.bounce_temporal & BOUNCE_TEMPORAL_ON) != 0u) {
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

// Ray i of a gather's `rays` about n. The seed is bounce_seed's for the hit;
// ray i's own is seed + i * 0x9e3779b9u (bounce_ray takes that).
float3 bounce_ray_dir(float3 n, uint seed, uint i, uint rays) {
    const auto s = seed + i * 0x9e3779b9u;
    auto u = float2(bounce_u01(s), bounce_u01(s ^ 0x85ebca6bu));
    if ((params.bounce_flags & BOUNCE_FLAG_BLUE) != 0u) {
        u = bounce_sample_2d(i, rays);
    }
    return bounce_dir(n, u.x, u.y);
}

// One bounce ray from ep along rd: what it brings back, unweighted, and where
// it hit. sub_tw is the throughput share the shadow gate sees; s the ray's own
// seed.
BounceHit bounce_ray_hit(float3 ep, float3 rd, float3 sub_tw, uint s) {
    prof_inc(PROF_BOUNCE_RAYS, 1u);
    if (FEAT_PORTAL) {
        // The sky and ambient this ray's hit sees are its own cell's.
        env_cell = cell_of(ep);
    }
    ray_mask = (S.trail_ab & 2u) != 0u ? RT_MASK_STATIC : 0xffu;
    // Only where bounce_resolve can put the shadow back: quarter mode.
    if (S.dyn_fade != nullptr && S.fx_on != 0u && ray_skip_u < 0.0f) {
        ray_skip_u = grain_u01(s ^ 0x5bd1e995u);
    }
    const auto hit = nearest_hit_max(ep, rd, fog_ray_limit());
    ray_mask = 0xffu;
    ray_skip_u = -1.0f;
    if (hit.idx == 0xffffffffu) {
        // The sky is indirect light like any other. Note this is the same
        // sky() the primary miss uses, so a bounce off a floor picks up
        // the real gradient rather than the ambient constant's average.
        // Fog attenuates it over the medium's whole extent (fog_atten caps
        // the distance at the visibility distance).
        return BounceHit{sky(rd) * fog_atten(fog_ray_limit()), -1.0f, float3(0.0f)};
    }
    const auto bhp = ep + rd * hit.t;
    const auto sf = surface_at(hit, ep, rd, bhp);
    if (sf.mat == MAT_EMIT) {
        return BounceHit{sf.alb * fog_atten(hit.t), hit.t, float3(sf.n)};
    }
    // record = false: the primary hit's shadow record was snapshotted
    // before this ran, and shade_diffuse resets those accumulators on
    // entry, so a bounce can never be mistaken for the pixel's own shadow.
    //
    // spec/shine 0: a bounce stands in for a broad patch of wall, and a
    // point light standing in for something broad draws a small bright dot
    // where the thing it represents would spread a wide dim sheen. Same
    // reason [[light]] carries `specular = false`. It is also what makes the
    // radiance leaving the hit the same toward every receiver, which ReSTIR GI
    // relies on.
    // The roulette seed is this ray's own, decorrelated from the direction
    // draw and forced nonzero (zero means "trace every shadow ray"). It
    // already carries the frame counter through bounce_seed, so successive
    // frames roulette differently and the temporal mean converges.
    //
    // Albedo above 1 is how a lamp shade is made to glow (lamp_albedo [8,8,7]
    // on art-deco-sphere-lamp): fine for the eye, but its light is already
    // its [[light]]'s, and reflected 8x into the bounce it makes the shade a
    // tiny, extreme source that one ray in thousands finds -- isolated
    // spikes the denoiser cannot spread, speckling thin geometry metres
    // away. A bounce sees it as a white surface (Scene.bounce_alb_cap).
    const auto balb = select(sf.alb, min(sf.alb, float3(1.0f)), S.bounce_alb_cap != 0u);
    const auto lo = shade_diffuse(bhp, balb, sf.n, bhp + sf.n * SURFACE_EPSILON, sub_tw, rd, 0.0, 0.0, false,
                                  (s ^ 0xb5297a4du) | 1u);
    return BounceHit{lo * fog_atten(hit.t), hit.t, float3(sf.n)};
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
    for (auto i = 0u; i < rays; i = i + 1u) {
        sum = sum + bounce_ray_hit(ep, bounce_ray_dir(n, seed, i, rays), sub_tw, seed + i * 0x9e3779b9u).lo;
    }
    // Irradiance, with the primary albedo deliberately *not* applied: see
    // bounce_alb in types.h. bounce_resolve multiplies it back in after the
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
    // The distance the primary ray travelled through portals (portal
    // continuation below) before its last stretch. Which portals is in the
    // segment's tag; portal_near undoes them at the one site that needs this
    // side's view. Carrying the composed transform instead kept twelve floats
    // live across the whole loop.
    // The records the screen-space filters keep -- the primary hit, the
    // pixel's own surface -- see a hit through a portal from this side, as
    // through a window.
    auto pri_hop_t = 0.0f;
    // Scene.fog_way: how far the camera ray has come, panes of glass passed.
    auto way_t = 0.0f;
    auto way_hop = float2(0.0f);
    auto way_path = 0u;
    auto shimmered = false;
    array<RaySeg, MAX_SEGS> stack = {};
    stack[0] = RaySeg{origin, dir0, float3(1.0, 1.0, 1.0), 0u,
                      RAYSEG_AIR | select(0u, RAYSEG_THRU, (params.bounce_flags & BOUNCE_FLAG_GLASS) != 0u)};
    auto sp = 1u;
    auto primary = Hit{0.0, 0xffffffffu, 0u, HIT_NO_INSTANCE};
    auto got_primary = false;
    auto pri_path = 0u;
    auto sec_seen = false;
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
        if (FEAT_PROFILE && (params.profile_enabled & PROF_COUNTERS) != 0u) {
            max_sp = max(max_sp, sp);
        }
        if (sp == 0u) {
            eye_path = 0u;
            break;
        }
        sp = sp - 1u;
        const auto seg = stack[sp];
        const auto ro = seg.ro;
        auto tw = seg.w;
        const auto depth = seg.depth;
        const auto seg_tag = seg.tag & RAYSEG_TAG_MASK;
        const auto seg_hops = (seg.tag >> RAYSEG_HOP_SHIFT) & 0xffu;
        // The portals between the camera and here, and as the tag bits every
        // child inherits.
        const auto path = FEAT_PORTAL ? seg.tag >> RAYSEG_PATH_SHIFT : 0u;
        const auto path_tag = path << RAYSEG_PATH_SHIFT;
        const auto rmask = select(0.0, 1.0, (seg_tag & RAYSEG_REFL) != 0u);
        const auto tmask = select(0.0, 1.0, (seg_tag & RAYSEG_REFR) != 0u);
        const auto inherit = seg_tag & RAYSEG_LOBE;
        auto rd = seg.rd;
        Hit hit = {};
        if (depth == 0u) {
            ray_mask = (S.trail_ab & 1u) != 0u ? RT_MASK_STATIC : 0xffu;
        }
        // The loop's only traversal: a bent ray and a portal's far side come
        // back round to it as segments of their own.
        const auto pre_ok = depth == 0u && primary_pre_ok;
        primary_pre_ok = false;
        hit = pre_ok ? primary_pre : nearest_hit(ro, rd);
        ray_mask = 0xffu;
        const auto hazed = S.fog_on != 0u && (seg_tag & RAYSEG_AIR) != 0u;
        const auto tw_fire = tw;
        if (hazed && depth > 0u) {
            // The haze behind a pane dims what is seen through it, and not the pane's
            // reflection: fog_march leaves that part of the dimming to this.
            // A flame is nearer than what is behind it, and dimmed by less.
            tw = tw * fog_clear(ro, rd, hit.t);
        }
        if (FEAT_CAMPFIRE && depth == 0u && !shimmered && params.campfire_count != 0u) {
            const auto rd_new = heat_shimmer_dir(ro, rd, scene_time(), hit.t, hit.idx != 0xffffffffu);
            if (dot(rd_new, rd) < 0.99999) {
                // Bent: traced again by this same call, as a portal's
                // continuation is.
                tap_volatile = true;
                shimmered = true;
                stack[sp] = RaySeg{ro, rd_new, tw, depth, seg.tag};
                sp = sp + 1u;
                continue;
            }
        }
        if ((seg_tag & RAYSEG_AIR) != 0u) {
            way_t = way_t + (hit.idx == 0xffffffffu ? T_MISS : hit.t);
        }
        // A live portal (plans/portals.md): the ray goes on from the linked
        // opening, moved by the link's transform -- pushed as this same
        // segment, one portal further, so the loop's own trace above follows
        // it and no second traversal is compiled in. Past PORTAL_DEPTH the
        // opening is shaded as what it is, an emissive fallback colour.
        const auto pslot = FEAT_PORTAL ? portal_slot(hit) : -1;
        if (FEAT_PORTAL && pslot >= 0 && seg_hops < PORTAL_DEPTH) {
            constant auto& L = S.portals[pslot];
            const auto p = ro + rd * hit.t;
            // The link is rigid, so the direction stays unit length.
            const auto rd_far = float3(dot(L.r0.xyz, rd), dot(L.r1.xyz, rd), dot(L.r2.xyz, rd));
            const auto ro_far = float3(dot(L.r0.xyz, p) + L.r0.w, dot(L.r1.xyz, p) + L.r1.w,
                                       dot(L.r2.xyz, p) + L.r2.w) + rd_far * PORTAL_STEP;
            if (depth == 0u) {
                pri_hop_t = pri_hop_t + hit.t + PORTAL_STEP;
                if (fire_shown()) {
                    fire_clear = fire_clear * fog_clear(ro, rd, hit.t);
                }
                const auto cd = path != 0u ? eye_dir : lobe_dir0;
                eye_dir = float3(dot(L.r0.xyz, cd), dot(L.r1.xyz, cd), dot(L.r2.xyz, cd));
                shimmered = false; // the far side's air bends it anew
            }
            const auto path_far = ((path << 4u) | (uint(pslot) + 1u)) & 0xffffu;
            if ((seg_tag & RAYSEG_AIR) != 0u) {
                way_t = way_t + PORTAL_STEP;
                if (seg_hops < 2u) {
                    way_hop[seg_hops] = way_t;
                    way_path = path_far;
                }
            }
            stack[sp] = RaySeg{ro_far, rd_far, tw, depth,
                               seg_tag | ((seg_hops + 1u) << RAYSEG_HOP_SHIFT) | (path_far << RAYSEG_PATH_SHIFT)};
            sp = sp + 1u;
            continue;
        }
        if (FEAT_PORTAL) {
            env_cell = cell_of(ro);
            eye_path = path;
            if (path != 0u) {
                eye = portal_far(path, params.cam_pos.xyz);
            }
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
            primary.t = hit.t + pri_hop_t;
            pri_path = path;
            got_primary = true;
        }
        if (seg_tag != RAYSEG_GHOST) {
            auto c_flame = tw_fire * accumulate_flame(ro, rd, hit.t, scene_time(), hazed);
            tap_volatile = tap_volatile || any(c_flame != float3(0.0));
            if (depth == 0u && fire_shown()) {
                // In front of the haze behind it, which write_pixel lays over
                // the whole pixel: against the sky it hid the flame.
                fire_own = fire_own + c_flame * fire_clear;
                c_flame = float3(0.0);
            }
            accum = accum + c_flame;
            refl_acc = refl_acc + c_flame * rmask;
            refr_acc = refr_acc + c_flame * tmask;
        }
        if (hit.idx == 0xffffffffu) {
            prof_inc(PROF_SKY, 1u);
            if (depth == 0u) {
                prof_inc(PROF_PRI_SKY, 1u);
            }
            const auto c_sky = tw * sky(rd);
            accum = accum + c_sky;
            refl_acc = refl_acc + c_sky * rmask;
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

        if (mat == MAT_EMIT) {
            const auto c_emit = tw * alb;
            accum = accum + c_emit;
            refl_acc = refl_acc + c_emit * rmask;
            refr_acc = refr_acc + c_emit * tmask;
            continue;
        }

        const auto ep = hp + n * surf_eps;
        if (seg_tag == RAYSEG_GHOST) {
            const auto c_ghost = tw * shade_ghost(hp, alb, n, ep);
            accum = accum + c_ghost;
            refl_acc = refl_acc + c_ghost * rmask;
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
        // SEG_MIN_CONTRIB are dropped: see the constant in types.h.
        const auto twm = tw_peak(tw);
        const auto twm_alb = twm * tw_peak(alb);

        if ((mat == MAT_MIRROR || mat == MAT_METAL) && reflective) {
            prof_inc(PROF_MIRROR_BOUNCES, 1u);
            if (twm_alb * 0.96 > SEG_MIN_CONTRIB && sp < MAX_SEGS) {
                stack[sp] = RaySeg{ep, jitter_dir(reflect(rd, n), lobe_seed(ro, hp, n, depth), rough), tw * alb * 0.96, depth + 1u, inherit | path_tag};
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

            // The transmitted lobe's entry: the jittered hit, or under MetalFX
            // AA where the pixel centre's ray meets the pane (refr_from_centre).
            // Entered along the jittered ray, a frosted pane's blurred view
            // through it was resampled at a new place every phase.
            const auto t_centre = blur.y > 0.0 && refr_from_centre(depth, blur.y);
            auto t_hp = hp;
            auto t_rd = rd;
            if (t_centre) {
                t_hp = lobe_seed(ro, hp, n, depth);
                t_rd = lobe_dir();
            }
            const auto t_cosi = max(0.0, -dot(t_rd, n));
            const auto t_k = 1.0 - eta * eta * (1.0 - t_cosi * t_cosi);

            if (thin) {
                // Single-sheet glass: enter + exit refraction in one hop (ior
                // controls bend strength). Skips a separate back-face trace hit
                // and its Fresnel lobes, so it stays cheaper than thick glass.
                if (!tir && t_k >= 0.0 && w_refl < 0.98 && w_trans > SEG_MIN_CONTRIB && sp < MAX_SEGS) {
                    const auto cost = sqrt(t_k);
                    const auto rd_in = normalize(t_rd * eta + n * (eta * t_cosi - cost));
                    const auto enter_hp = t_hp - n * surf_eps;
                    const auto t_span = thin_glass_exit_t(S.prims[hit.idx], enter_hp, rd_in, 0.0);
                    const auto exit_hp = enter_hp + rd_in * t_span;
                    const auto exit_n = -n;
                    const auto eta_out = ior;
                    const auto cosi_out = max(0.0, dot(rd_in, exit_n));
                    const auto k_out = 1.0 - eta_out * eta_out * (1.0 - cosi_out * cosi_out);
                    if (k_out >= 0.0) {
                        const auto cost_out = sqrt(k_out);
                        auto rd_out = jitter_dir(normalize(rd_in * eta_out - exit_n * (eta_out * cosi_out - cost_out)), exit_hp, rough * 0.35);
                        auto ttag = inherit;
                        auto t_skip = false;
                        if (depth == 0u && blur.y > 0.0 && refr_chan_on()) {
                            refr_blur = blur.y;
                            lobe_n = n;
                            lobe_d = lobe_record_depth(ro, rd, hp, n, hit.t, depth, blur.y, t_centre);
                            if (lobe_skip(gloss_mode, blur.y)) {
                                refr_t = -2.0;
                                t_skip = true;
                            } else {
                                ttag = RAYSEG_REFR;
                            }
                        }
                        if (!t_skip) {
                            if ((seg_tag & RAYSEG_THRU) != 0u && (ttag & RAYSEG_LOBE) == 0u) {
                                ttag = ttag | RAYSEG_THRU;
                            }
                            stack[sp] = RaySeg{exit_hp + exit_n * surf_eps, rd_out, tw * alb * (1.0 - reflectance), depth + 1u, ttag | (seg_tag & RAYSEG_AIR) | path_tag};
                            sp = sp + 1u;
                        }
                    }
                }
            } else {
                // Thick glass: refract at this interface; the back face is a
                // separate hit with its own Fresnel/refraction lobes.
                if (!tir && t_k >= 0.0 && w_refl < 0.98 && w_trans > SEG_MIN_CONTRIB && sp < MAX_SEGS) {
                    const auto cost = sqrt(t_k);
                    auto rr = jitter_dir(normalize(t_rd * eta + n * (eta * t_cosi - cost)), lobe_seed(ro, hp, n, depth), rough * 0.35);
                    auto ttag = inherit;
                    auto t_skip = false;
                    if (depth == 0u && blur.y > 0.0 && refr_chan_on()) {
                        refr_blur = blur.y;
                        lobe_n = n;
                        lobe_d = lobe_record_depth(ro, rd, hp, n, hit.t, depth, blur.y, t_centre);
                        if (lobe_skip(gloss_mode, blur.y)) {
                            refr_t = -2.0;
                            t_skip = true;
                        } else {
                            ttag = RAYSEG_REFR;
                        }
                    }
                    if (!t_skip) {
                        if ((seg_tag & RAYSEG_THRU) != 0u && (ttag & RAYSEG_LOBE) == 0u) {
                            ttag = ttag | RAYSEG_THRU;
                        }
                        stack[sp] = RaySeg{t_hp - n * surf_eps, rr, tw * alb * (1.0 - reflectance), depth + 1u, ttag | (seg_tag & RAYSEG_AIR) | path_tag};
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
                auto lo = ep;
                auto ld = rd;
                float3 lnrm = n;
                lobe_ray(hit, ro, rd, hp, n, ep, depth, blur.x, float3(0.0), lo, ld, lnrm);
                auto rd_refl = jitter_dir(reflect(ld, lnrm), lobe_seed(ro, hp, n, depth), rough);
                auto rtag = inherit;
                auto r_skip = false;
                if (depth == 0u && blur.x > 0.0 && refl_chan_on()) {
                    refl_blur = blur.x;
                    lobe_n = lnrm;
                    lobe_d = lobe_record_depth(ro, rd, hp, n, hit.t, depth, blur.x, lobe_from_centre(depth, blur.x));
                    if (lobe_skip(gloss_mode, blur.x)) {
                        refl_t = -2.0;
                        r_skip = true;
                    } else {
                        rtag = RAYSEG_REFL;
                    }
                }
                if (!r_skip) {
                    stack[sp] = RaySeg{lo, rd_refl, tw * w_refl, depth + 1u, rtag | path_tag};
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
                        stack[sp] = RaySeg{ep, ghost_rd, tw * ghost_w, max_depth, RAYSEG_GHOST | path_tag};
                        sp = sp + 1u;
                    }
                }
            }
            if (spec_strength > 0.0) {
                gate_under = depth > 0u ? accum : float3(-1.0);
                q_w = tw;
                q_chan = select(0u, SQ_REFL, rmask > 0.0) | select(0u, SQ_REFR, tmask > 0.0);
                const auto c_spec = tw * shade_specular(hp, n, ep, tw, rd, spec_strength, shininess);
                gate_under = float3(-1.0);
                accum = accum + c_spec;
                refl_acc = refl_acc + c_spec * rmask;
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
        sec_first = !own && !sec_seen && bounce_allowed;
        if (sec_first) {
            // Only one bounce away is the path's length known: the two rays'.
            sv_image = depth == 1u && path == 0u
                ? origin + dir0 * (primary.t + hit.t)
                : float3(0.0);
        }
        sec_seen = sec_seen || !own;
        gate_under = own ? float3(-1.0) : accum;
        const auto refl = surf.z;
        // A glossy lobe on a *primary* hit is the sheen the scene author asked
        // for, however faint, so it only has to clear the generic
        // SEG_MIN_CONTRIB floor. Only reflections seen inside another
        // reflection are pruned by GLOSSY_MIN_CONTRIB.
        auto glossy_min = GLOSSY_MIN_CONTRIB;
        if (depth == 0u) {
            glossy_min = SEG_MIN_CONTRIB;
        }
        const auto glossy = refl > 0.0 && reflective && twm * refl > glossy_min && (mat == MAT_DIFFUSE || mat == MAT_CHECKER) && sp < MAX_SEGS;
        // What this hit's light weighs in the pixel, for the shadow rays put off.
        q_w = tw * select(1.0, 1.0 - refl, glossy);
        q_chan = select(0u, SQ_REFL, rmask > 0.0) | select(0u, SQ_REFR, tmask > 0.0);
        auto lit = shade_diffuse(hp, alb, n, ep, tw, rd, spec_strength, shininess, own, 0u);
        gate_under = float3(-1.0);
        sec_first = false;
        if (own) {
            // Snapshot before any deeper segment shades and resets these.
            // Weighted by tw so a shadow seen through glass is softened by the
            // same amount its light was attenuated.
            // Behind a flat pane the ray is parallel to the camera ray but
            // shifted, so the depth is where the camera ray meets this
            // surface's plane: the rebuilt point stays on the surface.
            auto rec_t = hit.t + select(0.0f, pri_hop_t, depth == 0u);
            // Seen through a portal, the record holds the point and normal as
            // they appear from this side (identity without one).
            auto n_rec = float3(n);
            auto hp_rec = hp;
            if (FEAT_PORTAL && path != 0u) {
                portal_near(path, hp_rec, n_rec);
            }
            if (depth > 0u) {
                const auto ndd = dot(n_rec, dir0);
                rec_t = abs(ndd) > 0.05 ? dot(n_rec, hp_rec - origin) / ndd : distance(origin, hp_rec);
            }
            sh_out = shadow_aux_snapshot(tw, n_rec, rec_t);
            if (q_on && sh_record && q_head != 0xffffffffu) {
                S.sq_own[pixel_index(bounce_gid.x, bounce_gid.y)] = ShadowRayOwn{
                    float4(q_w, pixel_world_size(hp)),
                    float4(sh_full, sh_pen_sum), float4(sh_deficit, sh_pen_w),
                    float4(sh_full_m, sh_pen_sum_m), float4(sh_deficit_m, sh_pen_w_m)};
            }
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
                // Quarter-resolution mode gathers in its own kernel, at a
                // point rebuilt as camera + ray * depth. Behind glass that
                // turns the ray -- the office's slatted partition, rough
                // panes -- or through a portal, that point is somewhere else,
                // and gathering there put the light behind the partition in
                // the wrong places, as streaks. So a block's sample pixel
                // leaves its true hit in the record (the bounce slots, unused
                // until bounce_resolve in this mode) and bounce_quarter
                // gathers from it. Gathering here instead held whole SIMD
                // groups of this kernel for one pixel in four.
                if (S.fx_on != 0u && (thru || (FEAT_PORTAL && path != 0u)) &&
                    all((int2(bounce_gid) % fxq_k()) == 0)) {
                    thru_recorded = true;
                    sh_out.bounce = hp;
                    sh_out.bounce_len = select(0.0f, 1.0f, FEAT_PORTAL && path != 0u);
                    sh_out.bounce_h = float3(n);
                    sh_out.bounce_len_h = 1.0f;
                }
                if (FEAT_GATHER && bounce_traced(bounce_gid)) {
                    auto rays = brays;
                    if ((params.bounce_flags & BOUNCE_FLAG_ADAPT) != 0u && bounce_new_to_view(hp)) {
                        // Nothing to accumulate here and nothing to borrow, so
                        // spend the budget instead. Arithmetic only: the test is
                        // whether this point was inside the previous frustum,
                        // which needs no storage read in the hot path.
                        rays = min(rays * BOUNCE_ADAPT_BOOST, BOUNCE_MAX_RAYS);
                    }
                    seg_bounce = bounce_gather(hp, ep, n, alb, tw, rays);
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
        if (glossy) {
            const auto c_lit_r = tw * lit * (1.0 - refl);
            // Accumulated, not assigned: the loop keeps popping segments after
            // the primary hit, and every one of them carries seg_bounce = 0.
            bounce_out = bounce_out + seg_bounce * (1.0 - refl);
            ambient_out = ambient_out + seg_ambient * (1.0 - refl);
            accum = accum + c_lit_r;
            refl_acc = refl_acc + c_lit_r * rmask;
            refr_acc = refr_acc + c_lit_r * tmask;
            if (own) {
                // A glossy surface keeps only (1 - refl) of its direct lighting;
                // the rest is the reflected lobe. The record has to match, or
                // the filter adds back light this pixel never had.
                sh_out.full = sh_out.full * (1.0 - refl);
                sh_out.full_m = sh_out.full_m * (1.0 - refl);
                // The recorded gather's weight, as bounce_out's is.
                sh_out.bounce_len_h = sh_out.bounce_len_h * (1.0 - refl);
            }
            // The filter wants a *mirror* ray: the blur is applied afterwards,
            // from the roughness and the reflected distance, so perturbing the
            // ray here would only sample that blur once and call it noise.
            auto go = ep;
            auto gd = rd;
            float3 gn = n;
            lobe_ray(hit, ro, rd, hp, n, ep, depth, blur.x, float3(0.0), go, gd, gn);
            auto grd = jitter_dir(reflect(gd, gn), lobe_seed(ro, hp, n, depth), rough);
            auto gtag = inherit;
            // The ray keeps its jitter: `rough` is world-space roughness and
            // stays exactly what it was. reflect_blur only decides whether this
            // lobe is held out and widened afterwards.
            if (depth == 0u && blur.x > 0.0 && refl_chan_on()) {
                refl_blur = blur.x;
                // The blur's neighbour test (lobe_compatible) reads these: the
                // normal and depth the lobe was traced with, so a centre-traced
                // lobe's do not change with the phase either.
                lobe_n = gn;
                lobe_d = lobe_record_depth(ro, rd, hp, n, hit.t, depth, blur.x, lobe_from_centre(depth, blur.x));
                if (lobe_skip(gloss_mode, blur.x)) {
                    // -2 marks the lobe as owed rather than absent, which is
                    // what refl_fill looks for; -1 stays "no lobe at all".
                    refl_t = -2.0;
                    continue;
                }
                gtag = RAYSEG_REFL;
            }
            prof_inc(PROF_DIFFUSE_REFL, 1u);
            stack[sp] = RaySeg{go, grd, tw * refl, depth + 1u, gtag | path_tag};
            sp = sp + 1u;
            continue;
        }
        const auto c_lit = tw * lit;
        bounce_out = bounce_out + seg_bounce;
        ambient_out = ambient_out + seg_ambient;
        accum = accum + c_lit;
        refl_acc = refl_acc + c_lit * rmask;
        refr_acc = refr_acc + c_lit * tmask;
    }
    prof_max(PROF_MAX_SEGS, max_sp);
    if (FEAT_PORTAL && pri_path != 0u) {
        // The lobe filters compare neighbours along the camera's own rays.
        float3 p = float3(0.0);
        portal_near(pri_path, p, lobe_n);
    }
    return TraceResult{max(accum - refl_acc - refr_acc, float3(0.0, 0.0, 0.0)),
        refl_acc, refl_t, refl_blur, refr_acc, refr_t, refr_blur, lobe_n, lobe_d, primary, sh_out, bounce_alb_out, bounce_out, ambient_out, float4(way_t, way_hop, as_type<float>(way_path))};
}
