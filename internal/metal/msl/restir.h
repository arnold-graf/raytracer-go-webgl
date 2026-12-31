// restir.h -- ReSTIR GI (docs/restir-gi.md), off by default.
// Member functions of struct Tracer: included inside its body by tracer.metal.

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
