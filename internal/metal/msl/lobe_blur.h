// lobe_blur.h -- the reflection and refraction blur.
// Member functions of struct Tracer: included inside its body by tracer.metal.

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
