// metalfx.h -- MetalFX's inputs, the quarter-resolution bounce and its temporal gradients.
// Member functions of struct Tracer: included inside its body by tracer.metal.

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
