// bounce.h -- the bounce light's history, filter and resolve.
// Member functions of struct Tracer: included inside its body by tracer.metal.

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
