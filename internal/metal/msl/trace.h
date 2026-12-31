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
        auto flat_n = n;
        auto lrd = rd;
        if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
            lrd = xf_to_local_dir(p, rd);
        }
        auto lhp = tpl_hp;
        if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
            lhp = xf_to_local_point(p, tpl_hp);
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
        if ((params.profile_enabled & PROF_COUNTERS) != 0u) {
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
        if (S.fog_on != 0u && depth > 0u && (seg_tag & RAYSEG_AIR) != 0u) {
            // The haze behind a pane dims what is seen through it, and not the pane's
            // reflection: fog_march leaves that part of the dimming to this.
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
            const auto c_flame = tw * accumulate_flame(ro, rd, hit.t, scene_time());
            tap_volatile = tap_volatile || any(c_flame != float3(0.0));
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
                        auto rd_out = jitter_dir(normalize(rd_in * eta_out + exit_n * (eta_out * cosi_out - cost_out)), exit_hp, rough * 0.35);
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

// taa_post: after MetalFX AA, the dither and quantization write_pixel left
// out, applied to the resolved frame in place.
// MetalFX's linear result at frame pixel p: the texel itself, or under
// RT_TAA_2X the mean of the 2x2 block it covers.
float3 taa_res_at(int2 p) {
    p = clamp(p, int2(0), int2(to_i32(params.width) - 1, to_i32(params.height) - 1));
    if (S.taa_scale < 2u) {
        return max(S.taa_res.read(uint2(p)).xyz, float3(0.0));
    }
    const auto q = uint2(p) * 2u;
    const auto s = S.taa_res.read(q).xyz + S.taa_res.read(q + uint2(1, 0)).xyz +
                   S.taa_res.read(q + uint2(0, 1)).xyz + S.taa_res.read(q + uint2(1, 1)).xyz;
    return max(s * 0.25, float3(0.0));
}

// The G-buffer debug view (key 6): one channel of the primary hit through the
// pixel centre, written over the finished frame after every other pass. It
// traces its own ray, so it shows the scene's geometry, not any pass's
// record of it, and costs nothing while off.
//   1 albedo, as shaded (textures included);
//   2 normal, facing the camera, as 0.5 + 0.5 * n;
//   3 depth, log-scaled from 0.1 (white) to 1000 units (black);
//   4 motion, last frame's position minus this one in pixels, as
//     0.5 + mv / 16 in red and green, its length / 8 in blue.
void gbuf_show(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto ro = params.cam_pos.xyz;
    const auto dir = pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5);
    const auto hit = nearest_hit(ro, dir);
    auto c = float3(0.0f);
    if (hit.idx != 0xffffffffu) {
        const auto hp = ro + dir * hit.t;
        const auto sf = surface_at(hit, ro, dir, hp);
        auto n = float3(sf.n);
        n = select(n, -n, dot(n, dir) > 0.0f);
        if (S.gbuf_view == 1u) {
            c = saturate(float3(sf.alb));
        } else if (S.gbuf_view == 2u) {
            c = 0.5f + 0.5f * n;
        } else if (S.gbuf_view == 3u) {
            c = float3(1.0f - saturate(log(max(hit.t, 0.1f) / 0.1f) / log(1.0e4f)));
        } else {
            const auto prev = fx_reproject(hit_prev_pos(hit, hp));
            auto mv = float2(0.0f);
            if (prev.z > 0.0f) {
                mv = prev.xy - (float2(gid.xy) + 0.5f);
            }
            c = float3(saturate(0.5f + mv / 16.0f), saturate(length(mv) / 8.0f));
        }
    } else if (S.gbuf_view == 4u) {
        // Sky: rotation-only motion of a distant point.
        const auto prev = fx_reproject(ro + dir * 1.0e5f);
        auto mv = float2(0.0f);
        if (prev.z > 0.0f) {
            mv = prev.xy - (float2(gid.xy) + 0.5f);
        }
        c = float3(saturate(0.5f + mv / 16.0f), saturate(length(mv) / 8.0f));
    }
    const auto rgb = uint3(round(c * 255.0f));
    S.pixels[pixel_index(gid.x, gid.y)] = rgb.x | (rgb.y << 8u) | (rgb.z << 16u) | (255u << 24u);
}

// taa_post's dithered colour (0..255), held at last frame's while it stays
// within taa_hyst quantization steps of it (Scene.taa_hold). Per pixel and by
// value alone, so a real change -- a moving object, a lamp -- passes at once.
// A moving pixel (motion >= TAA_HYST_MOTION_PX) passes and refreshes the hold.
float3 taa_hysteresis(uint idx, float3 rgb, float motion_px) {
    if (S.taa_hold == nullptr || S.taa_hyst <= 0.0f || params.color_quant == 3u) {
        return rgb;
    }
    if (motion_px >= TAA_HYST_MOTION_PX) {
        S.taa_hold[idx] = float4(rgb, 1.0f);
        return rgb;
    }
    auto step = 1.0f;
    if (params.color_quant == 1u) {
        step = 255.0f / 31.0f;
    } else if (params.color_quant == 2u) {
        step = 255.0f / 23.0f;
    }
    const auto h = S.taa_hold[idx];
    const auto d = abs(rgb - h.xyz);
    if (h.w > 0.0f && max(d.x, max(d.y, d.z)) < S.taa_hyst * step) {
        return h.xyz;
    }
    S.taa_hold[idx] = float4(rgb, 1.0f);
    return rgb;
}

void taa_post(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    // MetalFX's linear result: write_pixel's grain and tonemap, here.
    const auto lin = taa_res_at(int2(gid.xy));
    auto lit = lin;
    if (params.color_quant == COLOR_QUANT_GRAIN) {
        lit = max(lin + pt_grain(gid.xy, lin), float3(0.0));
    }
    auto t = tonemap(lit);
    // Contrast-adaptive sharpening (CAS-style, display space), scaled by this
    // pixel's motion, so a still frame is left as MetalFX resolved it: what
    // MetalFX loses in motion is history-resampling blur, which sets in at any
    // speed (docs/metal-pure.md, MetalFX AA).
    auto motion_px = length(S.taa_mv.read(gid.xy).xy);
    const auto sharp = S.taa_sharp * saturate(motion_px / TAA_SHARP_MOTION_PX);
    if (sharp > 0.0) {
        const auto g = int2(gid.xy);
        const auto tn = tonemap(taa_res_at(g + int2(0, -1)));
        const auto ts = tonemap(taa_res_at(g + int2(0, 1)));
        const auto tw = tonemap(taa_res_at(g + int2(-1, 0)));
        const auto te = tonemap(taa_res_at(g + int2(1, 0)));
        const auto mn = min(t, min(min(tn, ts), min(tw, te)));
        const auto mx = max(t, max(max(tn, ts), max(tw, te)));
        const auto amp = sqrt(saturate(min(mn, 1.0 - mx) / max(mx, float3(1e-4))));
        const auto w = -amp * (sharp / 5.0);
        t = saturate((t + w * (tn + ts + tw + te)) / (1.0 + 4.0 * w));
    }
    auto rgb = clamp(t * 255.0, float3(0.0), float3(255.0));
    if (params.color_quant == 1u) {
        // A full quantization step of ordered dither. write_pixel's +-3 levels
        // is a partial dither that leaned on the render's own noise to cross
        // the 8-level steps; MetalFX has taken that noise out, and the partial
        // dither alone left smooth gradients posterized.
        const auto n = bayer_offset(gid.xy, 1u) / 6.0;
        rgb = clamp(rgb + float3(n * (255.0 / 31.0) * TAA_POST_DITHER), float3(0.0), float3(255.0));
    } else if (params.color_quant != 3u) {
        rgb = clamp(rgb + float3(bayer_offset(gid.xy, params.color_quant)), float3(0.0), float3(255.0));
    }
    if (S.fog_on != 0u && distance(params.cam_pos.xyz, S.fog_prev[0].xyz) >= FOG_WALK) {
        // The haze in front of a pixel changes as the camera walks, though the sky
        // behind it stands still: held, its slow gradients froze into bands.
        motion_px = max(motion_px, TAA_HYST_MOTION_PX);
    }
    rgb = taa_hysteresis(idx, rgb, motion_px);
    rgb = quantize_rgb(rgb, params.color_quant);
    const auto r = to_u32(floor(rgb.x));
    const auto g = to_u32(floor(rgb.y));
    const auto b = to_u32(floor(rgb.z));
    S.pixels[idx] = r | (g << 8u) | (b << 16u) | (255u << 24u);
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
// --- object motion --------------------------------------------------------------

// A point fixed to a primitive's geometry: what moves when a body is moved by
// rewriting its geometry rather than its transform.
float3 prim_anchor(Prim p) {
    const auto k = p.info.x;
    if (k == PRIM_CYLINDER || k == PRIM_CONE || k == PRIM_RING) {
        return float3(p.geo_a.x, p.geo_a.w, p.geo_a.y);
    }
    if (k == PRIM_PLANE) {
        return float3(0.0);
    }
    return p.geo_a.xyz;
}

// xf_to_local_point's inverse: R^T l + t.
float3 xf_to_world_point(Prim p, float3 l) {
    return xf_to_world_normal(p, l) + float3(p.xf0.w, p.xf1.w, p.xf2.w);
}

// Where hit point hp, on the surface hit landed on, was last frame: into the
// object's frame with this frame's transform and anchor, out of it with last
// frame's. hp itself for static geometry, terrain, water and the sky, and
// whenever last frame's records are not this scene's (mot_ok).
float3 hit_prev_pos(Hit hit, float3 hp) {
    if (S.mot_ok == 0u || hit.idx == 0xffffffffu || hit.kind != 0u) {
        return hp;
    }
    if (hit.inst_idx != HIT_NO_INSTANCE) {
        // An instance moves as a whole; its template does not.
        const auto l = inst_local_point(hit.inst_idx, hp);
        const auto r = S.prev_inst[hit.inst_idx];
        return float3(
            r.xf0.x * l.x + r.xf1.x * l.y + r.xf2.x * l.z,
            r.xf0.y * l.x + r.xf1.y * l.y + r.xf2.y * l.z,
            r.xf0.z * l.x + r.xf1.z * l.y + r.xf2.z * l.z) + float3(r.xf0.w, r.xf1.w, r.xf2.w);
    }
    const auto p = S.prims[hit.idx];
    const auto q = S.prev_prims[hit.idx];
    if (p.info.x != q.info.x) {
        return hp;
    }
    auto l = hp;
    if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        l = xf_to_local_point(p, hp);
    }
    l = l - prim_anchor(p) + prim_anchor(q);
    if ((q.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        return xf_to_world_point(q, l);
    }
    return l;
}

// The world-space motion trace_main recorded for this pixel.
float3 pixel_motion(uint idx) {
    return S.motion_ws != nullptr ? S.motion_ws[idx].xyz : float3(0.0);
}

// The pixel centre's ray where the primary hit is: lobe_dir0 from the camera,
// both moved through the portals in between (eye_path). ro, the start of the
// primary's last segment, is on the portal then, not at the camera.
float3 lobe_dir() {
    return FEAT_PORTAL && eye_path != 0u ? eye_dir : lobe_dir0;
}

float3 lobe_org(float3 ro) {
    return FEAT_PORTAL && eye_path != 0u ? eye : ro;
}

// The point jitter_dir seeds a primary glossy lobe from. jitter_dir's pattern
// is a function of the world point, finer than a distant pixel, so under
// MetalFX AA's jitter each frame landed on a new phase of it: a rough floor's
// reflection of the ceiling lights redrew itself every frame and flickered.
// The pixel centre's ray, met with the hit's tangent plane, lands on the same
// point every frame and stays fixed to the surface as the camera moves, which
// is what the unjittered image always had.
float3 lobe_seed(float3 ro, float3 hp, float3 n, uint depth) {
    if (depth != 0u || all(lobe_dir0 == float3(0.0))) {
        return hp;
    }
    const auto o = lobe_org(ro);
    const auto d = lobe_dir();
    const auto den = dot(d, n);
    if (abs(den) < 1.0e-4) {
        return hp;
    }
    return o + d * (dot(hp - o, n) / den);
}

// Whether this primary glossy lobe is traced from the pixel centre
// (Scene.taa_stable bit 4): held out for refl_blur, and wide enough that the
// blur hides the sub-pixel variation it gives up. Traced from the jittered
// hit, the mirror ray sampled the reflected scene -- a light grid, finer than
// a pixel -- at a new place every phase, and the blur of a few such samples
// still swung frame to frame.
bool lobe_from_centre(uint depth, float blur) {
    if (depth != 0u || (S.taa_stable & 4u) == 0u || all(lobe_dir0 == float3(0.0)) || !refl_chan_on()) {
        return false;
    }
    // The radius refl_radius_px gives a lobe whose image is as far behind the
    // surface as the surface is from the camera.
    const auto focal_px = 0.5 * float(params.width) / max(params.aspect * params.fov_scale, 1e-6);
    return 0.5 * REFL_SPREAD * blur * focal_px >= TAA_LOBE_CENTRE_MIN_PX;
}

// The same for the transmitted lobe (refr_blur, a glass `transmit_blur`): the
// refracted ray enters where the pixel centre's ray meets the pane.
bool refr_from_centre(uint depth, float blur) {
    if (depth != 0u || (S.taa_stable & 4u) == 0u || all(lobe_dir0 == float3(0.0)) || !refr_chan_on()) {
        return false;
    }
    const auto focal_px = 0.5 * float(params.width) / max(params.aspect * params.fov_scale, 1e-6);
    return 0.5 * REFR_SPREAD * blur * focal_px >= TAA_LOBE_CENTRE_MIN_PX;
}

// A normal-mapped primary hit's shading normal at the pixel centre's point on
// its tangent plane, or zero: not normal-mapped, or MetalFX AA's centre is not
// in use (Scene.taa_stable bit 4). A normal map (parquet, tiles, cobbles;
// terrain zones' bump) bends the normal below a pixel, so the jittered hit's
// changed with the phase wherever a groove crossed the pixel.
float3 centre_normal(Hit hit, float3 ro, float3 hp, float3 n) {
    if ((S.taa_stable & 4u) == 0u || all(lobe_dir0 == float3(0.0))) {
        return float3(0.0);
    }
    if (hit.kind == 0u) {
        if ((S.prims[hit.idx].info.w & PRIM_FLAG_TEXTURE_NORMAL_MAP) == 0u) {
            return float3(0.0);
        }
    } else if (hit.kind != 1u) {
        return float3(0.0);
    }
    return surface_at(hit, lobe_org(ro), lobe_dir(), lobe_seed(ro, hp, n, 0u)).n;
}

// The distance lobe_compatible's plane test takes the lobe's surface to be
// along the pixel centre's ray: the hit's, or for a centre-traced lobe where
// that ray meets the hit's tangent plane.
float lobe_record_depth(float3 ro, float3 rd, float3 hp, float3 n, float t, uint depth, float blur, bool centre) {
    if (centre) {
        return distance(lobe_seed(ro, hp, n, depth), lobe_org(ro));
    }
    return FEAT_PORTAL && eye_path != 0u ? distance(hp, eye) : t;
}

// The origin, incoming direction and normal a primary glossy lobe reflects
// with: the jittered hit's, or the pixel centre's on the hit's tangent plane,
// with its normal there (cn when the caller has it, else centre_normal):
// reflected off the jittered hit's bumped normal, whether a phase landed in a
// plank's groove decided whether the mirror ray found a ceiling light.
void lobe_ray(Hit hit, float3 ro, float3 rd, float3 hp, float3 n, float3 ep, uint depth, float blur, float3 cn,
              thread float3& o, thread float3& d, thread float3& ln) {
    o = ep;
    d = rd;
    ln = n;
    if (blur > 0.0 && lobe_from_centre(depth, blur)) {
        o = ep + (lobe_seed(ro, hp, n, depth) - hp);
        d = lobe_dir();
        if (all(cn == float3(0.0))) {
            cn = centre_normal(hit, ro, hp, n);
        }
        if (any(cn != float3(0.0))) {
            ln = cn;
        }
    }
}

// Traces the shadow rays trace_main listed. Traced where they were found, the
// few pixels in a SIMD group that need one hold up the rest; listed, every
// lane has one. Thread i takes rays i, i + n, ...
void shadow_rays(uint3 gid) {
    const auto gx = (params.width + 7u) / 8u;
    const auto n = gx * ((params.height + 7u) / 8u) * 64u;
    const auto cnt = min(atomic_load_explicit(S.sq_n, memory_order_relaxed), S.sq_cap);
    for (auto i = ((gid.y >> 3u) * gx + (gid.x >> 3u)) * 64u + (gid.y & 7u) * 8u + (gid.x & 7u); i < cnt; i += n) {
        const ShadowRay q = S.sq_ray[i];
        sh_src = S.sq_light[i].flags & SQ_SRC_MASK;
        const auto blk = shadow_blocker_t(float3(q.o), float3(q.d), q.tmax);
        S.sq_ray[i].d = packed_float3(blk.x, blk.y, 0.0f);
        sv_answer(q.slot, S.sq_light[i].key, blk);
    }
}

// Finishes each pixel with the lights shadow_rays answered for: its colour,
// the held-out lobes, and the penumbra filter's record.
void shadow_apply(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height || S.sq_cap == 0u) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    auto k = S.sq_head[idx];
    if (k == 0xffffffffu) {
        return;
    }
    const auto filt = (params.refl_filter & 1u) != 0u;
    auto col = float3(0.0);
    auto refl = float3(0.0);
    auto refr = float3(0.0);
    ShadowRayOwn own = {};
    auto own_seen = false;
    sh_record = true;
    while (k != 0xffffffffu) {
        const ShadowRayLight l = S.sq_light[k];
        const auto t_block = S.sq_ray[k].d[0];
        const auto trans = S.sq_ray[k].d[1];
        auto add = float3(l.total) * trans;
        if ((l.flags & SQ_OWN) != 0u) {
            if (!own_seen) {
                own_seen = true;
                own = S.sq_own[idx];
                sh_full = own.full_sum.xyz;
                sh_pen_sum = own.full_sum.w;
                sh_deficit = own.deficit_w.xyz;
                sh_pen_w = own.deficit_w.w;
                sh_full_m = own.full_sum_m.xyz;
                sh_pen_sum_m = own.full_sum_m.w;
                sh_deficit_m = own.deficit_w_m.xyz;
                sh_pen_w_m = own.deficit_w_m.w;
            }
            shadow_aux_note_px(own.weight_px.w, float3(l.total), S.sq_ray[k].tmax, t_block, l.light_r, l.vote, 1.0 - trans);
            add = add * own.weight_px.xyz;
        }
        if (filt && (l.flags & SQ_REFL) != 0u) {
            refl = refl + add;
        } else if (filt && (l.flags & SQ_REFR) != 0u) {
            refr = refr + add;
        } else {
            col = col + add;
        }
        k = l.next;
    }
    device auto& aux = S.shadow_aux[idx];
    if (own_seen) {
        // As shadow_aux_snapshot.
        const auto eps = float3(PENUMBRA_EPS, PENUMBRA_EPS, PENUMBRA_EPS);
        const auto frac = sh_deficit / max(sh_full, eps);
        const auto frac_m = sh_deficit_m / max(sh_full_m, eps);
        aux.frac = frac;
        aux.frac_h = frac;
        aux.pen_px = shadow_chan_pen(sh_pen_sum, sh_pen_w);
        aux.full = own.weight_px.xyz * sh_full;
        aux.frac_m = frac_m;
        aux.frac_h_m = frac_m;
        aux.pen_m = shadow_chan_pen(sh_pen_sum_m, sh_pen_w_m);
        aux.full_m = own.weight_px.xyz * sh_full_m;
    }
    if (any(refl != float3(0.0))) {
        aux.refl_color = float3(aux.refl_color) + refl;
        aux.refl_color_h = float3(aux.refl_color_h) + refl;
    }
    if (any(refr != float3(0.0))) {
        aux.refr_color = float3(aux.refr_color) + refr;
        aux.refr_color_h = float3(aux.refr_color_h) + refr;
    }
    if (any(col != float3(0.0))) {
        col = col + S.hdr_pixels[idx].xyz;
        S.hdr_pixels[idx] = float4(col, display_luma(col));
        write_pixel(gid.xy, col);
    }
}

// The ray trace_main shaded pixel p along, and its hit distance (< 0: none),
// from motion_ws.w: the jittered one, or the centre's where taa_stable chose
// it. Passes that rebuild the hit point from a depth must use the same ray --
// rebuilt along the other, a grazing floor's point lands off the surface.
float4 primary_ray(uint2 p) {
    const auto jit = taa_jitter();
    const auto idx = pixel_index(p.x, p.y);
    auto t = -1.0f;
    auto sx = 0.5f + jit.x;
    auto sy = 0.5f + jit.y;
    if (S.motion_ws != nullptr) {
        t = S.motion_ws[idx].w;
        if (t < -1.0f) {
            t = -1.0f - t;
            sx = 0.5f;
            sy = 0.5f;
        }
    }
    return float4(pixel_ray_dir(float(p.x), float(p.y), sx, sy), t);
}

// primary_ray's distance alone.
float primary_ray_t(uint2 p) {
    if (S.motion_ws == nullptr) {
        return -1.0f;
    }
    const auto t = S.motion_ws[pixel_index(p.x, p.y)].w;
    return t < -1.0f ? -1.0f - t : t;
}

// Whether that distance is a glass surface's, with more to see behind it.
bool primary_glass(uint2 p) {
    return S.motion_ws != nullptr && (as_type<uint>(S.motion_ws[pixel_index(p.x, p.y)].w) & 1u) != 0u &&
           primary_ray_t(p) >= 0.0f;
}

// The sub-pixel offset from the pixel centre that primary_ray(p) went through.
float2 primary_jit(uint2 p) {
    if (S.motion_ws != nullptr && S.motion_ws[pixel_index(p.x, p.y)].w < -1.0f) {
        return float2(0.0f);
    }
    return taa_jitter();
}

// Whether two primary rays met the same surface: both missed, or the same
// primitive of the same instance within TAA_SAME_T of each other's distance
// (a mesh is one primitive per triangle, so a fold between faces counts as an
// edge).
bool taa_same_surface(Hit a, Hit b) {
    if (a.idx == 0xffffffffu || b.idx == 0xffffffffu) {
        return a.idx == b.idx;
    }
    return a.idx == b.idx && a.kind == b.kind && a.inst_idx == b.inst_idx &&
           abs(a.t - b.t) <= TAA_SAME_T * min(a.t, b.t);
}

// The primary ray's sub-pixel offset this frame: MetalFX AA's jitter, or none.
float2 taa_jitter() {
    return S.taa_on != 0u ? S.taa_jitter : float2(0.0);
}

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

// --- volumetric fog ---------------------------------------------------------
// Haze is a property of a place: every level (cell) has its own air, and a
// camera ray gathers it from each level it passes through, portals included. A
// room can have air of its own (fog_box).
//
// fog_fill keeps a volume of the light in the air in front of the camera: froxels
// a few pixels wide and thicker with distance. Each frame it takes one jittered
// sample per froxel -- a random point in it, a light drawn in proportion to what
// it adds there, a random point on that light -- and averages it into what the
// same spot in the air held last frame. fog_blur smooths it, fog_march sums it along
// each quarter-resolution ray, and write_pixel composites it.
//
// Before 2026-12-27 each ray was marched on its own, with visibility at six
// fixed depths toward the lights' centres and its history tied to the surface
// behind. That drew beams as a few sharp sheets, smeared them in motion, and had
// no haze in a level seen from outside. See docs/metal-pure.md.

// The air of the level the current segment is in.
constant FogAir& fog_here() {
    return S.fog_air[FEAT_PORTAL && S.cell_n != 0u ? env_cell : 0u];
}

// Whether that air dims direct light and bounce rays, not only the camera's.
bool fog_dims() {
    return S.fog_dim != 0u && fog_here().atten != 0.0f && fog_here().sigma > 0.0f;
}

float fog_atten(float t) {
    if (S.fog_on == 0u || fog_here().sigma <= 0.0f) {
        return 1.0f;
    }
    return exp(-fog_here().sigma * min(t, fog_here().t_vis));
}

// The distance secondary rays are cut at: past it the medium has taken all but
// 5% of what they would bring.
float fog_ray_limit() {
    return fog_dims() ? fog_here().t_vis : T_MISS;
}

// Henyey-Greenstein phase, forward peaked for g > 0: beams read when looking
// toward the light.
float fog_phase(float g, float3 ln, float3 rd) {
    g = clamp(g, -0.95f, 0.95f);
    const auto ct = dot(-ln, rd);
    const auto den = max(1.0f + g * g - 2.0f * g * ct, 1.0e-4f);
    return (1.0f - g * g) / (12.566370614f * den * sqrt(den));
}

float fog_lum(float3 c) {
    return dot(c, float3(0.2126f, 0.7152f, 0.0722f));
}

// What one light adds at p seen along rd, unshadowed: radiance arriving there
// times the phase.
float3 fog_light_at(Light light, float3 p, float3 rd, FogAir air) {
    const auto ld = light.pos.xyz - p;
    const auto d2 = dot(ld, ld);
    if (d2 > min(light.falloff.x, air.t_vis * air.t_vis)) {
        return float3(0.0f);
    }
    const auto ldist = max(sqrt(d2), 1.0e-3f);
    const auto ln = ld / ldist;
    auto att = light_atten(d2);
    if (light.falloff.y > 0.0f) {
        const auto x = d2 * light.falloff.y;
        const auto w = max(1.0f - x * x, 0.0f);
        att = att * w * w;
    }
    if (light.pos.w > 0.5f) {
        const auto axis = spot_dir(light.falloff.z, light.falloff.w);
        const auto cos_outer = light.color.w;
        const auto cs = dot(-ln, axis);
        if (cs < cos_outer) {
            return float3(0.0f);
        }
        att = att * smoothstepf(cos_outer, cos_outer + min(0.2f, 1.0f - cos_outer), cs);
    }
    if (air.atten != 0.0f) {
        att = att * exp(-air.sigma * ldist);
    }
    return light.color.xyz * att * fog_phase(air.scatter.w, ln, rd);
}

// The share of a light that reaches p, from a random point on the light: a beam
// past an edge is then as soft as the light is large.
float fog_visibility(Light light, float3 p, uint seed) {
    const auto z = 2.0f * grain_u01(seed ^ 0x9e3779b9u) - 1.0f;
    const auto a = 6.2831853f * grain_u01(seed ^ 0x7f4a7c15u);
    const auto on = float3(sqrt(max(1.0f - z * z, 0.0f)) * float2(cos(a), sin(a)), z);
    const auto ld = light.pos.xyz + on * resolved_light_radius(light.shape.x, length(light.pos.xyz - p)) - p;
    const auto ldist = length(ld);
    if (ldist < 1.0e-3f) {
        return 1.0f;
    }
    const auto blk = blocker_bvh_any_hit(p, ld / ldist, ldist);
    return blk.x < 0.0f ? 1.0f : blk.y;
}

// One random estimate of the light in the air at p. Lights are drawn in
// proportion to what they add unshadowed and each drawn one is shadowed, so all
// of them count, none leaks through a wall, and there is no line where one
// light's turn ends and another's begins.
float3 fog_sample(float3 p, float3 rd, FogAir air, uint seed) {
    const auto n = clamp(uint(air.rays), 1u, FOG_MAX_RAYS);
    auto total = 0.0f;
    auto pick = int4(-1);
    auto u = float4(grain_u01(seed), grain_u01(seed ^ 0x51ed270bu), grain_u01(seed ^ 0xb5297a4du),
                    grain_u01(seed ^ 0x68e31da4u));
    const uint2 spans[2] = {wide_span(), light_span(p)};
    for (auto s = 0u; s < 2u; s = s + 1u) {
        for (auto i = spans[s].x; i < spans[s].y; i = i + 1u) {
            const auto idx = to_i32(S.idx_tables[i]);
            const auto w = fog_lum(fog_light_at(S.lights[idx], p, rd, air));
            if (w <= 0.0f) {
                continue;
            }
            total = total + w;
            const auto q = w / total;
            for (auto j = 0u; j < n; j = j + 1u) {
                if (u[j] < q) {
                    pick[j] = idx;
                    u[j] = u[j] / q;
                } else {
                    u[j] = (u[j] - q) / max(1.0f - q, 1.0e-6f);
                }
            }
        }
    }
    auto sum = float3(0.0f);
    for (auto j = 0u; j < n; j = j + 1u) {
        if (pick[j] < 0) {
            continue;
        }
        const auto l = fog_light_at(S.lights[pick[j]], p, rd, air);
        const auto y = fog_lum(l);
        if (y > 0.0f) {
            sum = sum + l * (total / y) * fog_visibility(S.lights[pick[j]], p, seed + 7919u * (j + 1u));
        }
    }
    return sum / float(n);
}

// Where the ray o + t * d is inside a box, as a span of t (empty: x >= y). grow
// widens the box by that many metres.
float2 fog_box_span(constant FogBox& B, float3 o, float3 d, float grow) {
    const auto lo = float3(dot(B.r0.xyz, o) + B.r0.w, dot(B.r1.xyz, o) + B.r1.w, dot(B.r2.xyz, o) + B.r2.w);
    auto ld = float3(dot(B.r0.xyz, d), dot(B.r1.xyz, d), dot(B.r2.xyz, d));
    ld = select(ld, float3(1.0e-7f), abs(ld) < 1.0e-7f);
    const auto e = 1.0f + grow * float3(length(B.r0.xyz), length(B.r1.xyz), length(B.r2.xyz));
    const auto x = (-e - lo) / ld;
    const auto y = (e - lo) / ld;
    const auto n = min(x, y);
    const auto f = max(x, y);
    return float2(max3(n.x, n.y, n.z), min3(f.x, f.y, f.z));
}

// Whether a camera ray can meet any haze: always from inside some, else only
// through one of Scene.fog_gate that begins nearer than `far`, the first thing
// the ray cannot pass (negative: not known). Saves the clear part of the frame its
// rays. fog_fill passes no `far`: haze behind a wall is kept ready for when the
// camera comes round it.
bool fog_ahead(float3 o, float3 d, float far) {
    if (S.fog_gate_n == FOG_GATES_ALL) {
        return true;
    }
    // Two columns' width around it, so the volume's edge has its neighbours.
    const auto spread = 4.0f * float(S.fog_tile) * params.fov_scale / float(params.height);
    for (auto i = 0u; i < S.fog_gate_n; i = i + 1u) {
        constant auto& B = S.fog_gate[i];
        const auto lo = float3(dot(B.r0.xyz, o) + B.r0.w, dot(B.r1.xyz, o) + B.r1.w, dot(B.r2.xyz, o) + B.r2.w);
        const auto dist = length(lo / float3(length(B.r0.xyz), length(B.r1.xyz), length(B.r2.xyz)));
        const auto s = fog_box_span(B, o, d, 0.1f + spread * dist);
        if (s.y > max(s.x, 0.0f) && (far < 0.0f || s.x < far)) {
            return true;
        }
    }
    return false;
}

// What the air leaves of light from distance t (a miss: from beyond the haze).
float fog_clear(float3 o, float3 d, float t) {
    constant auto& air = S.fog_air[cell_of(o)];
    auto tau = air.sigma > 0.0f ? air.sigma * min(t, air.t_vis) : 0.0f;
    for (auto i = 0u; i < S.fog_box_n; i = i + 1u) {
        const auto s = fog_box_span(S.fog_box[i], o, d, 0.0f);
        tau = tau + (S.fog_air[CELL_MAX + i].sigma - air.sigma) * max(min(s.y, t) - max(s.x, 0.0f), 0.0f);
    }
    return exp(-max(tau, 0.0f));
}

// Adds the stretch t0..t1 of a camera ray, o its start, through one level: its air,
// cut where the ray passes through haze boxes.
void fog_stretch(thread FogPath& P, float3 o, float3 d, float t0, float t1) {
    const auto cell = cell_of(o);
    auto cur = t0;
    while (P.n < FOG_SEGS) {
        auto a = t1;
        auto b = t1;
        auto air = cell;
        if (P.n + 2u < FOG_SEGS) {
            for (auto i = 0u; i < S.fog_box_n; i = i + 1u) {
                const auto s = fog_box_span(S.fog_box[i], o, d, 0.0f);
                const auto in = max(t0 + s.x, cur);
                const auto out = min(t0 + s.y, t1);
                if (out > in + 1.0e-3f && in < a) {
                    a = in;
                    b = out;
                    air = CELL_MAX + i;
                }
            }
        }
        if (a > cur) {
            P.o[P.n] = o + d * (cur - t0);
            P.d[P.n] = d;
            P.t0[P.n] = cur;
            P.t1[P.n] = a;
            P.air[P.n] = cell;
            P.n = P.n + 1u;
        }
        if (a >= t1) {
            return;
        }
        P.o[P.n] = o + d * (a - t0);
        P.d[P.n] = d;
        P.t0[P.n] = a;
        P.t1[P.n] = b;
        P.air[P.n] = air;
        P.n = P.n + 1u;
        cur = b;
        if (cur >= t1) {
            return;
        }
    }
}

// The air along the camera ray of fog_tex texel q, stretch by stretch, to what
// stopped it: glass and up to two portals are passed. trace_main found the way
// (Scene.fog_way), so nothing is traced here -- a pass with a ray query in it is
// several times slower even for the pixels that never use it.
FogPath fog_path(float3 ro, float3 dir, uint2 q) {
    const auto way = S.fog_way[q.y * S.fog_w + q.x];
    FogPath P;
    P.n = 0u;
    P.t_end = min(way.x, S.fog_far);
    auto o = ro;
    auto d = dir;
    auto t = 0.0f;
    const auto path = as_type<uint>(way.w);
    if (FEAT_PORTAL && path != 0u) {
        const auto hops = path > 15u ? 2u : 1u;
        for (auto i = 0u; i < hops && t < P.t_end; i = i + 1u) {
            constant auto& L = S.portals[((path >> (4u * (hops - 1u - i))) & 15u) - 1u];
            const auto t1 = i == 0u ? way.y : way.z;
            const auto p = o + d * (t1 - PORTAL_STEP - t);
            fog_stretch(P, o, d, t, min(t1, P.t_end));
            d = float3(dot(L.r0.xyz, d), dot(L.r1.xyz, d), dot(L.r2.xyz, d));
            o = float3(dot(L.r0.xyz, p) + L.r0.w, dot(L.r1.xyz, p) + L.r1.w, dot(L.r2.xyz, p) + L.r2.w) + d * PORTAL_STEP;
            t = t1;
        }
    }
    if (P.t_end > t) {
        fog_stretch(P, o, d, t, P.t_end);
    }
    return P;
}

// Slice boundary s lies fog_slice_t(s) from the camera; fog_slice_of undoes it.
float fog_slice_t(float s) {
    return S.fog_far * (exp(FOG_SLICE_K * s / float(S.fog_vd)) - 1.0f) / (exp(FOG_SLICE_K) - 1.0f);
}
float fog_slice_of(float t) {
    return float(S.fog_vd) / FOG_SLICE_K * log(1.0f + t / S.fog_far * (exp(FOG_SLICE_K) - 1.0f));
}

// A froxel's w: which air it holds (fog_air index + 1) and how many frames are in
// it; 0 is an empty froxel.
float fog_tag(uint air, float len) {
    return float(air + 1u) * FOG_TAG + len;
}

float4 fog_load(device const half4* vol, uint i) {
    const auto v = float4(vol[i]);
    return float4(v.xyz / FOG_HALF, v.w);
}
half4 fog_pack(float4 v) {
    return half4(float4(min(v.xyz * FOG_HALF, 65000.0f), v.w));
}

// One slice of the volume read bilinearly at c, from the froxels that hold
// `want`'s air (index + 1): sums and, in wsum, their weight. w is the history length.
float4 fog_slice_at(uint set, float2 c, int z, uint want, thread float& wsum) {
    const auto dim = int3(int(S.fog_vw), int(S.fog_vh), int(S.fog_vd));
    const auto vol = S.fog_vol + set * S.fog_vw * S.fog_vh * S.fog_vd;
    const auto c0 = floor(c);
    const auto f = c - c0;
    auto sum = float4(0.0f);
    wsum = 0.0f;
    for (auto k = 0; k < 4; k = k + 1) {
        const auto e = int2(k & 1, k >> 1);
        const auto b = clamp(int3(int2(c0) + e, z), int3(0), dim - 1);
        const auto v = fog_load(vol, uint((b.z * dim.y + b.y) * dim.x + b.x));
        if (uint(v.w / FOG_TAG) != want) {
            continue;
        }
        const auto w = (e.x == 1 ? f.x : 1.0f - f.x) * (e.y == 1 ? f.y : 1.0f - f.y);
        sum = sum + float4(v.xyz, v.w - FOG_TAG * float(want)) * w;
        wsum = wsum + w;
    }
    return sum;
}

// The volume read trilinearly at c (froxel centres at whole numbers), from the
// froxels that hold `want`'s air (index + 1; 0 takes the nearest froxel alone
// and returns its air). w is the mean history length, 0 if there was nothing to read.
float4 fog_vol_at(uint set, float3 c, thread uint& want) {
    if (want == 0u) {
        const auto dim = int3(int(S.fog_vw), int(S.fog_vh), int(S.fog_vd));
        const auto b = clamp(int3(floor(c + 0.5f)), int3(0), dim - 1);
        const auto v = fog_load(S.fog_vol + set * S.fog_vw * S.fog_vh * S.fog_vd, uint((b.z * dim.y + b.y) * dim.x + b.x));
        want = uint(v.w / FOG_TAG);
        return want == 0u ? float4(0.0f) : float4(v.xyz, v.w - FOG_TAG * float(want));
    }
    const auto z = floor(c.z);
    auto wa = 0.0f;
    auto wb = 0.0f;
    const auto a = fog_slice_at(set, c.xy, int(z), want, wa);
    const auto b = fog_slice_at(set, c.xy, int(z) + 1, want, wb);
    const auto w = mix(wa, wb, c.z - z);
    return w > 1.0e-3f ? mix(a, b, c.z - z) / w : float4(0.0f);
}

// Where a point in front of the camera was in last frame's volume. Points beyond
// a portal are given where they appear to be, straight ahead: a portal moves the
// air behind it as rigidly as anything else in view.
// d is the point's offset from last frame's camera.
bool fog_was_at(float3 d, thread float3& c) {
    const auto pz = dot(d, S.fog_prev[1].xyz);
    if (pz <= 1.0e-4f) {
        return false;
    }
    const auto u = dot(d, S.fog_prev[2].xyz) / pz / (params.aspect * params.fov_scale);
    const auto v = dot(d, S.fog_prev[3].xyz) / pz / params.fov_scale;
    if (abs(u) > 1.0f || abs(v) > 1.0f) {
        return false;
    }
    const auto px = float2((u * 0.5f + 0.5f) * float(params.width), (0.5f - v * 0.5f) * float(params.height));
    c = float3(px / float(S.fog_tile), fog_slice_of(length(d))) - 0.5f;
    return c.z < float(S.fog_vd);
}

// One column of the volume.
void fog_fill(uint3 gid) {
    if (S.fog_on == 0u || S.fog_vol == nullptr || gid.x >= S.fog_vw || gid.y >= S.fog_vh) {
        return;
    }
    const auto tile = float(S.fog_tile);
    const auto ro = params.cam_pos.xyz;
    const auto seed = (gid.x * 73856093u) ^ (gid.y * 19349663u);
    // Low-discrepancy in time, so a froxel's samples spread over it evenly.
    const auto ph = float(S.fog_frame & 1023u);
    const auto j = fract(float2(grain_u01(seed), grain_u01(seed ^ 0x2545f491u)) + ph * float2(0.7548777f, 0.5698403f));
    const auto at = float2(gid.xy) * tile;
    // Along one of the column's pixels whose way the frame has recorded.
    const auto q = min((gid.xy * S.fog_tile + uint2(j * tile)) / S.fog_res, uint2(S.fog_w, S.fog_h) - 1u);
    const auto dir = primary_ray(q * S.fog_res).xyz;
    const auto mid = pixel_ray_dir(at.x, at.y, 0.5f * tile, 0.5f * tile);
    const auto set = S.fog_frame & 1u;
    const auto layer = S.fog_vw * S.fog_vh;
    if (!fog_ahead(ro, mid, -1.0f)) {
        for (auto z = 0u; z < S.fog_vd; z = z + 1u) {
            S.fog_vol[(set * S.fog_vd + z) * layer + gid.y * S.fog_vw + gid.x] = half4(0.0h);
        }
        return;
    }
    const auto P = fog_path(ro, dir, q);
    const auto step = ro - S.fog_prev[0].xyz;
    const auto moved = length(step);
    // With the camera at rest every froxel is where it was, and reads only itself.
    auto c_far = float3(0.0f);
    const auto still = moved < 1.0e-6f && fog_was_at(mid, c_far) &&
                       all(abs(c_far.xy - float2(gid.xy)) < 1.0e-2f);
    // The run the ray is in, out of P: thread memory is slow to read per froxel.
    auto seg = 0u;
    const auto runs = P.n;
    const auto t_end = P.t_end;
    auto run_o = P.o[0];
    auto run_d = P.d[0];
    auto run_t0 = P.t0[0];
    auto run_t1 = P.t1[0];
    auto run_air = P.air[0];
    auto run_sigma = runs != 0u ? S.fog_air[run_air].sigma : 0.0f;
    // Slice boundary z and the middle after it: fog_slice_t by its own recurrence.
    const auto grow = exp(FOG_SLICE_K / float(S.fog_vd));
    const auto scale = S.fog_far / (exp(FOG_SLICE_K) - 1.0f);
    auto e = 1.0f;
    for (auto z = 0u; z < S.fog_vd; z = z + 1u, e = e * grow) {
        const auto t_mid = scale * (e * sqrt(grow) - 1.0f);
        const auto zs = seed ^ (z * 83492791u);
        const auto t = scale * (e * exp(FOG_SLICE_K / float(S.fog_vd) * fract(grain_u01(zs) + ph * 0.6180340f)) - 1.0f);
        while (seg + 1u < runs && t >= run_t1) {
            seg = seg + 1u;
            run_o = P.o[seg];
            run_d = P.d[seg];
            run_t0 = P.t0[seg];
            run_t1 = P.t1[seg];
            run_air = P.air[seg];
            run_sigma = S.fog_air[run_air].sigma;
        }
        // Behind a surface, or in clear air, there is no new sample: the froxel
        // keeps what it had, so the haze is there when the camera moves round.
        const auto air_here = t < t_end && run_sigma > 0.0f;
        auto tag = air_here ? run_air + 1u : 0u;
        auto was = float4(0.0f);
        auto c = float3(0.0f);
        if (S.fog_reset != 0u) {
        } else if (still) {
            const auto v = fog_load(S.fog_vol, ((set ^ 1u) * S.fog_vd + z) * layer + gid.y * S.fog_vw + gid.x);
            const auto had = uint(v.w / FOG_TAG);
            if (had != 0u && (tag == 0u || tag == had)) {
                tag = had;
                was = float4(v.xyz, v.w - FOG_TAG * float(had));
            }
        } else if (fog_was_at(step + mid * t_mid, c)) {
            // Hidden froxels read one of the eight, drawn by its weight: always the
            // nearest would drag the haze along with the camera.
            const auto n = float3(grain_u01(zs ^ S.fog_frame), grain_u01(zs ^ S.fog_frame ^ 0x51ed270bu),
                                  grain_u01(zs ^ S.fog_frame ^ 0xb5297a4du)) - 0.5f;
            was = fog_vol_at(set ^ 1u, tag == 0u ? c + n : c, tag);
        }
        auto out = float4(0.0f);
        // Every other slice each frame, the same ones in every column so that the
        // whole group skips together; a froxel with nothing in it cannot wait.
        const auto fresh = air_here && (((z + S.fog_frame) & 1u) == 0u || was.w < 2.0f);
        if (fresh) {
            const auto p = run_o + run_d * (t - run_t0);
            const auto l = fog_sample(p, run_d, S.fog_air[run_air], zs ^ (S.fog_frame * 2654435761u));
            const auto keep = 0.5f * FOG_STAB_ANGLE * t_mid / max(moved, 1.0e-6f);
            const auto len = min(was.w + 1.0f, clamp(keep, FOG_STAB_MOVE, FOG_STAB));
            out = float4(mix(was.xyz, l, 1.0f / len), fog_tag(run_air, len));
        } else if (was.w > 0.0f) {
            out = float4(was.xyz, fog_tag(tag - 1u, air_here ? was.w : max(was.w - 0.25f, 0.5f)));
        }
        if (!fxq_finite(out.xyz)) {
            out = float4(0.0f);
        }
        S.fog_vol[(set * S.fog_vd + z) * layer + gid.y * S.fog_vw + gid.x] = fog_pack(out);
    }
}

// Smooths the volume across the view for fog_march: a froxel's own samples are few,
// and what noise they leave is as big as the froxel, which reads as blotches. Each
// froxel is weighed by the samples behind it and mixes only with the same air. The
// result goes to sets of its own: the history itself stays unblurred, or it would
// spread a little further every frame.
void fog_blur(uint3 gid, uint from, uint to, int2 step) {
    if (S.fog_on == 0u || S.fog_vol == nullptr || gid.x >= S.fog_vw || gid.y >= S.fog_vh) {
        return;
    }
    const auto dim = int2(int(S.fog_vw), int(S.fog_vh));
    const auto layer = S.fog_vw * S.fog_vh;
    const auto here = int2(gid.xy);
    for (auto z = 0u; z < S.fog_vd; z = z + 1u) {
        const auto src = S.fog_vol + (from * S.fog_vd + z) * layer;
        const auto v = float4(src[gid.y * S.fog_vw + gid.x]);
        auto out = v;
        const auto air = uint(v.w / FOG_TAG);
        if (air != 0u) {
            const auto len = v.w - FOG_TAG * float(air);
            auto w = FOG_BLUR[0] * len;
            auto sum = v.xyz * w;
            for (auto i = 1; i <= FOG_BLUR_R; i = i + 1) {
                for (auto s = -1; s <= 1; s = s + 2) {
                    const auto q = here + step * (i * s);
                    if (any(q < int2(0)) || any(q >= dim)) {
                        continue;
                    }
                    const auto n = float4(src[uint(q.y) * S.fog_vw + uint(q.x)]);
                    if (uint(n.w / FOG_TAG) != air) {
                        continue;
                    }
                    const auto nw = FOG_BLUR[i] * (n.w - FOG_TAG * float(air));
                    sum = sum + n.xyz * nw;
                    w = w + nw;
                }
            }
            out = float4(sum / max(w, 1.0e-6f), v.w);
        }
        S.fog_vol[(to * S.fog_vd + z) * layer + gid.y * S.fog_vw + gid.x] = half4(out);
    }
}
void fog_blur_h(uint3 gid) { fog_blur(gid, S.fog_frame & 1u, 2u, int2(1, 0)); }
void fog_blur_v(uint3 gid) { fog_blur(gid, 2u, 3u, int2(0, 1)); }

// One quarter-resolution texel of the result: the volume summed along the ray.
void fog_march(uint3 gid) {
    if (S.fog_on == 0u || S.fog_tex == nullptr || gid.x >= S.fog_w || gid.y >= S.fog_h) {
        return;
    }
    const auto p = min(gid.xy * max(S.fog_res, 1u), uint2(params.width - 1u, params.height - 1u));
    const auto pr = primary_ray(p);
    // Through a pane, however far the ray gets.
    const auto pane = primary_glass(p);
    const auto far = pane ? -1.0f : pr.w;
    if (!fog_ahead(params.cam_pos.xyz, pr.xyz, far)) {
        S.fog_tex[gid.y * S.fog_w + gid.x] = float4(0.0f, 0.0f, 0.0f, 1.0f);
        return;
    }
    const auto P = fog_path(params.cam_pos.xyz, pr.xyz, gid.xy);
    const auto col = (float2(p) + 0.5f + primary_jit(p)) / float(S.fog_tile) - 0.5f;
    const auto set = 3u; // fog_blur_v's
    auto acc = float3(0.0f);
    auto T = 1.0f;
    // What the pixel itself is dimmed by: the air before the pane, if there is one.
    // Behind it ray_color dims what comes through (fog_clear).
    const auto t_dim = pane ? pr.w : T_MISS;
    auto dim = 1.0f;
    for (auto s = 0u; s < P.n; s = s + 1u) {
        const auto run_air = P.air[s];
        const auto run_t1 = P.t1[s];
        const auto air = S.fog_air[run_air];
        if (air.sigma <= 0.0f) {
            continue;
        }
        const auto want = run_air + 1u;
        auto l = float3(0.0f);
        auto t = P.t0[s];
        // The two slices around the last sample. A ray stays in its column, so the
        // next step needs one new slice, not two.
        auto za = -100;
        auto a0 = float4(0.0f);
        auto a1 = float4(0.0f);
        auto w0 = 0.0f;
        auto w1 = 0.0f;
        for (auto k = 0u; k <= S.fog_vd && t < run_t1; k = k + 1u) {
            auto tn = min(fog_slice_t(floor(fog_slice_of(t) + 1.0e-3f) + 1.0f), run_t1);
            if (t < t_dim) {
                tn = min(tn, t_dim);
            }
            const auto cz = fog_slice_of(0.5f * (t + tn)) - 0.5f;
            const auto z0 = int(floor(cz));
            if (z0 != za) {
                if (z0 == za + 1) {
                    a0 = a1;
                    w0 = w1;
                } else {
                    a0 = fog_slice_at(set, col, z0, want, w0);
                }
                a1 = fog_slice_at(set, col, z0 + 1, want, w1);
                za = z0;
            }
            const auto w = mix(w0, w1, cz - float(z0));
            if (w > 1.0e-3f) {
                l = mix(a0.xyz, a1.xyz, cz - float(z0)) / w;
            }
            const auto a = exp(-air.sigma * (tn - t));
            acc = acc + T * (1.0f - a) / air.sigma * air.scatter.xyz * l;
            T = T * a;
            dim = t < t_dim ? T : dim;
            t = max(tn, t + 1.0e-4f);
        }
        if (s + 1u == P.n && P.t_end >= S.fog_far && P.air[s] < CELL_MAX) {
            // Past the volume: the same air, as far as anything can be seen.
            const auto a = exp(-air.sigma * max(air.t_vis - S.fog_far, 0.0f));
            acc = acc + T * (1.0f - a) / air.sigma * air.scatter.xyz * l;
            T = T * a;
        }
    }
    S.fog_tex[gid.y * S.fog_w + gid.x] = float4(acc, pane ? dim : T);
}

// How far the haze in front of pixel p goes: to its surface, or the volume's end.
float fog_depth(uint2 p) {
    const auto t = primary_ray_t(p);
    return t < 0.0f ? S.fog_far : min(t, S.fog_far);
}

// The fog's bilinear read for a full-resolution pixel: the texel grid covers
// the frame at one sample per 2x2 pixels, so a pixel centre sits at
// (px + 0.5) / 2 - 0.5 in texel coordinates. Texels that reached another depth
// count for almost nothing: a sky pixel with a roof's short, thin haze over it
// kept its full brightness, and drew a bright line round every building.
float4 fog_lookup(uint2 px) {
    const auto here = fog_depth(px);
    const auto res = max(to_i32(S.fog_res), 1);
    const auto fw = to_i32(S.fog_w);
    const auto fh = to_i32(S.fog_h);
    const auto uv = (float2(px) + 0.5f) / float(res) - 0.5f;
    const auto b0 = int2(floor(uv));
    const auto f = uv - floor(uv);
    auto sum = float4(0.0f);
    auto total = 0.0f;
    for (auto dy = 0; dy <= 1; dy = dy + 1) {
        for (auto dx = 0; dx <= 1; dx = dx + 1) {
            const auto b = clamp(b0 + int2(dx, dy), int2(0), int2(fw - 1, fh - 1));
            // The pixel fog_march traced for this texel.
            const auto q = min(uint2(b * res), uint2(params.width - 1u, params.height - 1u));
            const auto there = fog_depth(q);
            const auto off = (there - here) / max(min(there, here), 1.0e-3f);
            const auto w = ((dx == 1 ? f.x : 1.0f - f.x) * (dy == 1 ? f.y : 1.0f - f.y) + 1.0e-3f) / (FOG_EDGE + off * off);
            sum = sum + S.fog_tex[b.y * fw + b.x] * w;
            total = total + w;
        }
    }
    return sum / total;
}

void write_pixel(uint2 gid, float3 col) {
    // Fog last, on the pixel's final radiance: one bilinear read of the
    // quarter-resolution in-scatter. Every writer of the frame goes through
    // here (main, the AA resolve, the soft-shadow pass), so the fog cannot be
    // applied twice or skipped at one of them.
    if (S.fog_on != 0u && S.fog_tex != nullptr) {
        const auto fog = fog_lookup(gid);
        col = col * fog.w + fog.xyz;
    }
    if (S.taa_on != 0u) {
        // MetalFX AA in linear light: the colour as traced, before grain,
        // tonemap, dither and quantization, which taa_post applies to the
        // resolved frame. Applied before it, MetalFX averaged the dither
        // away as noise and resolved an already-posterized frame.
        S.taa_in.write(float4(col, 1.0), gid);
        return;
    }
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
    const auto jit = taa_jitter();
    auto dir0 = pixel_ray_dir(gx, gy, 0.5 + jit.x, 0.5 + jit.y);
    if (S.taa_on != 0u && S.taa_stable != 0u) {
        lobe_dir0 = pixel_ray_dir(gx, gy, 0.5, 0.5);
        // The jitter is only there to find where a surface's edge crosses the
        // pixel. Where the jittered ray lands on the same surface as the
        // centre's, there is no edge, and shading the centre leaves the colour
        // independent of the phase: one ray a frame swung a glossy reflection
        // across a light, and MetalFX kept each phase as new content.
        if ((S.taa_stable & 3u) >= 2u && any(jit != float2(0.0))) {
            ray_mask = (S.trail_ab & 1u) != 0u ? RT_MASK_STATIC : 0xffu;
            const auto hj = nearest_hit(ro, dir0);
            const auto hc = nearest_hit(ro, lobe_dir0);
            ray_mask = 0xffu;
            primary_pre = hj;
            if (taa_same_surface(hj, hc)) {
                dir0 = lobe_dir0;
                primary_pre = hc;
            }
            primary_pre_ok = true;
        }
    }
    const auto idx = pixel_index(gid.x, gid.y);
    if (S.sv_write != 0u) {
        sv_dst = idx;
        if ((S.sv_write & 2u) != 0u) {
            sv2_dst = idx;
        }
    }
    q_on = S.sq_cap != 0u;
    const auto tr = ray_color(ro, dir0, select(GLOSS_IF_SHARP, GLOSS_ALWAYS, lead));
    if (q_on) {
        S.sq_head[idx] = q_head;
    }
    q_on = false;
    if (sv_dst != 0xffffffffu) {
        // No diffuse hit of its own (sky, emitters, a lobe cut short): nothing
        // for next frame to reuse here.
        S.sv_geo[(S.sv_frame & 1u) * S.sv_px + idx] = SvGeo{packed_float3(0.0f), SV_NO_SURFACE << SV_COUNT_SHIFT};
        sv_dst = 0xffffffffu;
    }
    if (sv2_dst != 0xffffffffu) {
        S.sv_geo[((S.sv_frame & 1u) + 2u) * S.sv_px + idx] = SvGeo{packed_float3(0.0f), SV_NO_SURFACE << SV_COUNT_SHIFT};
        sv2_dst = 0xffffffffu;
    }

    prof_inc(PROF_BVH_STEPS, bvh_steps_acc);
    prof_inc(PROF_PRIM_TESTS, prim_tests_acc);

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
        aux.bounce_alb = tr.bounce_alb;
        // A recorded hit (ray_color, thru_recorded) keeps its slots.
        if (!thru_recorded) {
            aux.bounce = tr.bounce;
            aux.bounce_h = tr.bounce;
            const auto n_samp = select(-1.0f, 0.0f, bounce_traced(g2));
            aux.bounce_len = n_samp;
            aux.bounce_len_h = n_samp;
        }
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
    // shadow_apply adds to it too.
    if (params.adaptive_aa != 0u || soft || filt || bfilt || q_head != 0xffffffffu) {
        S.hdr_pixels[idx] = float4(col, display_luma(col));
    }
    if (params.adaptive_aa != 0u) {
        S.aa_hits[idx] = pack_hit(tr.primary);
    }
    if (S.motion_ws != nullptr) {
        auto mo = float3(0.0);
        if (tr.primary.idx != 0xffffffffu) {
            const auto php = ro + dir0 * tr.primary.t;
            mo = hit_prev_pos(tr.primary, php) - php;
        }
        // w: the primary hit's distance along dir0 (-1: none), negated past
        // -1 when dir0 was the pixel centre's ray (primary_ray).
        auto w = -1.0f;
        if (tr.primary.idx != 0xffffffffu) {
            w = all(dir0 == lobe_dir0) ? -1.0f - tr.primary.t : tr.primary.t;
            // Its lowest bit: that was glass (primary_glass).
            const auto pane = tr.primary.kind == 0u && S.prims[tr.primary.idx].info.y == MAT_GLASS;
            w = as_type<float>((as_type<uint>(w) & ~1u) | select(0u, 1u, pane));
        }
        S.motion_ws[idx] = float4(mo, w);
    }
    if (S.fog_on != 0u && all(g2 % S.fog_res == 0u)) {
        S.fog_way[g2.y / S.fog_res * S.fog_w + g2.x / S.fog_res] = tr.way;
    }
    if (soft || filt || bfilt || bon) {
        S.shadow_aux[idx] = aux;
    }
    write_pixel(g2, col);
    heat_flush(idx, PROF_HEAT_MAIN);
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
    // One tap per pixel when the comb is wider than the radius: 33 taps over
    // a few pixels' radius rounded onto the same pixels, each a read of a
    // 288-byte record. Same kernel shape, without the duplicates: -0.5 ms on
    // office-sunset's glossy sphere view (2026-10-29), image unchanged.
    const auto ntaps = min(REFL_TAPS, 2u * uint(ceil(r_max)) + 1u);
    for (auto i = 0u; i < ntaps; i = i + 1u) {
        const auto o = (float(i) / float(ntaps - 1u) * 2.0 - 1.0) * r_max;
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
        // One tap per pixel when the comb is wider than the radius: 33 taps over
        // a few pixels' radius rounded onto the same pixels, each a read of a
        // 288-byte record. Same kernel shape, without the duplicates.
        const auto ntaps = min(REFL_TAPS, 2u * uint(ceil(r_max)) + 1u);
        for (auto i = 0u; i < ntaps; i = i + 1u) {
            const auto o = (float(i) / float(ntaps - 1u) * 2.0 - 1.0) * r_max;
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
            const auto h = bounce_history(pr, aux);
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
                    const auto alpha = max(params.bounce_filt.x, 1.0 / (len + 1.0));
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
    auto new_len = len + 1.0;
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
    // A moving body's pixels take the moving bodies' denoiser (fxm_out): the
    // static one's image under it is the surface behind (bounce_quarter).
    const auto mov = S.fxq_behind != 0u && fxq_on_mover(int2(gid.xy));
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
            if (mov) {
                irr = S.fxm_out.read(bq).xyz;
            }
            any_sum = any_sum + irr * w;
            any_w = any_w + w;
            // The tap's normal and depth from shadow_pack's dense copy when it
            // ran (it now precedes bounce_resolve): consecutive taps share
            // cache lines instead of each touching a 288-byte record.
            auto same = false;
            if (params.soft_shadows != 0u) {
                const auto tg = S.sf_geo[pixel_index(uint(tp.x), uint(tp.y))];
                same = tg.w > 0.0 && shadow_same_surface_g(me, tg, tp.x, tp.y, ndv0);
            } else {
                const auto t = S.shadow_aux[pixel_index(uint(tp.x), uint(tp.y))];
                same = t.depth > 0.0 && shadow_same_surface(me, t, tp.x, tp.y, ndv0);
            }
            if (same) {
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

// A proxy's ellipsoid in its primitive's own frame: centre c, semi-axes ax.
// A box or cylinder becomes the ellipsoid with its silhouette area
// (DYN_PROXY_SCALE). false for kinds that get no proxy.
bool dyn_proxy_shape(Prim pr, thread float3& c, thread float3& ax) {
    const auto kind = pr.info.x;
    if (kind == PRIM_BOX) {
        c = 0.5f * (pr.geo_a.xyz + pr.geo_b.xyz);
        ax = 0.5f * DYN_PROXY_SCALE * (pr.geo_b.xyz - pr.geo_a.xyz);
    } else if (kind == PRIM_CYLINDER) {
        const auto r = max(pr.geo_a.z, pr.geo_b.y);
        c = float3(pr.geo_a.x, 0.5f * (pr.geo_a.w + pr.geo_b.x), pr.geo_a.y);
        ax = float3(r, 0.5f * DYN_PROXY_SCALE * (pr.geo_b.x - pr.geo_a.w), r);
    } else if (kind == PRIM_SPHERE) {
        c = pr.geo_a.xyz;
        ax = float3(pr.geo_a.w);
    } else {
        return false;
    }
    ax = max(ax, float3(1e-4f));
    return true;
}

// The proxy's centre in world space.
float3 dyn_proxy_center(Prim pr, float3 c) {
    if ((pr.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        return xf_to_world_point(pr, c);
    }
    return c;
}

// The cosine-weighted share of the hemisphere over p (normal n) that a
// proxy's ellipsoid covers. Scaled to a unit sphere, a sphere at angular
// radius alpha and angle theta from the normal covers cos(theta) *
// sin^2(alpha) of it. A point inside is the body's own surface and gets 0, as
// does anything facing away.
float dyn_proxy_share(Prim pr, float3 c, float3 ax, float3 p, float3 n) {
    auto lp = p;
    auto ln = n;
    if ((pr.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        lp = xf_to_local_point(pr, p);
        ln = xf_to_local_dir(pr, n);
    }
    const auto d = (c - lp) / ax;
    const auto dist2 = dot(d, d);
    if (dist2 <= 1.0f) {
        return 0.0f;
    }
    // A normal goes through the inverse scale's transpose: times ax.
    const auto cosv = dot(normalize(ln * ax), d) * rsqrt(dist2);
    return max(cosv, 0.0f) / dist2;
}

// One of a proxy probe's rays (Scene.dyn_probe), from bounce_quarter's
// thread lin: proxy lin / DYN_PROBE_RAYS, ray lin % DYN_PROBE_RAYS. It skips
// every moving primitive, its own body included, so the probe sees what the
// body hides.
void dyn_probe_ray(uint lin) {
    if (S.dyn_probe == nullptr || S.dyn_proxy == nullptr) {
        return;
    }
    const auto j = lin / DYN_PROBE_RAYS;
    if (j >= S.dyn_proxy_n) {
        return;
    }
    const auto k = lin % DYN_PROBE_RAYS;
    const auto pr = S.prims[S.dyn_proxy[j].x];
    auto c = float3(0.0);
    auto ax = float3(1.0);
    if (!dyn_proxy_shape(pr, c, ax)) {
        return;
    }
    const auto o = dyn_proxy_center(pr, c);
    // Spherical Fibonacci direction k of DYN_PROBE_RAYS.
    const auto z = 1.0f - (2.0f * float(k) + 1.0f) / float(DYN_PROBE_RAYS);
    const auto r = sqrt(max(1.0f - z * z, 0.0f));
    const auto phi = float(k) * 2.39996323f;
    const auto d = float3(r * cos(phi), z, r * sin(phi));
    ray_skip_u = 0.0f;
    const auto lo = bounce_ray_hit(o, d, float3(1.0f), 0x9e3779b9u * (k + 1u)).lo;
    ray_skip_u = -1.0f;
    const auto bin = uint2(min(dyn_oct(d) * float(DYN_PROBE_RES), float2(float(DYN_PROBE_RES) - 0.5f)));
    const auto base = ((j * DYN_PROBE_RES + bin.y) * DYN_PROBE_RES + bin.x) * 4u;
    atomic_fetch_add_explicit(&S.dyn_probe[base + 0u], lo.x, memory_order_relaxed);
    atomic_fetch_add_explicit(&S.dyn_probe[base + 1u], lo.y, memory_order_relaxed);
    atomic_fetch_add_explicit(&S.dyn_probe[base + 2u], lo.z, memory_order_relaxed);
    atomic_fetch_add_explicit(&S.dyn_probe[base + 3u], 1.0f, memory_order_relaxed);
}

// Octahedral map of a unit direction onto [0,1]^2, +y in the middle.
float2 dyn_oct(float3 d) {
    auto p = d.xz / (abs(d.x) + abs(d.y) + abs(d.z));
    if (d.y < 0.0f) {
        const auto s = float2(select(-1.0f, 1.0f, p.x >= 0.0f), select(-1.0f, 1.0f, p.y >= 0.0f));
        p = (1.0f - abs(p.yx)) * s;
    }
    return p * 0.5f + 0.5f;
}

// One bin of proxy j's probe: mean radiance, and whether any ray landed.
float4 dyn_probe_bin(uint j, int2 b) {
    const auto c = clamp(b, int2(0), int2(int(DYN_PROBE_RES) - 1));
    const auto base = ((j * DYN_PROBE_RES + uint(c.y)) * DYN_PROBE_RES + uint(c.x)) * 4u;
    const auto n = atomic_load_explicit(&S.dyn_probe[base + 3u], memory_order_relaxed);
    if (n <= 0.0f) {
        return float4(0.0f);
    }
    return float4(atomic_load_explicit(&S.dyn_probe[base + 0u], memory_order_relaxed),
                  atomic_load_explicit(&S.dyn_probe[base + 1u], memory_order_relaxed),
                  atomic_load_explicit(&S.dyn_probe[base + 2u], memory_order_relaxed), n) / n;
}

// Proxy j's probe looked up along w, bilinear over the bins that have rays:
// the radiance its body hides from a point that sees it in direction w.
float3 dyn_probe_at(uint j, float3 w) {
    const auto uv = dyn_oct(w) * float(DYN_PROBE_RES) - 0.5f;
    const auto b0 = int2(floor(uv));
    const auto f = uv - floor(uv);
    auto sum = float3(0.0);
    auto wsum = 0.0f;
    for (auto dy = 0; dy <= 1; dy = dy + 1) {
        for (auto dx = 0; dx <= 1; dx = dx + 1) {
            const auto v = dyn_probe_bin(j, b0 + int2(dx, dy));
            const auto wt = (dx == 1 ? f.x : 1.0f - f.x) * (dy == 1 ? f.y : 1.0f - f.y) * v.w;
            sum = sum + v.xyz * wt;
            wsum = wsum + wt;
        }
    }
    return wsum > 0.0f ? sum / wsum : float3(0.0f);
}

// The bounce irradiance the moving bodies would block at p (normal n), in the
// bounce's own units (mean cosine-weighted radiance): bounce rays skip them
// (Scene.dyn_fade), so what comes out of the denoiser is the scene without
// them, and this puts their shadow back. Each proxy blocks its share of the
// hemisphere (dyn_proxy_share) times the light its probe saw coming from
// behind it. Recomputed every frame and never filtered, so it moves with the
// body exactly.
float3 dyn_proxy_blocked(float3 p, float3 n, float3 irr_here) {
    auto sum = float3(0.0);
    for (auto i = 0u; i < S.dyn_proxy_n; i = i + 1u) {
        const auto e = S.dyn_proxy[i];
        const auto pr = S.prims[e.x];
        auto c = float3(0.0);
        auto ax = float3(1.0);
        if (!dyn_proxy_shape(pr, c, ax)) {
            continue;
        }
        const auto share = dyn_proxy_share(pr, c, ax, p, n);
        if (share <= DYN_PROXY_MIN_SHARE) {
            continue;
        }
        // A negative weight asks for the isotropic form: the share of the
        // pixel's own irradiance, as if light came equally from everywhere.
        const auto wt = as_type<float>(e.y);
        if (wt < 0.0f) {
            sum = sum + min(share * -wt, 1.0f) * irr_here;
            continue;
        }
        // Up close a body fills a wide cone, and what it hides is the light
        // across all of it, not just behind its centre (from the floor beside
        // a block, the centre is the ceiling; the block also hides the bright
        // wall). So the probe is averaged toward the centre and six points
        // at DYN_PROXY_SPREAD of each semi-axis.
        auto lit = dyn_probe_at(i, normalize(dyn_proxy_center(pr, c) - p));
        for (auto a = 0u; a < 3u; a = a + 1u) {
            auto off = float3(0.0f);
            off[a] = DYN_PROXY_SPREAD * ax[a];
            lit = lit + dyn_probe_at(i, normalize(dyn_proxy_center(pr, c + off) - p));
            lit = lit + dyn_probe_at(i, normalize(dyn_proxy_center(pr, c - off) - p));
        }
        sum = sum + min(share, 1.0f) * as_type<float>(e.y) * lit * (1.0f / 7.0f);
    }
    return sum;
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
    // Quarter-resolution mode (fx_on) hands back denoised quarter-
    // resolution *irradiance*, upsampled here onto this pixel's own surface;
    // the albedo goes back on at full resolution, so texture detail never went
    // through the quarter-resolution image.
    if (S.fx_on != 0u) {
        auto irr = fx_quarter_upsample(gid, aux);
        // The moving bodies' shadow, put back (dyn_proxy_blocked).
        if (S.dyn_proxy_n > 0u && S.dyn_probe != nullptr && aux.depth > 0.0) {
            const auto hp = params.cam_pos.xyz + primary_ray(gid.xy).xyz * aux.depth;
            irr = max(irr - dyn_proxy_blocked(hp, aux.normal, irr), float3(0.0));
        }
        radiance = select(float3(0.0), irr * aux.bounce_alb, aux.depth > 0.0);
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

// The same test against a tap's packed normal (xyz) and depth (w) from
// sf_geo: what the soft-shadow filter passes read instead of a whole record.
bool shadow_same_surface_g(ShadowAux me, float4 tg, int tx, int ty, float ndv0) {
    if (dot(tg.xyz, me.normal) < SHADOW_SOFTEN_MIN_DOT) {
        return false;
    }
    const auto v_tap = pixel_ray_dir(float(tx), float(ty), 0.5, 0.5);
    const auto denom = dot(me.normal, v_tap);
    if (abs(denom) < SHADOW_SOFTEN_MIN_DENOM) {
        return false;
    }
    const auto t_pred = me.depth * ndv0 / denom;
    return abs(tg.w - t_pred) <= me.depth * SHADOW_SOFTEN_DEPTH_REL;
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

// The index shadow_tap would read, for the packed sf_* buffers.
uint shadow_tap_idx(int x, int y) {
    const auto cx = to_u32(clamp(x, 0, to_i32(params.width) - 1));
    const auto cy = to_u32(clamp(y, 0, to_i32(params.height) - 1));
    return pixel_index(cx, cy);
}

// shadow_pack copies what the filter passes read from *neighbours* into small
// per-pixel buffers, so a tap costs 16-40 bytes instead of a 288-byte record:
// the horizontal passes read consecutive pixels, which now share cache lines.
// Runs before shadow_radius_h; the passes keep ShadowAux authoritative and
// add the packed copy of whatever the next pass reads.
void shadow_pack(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.shadow_aux[idx];
    S.sf_geo[idx] = float4(float3(me.normal), me.depth);
    S.sf_pen[idx] = float2(me.pen_px, me.pen_m);
    S.sf_frac[idx] = ShadowFracPair{me.frac, me.frac_m};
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
        const auto ti = shadow_tap_idx(tx, iy);
        if (!shadow_same_surface_g(me, S.sf_geo[ti], tx, iy, ndv0)) {
            continue;
        }
        const auto tpen = S.sf_pen[ti];
        // Compressed *before* the reach test. pen_px is stored raw and can
        // run to hundreds of pixels when an occluder sits near the light, so
        // an untamed value reaches everywhere and wins the maximum over the
        // whole row. Compressing first lets distance actually decide.
        if (lit) {
            const auto tp = min(shadow_radius(tpen.x), SHADOW_DILATE_OFFER_PX);
            r = max(r, tp * shadow_dilate_weight(abs(o), tp));
        }
        if (lit_m) {
            const auto tp_m = min(shadow_radius(tpen.y), SHADOW_DILATE_OFFER_PX);
            r_m = max(r_m, tp_m * shadow_dilate_weight(abs(o), tp_m));
        }
    }
    S.shadow_aux[idx].r_h = min(r, SHADOW_SOFTEN_MAX_PX);
    S.shadow_aux[idx].r_h_m = min(r_m, SHADOW_SOFTEN_MAX_PX);
    S.sf_r[idx] = float2(min(r, SHADOW_SOFTEN_MAX_PX), min(r_m, SHADOW_SOFTEN_MAX_PX));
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
        const auto ti = shadow_tap_idx(ix, ty);
        if (!shadow_same_surface_g(me, S.sf_geo[ti], ix, ty, ndv0)) {
            continue;
        }
        const auto tr = S.sf_r[ti];
        if (lit) {
            const auto tp = min(tr.x, SHADOW_DILATE_OFFER_PX);
            r = max(r, tp * shadow_dilate_weight(abs(o), tp));
        }
        if (lit_m) {
            const auto tp_m = min(tr.y, SHADOW_DILATE_OFFER_PX);
            r_m = max(r_m, tp_m * shadow_dilate_weight(abs(o), tp_m));
        }
    }
    S.shadow_aux[idx].pen_px = min(r, SHADOW_SOFTEN_MAX_PX);
    S.shadow_aux[idx].pen_m = min(r_m, SHADOW_SOFTEN_MAX_PX);
    S.sf_pen[idx] = float2(min(r, SHADOW_SOFTEN_MAX_PX), min(r_m, SHADOW_SOFTEN_MAX_PX));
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
        const auto ti = shadow_tap_idx(tx, ty);
        if (!shadow_same_surface_g(me, S.sf_geo[ti], tx, ty, ndv0)) {
            continue;
        }
        const auto u = abs(o) / reach;
        const auto w = 1.0 - u * u;
        // Horizontal reads radius_v's parked maxima (pen), vertical
        // soften_h's smoothed radii (r).
        const auto tvv = vertical ? S.sf_r[ti] : S.sf_pen[ti];
        auto tv = tvv.x;
        if (muted) {
            tv = tvv.y;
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
    S.sf_r[idx] = float2(r, r_m);
    auto fh = float3(me.frac);
    if (r >= 1.0) {
        fh = shadow_soften_gather_h(me, ix, iy, ndv0, r, false);
    }
    auto fh_m = float3(me.frac_m);
    if (r_m >= 1.0) {
        fh_m = shadow_soften_gather_h(me, ix, iy, ndv0, r_m, true);
    }
    S.shadow_aux[idx].frac_h = fh;
    S.shadow_aux[idx].frac_h_m = fh_m;
    S.sf_frac_h[idx] = ShadowFracPair{fh, fh_m};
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
    // One tap per pixel below SHADOW_SOFTEN_MAX_PX: the comb is sized to
    // step at most a pixel at the widest radius, so a narrower one lands
    // several taps on every pixel. Never skips one.
    const auto ntaps = min(SHADOW_SOFTEN_TAPS, 2u * uint(ceil(r)) + 1u);
    for (auto i = 0u; i < ntaps; i = i + 1u) {
        const auto o = (float(i) / float(ntaps - 1u) * 2.0 - 1.0) * r;
        const auto tx = shadow_clamp_x(ix + to_i32(rint(o)));
        const auto ti = shadow_tap_idx(tx, iy);
        if (!shadow_same_surface_g(me, S.sf_geo[ti], tx, iy, ndv0)) {
            continue;
        }
        const auto u = abs(o) / r;
        const auto w = 1.0 - u * u;
        const auto tfp = S.sf_frac[ti];
        auto tf = float3(tfp.a);
        if (muted) {
            tf = float3(tfp.m);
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
    // One tap per pixel below SHADOW_SOFTEN_MAX_PX: the comb is sized to
    // step at most a pixel at the widest radius, so a narrower one lands
    // several taps on every pixel. Never skips one.
    const auto ntaps = min(SHADOW_SOFTEN_TAPS, 2u * uint(ceil(r)) + 1u);
    for (auto i = 0u; i < ntaps; i = i + 1u) {
        const auto o = (float(i) / float(ntaps - 1u) * 2.0 - 1.0) * r;
        const auto ty = shadow_clamp_y(iy + to_i32(rint(o)));
        const auto ti = shadow_tap_idx(ix, ty);
        if (!shadow_same_surface_g(me, S.sf_geo[ti], ix, ty, ndv0)) {
            continue;
        }
        const auto u = abs(o) / r;
        const auto w = 1.0 - u * u;
        const auto tfp = S.sf_frac_h[ti];
        auto tf = float3(tfp.a);
        if (muted) {
            tf = float3(tfp.m);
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
    const auto col = supersample_edge(float(px.x), float(px.y), S.hdr_pixels[idx].xyz, aa_task_tap(task), idx, task);
    write_pixel(px, col);
    heat_flush(idx, PROF_HEAT_AA);
}

// --- MetalFX --------------------------------------------------------------------

// bounce_reproject, through the previous camera the host hands MetalFX.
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

// bounce_quarter is the quarter-resolution MetalFX bounce (fx_on): one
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
// Whether the surface at full-resolution pixel p moved this frame: a moving
// body. trace_main's world motion for static geometry is rounding noise
// (hit_prev_pos re-anchors the point), under 1e-5; FXQ_MOVER_MIN is well
// above that and well below any visible motion.
bool fxq_on_mover(int2 p) {
    if (S.motion_ws == nullptr || p.x < 0 || p.y < 0 || p.x >= int(params.width) || p.y >= int(params.height)) {
        return false;
    }
    const auto m = S.motion_ws[pixel_index(uint(p.x), uint(p.y))].xyz;
    return dot(m, m) > FXQ_MOVER_MIN * FXQ_MOVER_MIN;
}

// The moving bodies' denoiser's G-buffer for quarter texel q (bounce_quarter):
// a texel on a moving body gets the body's own surface, bounce and motion;
// every other texel the same as the static denoiser (fx_*), or nothing with
// fxq_mov_only. Its reactive mask is written here only for the body's texels;
// bounce_quarter writes the rest with its own.
void fxq_write_mov(uint2 q, int2 p, bool in_screen, bool behind, float3 own_irr, float own_depth, float3 own_n,
                   float3 dir, float2 jit, int2 k, float3 irr, bool has, float dz, float2 mv, float3 n, bool fresh) {
    const auto ro = params.cam_pos.xyz;
    if (behind) {
        const auto ohp = ro + dir * own_depth;
        const auto oz = max(dot(ohp - ro, params.fwd.xyz), FX_NEAR);
        const auto a = -FX_NEAR / (FX_FAR - FX_NEAR);
        const auto b = FX_NEAR * FX_FAR / (FX_FAR - FX_NEAR);
        // The body's point last frame, through last frame's camera: its
        // history follows the body.
        const auto prev = fx_reproject(ohp + pixel_motion(pixel_index(uint(p.x), uint(p.y))));
        auto omv = float2(0.0f);
        if (prev.z > 0.0f) {
            omv = prev.xy / float2(k) - (float2(p) + 0.5f + select(jit, primary_jit(uint2(p)), in_screen)) / float2(k);
        }
        S.fxm_color.write(float4(own_irr, 1.0f), q);
        S.fxm_depth.write(float4(clamp(a + b / oz, 0.0f, 1.0f)), q);
        S.fxm_motion.write(float4(omv, 0.0f, 0.0f), q);
        S.fxm_normal.write(float4(own_n, 0.0f), q);
        S.fxm_diffuse.write(float4(1.0f), q);
        S.fxm_reactive.write(float4(select(0.0f, 1.0f, prev.z <= 0.0f)), q);
    } else if (S.fxq_mov_only != 0u) {
        S.fxm_color.write(float4(0.0f), q);
        S.fxm_depth.write(float4(0.0f), q);
        S.fxm_motion.write(float4(0.0f), q);
        S.fxm_normal.write(float4(0.0f), q);
        S.fxm_diffuse.write(float4(0.0f, 0.0f, 0.0f, 1.0f), q);
        S.fxm_reactive.write(float4(1.0f), q);
    } else {
        S.fxm_color.write(float4(irr, 1.0f), q);
        S.fxm_depth.write(float4(select(0.0f, clamp(dz, 0.0f, 1.0f), has)), q);
        S.fxm_motion.write(float4(mv, 0.0f, 0.0f), q);
        S.fxm_normal.write(float4(select(float3(0.0), n, has), 0.0f), q);
        S.fxm_diffuse.write(float4(select(float3(0.0f), float3(1.0f), has), 1.0f), q);
    }
    S.fxm_specular.write(float4(0.0f), q);
    S.fxm_rough.write(float4(1.0f), q);
}

void bounce_quarter(uint3 gid) {
    const auto guard = to_i32(S.fx_guard);
    const auto qw = to_i32(fxq_dims().x);
    const auto qh = to_i32(fxq_dims().y);
    const auto k = fxq_k();
    if (to_i32(gid.x) >= qw + 2 * guard || to_i32(gid.y) >= qh + 2 * guard) {
        return;
    }
    // The moving bodies' probes ride on the first threads of the grid.
    dyn_probe_ray(gid.y * uint(qw + 2 * guard) + gid.x);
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
    // aux.depth is along trace_main's ray, jittered under MetalFX AA: rebuild
    // the point along that same ray, or it slides off the surface by the
    // jitter -- a different point every frame, across every depth edge.
    const auto jit = taa_jitter();
    auto dir = pixel_ray_dir(float(p.x), float(p.y), 0.5 + jit.x, 0.5 + jit.y);
    if (in_screen) {
        dir = primary_ray(uint2(p)).xyz;
    }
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
        ray_mask = (S.trail_ab & 1u) != 0u ? RT_MASK_STATIC : 0xffu;
        const auto hit = nearest_hit(ro, dir);
        ray_mask = 0xffu;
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
    // A moving body is kept out of the static denoiser's G-buffer: where this
    // texel's surface moves (fxq_on_mover), fx_* gets the static surface
    // behind it -- its point, normal and bounce -- so that history only ever
    // holds the static scene and has nothing of the body to leave behind
    // where it was (the short trail that remained once bounce rays skipped
    // moving bodies; the reactive mask did not clear it). The body's own
    // surface and bounce go to the second denoiser (fxm_*, below), which
    // bounce_resolve reads for the body's pixels.
    auto behind = false;
    const auto own_depth = depth;
    const auto own_n = n;
    const auto own_alb = alb;
    if (S.fxq_behind != 0u && in_screen && has && !stand_in && fxq_on_mover(p)) {
        ray_mask = RT_MASK_STATIC;
        const auto hit = nearest_hit(ro, dir);
        ray_mask = 0xffu;
        if (hit.idx != 0xffffffffu) {
            const auto shp = ro + dir * hit.t;
            const auto sf = surface_at(hit, ro, dir, shp);
            n = float3(sf.n);
            n = select(n, -n, dot(n, dir) > 0.0f);
            depth = hit.t;
            alb = sf.alb;
        } else {
            has = false;
        }
        behind = true;
    }
    const auto hp = ro + dir * select(1.0e5f, depth, has);
    // The body's own bounce, with the same rays as every other texel: MetalFX
    // loses energy in proportion to the noise it is handed, so a body keeps
    // its brightness from motion to rest only if both get the same.
    auto own_irr = float3(0.0f);
    if (behind) {
        const auto ohp = ro + dir * own_depth;
        bounce_pixel = float2(p);
        bounce_gid = uint2(p);
        own_irr = bounce_gather(ohp, ohp + own_n * SURFACE_EPSILON, own_n, own_alb, float3(1.0f), bounce_rays_wanted());
    }
    if (S.gi_mode != 0u) {
        // No receiver unless gi_initial runs for this texel below.
        S.gi_surf[fxq_stab_slot(gid.y * uint(qw + 2 * guard) + gid.x, bounce_frame())] = GiSurf{};
    }

    auto irr = float3(0.0f);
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

        // Behind glass or through a portal: gather at the true hit ray_color
        // recorded (thru_recorded); hp is only rebuilt along the camera ray.
        const auto rec = in_screen && aux.bounce_len >= 0.0 && !behind;
        auto g_hp = hp;
        auto g_n = n;
        auto g_w = 1.0f;
        if (rec) {
            g_hp = float3(aux.bounce);
            g_n = float3(aux.bounce_h);
            g_w = aux.bounce_len_h;
            rays = bounce_rays_wanted();
            // Through a portal the far-side point was never in this camera's
            // frustum; the near-side one says whether the view is new.
            if ((params.bounce_flags & BOUNCE_FLAG_ADAPT) != 0u &&
                bounce_new_to_view(select(g_hp, hp, aux.bounce_len > 0.0))) {
                rays = min(rays * BOUNCE_ADAPT_BOOST, BOUNCE_MAX_RAYS);
            }
        }
        if (S.gi_mode != 0u && !rec) {
            // ReSTIR GI: the primary footprint, |x0 - x1|^2 / (cos theta0 4 pi),
            // scaled by the criterion's c / 100.
            const auto cos0 = max(abs(dot(n, dir)), 1e-3f);
            const auto fp = GI_FOOTPRINT_C * depth * depth / (cos0 * 4.0f * 3.14159265f);
            irr = gi_initial(gid.y * uint(qw + 2 * guard) + gid.x, hp, n, alb, rays, fp);
        } else {
            irr = bounce_gather(g_hp, g_hp + g_n * SURFACE_EPSILON, g_n, alb, float3(1.0f), rays) * g_w;
        }
        if (in_screen && aux.depth > 0.0 && aux.bounce_len < 0.0 && !behind) {
            // One sample per tile is kept whole, so fxq_grad can replay it
            // next frame; which one rotates by frame. Not behind glass: that
            // gather ran in ray_color at the true hit, with the panes'
            // throughput, and replaying it here at the camera-ray point measured
            // a "change" every frame -- history cut, and the swim never settled
            // (the office's window reveals, 2026-10-02).
            const auto tile = uint2(blk) / FXQ_GRAD_TILE;
            const auto local = uint2(blk) % FXQ_GRAD_TILE;
            if (fxq_grad_pick(tile) == local.y * FXQ_GRAD_TILE + local.x) {
                const auto t = fxq_grad_slot(tile, bounce_frame());
                S.fxq_grad[t + 0u] = float4(hp, dot(irr, float3(0.2126, 0.7152, 0.0722)));
                S.fxq_grad[t + 1u] = float4(n, as_type<float>(bounce_frame()));
                S.fxq_grad[t + 2u] = float4(alb, as_type<float>(uint(p.x) | (uint(p.y) << 16u)));
                S.fxq_grad[t + 3u] = float4(0.0f, 1.0f, as_type<float>(rays), scene_time());
            }
            if (S.fxq_pair_on != 0u) {
                // Every texel's, for fxq_pairs (the same record).
                const auto t = fxq_rep_slot(uint2(blk), bounce_frame());
                S.fxq_rep[t + 0u] = float4(hp, dot(irr, float3(0.2126, 0.7152, 0.0722)));
                S.fxq_rep[t + 1u] = float4(n, as_type<float>(bounce_frame()));
                S.fxq_rep[t + 2u] = float4(alb, as_type<float>(uint(p.x) | (uint(p.y) << 16u)));
                S.fxq_rep[t + 3u] = float4(0.0f, 1.0f, as_type<float>(rays), scene_time());
            }
        } else if (in_screen && S.fxq_pair_on != 0u) {
            // Nothing to replay here: no record, so nothing stale is replayed.
            S.fxq_rep[fxq_rep_slot(uint2(blk), bounce_frame()) + 3u] = float4(0.0f);
        }
    } else if (in_screen && S.fxq_pair_on != 0u) {
        S.fxq_rep[fxq_rep_slot(uint2(blk), bounce_frame()) + 3u] = float4(0.0f);
    }

    const auto z = max(dot(hp - ro, params.fwd.xyz), FX_NEAR);
    const auto a = -FX_NEAR / (FX_FAR - FX_NEAR);
    const auto b = FX_NEAR * FX_FAR / (FX_FAR - FX_NEAR);
    const auto q = gid.xy;
    S.fx_depth.write(float4(select(0.0f, clamp(a + b / z, 0.0f, 1.0f), has)), q);
    const auto prev = fx_reproject(hp);
    auto mv = float2(0.0f);
    if (prev.z > 0.0f) {
        mv = prev.xy / float2(k) - (float2(p) + 0.5f + select(jit, primary_jit(uint2(p)), in_screen)) / float2(k);
    }
    S.fx_motion.write(float4(mv, 0.0f, 0.0f), q);
    S.fx_color.write(float4(irr, 1.0f), q);
    S.fx_diffuse.write(float4(select(float3(0.0f), float3(1.0f), has), 1.0f), q);
    S.fx_specular.write(float4(0.0f), q);
    S.fx_rough.write(float4(1.0f), q);
    S.fx_normal.write(float4(select(float3(0.0), n, has), 0.0f), q);
    if (S.fxq_behind != 0u) {
        fxq_write_mov(q, p, in_screen, behind, own_irr, own_depth, own_n, dir, jit, k,
                      irr, has, a + b / z, mv, n, fresh);
    }
    auto react = select(0.0f, 1.0f, fresh);
    if (S.fxq_pair_live != 0u && in_screen) {
        // Where the light was measured to change (fxq_pairs ran first), the
        // denoiser's own history is out of date: let it drop it.
        react = max(react, saturate(FXQ_PAIR_REACT * abs(fxq_pair_raw(blk) - 1.0f)));
    }
    S.fx_reactive.write(float4(react), q);
    if (S.fxq_behind != 0u && !behind && S.fxq_mov_only == 0u) {
        S.fxm_reactive.write(float4(react), q);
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

// --- ReSTIR GI (docs/restir-gi.md) ---------------------------------------------
//
// Reservoirs per quarter-resolution texel, margin included, indexed like
// fxq_stab's history (fxq_stab_slot for the two parity sets). A reservoir's W
// is always with respect to its own texel's receiver (GiSurf).

float gi_lum(float3 c) {
    return dot(c, float3(0.2126, 0.7152, 0.0722));
}

bool gi_sky(GiRes r) {
    return dot(r.n.xyz, r.n.xyz) < 0.25f;
}

// Direction from receiver s to the sample, and the squared distance (0 for sky).
float3 gi_dir(GiSurf s, GiRes r, thread float& d2) {
    if (gi_sky(r)) {
        d2 = 0.0f;
        return r.a.xyz;
    }
    const auto v = r.a.xyz - s.x.xyz;
    d2 = max(dot(v, v), 1e-8f);
    return v * rsqrt(d2);
}

// The sample's integrand at receiver s, Lo cos(theta1) / pi, without
// visibility; zero where the sample is behind either surface.
float3 gi_f(GiSurf s, GiRes r) {
    if (s.x.w <= 0.0f) {
        return float3(0.0f);
    }
    auto d2 = 0.0f;
    const auto d = gi_dir(s, r, d2);
    const auto c1 = dot(s.n.xyz, d);
    if (c1 <= 0.0f || (!gi_sky(r) && dot(r.n.xyz, d) >= 0.0f)) {
        return float3(0.0f);
    }
    return r.b.xyz * (c1 * (1.0f / 3.14159265f));
}

float gi_phat(GiSurf s, GiRes r) {
    return gi_lum(gi_f(s, r));
}

// The solid-angle Jacobian of reconnecting r's hit from receiver a to receiver
// b: (cos phi_b / cos phi_a) (d_a^2 / d_b^2), phi at the hit. 1 for sky; 0 when
// either receiver is behind the hit.
float gi_jac(GiSurf a, GiSurf b, GiRes r) {
    if (gi_sky(r)) {
        return 1.0f;
    }
    auto da = 0.0f;
    auto db = 0.0f;
    const auto va = gi_dir(a, r, da);
    const auto vb = gi_dir(b, r, db);
    const auto ca = -dot(r.n.xyz, va);
    const auto cb = -dot(r.n.xyz, vb);
    if (ca <= 0.0f || cb <= 0.0f) {
        return 0.0f;
    }
    return (cb / ca) * (da / db);
}

// The footprint criterion (Lin et al. 2026, Eq. 5): r's base path from receiver
// s may be reconnected only where the ray footprint at the hit, pi d^2 /
// (cos theta1 cos phi), is at least c/100 of the primary footprint (s.n.w).
// For a diffuse or emissive hit that is the whole test; sky always passes.
bool gi_footprint_ok(GiSurf s, GiRes r) {
    if (gi_sky(r)) {
        return true;
    }
    auto d2 = 0.0f;
    const auto d = gi_dir(s, r, d2);
    const auto c1 = max(dot(s.n.xyz, d), 1e-4f);
    const auto c2 = max(-dot(r.n.xyz, d), 1e-4f);
    return 3.14159265f * d2 / (c1 * c2) >= s.n.w;
}

uint gi_texels() {
    return fxq_stab_texels();
}

float gi_u01(uint i, uint salt) {
    return bounce_u01(bounce_hash(i * 0x9e3779b9u ^ bounce_frame() * 0x85ebca6bu ^ salt));
}

// bounce_quarter's ReSTIR half: the texel's candidates resampled to one
// reservoir (RIS; with a cosine source pdf the weight is lum(Lo)), written to
// gi_tmp with the receiver to this frame's gi_surf. Returns the plain mean of
// the candidates -- what bounce_gather would have -- for the gradients.
float3 gi_initial(uint ti, float3 hp, float3 n, float3 alb, uint rays, float footprint) {
    const auto ep = hp + n * SURFACE_EPSILON;
    const auto seed = bounce_seed(hp);
    const auto inv = 1.0 / float(max(rays, 1u));
    const auto sub_tw = alb * inv;
    auto sum = float3(0.0f);
    auto wsum = 0.0f;
    GiRes r = {};
    for (auto i = 0u; i < rays; i = i + 1u) {
        const auto rd = bounce_ray_dir(n, seed, i, rays);
        const auto h = bounce_ray_hit(ep, rd, sub_tw, seed + i * 0x9e3779b9u);
        if (!fxq_finite(h.lo)) {
            continue;
        }
        sum = sum + h.lo;
        const auto w = gi_lum(h.lo);
        wsum = wsum + w;
        if (w > 0.0f && gi_u01(ti, 0x51ed27u + i) * wsum <= w) {
            r.a = float4(h.t < 0.0f ? rd : ep + rd * h.t, 0.0f);
            r.b = float4(h.lo, 0.0f);
            r.n = float4(h.t < 0.0f ? float3(0.0f) : h.n,
                         as_type<float>(bounce_hash(ti * 0x2c1b3c6du ^ bounce_frame() * 0x297a2d39u ^ i) | 1u));
        }
    }
    const GiSurf sf = {float4(hp, 1.0f), float4(n, footprint)};
    const auto ph = gi_phat(sf, r);
    r.a.w = ph > 0.0f ? (wsum * inv) / ph : 0.0f;
    r.b.w = 1.0f;
    S.gi_tmp[ti] = r;
    S.gi_surf[fxq_stab_slot(ti, bounce_frame())] = sf;
    return sum * inv;
}

// Temporal reuse: this frame's initial reservoir (canonical) and last frame's
// final one at the reprojected texel, two-sample GRIS with balance-heuristic
// MIS over confidence. No visibility test: same surface, one frame apart.
void gi_temporal(uint3 gid) {
    const auto guard = S.fx_guard;
    const auto qw = fxq_dims().x + 2u * guard;
    const auto qh = fxq_dims().y + 2u * guard;
    if (S.gi_mode == 0u || gid.x >= qw || gid.y >= qh) {
        return;
    }
    const auto ti = gid.y * qw + gid.x;
    const auto f = bounce_frame();
    const auto s = S.gi_surf[fxq_stab_slot(ti, f)];
    if (s.x.w <= 0.0f || (params.bounce_temporal & BOUNCE_TEMPORAL_RESET) != 0u) {
        return;
    }
    // Where this receiver was last frame, in quarter-resolution texels.
    const auto pr = fx_reproject(s.x.xyz);
    if (pr.z <= 0.0f) {
        return;
    }
    const auto k = float2(fxq_k());
    const auto pq = int2(floor(pr.xy / k + float(guard)));
    if (pq.x < 0 || pq.y < 0 || pq.x >= int(qw) || pq.y >= int(qh)) {
        return;
    }
    const auto pi = uint(pq.y) * qw + uint(pq.x);
    const auto ps = S.gi_surf[fxq_stab_slot(pi, f + 1u)];
    const auto dist = length(s.x.xyz - params.cam_pos.xyz);
    if (ps.x.w <= 0.0f || dot(ps.n.xyz, s.n.xyz) < FXQ_STAB_MIN_DOT ||
        abs(dot(ps.x.xyz - s.x.xyz, s.n.xyz)) > FXQ_STAB_DEPTH_REL * dist) {
        return;
    }
    auto pres = S.gi_res[fxq_stab_slot(pi, f + 1u)];
    auto cap = S.gi_ccap;
    if (S.gi_mode >= 3u) {
        // The duplication map: where last frame's neighbourhood shares this
        // sample, trust history less (Lin et al. 2026, Section 5).
        cap = mix(cap, GI_CCAP_MIN, pow(saturate(S.gi_dup[pi]), GI_DUP_ALPHA));
    }
    auto ct = min(pres.b.w, cap);
    const auto blk = int2(gid.xy) - int(guard);
    if (blk.x >= 0 && blk.y >= 0 && blk.x < int(fxq_dims().x) && blk.y < int(fxq_dims().y)) {
        // A measured change of the light (fxq_grad): stored Lo is stale.
        ct = ct * (1.0f - fxq_grad_change(uint2(blk) / FXQ_GRAD_TILE));
    }
    auto cur = S.gi_tmp[ti];
    const auto cc = cur.b.w;
    if (ct <= 0.0f || pres.a.w <= 0.0f || !fxq_finite(pres.b.xyz)) {
        return;
    }
    // The temporal sample at this receiver.
    const auto jt = gi_footprint_ok(ps, pres) ? gi_jac(ps, s, pres) : 0.0f;
    const auto pc_t = jt > 0.0f ? gi_phat(s, pres) : 0.0f;
    const auto pt_t = jt > 0.0f ? gi_phat(ps, pres) / jt : 0.0f;
    // The canonical sample at last frame's receiver.
    const auto jc = gi_footprint_ok(s, cur) ? gi_jac(s, ps, cur) : 0.0f;
    const auto pc_c = gi_phat(s, cur);
    const auto pt_c = gi_phat(ps, cur) * jc;
    const auto mt = pt_t > 0.0f ? ct * pt_t / (ct * pt_t + cc * pc_t) : 0.0f;
    const auto mc = pc_c > 0.0f ? cc * pc_c / (cc * pc_c + ct * pt_c) : 0.0f;
    const auto wc = mc * pc_c * cur.a.w;
    const auto wt = mt * pc_t * pres.a.w * jt;
    const auto wsum = wc + wt;
    auto out = cur;
    auto ph = pc_c;
    if (wt > 0.0f && gi_u01(ti, 0x7e3a1u) * wsum < wt) {
        out = pres;
        ph = pc_t;
    }
    out.a.w = ph > 0.0f ? wsum / ph : 0.0f;
    out.b.w = cc + ct;
    S.gi_tmp[ti] = out;
}

// Texel ti's partner in pairing texture k this frame, or -1. The texture is
// read through this frame's flip, mirror, transpose and offset (gi_xf); the
// delta is mapped back the same way, so the pairing stays mutual.
int gi_partner(uint2 q, uint k, uint qw, uint qh) {
    const auto w = k == 0u ? GI_PTEX_W0 : (k == 1u ? GI_PTEX_W1 : GI_PTEX_W2);
    const auto base = k == 0u ? 0u : (k == 1u ? GI_PTEX_W0 * GI_PTEX_W0 : GI_PTEX_W0 * GI_PTEX_W0 + GI_PTEX_W1 * GI_PTEX_W1);
    const auto xf = S.gi_xf[k];
    auto p = int2(q);
    if ((xf & (1u << 26u)) != 0u) {
        p = p.yx;
    }
    p = select(p, -p, bool2((xf & (1u << 24u)) != 0u, (xf & (1u << 25u)) != 0u));
    const auto t = uint2((p + int2(int(xf & 0xfffu), int((xf >> 12u) & 0xfffu)) + int(w) * 64) % int(w));
    const auto e = S.gi_ptex[base + t.y * w + t.x];
    auto d = int2(int(short(e & 0xffffu)), int(short(e >> 16u)));
    d = select(d, -d, bool2((xf & (1u << 24u)) != 0u, (xf & (1u << 25u)) != 0u));
    if ((xf & (1u << 26u)) != 0u) {
        d = d.yx;
    }
    const auto b = int2(q) + d;
    if (b.x < 0 || b.y < 0 || b.x >= int(qw) || b.y >= int(qh) || all(d == 0)) {
        return -1;
    }
    return b.y * int(qw) + b.x;
}

// Is the sample visible from receiver s? A ray to the hit (to infinity for sky).
bool gi_visible(GiSurf s, GiRes r) {
    auto d2 = 0.0f;
    const auto d = gi_dir(s, r, d2);
    const auto ro = s.x.xyz + s.n.xyz * SURFACE_EPSILON;
    const auto hit = nearest_hit(ro, d);
    if (gi_sky(r)) {
        return hit.idx == 0xffffffffu;
    }
    return hit.idx == 0xffffffffu || hit.t >= sqrt(d2) * 0.995f - SURFACE_EPSILON * 4.0f;
}

// r's sample, from its own receiver `from`, shifted to receiver `to`: the target
// there (visibility included) in x, the Jacobian in y. Zero when the base path
// fails the footprint criterion or the shift lands behind either surface.
float2 gi_shift(GiSurf from, GiSurf to, GiRes r) {
    if (r.a.w <= 0.0f || !gi_footprint_ok(from, r)) {
        return float2(0.0f);
    }
    const auto j = gi_jac(from, to, r);
    const auto ph = j > 0.0f ? gi_phat(to, r) : 0.0f;
    if (ph <= 0.0f || (S.gi_vis != 0u && !gi_visible(to, r))) {
        return float2(0.0f);
    }
    return float2(ph, j);
}

// Paired spatial reuse (Lin et al. 2026, Section 3): for each pair, the thread
// of the lower-indexed texel shifts both samples both ways, once, and files
// the results for both texels -- each texel's slot k holds (its partner's
// sample here: target, Jacobian; its own sample at the partner: target,
// Jacobian).
void gi_pair(uint3 gid) {
    const auto guard = S.fx_guard;
    const auto qw = fxq_dims().x + 2u * guard;
    const auto qh = fxq_dims().y + 2u * guard;
    if (S.gi_mode < 2u || gid.x >= qw || gid.y >= qh) {
        return;
    }
    const auto ti = gid.y * qw + gid.x;
    const auto f = bounce_frame();
    const auto sa = S.gi_surf[fxq_stab_slot(ti, f)];
    for (auto k = 0u; k < S.gi_k; k = k + 1u) {
        const auto pb = gi_partner(gid.xy, k, qw, qh);
        if (pb < 0 || uint(pb) < ti) {
            continue;
        }
        const auto tb = uint(pb);
        const auto sb = S.gi_surf[fxq_stab_slot(tb, f)];
        auto ab = float4(0.0f);
        auto ba = float4(0.0f);
        const auto dist = length(sa.x.xyz - params.cam_pos.xyz);
        // Reuse only between similar surfaces: normals within ~37 degrees and
        // the partner near this receiver's plane.
        if (sa.x.w > 0.0f && sb.x.w > 0.0f && dot(sa.n.xyz, sb.n.xyz) > 0.8f &&
            abs(dot(sb.x.xyz - sa.x.xyz, sa.n.xyz)) < 0.1f * dist) {
            const auto ra = S.gi_tmp[ti];
            const auto rb = S.gi_tmp[tb];
            // Neither texel will reuse (gi_sp_c): no shifts, no rays.
            if (S.gi_sp_c <= 0.0f || ra.b.w < S.gi_sp_c || rb.b.w < S.gi_sp_c) {
                const auto b_at_a = gi_shift(sb, sa, rb);
                const auto a_at_b = gi_shift(sa, sb, ra);
                ab = float4(b_at_a, a_at_b);
                ba = float4(a_at_b, b_at_a);
            }
        }
        S.gi_pair[ti * GI_PAIRS + k] = ab;
        S.gi_pair[tb * GI_PAIRS + k] = ba;
    }
}

// The last ReSTIR pass: spatial reuse over each texel's partners (from mode 2),
// pairwise MIS against the canonical sample, then the final reservoir for this
// frame (next frame's temporal input) and the shaded estimate into MetalFX's
// colour input -- with vector-valued weights from mode 3 (Lin et al. 2026,
// Section 6.3), which average the colour noise a luminance target leaves.
void gi_spatial(uint3 gid) {
    const auto guard = S.fx_guard;
    const auto qw = fxq_dims().x + 2u * guard;
    const auto qh = fxq_dims().y + 2u * guard;
    if (S.gi_mode == 0u || gid.x >= qw || gid.y >= qh) {
        return;
    }
    const auto ti = gid.y * qw + gid.x;
    const auto f = bounce_frame();
    const auto s = S.gi_surf[fxq_stab_slot(ti, f)];
    auto cur = S.gi_tmp[ti];
    if (s.x.w <= 0.0f) {
        S.gi_res[fxq_stab_slot(ti, f)] = GiRes{};
        return;
    }
    auto out = cur;
    auto irr = gi_f(s, cur) * cur.a.w;
    if (S.gi_mode >= 2u && (S.gi_sp_c <= 0.0f || cur.b.w < S.gi_sp_c)) {
        // Partners that paired this frame (gi_pair wrote zeros otherwise).
        float4 pr[GI_PAIRS];
        GiRes rn[GI_PAIRS];
        auto kv = 0u;
        for (auto k = 0u; k < GI_PAIRS; k = k + 1u) {
            const auto pb = k < S.gi_k ? gi_partner(gid.xy, k, qw, qh) : -1;
            pr[k] = pb >= 0 ? S.gi_pair[ti * GI_PAIRS + k] : float4(0.0f);
            rn[k] = pb >= 0 ? S.gi_tmp[uint(pb)] : GiRes{};
            if (pb >= 0) {
                kv = kv + 1u;
            }
        }
        const auto cc = cur.b.w;
        const auto pc_c = gi_phat(s, cur);
        const auto lam = 1.0f / float(max(kv, 1u));
        // Pairwise MIS: for each partner a two-technique balance heuristic over
        // confidence; the canonical sample collects what the partners leave.
        auto mc = kv == 0u ? 1.0f : 0.0f;
        float w[GI_PAIRS];
        float3 wv[GI_PAIRS];
        auto wsum = 0.0f;
        auto vsum = float3(0.0f);
        for (auto k = 0u; k < GI_PAIRS; k = k + 1u) {
            w[k] = 0.0f;
            wv[k] = float3(0.0f);
            const auto pb = k < S.gi_k ? gi_partner(gid.xy, k, qw, qh) : -1;
            if (pb < 0) {
                continue;
            }
            const auto ck = rn[k].b.w;
            // The canonical sample as seen from the partner.
            const auto pk_c = pr[k].z * pr[k].w;
            mc = mc + lam * (pc_c > 0.0f ? cc * pc_c / (cc * pc_c + ck * pk_c) : 0.0f);
            // The partner's sample here.
            const auto pc_n = pr[k].x;
            const auto jn = pr[k].y;
            if (pc_n <= 0.0f || jn <= 0.0f) {
                continue;
            }
            const auto sb = S.gi_surf[fxq_stab_slot(uint(pb), f)];
            const auto pk_n = gi_phat(sb, rn[k]) / jn;
            const auto mk = lam * ck * pk_n / (ck * pk_n + cc * pc_n);
            w[k] = mk * pc_n * rn[k].a.w * jn;
            wv[k] = mk * gi_f(s, rn[k]) * rn[k].a.w * jn;
        }
        const auto wc = mc * pc_c * cur.a.w;
        wsum = wc;
        vsum = mc * gi_f(s, cur) * cur.a.w;
        auto ph = pc_c;
        auto ctot = cc;
        auto moved = false;
        for (auto k = 0u; k < GI_PAIRS; k = k + 1u) {
            ctot = ctot + ((k < S.gi_k && gi_partner(gid.xy, k, qw, qh) >= 0) ? rn[k].b.w : 0.0f);
            if (w[k] <= 0.0f) {
                continue;
            }
            wsum = wsum + w[k];
            vsum = vsum + wv[k];
            if (gi_u01(ti, 0x3c6ef3u + k) * wsum < w[k]) {
                out = rn[k];
                ph = pr[k].x;
                moved = true;
            }
        }
        out.a.w = ph > 0.0f ? wsum / ph : 0.0f;
        out.b.w = ctot;
        // Visibility only for the selected sample (RT_GI_VIS=0): the weights
        // assumed it, so an occluded pick is dropped. Biased dark where
        // partners see light this texel does not, but one ray at most.
        if (S.gi_vis == 0u && moved && !gi_visible(s, out)) {
            out.a.w = 0.0f;
        }
        // Vector weights need visibility in every weight; without it they
        // would leak light through occluders, so shade the selected sample.
        irr = (S.gi_mode >= 3u && S.gi_vis != 0u) ? vsum : gi_f(s, out) * out.a.w;
    }
    S.fx_color.write(float4(fxq_finite(irr) ? irr : float3(0.0f), 1.0f), gid.xy);
    S.gi_res[fxq_stab_slot(ti, f)] = out;
}

// The duplication map (Lin et al. 2026, Section 5): the share of each texel's
// 9x9 neighbourhood holding a copy of its own final sample. Next frame's
// temporal pass lowers its confidence cap where this is high.
void gi_dup(uint3 gid) {
    const auto guard = S.fx_guard;
    const auto qw = fxq_dims().x + 2u * guard;
    const auto qh = fxq_dims().y + 2u * guard;
    if (S.gi_mode < 3u || gid.x >= qw || gid.y >= qh) {
        return;
    }
    const auto ti = gid.y * qw + gid.x;
    const auto f = bounce_frame();
    const auto id = as_type<uint>(S.gi_res[fxq_stab_slot(ti, f)].n.w);
    auto same = 0u;
    if (id != 0u) {
        for (auto dy = -GI_DUP_R; dy <= GI_DUP_R; dy = dy + 1) {
            for (auto dx = -GI_DUP_R; dx <= GI_DUP_R; dx = dx + 1) {
                const auto t = int2(gid.xy) + int2(dx, dy);
                if ((dx == 0 && dy == 0) || t.x < 0 || t.y < 0 || t.x >= int(qw) || t.y >= int(qh)) {
                    continue;
                }
                same = same + uint(as_type<uint>(S.gi_res[fxq_stab_slot(uint(t.y) * qw + uint(t.x), f)].n.w) == id);
            }
        }
    }
    const auto n = float((2 * GI_DUP_R + 1) * (2 * GI_DUP_R + 1) - 1);
    S.gi_dup[ti] = float(same) / n;
}

// --- temporal gradients -------------------------------------------------------
//
// fxq_stab's long-term average lagged whenever the light itself changed -- a
// door opening, the torch -- because nothing told them it had: a band around
// MetalFX's answer only trips on a large change, and a noise-based test cannot
// tell a small real change from two rays' worth of noise. So measure it.
// A-SVGF's temporal gradient: each 4x4 tile of samples keeps one sample whole
// (point, normal, albedo, the pixel and frame that seeded its directions, its
// value), and next frame fxq_grad traces exactly that sample again -- same
// point, same random numbers. With nothing changed the result is bit for bit
// the same, whatever the camera did in between; any difference is the light.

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
    if (S.fxq_stab <= 0.0f || gid.x >= fxq_grad_tiles_x() ||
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

// --- paired change measurement (RT_FXQ_PAIR) ------------------------------------

// Record of on-screen quarter texel q in the set for frame f.
uint fxq_rep_slot(uint2 q, uint f) {
    const auto n = fxq_dims().x * fxq_dims().y;
    return ((f & 1u) * n + q.y * fxq_dims().x + q.x) * 4u;
}

// fxq_pairs replays every texel's sample from last frame against this frame's
// scene, with its rays and its clock: fxq_grad's measurement, for every texel.
void fxq_pairs(uint3 gid) {
    if (S.fxq_pair_live == 0u || gid.x >= fxq_dims().x || gid.y >= fxq_dims().y) {
        return;
    }
    const auto t = fxq_rep_slot(gid.xy, bounce_frame() + 1u);
    const auto meta = S.fxq_rep[t + 3u];
    auto pair = float2(0.0f);
    if (meta.y > 0.0f && (params.bounce_temporal & BOUNCE_TEMPORAL_RESET) == 0u) {
        const auto a = S.fxq_rep[t + 0u];
        const auto b = S.fxq_rep[t + 1u];
        const auto c = S.fxq_rep[t + 2u];
        const auto pix = as_type<uint>(c.w);
        const auto p = uint2(pix & 0xffffu, pix >> 16u);
        bounce_pixel = float2(p);
        bounce_gid = p;
        bounce_frame_replay = as_type<uint>(b.w);
        time_replay_on = true;
        time_replay = meta.w;
        const auto irr = bounce_gather(a.xyz, a.xyz + b.xyz * SURFACE_EPSILON, b.xyz, c.xyz, float3(1.0f), as_type<uint>(meta.z));
        const auto l = dot(irr, float3(0.2126, 0.7152, 0.0722));
        if (fxq_finite(float3(l)) && fxq_finite(float3(a.w))) {
            pair = float2(l, a.w);
        }
    }
    S.fxq_pair[gid.y * fxq_dims().x + gid.x] = pair;
}

// The light's measured change around on-screen texel q this frame: the ratio
// of the replayed to the original samples over the window. Exactly 1 where
// nothing changed.
float fxq_pair_ratio(int2 q) {
    return clamp(fxq_pair_raw(q), 0.25f, 4.0f);
}

// The measured ratio itself, 1 where nothing is known.
float fxq_pair_raw(int2 q) {
    const auto w = to_i32(fxq_dims().x);
    const auto h = to_i32(fxq_dims().y);
    auto sn = 0.0f;
    auto so = 0.0f;
    // Gaussian over the window (sigma half its radius), so no window edge
    // shows; and each texel's own change clamped to FXQ_PAIR_CLAMP either
    // way, so one 1-ray sample that happened to cross the object cannot
    // carry the whole window.
    const auto sig2 = 0.25f * float(FXQ_PAIR_R * FXQ_PAIR_R);
    for (auto dy = -FXQ_PAIR_R; dy <= FXQ_PAIR_R; dy = dy + 1) {
        for (auto dx = -FXQ_PAIR_R; dx <= FXQ_PAIR_R; dx = dx + 1) {
            const auto t = q + int2(dx, dy);
            if (t.x < 0 || t.y < 0 || t.x >= w || t.y >= h) {
                continue;
            }
            const auto pr = S.fxq_pair[t.y * w + t.x];
            if (pr.y <= 0.0f) {
                continue;
            }
            const auto wt = exp(-float(dx * dx + dy * dy) / (2.0f * sig2));
            sn = sn + wt * clamp(pr.x, pr.y / FXQ_PAIR_CLAMP, pr.y * FXQ_PAIR_CLAMP);
            so = so + wt * pr.y;
        }
    }
    if (so <= FXQ_FLOOR) {
        return 1.0f;
    }
    return sn / so;
}

// Finite by the bits: fast math may fold isfinite() to true.
bool fxq_finite(float3 v) {
    const auto e = as_type<uint3>(v) & 0x7f800000u;
    return all(e != 0x7f800000u);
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
        // Where this texel's sample sits in it: its block's top-left pixel
        // centre, moved by MetalFX AA's jitter.
        const auto own = (0.5f + taa_jitter()) / float2(fxq_k());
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
    if (S.fxq_pair_live != 0u && len > 0.0f) {
        // The light measured to have changed here this frame, by replaying
        // last frame's samples: history moves with it now, instead of fading
        // over fxq_stab frames. MetalFX's own answer lags the same way.
        const auto q = int2(gid.xy) - to_i32(guard);
        if (q.x >= 0 && q.y >= 0 && q.x < to_i32(fxq_dims().x) && q.y < to_i32(fxq_dims().y)) {
            const auto r = fxq_pair_ratio(q);
            hist = hist * r;
            col = col * r;
        }
    }
    const auto nmax = max(mix(S.fxq_stab, S.fxq_stab_move, mv), 1.0f);
    len = min(len + 1.0f, nmax);
    S.fxq_hist[me].col = float4(mix(hist, col, 1.0f / len), len);
}

// fi_gbuffer feeds MetalFX frame interpolation: depth and motion for every
// pixel of the finished frame. Nothing else in the chain has them for all
// pixels -- ShadowAux records only diffuse hits -- so it traces the
// primary ray once more, through the pixel centre, for its nearest hit. Glass
// and mirrors therefore move with their surface, not with what they show; the
// interpolator has no second layer to put that in anyway.
//
// Motion is current to previous in pixels, through fx_reproject: the host
// hands over the previous camera every frame, bounce on or off.
void fi_gbuffer(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto ro = params.cam_pos.xyz;
    const auto pr = primary_ray(gid.xy);
    const auto dir = pr.xyz;
    const auto idx = pixel_index(gid.x, gid.y);
    // trace_main's hit along this same ray (motion_ws.w; < 0 for none),
    // rather than tracing it again: 0.3-0.8 ms (2026-10-15).
    auto ht = -1.0f;
    if (S.motion_ws != nullptr) {
        ht = pr.w;
    } else {
        const auto hit = nearest_hit(ro, dir);
        ht = hit.idx != 0xffffffffu ? hit.t : -1.0f;
    }
    const auto has = ht >= 0.0f;
    // Sky: far depth and the rotation-only motion of a distant point.
    const auto hp = ro + dir * select(1.0e5f, ht, has);
    const auto z = max(dot(hp - ro, params.fwd.xyz), FX_NEAR);
    const auto a = -FX_NEAR / (FX_FAR - FX_NEAR);
    const auto b = FX_NEAR * FX_FAR / (FX_FAR - FX_NEAR);
    S.fi_depth.write(float4(select(0.0f, clamp(a + b / z, 0.0f, 1.0f), has)), gid.xy);
    // The point as it was last frame, object motion included, seen through
    // last frame's camera.
    const auto prev = fx_reproject(hp + select(float3(0.0f), pixel_motion(idx), has));
    auto mv = float2(0.0f);
    if (prev.z > 0.0f) {
        // Jitter-free, as MetalFX wants it: the point sits at the jittered
        // position in this frame and at prev.xy in the last.
        mv = prev.xy - (float2(gid.xy) + 0.5f + primary_jit(gid.xy));
    }
    S.fi_motion.write(float4(mv, 0.0f, 0.0f), gid.xy);
    if (S.taa_on != 0u) {
        // MetalFX's reactive mask. Inside a box a moved object swept this
        // frame, history may hold the object where it no longer is: the trail
        // behind a thrown object, which no motion vector can point away from
        // because the background there really did not move.
        auto react = 0.0f;
        if (S.taa_dyn_bg > 0.0f && S.sv_dyn_n > 0u && sv_dyn_hit(ro, ro + dir * select(1.0e4f, ht, has))) {
            const auto mo = pixel_motion(idx);
            const auto on_mover = has && dot(mo, mo) > 1e-12f;
            react = on_mover ? 0.0f : S.taa_dyn_bg;
        }
        S.taa_react.write(float4(react), gid.xy);
    }
}
