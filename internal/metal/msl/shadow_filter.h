// shadow_filter.h -- the shadow-ray pass and the penumbra filter.
// Member functions of struct Tracer: included inside its body by tracer.metal.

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
