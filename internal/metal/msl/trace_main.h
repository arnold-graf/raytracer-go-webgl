// trace_main.h -- the main pass and the primary ray it leaves behind.
// Member functions of struct Tracer: included inside its body by tracer.metal.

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
    if (params.adaptive_aa != 0u || soft || filt || bfilt || q_head != 0xffffffffu || S.thin_on != 0u) {
        S.hdr_pixels[idx] = float4(col, display_luma(col));
    }
    if (params.adaptive_aa != 0u) {
        S.aa_hits[idx] = pack_hit(tr.primary);
    }
    if (S.thin_on != 0u) {
        S.thin_id[S.thin_par * params.width * params.height + idx] = pack_hit(tr.primary);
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
    if (fire_shown()) {
        S.fire[idx] = half4(half3(fire_own), 0.0h);
    }
    if (soft || filt || bfilt || bon) {
        S.shadow_aux[idx] = aux;
    }
    write_pixel(g2, col);
    heat_flush(idx, PROF_HEAT_MAIN);
}
