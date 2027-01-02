// shade.h -- shade functions.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// Lighting, shadows, and surface normals.
// Computes shading normals per primitive, casts hard shadow rays toward lights,
// evaluates point lights and flickering campfires, samples baked ambient
// occlusion, and assembles direct diffuse lighting (shade_diffuse).

// face_axis returns (normal.xyz, dist.w): the outward axis normal of the
// [mn,mx] box face nearest to hp, plus that distance. Mirrors scene.faceAxis.

float4 face_axis(float3 mn, float3 mx, float3 hp) {
    auto n = float3(-1.0, 0.0, 0.0);
    auto d = abs(hp.x - mn.x);
    const auto dxh = abs(hp.x - mx.x);
    if (dxh < d) { n = float3(1.0, 0.0, 0.0); d = dxh; }
    const auto dyl = abs(hp.y - mn.y);
    if (dyl < d) { n = float3(0.0, -1.0, 0.0); d = dyl; }
    const auto dyh = abs(hp.y - mx.y);
    if (dyh < d) { n = float3(0.0, 1.0, 0.0); d = dyh; }
    const auto dzl = abs(hp.z - mn.z);
    if (dzl < d) { n = float3(0.0, 0.0, -1.0); d = dzl; }
    const auto dzh = abs(hp.z - mx.z);
    if (dzh < d) { n = float3(0.0, 0.0, 1.0); d = dzh; }
    return float4(n, d);
}

// face_axis for an arched region: above the springing line the nearer arc
// stands in for its sides and top. Mirrors scene.AABB.face.
NOINLINE float4 arch_face(Hole h, float3 hp) {
    const auto f = arch_frame(h);
    if (hp.y <= f.spring) {
        return face_axis(h.mn.xyz, h.mx.xyz, hp);
    }
    const auto along_x = h.mn.w < 0.0f;
    const auto u = (along_x ? hp.z : hp.x) - f.c;
    const auto v = float2(u - (u > 0.0f ? -f.cx : f.cx), hp.y - f.cy);
    const auto l = max(length(v), 1e-9f);
    auto best = along_x ? float4(0.0f, v.y / l, v.x / l, abs(l - f.r)) : float4(v.x / l, v.y / l, 0.0f, abs(l - f.r));
    const auto end = along_x ? float3(1.0f, 0.0f, 0.0f) : float3(0.0f, 0.0f, 1.0f);
    const auto e0 = abs(dot(hp - h.mn.xyz, end));
    const auto e1 = abs(dot(hp - h.mx.xyz, end));
    const auto b = abs(hp.y - h.mn.y); // the arc may start at the very bottom
    if (b < best.w) { best = float4(0.0f, -1.0f, 0.0f, b); }
    if (e0 < best.w) { best = float4(-end, e0); }
    if (e1 < best.w) { best = float4(end, e1); }
    return best;
}

// face_axis for a stone. Mirrors scene.AABB.chipFace.
NOINLINE float4 chip_face(Hole h, float3 hp) {
    auto best = face_axis(h.mn.xyz, h.mx.xyz, hp);
    const auto inv = 2.0f / (h.mx.xyz - h.mn.xyz);
    const auto o = hp - 0.5f * (h.mn.xyz + h.mx.xyz);
    const auto seed = chip_seed(h);
    for (auto i = 0u; i < 14u; i++) {
        const auto p = chip_plane(seed, h.mn.w, i);
        const auto n = p.xyz * inv;
        const auto l = length(n);
        const auto d = abs(p.w - dot(n, o)) / l;
        if (d < best.w) { best = float4(n / l, d); }
    }
    return best;
}

float4 region_face(Hole h, float3 hp) {
    if (FEAT_ARCH && h.mx.w != 0.0f) {
        return arch_face(h, hp);
    }
    return face_axis(h.mn.xyz, h.mx.xyz, hp);
}

float3 box_normal(Prim p, float3 hp) {
    auto best = face_axis(p.geo_a.xyz, p.geo_b.xyz, hp);
    // On the inner face of a cutout the outward normal points into the opening
    // (the negative of the hole's own face normal). Mirrors scene.Box.Normal.
    const auto count = to_u32(p.geo_b.w);
    const auto start = to_u32(p.geo_a.w);
    for (auto i = 0u; i < count; i = i + 1u) {
        const auto hole = S.holes[start + i];
        if (FEAT_BROKEN && hole.mx.w <= OUTLINE_CHIP) {
            best = hole.mx.w <= OUTLINE_BROKEN ? broken_face(hole, start + count, hp) : chip_face(hole, hp);
            continue;
        }
        const auto fa = region_face(hole, hp);
        if (FEAT_ARCH && hole.mx.w < 0.0f) { // the box's own outline
            best = fa;
        } else if (fa.w < best.w) {
            best = float4(-fa.xyz, fa.w);
        }
    }
    return best.xyz;
}

// What a broken wall is made of shows wherever p, in the box's space, is not on
// one of its plastered sides, and where the plaster came off: below the break
// and here and there. Swaps the material in p for it.
NOINLINE void broken_material(thread Prim& p, float3 hp) {
    const auto start = to_u32(p.geo_a.w);
    const auto h = S.holes[start];
    if (h.mx.w > OUTLINE_BROKEN) { return; }
    const auto base = start + to_u32(p.geo_b.w);
    const auto mat = S.holes[base].mn;
    const auto g = S.holes[base].mx;
    const auto along_z = g.z > 0.5f;
    const auto e = min(abs(hp - h.mn.xyz), abs(hp - h.mx.xyz));
    if (min(e.x, e.z) < 1e-3f) {
        const auto n = int2(int(g.x), int(g.y));
        const auto lo = along_z ? h.mn.zx : h.mn.xz;
        const auto sz = (along_z ? h.mx.zx : h.mx.xz) - lo;
        const auto c = clamp(int2(((along_z ? hp.zx : hp.xz) - lo) / sz * float2(n)), int2(0), n - 1);
        const auto below = broken_height(base, uint(c.y * n.x + c.x)) - hp.y;
        const auto big = perlin(hp.x * 0.9f + h.mn.x, hp.y * 0.9f, hp.z * 0.9f + h.mn.z);
        const auto fine = perlin(hp.x * 4.0f, hp.y * 4.0f, hp.z * 4.0f);
        if (below > 0.35f + 0.9f * big + 0.35f * fine && big + 0.3f * fine < 0.33f) { return; }
    }
    p.albedo.xyz = mat.xyz;
    p.info.z = to_u32(mat.w);
    if (p.info.z == TEX_BRICK) {
        p.info.w |= PRIM_FLAG_TEXTURE_NORMAL_MAP;
        p.albedo2.z = 0.0f; // the default relief
    }
}

float3 round_cone_normal(Prim p, float3 hp) {
    const auto r0 = p.geo_a.z;
    const auto r1 = p.geo_b.y;
    const auto l = p.geo_b.x - r1 - (p.geo_a.w + r0);
    const auto s = (r0 - r1) / l;
    const auto q = hp - float3(p.geo_a.x, p.geo_a.w + r0, p.geo_a.y);
    if (q.y <= r0 * s) {
        return normalize(q);
    }
    if (q.y >= l + r1 * s) {
        return normalize(q - float3(0.0, l, 0.0));
    }
    const auto k = sqrt(1.0 - s * s) / max(length(q.xz), 1e-9f);
    return float3(q.x * k, s, q.z * k);
}

float3 cylinder_normal(Prim p, float3 hp) {
    if (is_round_cone(p)) {
        return round_cone_normal(p, hp);
    }
    const auto ymin = p.geo_a.w;
    const auto ymax = p.geo_b.x;
    // An open end has no flat face: its last millimetre is still the side.
    if (p.geo_b.z < 0.5 && hp.y <= ymin + 1e-3) {
        return float3(0.0, -1.0, 0.0);
    }
    if (p.geo_b.w < 0.5 && hp.y >= ymax - 1e-3) {
        return float3(0.0, 1.0, 0.0);
    }
    const auto r0 = p.geo_a.z;
    auto r1 = p.geo_b.y;
    if (r1 == 0.0) {
        r1 = r0;
    }
    const auto h = ymax - ymin;
    const auto alpha = (r1 - r0) / h;
    const auto ry = r0 + alpha * (hp.y - ymin);
    const auto dx = hp.x - p.geo_a.x;
    const auto dz = hp.z - p.geo_a.y;
    return normalize(float3(dx, -ry * alpha, dz));
}

float3 cone_cap_normal_world(Prim p, float3 ro, float3 hp) {
    auto plane_out = float3(0.0, -1.0, 0.0);
    if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        plane_out = normalize(xf_to_world_normal(p, plane_out));
    }
    const auto to_hit = hp - ro;
    if (dot(to_hit, plane_out) < 0.0) {
        return plane_out;
    }
    return -plane_out;
}

float3 cone_normal(Prim p, float3 hp, float3 rd) {
    const auto cx = p.geo_a.x;
    const auto cz = p.geo_a.y;
    const auto rbase = p.geo_a.z;
    const auto ybase = p.geo_a.w;
    const auto ytip = p.geo_b.x;
    if (abs(hp.y - ybase) < 0.01 && p.geo_b.y > 0.5) {
        // Untransformed cones only; transformed caps use cone_cap_normal_world.
        if (rd.y > 0.0) {
            return float3(0.0, -1.0, 0.0);
        }
        return float3(0.0, 1.0, 0.0);
    }
    const auto k = rbase / (ytip - ybase);
    const auto lx = hp.x - cx;
    const auto lz = hp.z - cz;
    auto lr = sqrt(lx * lx + lz * lz);
    if (lr == 0.0) { lr = 1e-9; }
    const auto denom = sqrt(1.0 + k * k);
    const auto ny = k / denom;
    const auto ns = 1.0 / denom;
    return float3(lx / lr * ns, ny, lz / lr * ns);
}

float3 torus_normal(Prim p, float3 hp) {
    const auto center = p.geo_a.xyz;
    const auto bigR = p.geo_a.w;
    const auto e = hp - center;
    auto l = sqrt(e.x * e.x + e.z * e.z);
    if (l == 0.0) { l = 1e-9; }
    const auto cos_half = p.geo_b.w;
    if (cos_half > -1.0) { // a partial ring's flat ends
        const auto tube = abs(length(float2(l - bigR, e.y)) - p.geo_b.x);
        for (auto i = 0; i < 2; i++) {
            const auto s = sqrt(max(1.0 - cos_half * cos_half, 0.0)) * (i == 0 ? 1.0 : -1.0);
            const auto al = float2(p.geo_b.y * cos_half - p.geo_b.z * s, p.geo_b.z * cos_half + p.geo_b.y * s);
            const auto n = i == 0 ? float2(-al.y, al.x) : float2(al.y, -al.x);
            if (dot(e.xz, al) > 0.0 && abs(dot(e.xz, n)) < tube) {
                return float3(n.x, 0.0, n.y);
            }
        }
    }
    const auto c = float3(e.x / l * bigR, 0.0, e.z / l * bigR);
    return normalize(e - c);
}

float3 ring_normal(Prim p, float3 hp) {
    const auto cx = p.geo_a.x;
    const auto cz = p.geo_a.y;
    const auto cy = p.geo_a.w;
    auto height = p.geo_b.x;
    if (height <= 0.0) {
        height = 0.03;
    }
    const auto band_half = height * 0.5;
    if (p.geo_b.y > 0.0) {
        // Solid: the face hp is nearest to, sure of itself far from the origin too.
        const auto e = hp - float3(cx, cy, cz);
        const auto l = max(length(e.xz), 1e-9);
        const auto d = l - p.geo_a.z;
        const auto arc_l = length(p.geo_b.zw);
        if (arc_l > 0.0) { // a partial ring's flat ends
            const auto mid = p.geo_b.zw / arc_l;
            const auto ch = arc_l - 2.0;
            const auto near = min(band_half - abs(e.y), p.geo_b.y * 0.5 - abs(d));
            for (auto i = 0; i < 2; i++) {
                const auto s = sqrt(max(1.0 - ch * ch, 0.0)) * (i == 0 ? 1.0 : -1.0);
                const auto al = float2(mid.x * ch - mid.y * s, mid.y * ch + mid.x * s);
                const auto n = i == 0 ? float2(-al.y, al.x) : float2(al.y, -al.x);
                if (dot(e.xz, al) > 0.0 && abs(dot(e.xz, n)) < near) { return float3(n.x, 0.0, n.y); }
            }
        }
        if (band_half - abs(e.y) < p.geo_b.y * 0.5 - abs(d)) { return float3(0.0, e.y < 0.0 ? -1.0 : 1.0, 0.0); }
        return float3(e.x, 0.0, e.z) * ((d < 0.0 ? -1.0 : 1.0) / l);
    }
    if (hp.y <= cy - band_half + 1e-4) {
        return float3(0.0, -1.0, 0.0);
    }
    if (hp.y >= cy + band_half - 1e-4) {
        return float3(0.0, 1.0, 0.0);
    }
    const auto lx = hp.x - cx;
    const auto lz = hp.z - cz;
    auto l = sqrt(lx * lx + lz * lz);
    if (l == 0.0) { l = 1e-9; }
    return float3(lx / l, 0.0, lz / l);
}

float3 lens_normal(Prim p, float3 hp) {
    const auto cx = p.geo_a.x;
    const auto cy = p.geo_a.y;
    const auto cz = p.geo_a.z;
    const auto r_front = p.geo_b.x;
    const auto r_back = p.geo_b.y;
    auto thickness = p.geo_b.z;
    if (thickness <= 0.0) {
        thickness = 0.004;
    }
    const auto half_t = thickness * 0.5;
    const auto y_front = cy - half_t + r_front;
    const auto y_back = cy + half_t - r_back;
    if (hp.y < cy) {
        auto n = float3(hp.x - cx, hp.y - y_front, hp.z - cz);
        const auto l = length(n);
        if (l > 1e-12) {
            return n / l;
        }
        return float3(0.0, -1.0, 0.0);
    }
    auto n = float3(hp.x - cx, hp.y - y_back, hp.z - cz);
    const auto l = length(n);
    if (l > 1e-12) {
        return n / l;
    }
    return float3(0.0, 1.0, 0.0);
}

float3 normal_at(Prim p, float3 hp, float3 rd) {
    const auto kind = p.info.x;
    if (FEAT_PRIM_SPHERE && kind == PRIM_SPHERE) {
        return normalize(hp - p.geo_a.xyz);
    }
    if (FEAT_PRIM_PLANE && kind == PRIM_PLANE) {
        return p.geo_a.xyz;
    }
    if (FEAT_PRIM_BOX && kind == PRIM_BOX) {
        return box_normal(p, hp);
    }
    if (FEAT_PRIM_CYLINDER && kind == PRIM_CYLINDER) {
        return cylinder_normal(p, hp);
    }
    if (FEAT_PRIM_CONE && kind == PRIM_CONE) {
        return cone_normal(p, hp, rd);
    }
    if (FEAT_PRIM_RING && kind == PRIM_RING) {
        return ring_normal(p, hp);
    }
    if (FEAT_PRIM_LENS && kind == PRIM_LENS) {
        return lens_normal(p, hp);
    }
    if (!FEAT_PRIM_TORUS) {
        return float3(0.0, 1.0, 0.0);
    }
    return torus_normal(p, hp);
}

// PCG, the same one grain_pcg uses. Duplicated here rather than imported
// because trace.h imports this module and the dependency cannot run both
// ways.
float sh_rr_u01() {
    sh_rr_state = sh_rr_state * 747796405u + 2891336453u;
    const auto word = ((sh_rr_state >> ((sh_rr_state >> 28u) + 4u)) ^ sh_rr_state) * 277803737u;
    return float((word >> 22u) ^ word) * (1.0 / 4294967296.0);
}

// Linear Rec.709 luminance, for weighting penumbra widths by how much light each
// blocked source actually contributes.
float shadow_luma(float3 c) {
    return 0.2126 * c.x + 0.7152 * c.y + 0.0722 * c.z;
}

// A campfire's sub-lights inherit the fire's emitter radius, falling back to the
// global default when the scene did not give one.
// The factor that turns a sub-light's flickering amplitude back into the fire's
// steady output, for the penumbra-width vote only. cf.param.x is the authored
// brightness the flicker oscillates around.
float campfire_steady_scale(CampfireParams cf, CampfireSample sl) {
    return cf.param.x / max(sl.intensity, PENUMBRA_EPS);
}

// 0 means the scene declared no size, which shadow_aux_note resolves from
// distance rather than substituting a fixed one. The size breathes with the
// flicker, so it comes from the sub-light sample, not the static parameters.
float campfire_light_radius(CampfireSample sl) {
    return sl.radius;
}

uint campfire_light_count(CampfireParams cf) {
    const auto n = to_u32(cf.color.w);
    if (n == 0u) {
        return 3u;
    }
    return min(n, 3u);
}

void shadow_aux_reset() {
    sh_deficit = float3(0.0, 0.0, 0.0);
    sh_full = float3(0.0, 0.0, 0.0);
    sh_pen_sum = 0.0;
    sh_pen_w = 0.0;
    sh_deficit_m = float3(0.0, 0.0, 0.0);
    sh_full_m = float3(0.0, 0.0, 0.0);
    sh_pen_sum_m = 0.0;
    sh_pen_w_m = 0.0;
    sh_ao = 1.0;
    sh_ao_direct = 1.0;
    sh_ambient = float3(0.0, 0.0, 0.0);
}

// A declared radius is a world size and is used as given. An undeclared one
// becomes an angle: the same assumed angular size at any range. Every consumer
// of a light's size resolves it through here, so the width formula and the tests
// in front of it can never disagree about how big a light is.
float resolved_light_radius(float declared_r, float ldist) {
    if (declared_r > 0.0) {
        return declared_r;
    }
    return min(PENUMBRA_LIGHT_RADIUS * ldist / PENUMBRA_LIGHT_REF_DIST, PENUMBRA_LIGHT_MAX_RADIUS);
}

// World size of one pixel at this depth, so the penumbra width is expressed in
// the units the screen-space filter will gather in.
float pixel_world_size(float3 hp) {
    return 2.0 * params.fov_scale * length(hp - eye_pos()) / float(params.height);
}

// shadow_aux_note records the light one blocked source is withholding from this
// point, and how wide its penumbra should be.
//
// The width is pure geometry: a light of radius r, an occluder at t_block from
// the receiver and the light at ldist project a half-shadow of r*t/(ldist-t)
// onto the receiver. One blocker distance sizes it exactly, which is what makes
// contact hardening free — an occluder touching the surface gives t=0 and a hard
// edge, and the shadow softens with height on its own.
//
// Several blocked lights are averaged by contribution, so the brightest shadow
// dominates the width without the result jumping when they trade places.
// `occl` is the share of this light the blocker is actually withholding: 1 for
// anything opaque, 1 - GLASS_SHADOW_TRANSMIT for a glass pane that casts. It
// scales the deficit and the width vote but never `full`, which has to keep
// meaning "what would arrive unoccluded" at every pixel or the filter's
// deficit/full ratio stops comparing like with like across neighbours.
void shadow_aux_note(float3 hp, float3 total, float ldist, float t_block, float declared_r, float weight_scale, float occl) {
    if (sh_record) {
        shadow_aux_note_px(pixel_world_size(hp), total, ldist, t_block, declared_r, weight_scale, occl);
    }
}

// px: pixel_world_size at the hit.
void shadow_aux_note_px(float px, float3 total, float ldist, float t_block, float declared_r, float weight_scale, float occl) {
    // Every caller but the primary diffuse hit resets these on the next shade
    // and never snapshots them. The power mean below costs a pow() per blocked
    // light, so it is worth not doing for a record that is discarded.
    if (!sh_record) {
        return;
    }
    // penumbra_blur_vote = false (weight_scale 0) writes the muted channel, not
    // the local one. Dropping those lights from the filter entirely left their
    // shadows as point samples — hard sun/moon umbrae. Mixing them into frac
    // was the original bug: a blocked moon is brighter than the campfire, so
    // every indoor pixel's frac sat near 1 and the campfire edge had no
    // contrast left to blur.
    const auto muted = weight_scale <= 0.0;
    if (muted) {
        sh_full_m = sh_full_m + total;
    } else {
        sh_full = sh_full + total;
    }
    if (t_block < 0.0 || occl <= 0.0) {
        return;
    }
    const auto blocked = total * occl;
    if (muted) {
        sh_deficit_m = sh_deficit_m + blocked;
    } else {
        sh_deficit = sh_deficit + blocked;
    }
    const auto light_r = resolved_light_radius(declared_r, ldist);
    // A blocker closer to the light than the light's own radius is *inside* the
    // source, and r*t/(ldist-t) diverges there. Clamping the gap to the source's
    // own radius bounds the width at r*t/r = t: a penumbra can be as wide as the
    // throw distance and no wider, which is the correct limit for an occluder
    // sitting in the emitter.
    //
    // This used to `return` instead, withholding the penumbra and drawing a hard
    // edge, out of a fear that blurring such a shadow would leak light through
    // whatever encloses the lamp. That fear was misplaced twice over. The leaking
    // it was guarding against turned out to be the *old* depth tolerance, which
    // reached 43% of the depth at grazing angles and has since been replaced by
    // an exact plane prediction; and the width no longer runs away regardless,
    // because shadow_radius() compresses rather than clips.
    //
    // What the guard did do was fire on every campfire in the game. A fire's logs
    // lie across the flame, so the blocker really is inside the emitter, gap is
    // ~0, and every log drew a pitch-black razor-edged shadow — the one case
    // where the answer should obviously have been "very soft indeed".
    const auto gap = max(ldist - t_block, light_r);
    const auto pen = (light_r * t_block / gap) / max(px, PENUMBRA_EPS);
    // Weighted by how much light this source represents, so the brightest shadow
    // sets the width without the result jumping when two lights trade places.
    //
    // `weight_scale` divides out any animated amplitude. Penumbra width is pure
    // geometry — r * t / gap — and does not depend on brightness at all; the
    // luminance here only arbitrates *which* blocked light's width wins. Letting
    // an instantaneous flicker do that arbitration makes the blur radius pulse
    // on surfaces the flickering light never reaches: a campfire sealed behind a
    // closed door is fully blocked, so it is still recorded (correctly — its
    // light really is missing), and its vote on the width then throbbed at the
    // flame's rate. Measured on the server-room frame, that alone moved the
    // radius on 26.6% of filtered pixels, by up to 5.7 px.
    auto scale = weight_scale;
    if (muted) {
        // Muted lights still vote among themselves; the flag only keeps them
        // off the local channel.
        scale = 1.0;
    }
    // Weighted by the light this source is *withholding*, so a pane letting half
    // of it through votes at half strength on the width its neighbours share.
    const auto weight = shadow_luma(total) * scale * occl;
    // Combined as a contribution-weighted *power* mean with a negative exponent,
    // not an arithmetic one.
    //
    // Several lights blocked at one point have to agree on a single width, and
    // the average chosen decides what the surface looks like. An arithmetic mean
    // is the wrong one: superimpose a hard step on a soft ramp and the result
    // reads hard — the sharpest component dominates what the eye sees — but the
    // arithmetic mean smears it. A contact shadow at 0.5 px crossing a broad one
    // at 60 averages to 30, and the contact edge is gone. That is the "contact
    // shadows are uniformly soft" report, and it is why every attempt to fix it
    // by splitting the deficit into per-width bands was solving the wrong
    // problem: the goal was only ever to avoid taking this average.
    //
    // A negative exponent lets the tightest blocked light pull the result toward
    // itself, in proportion to how much light it actually blocks, so a negligible
    // sliver cannot harden everything. SHADOW_WIDTH_MEAN_POWER = -1 cancels back
    // to the arithmetic mean exactly, 1 is the harmonic mean, and large values
    // approach the minimum.
    //
    // It is also structurally incapable of inventing edges, unlike every banded
    // scheme: there is one signal filtered at one radius, so there is no
    // partition whose parts can fail to recombine.
    const auto term = weight / pow(max(pen, SHADOW_WIDTH_FLOOR), SHADOW_WIDTH_MEAN_POWER);
    if (muted) {
        sh_pen_sum_m = sh_pen_sum_m + term;
        sh_pen_w_m = sh_pen_w_m + weight;
    } else {
        sh_pen_sum = sh_pen_sum + term;
        sh_pen_w = sh_pen_w + weight;
    }
}

float shadow_chan_pen(float sum, float w) {
    if (w > 0.0 && sum > 0.0) {
        return pow(w / sum, 1.0 / SHADOW_WIDTH_MEAN_POWER);
    }
    return 0.0;
}

ShadowAux shadow_aux_snapshot(float3 tw, float3 n, float depth) {
    const auto pen = shadow_chan_pen(sh_pen_sum, sh_pen_w);
    const auto pen_m = shadow_chan_pen(sh_pen_sum_m, sh_pen_w_m);
    // The fraction needs no scaling at all — tw and AO are in both sums.
    const auto eps = float3(PENUMBRA_EPS, PENUMBRA_EPS, PENUMBRA_EPS);
    const auto frac = sh_deficit / max(sh_full, eps);
    const auto frac_m = sh_deficit_m / max(sh_full_m, eps);
    return ShadowAux{frac, pen, n, depth, frac, 0.0, tw * sh_full * sh_ao_direct, 0.0,
        frac_m, pen_m, frac_m, 0.0, tw * sh_full_m * sh_ao_direct, 0.0,
        float3(0.0, 0.0, 0.0), -1.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), -1.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), 0.0,
        // Bounce filter slots: ping, pong, history, history-write, prev
        // geometry, held-out albedo.
        float3(0.0, 0.0, 0.0), 0.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), 0.0, float3(0.0, 0.0, 0.0), 0.0,
        float3(0.0, 0.0, 0.0), 0.0, float3(1.0, 1.0, 1.0), 0.0};
}

// Returns (t_block, transmittance); see blocker_bvh_any_hit. Planes and terrain
// are always opaque, so only the BVH can come back partly transparent.
float2 shadow_blocker_t(float3 origin, float3 dir, float max_t) {
    prof_inc(PROF_SHADOW_RAYS, 1u);
    prof_inc(PROF_SHR_BASE + min(sh_src, SHR_COUNT - 1u), 1u);
    auto best = -1.0;
    auto trans = 1.0;
    const auto blk = blocker_bvh_any_hit(origin, dir, max_t);
    const auto tb = blk.x;
    if (tb >= 0.0) {
        trans = blk.y;
        // The approximate widest pick stops here, exactly as the plain any-hit
        // did. Falling through to the plane list and the terrain march to ask
        // whether either is *farther* is what a widest search would want, and it
        // is not worth what it costs: on the night villa it more than doubled
        // the terrain marching (281k steps to 677k) for a frame whose blockers
        // are already found in the BVH. Precedence between the BVH and terrain
        // was arbitrary before and stays arbitrary; only the choice *within* the
        // blocker tree drove the artifact this exists to fix.
        //
        // Only an *opaque* hit may take that early return. A glass-only hit has
        // to go on and ask the plane list and the terrain, or a wall standing
        // behind a pane would stop casting its own shadow.
        if (trans <= 0.0 && !SHADOW_NEAREST_BLOCKER && (!SHADOW_WIDEST_BLOCKER || !SHADOW_WIDEST_EXACT)) {
            prof_inc(PROF_SHADOW_BLOCK, 1u);
            return float2(tb, 0.0);
        }
        best = tb;
    }
    const auto limit = max_t - 0.05;
    for (auto i = 0u; i < params.blocker_plane_count; i = i + 1u) {
        const auto bi = S.idx_tables[params.table_base.x + i];
        const auto t = intersect_blocker(bi, origin, dir);
        if (t > RAY_EPSILON && t < limit) {
            if (!SHADOW_NEAREST_BLOCKER && !SHADOW_WIDEST_BLOCKER) {
                prof_inc(PROF_SHADOW_BLOCK, 1u);
                return float2(t, 0.0);
            }
            if (SHADOW_WIDEST_BLOCKER && !SHADOW_WIDEST_EXACT) {
                prof_inc(PROF_SHADOW_BLOCK, 1u);
                return float2(t, 0.0);
            }
            trans = 0.0;
            if (SHADOW_WIDEST_BLOCKER) {
                best = max(best, t);
            } else if (best < 0.0 || t < best) {
                best = t;
            }
        }
    }
    for (auto i = 0u; i < params.terrain_count; i = i + 1u) {
        if (terrain_shadow_skip(i, origin, dir, max_t)) {
            continue;
        }
        const auto t = hit_terrain(i, origin, dir, max_t, true, true);
        if (t > RAY_EPSILON && t < limit) {
            if (!SHADOW_NEAREST_BLOCKER && !SHADOW_WIDEST_BLOCKER) {
                prof_inc(PROF_SHADOW_BLOCK, 1u);
                return float2(t, 0.0);
            }
            if (SHADOW_WIDEST_BLOCKER && !SHADOW_WIDEST_EXACT) {
                prof_inc(PROF_SHADOW_BLOCK, 1u);
                return float2(t, 0.0);
            }
            trans = 0.0;
            if (SHADOW_WIDEST_BLOCKER) {
                best = max(best, t);
            } else if (best < 0.0 || t < best) {
                best = t;
            }
        }
    }
    // The clay face is opaque, as terrain is.
    if (FEAT_CLAY && S.clay.spec.w == 0.0f) {
        const auto t = hit_clay(origin, dir, limit);
        if (t > RAY_EPSILON && t < limit) {
            if (!SHADOW_NEAREST_BLOCKER && !SHADOW_WIDEST_BLOCKER) {
                prof_inc(PROF_SHADOW_BLOCK, 1u);
                return float2(t, 0.0);
            }
            if (SHADOW_WIDEST_BLOCKER && !SHADOW_WIDEST_EXACT) {
                prof_inc(PROF_SHADOW_BLOCK, 1u);
                return float2(t, 0.0);
            }
            trans = 0.0;
            if (SHADOW_WIDEST_BLOCKER) {
                best = max(best, t);
            } else if (best < 0.0 || t < best) {
                best = t;
            }
        }
    }
    if (best >= 0.0) {
        prof_inc(PROF_SHADOW_BLOCK, 1u);
    }
    return float2(best, trans);
}

// --- shadow visibility reuse ---------------------------------------------------
//
// plans/shadow-visibility-reuse.md. In a still frame nearly every shadow ray a
// primary diffuse hit casts returns exactly what it returned last frame, so
// each pixel keeps its answers (sv_slot) and the surface they belong to
// (sv_geo), and the next frame takes them instead of tracing wherever that
// surface is still under it and nothing between it and the light moved.
//
// The answer kept is shadow_blocker_t's whole result, not a bit: the nearest
// blocker sizes the penumbra. A reused answer is the traced one, so a still
// frame is unchanged. Only opaque-or-clear results are kept; partly through
// glass is traced every time.

// A light is known by its position: what a shadow ray toward it depends on. A
// light that moves, or a list that is reordered or grows, is a new key.
uint sv_light_key(float3 pos) {
    auto h = bounce_hash(as_type<uint>(pos.x));
    h = bounce_hash(h ^ as_type<uint>(pos.y));
    h = bounce_hash(h ^ as_type<uint>(pos.z));
    return max(h & ~SV_EDGE, 1u);
}

uint sv_count(uint meta) {
    return (meta >> SV_COUNT_SHIFT) & 255u;
}

// The sets this frame writes and last frame wrote, for the record being
// shaded: sets 0 and 1 hold the pixel's own hit, 2 and 3 its first secondary
// diffuse hit (sv_layer 1).
uint sv_set_now() {
    return (S.sv_frame & 1u) + 2u * sv_layer;
}

uint sv_set_prev() {
    return ((S.sv_frame & 1u) ^ 1u) + 2u * sv_layer;
}

uint sv_slot_at(uint set, uint k, uint px) {
    return (set * SV_SLOTS + k) * S.sv_px + px;
}

// Octahedral, 10 bits per axis.
uint sv_pack_normal(float3 n) {
    auto p = n.xy / (abs(n.x) + abs(n.y) + abs(n.z));
    if (n.z < 0.0f) {
        p = (1.0f - abs(p.yx)) * select(float2(-1.0f), float2(1.0f), p >= 0.0f);
    }
    const auto q = to_u32(clamp(p * 0.5f + 0.5f, 0.0f, 1.0f) * 1023.0f + 0.5f);
    return q.x | (q.y << 10u);
}

float3 sv_unpack_normal(uint meta) {
    const auto p = float2(float(meta & 1023u), float((meta >> 10u) & 1023u)) / 1023.0f * 2.0f - 1.0f;
    auto n = float3(p, 1.0f - abs(p.x) - abs(p.y));
    const auto t = max(-n.z, 0.0f);
    n.xy = n.xy + select(float2(t), float2(-t), n.xy >= 0.0f);
    return normalize(n);
}

// fx_reproject through sv_prev_*, which the host keeps whether or not MetalFX
// runs.
float3 sv_reproject(float3 wp) {
    const auto d = wp - S.sv_prev_pos.xyz;
    const auto pz = dot(d, S.sv_prev_fwd.xyz);
    if (pz <= 1e-4f) {
        return float3(0.0f, 0.0f, -1.0f);
    }
    const auto u = dot(d, S.sv_prev_right.xyz) / pz / (params.aspect * params.fov_scale);
    const auto v = dot(d, S.sv_prev_up.xyz) / pz / params.fov_scale;
    return float3((u * 0.5f + 0.5f) * float(params.width), (0.5f - v * 0.5f) * float(params.height), pz);
}

// Whole 8x8 tiles refresh together, spread over the screen by a 4x4 Bayer
// order of tiles. Per pixel, the few lanes re-tracing every light would hold
// their whole SIMD group for as long as a full trace, and save almost nothing.
bool sv_refresh_tile(uint2 gid) {
    const auto t = gid >> 3u;
    const auto rank = SV_BAYER[(t.y & 3u) * 4u + (t.x & 3u)];
    return (rank * S.sv_refresh) / 16u == S.sv_frame % S.sv_refresh;
}

// Picks last frame's record of this hit, if there is one to trust: the
// pixel's own when it holds this very point (the camera and the surface
// stood still), else the pixel the point reprojects to, if it lies on this
// surface close by.
void sv_begin(float3 hp, float3 n) {
    sv_src = 0xffffffffu;
    sv_shift = false;
    sv_n = 0u;
    if (((S.sv_read >> sv_layer) & 1u) == 0u) {
        return;
    }
    if (S.sv_refresh > 0u && sv_refresh_tile(bounce_gid)) {
        return;
    }
    const auto prev = sv_set_prev() * S.sv_px;
    const auto own = S.sv_geo[prev + sv_cur];
    if (sv_count(own.meta) != SV_NO_SURFACE && all(float3(own.pos) == hp) &&
        (own.meta & 0xfffffu) == sv_pack_normal(n)) {
        sv_src = sv_cur;
        sv_src_meta = own.meta;
        return;
    }
    // On screen the point is where the portals in between show it, and a
    // reflected or refracted one where its image stands (sv_image): straight
    // on from the camera by the whole path's length. A flat mirror's image of
    // a point at rest is at rest too, so it reprojects like any point; where
    // the image does move -- a curved mirror, a bump -- the record found there
    // holds another point and the test below turns it down.
    auto hp_scr = hp;
    if (sv_layer != 0u) {
        if (all(sv_image == float3(0.0f))) {
            return;
        }
        hp_scr = sv_image;
    } else if (FEAT_PORTAL && eye_path != 0u) {
        auto n_scr = n;
        portal_near(eye_path, hp_scr, n_scr);
    }
    const auto pp = sv_reproject(hp_scr);
    if (pp.z <= 0.0f || pp.x < 0.0f || pp.y < 0.0f || pp.x >= float(params.width) || pp.y >= float(params.height)) {
        return;
    }
    // The pixel it falls in, then the nearest ones beside and above or below:
    // at a silhouette the camera's sub-pixel jitter puts one surface in the
    // pixel on one frame and the other on the next, and the record of this one
    // is next door.
    const auto px = pixel_world_size(sv_layer != 0u ? sv_image : hp);
    const auto cx = to_u32(pp.x);
    const auto cy = to_u32(pp.y);
    const auto nx = select(int(cx) - 1, int(cx) + 1, fract(pp.x) >= 0.5f);
    const auto ny = select(int(cy) - 1, int(cy) + 1, fract(pp.y) >= 0.5f);
    for (auto k = 0u; k < 3u; k = k + 1u) {
        const auto qx = k == 1u ? nx : int(cx);
        const auto qy = k == 2u ? ny : int(cy);
        if (qx < 0 || qy < 0 || qx >= int(params.width) || qy >= int(params.height)) {
            continue;
        }
        const auto pi = pixel_index(uint(qx), uint(qy));
        const auto g = S.sv_geo[prev + pi];
        if (sv_count(g.meta) == SV_NO_SURFACE || dot(sv_unpack_normal(g.meta), n) < SV_MIN_DOT) {
            continue;
        }
        const auto d = float3(g.pos) - hp;
        if (abs(dot(d, n)) > SV_PLANE_PX * px || dot(d, d) > (SV_LATERAL_PX * px) * (SV_LATERAL_PX * px)) {
            continue;
        }
        sv_src = pi;
        sv_src_meta = g.meta;
        // A blurred lobe is aimed at the same point every frame (lobe_seed),
        // but from the jittered hit, so it lands there only up to rounding.
        sv_shift = dot(d, d) > (SV_SAME_PX * px) * (SV_SAME_PX * px);
        return;
    }
}

// Stamps the surface this record's slots belong to and disarms it: one own
// hit and one secondary hit per pixel write them.
void sv_end(float3 hp, float3 n) {
    S.sv_geo[sv_set_now() * S.sv_px + sv_cur] =
        SvGeo{packed_float3(hp), sv_pack_normal(n) | (sv_n << SV_COUNT_SHIFT)};
    if (sv_layer == 0u) {
        sv_dst = 0xffffffffu;
    } else {
        sv2_dst = 0xffffffffu;
    }
    sv_cur = 0xffffffffu;
    sv_src = 0xffffffffu;
}

// Does the segment a..b cross a box a blocker swept since last frame?
bool sv_dyn_hit(float3 a, float3 b) {
    const auto d = b - a;
    const auto inv = 1.0f / select(d, float3(1e-12f), abs(d) < 1e-12f);
    for (auto i = 0u; i < S.sv_dyn_n; i = i + 1u) {
        const auto t0 = (S.sv_dyn[2u * i].xyz - a) * inv;
        const auto t1 = (S.sv_dyn[2u * i + 1u].xyz - a) * inv;
        const auto lo = min(t0, t1);
        const auto hi = max(t0, t1);
        if (max(max(lo.x, lo.y), max(lo.z, 0.0f)) <= min(min(hi.x, hi.y), min(hi.z, 1.0f))) {
            return true;
        }
    }
    return false;
}

// shadow_blocker_t for a light at lpos, through the slots while sv_on.
float2 sv_shadow(float3 ep, float3 ln, float ldist, float3 lpos) {
    if (!sv_on) {
        if (q_on && !sh_rr_on) {
            q_slot = 0xffffffffu;
            return float2(SQ_POSTPONE, 1.0);
        }
        return shadow_blocker_t(ep, ln, ldist);
    }
    const auto key = sv_light_key(lpos);
    auto found = false;
    auto nearest = 0.0f;
    // Why a light was traced after all, for the profile counters.
    auto why = PROF_SV_NOSLOT;
    if (sv_src == 0xffffffffu) {
        why = select(PROF_SV_NOHIST, PROF_SV_REFRESH, S.sv_read != 0u && S.sv_refresh > 0u && sv_refresh_tile(bounce_gid));
    } else if (S.sv_dyn_n > 0u && sv_dyn_hit(ep, lpos)) {
        why = PROF_SV_DYN;
    } else {
        const auto prev = sv_set_prev();
        const auto cnt = min(sv_count(sv_src_meta), SV_SLOTS);
        // Lights are shaded in the same order every frame, so the slot this
        // one is about to be written to is where last frame's usually is.
        auto k = select(0u, sv_n, sv_n < cnt);
        for (auto i = 0u; i < cnt; i = i + 1u) {
            const auto s = S.sv_slot[sv_slot_at(prev, k, sv_src)];
            if ((s.x & ~SV_EDGE) == key) {
                // A point other than the one traced, beside a neighbour that
                // disagreed: the shadow's edge may lie between the two.
                const auto edge = sv_shift && (s.x & SV_EDGE) != 0u;
                found = !edge;
                why = select(PROF_SV_REUSED, PROF_SV_EDGE, edge);
                nearest = as_type<float>(s.y);
                break;
            }
            k = select(k + 1u, 0u, k + 1u >= cnt);
        }
    }
    if (sv_layer == 0u) {
        prof_inc(why, 1u);
    } else if (found) {
        prof_inc(PROF_SV2_REUSED, 1u);
    }
    auto slot = 0xffffffffu;
    if (sv_n < SV_SLOTS) {
        slot = sv_slot_at(sv_set_now(), sv_n, sv_cur);
    }
    if (!found && q_on && !sh_rr_on) {
        // The slot is taken now and filled when the ray is traced.
        q_slot = slot;
        q_key = key;
        sv_n = sv_n + select(0u, 1u, slot != 0xffffffffu);
        return float2(SQ_POSTPONE, 1.0);
    }
    float2 blk;
    if (found) {
        blk = float2(nearest, select(0.0f, 1.0f, nearest < 0.0f));
    } else {
        blk = shadow_blocker_t(ep, ln, ldist);
    }
    if (slot != 0xffffffffu && sv_keepable(blk)) {
        S.sv_slot[slot] = uint2(key, as_type<uint>(blk.x));
        sv_n = sv_n + 1u;
    }
    return blk;
}

// A slot holds clear or blocked, not a pane's fraction.
bool sv_keepable(float2 blk) {
    return (blk.x < 0.0f && blk.y >= 1.0f) || (blk.x >= 0.0f && blk.y <= 0.0f);
}

// Answers a postponed ray's slot. One that cannot be kept gets key 0, which no
// light has.
void sv_answer(uint slot, uint key, float2 blk) {
    if (slot != 0xffffffffu) {
        S.sv_slot[slot] = sv_keepable(blk) ? uint2(key, as_type<uint>(blk.x)) : uint2(0u, as_type<uint>(-1.0f));
    }
}

// Lists a shadow ray for shadow_rays; false when the list is full.
bool q_push(float3 ep, float3 ln, float ldist, float3 total, float light_r, float vote) {
    const auto k = atomic_fetch_add_explicit(S.sq_n, 1u, memory_order_relaxed);
    if (k >= S.sq_cap) {
        return false;
    }
    S.sq_ray[k] = ShadowRay{packed_float3(ep), ldist, packed_float3(ln), q_slot};
    const auto w = select(q_w, float3(1.0), sh_record);
    S.sq_light[k] = ShadowRayLight{packed_float3(total * w), light_r, vote, q_key, q_head,
                                   sh_src | q_chan | select(0u, SQ_OWN, sh_record)};
    q_head = k;
    return true;
}

// sv_edges marks, in this frame's records, each slot whose light a neighbour
// (of the 8) saw differently: where a shadow edge runs. Next frame, a hit
// reusing a record from a point other than its own re-traces those lights.
// Runs after trace_main. It writes only the edge bit of its own keys, which it
// masks off its neighbours'.
void sv_edges(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height || S.sv_write == 0u) {
        return;
    }
    sv_edges_of(gid, S.sv_frame & 1u);
    if ((S.sv_write & 2u) != 0u) {
        sv_edges_of(gid, (S.sv_frame & 1u) + 2u);
    }
}

void sv_edges_of(uint3 gid, uint set) {
    const auto gb = set * S.sv_px;
    const auto idx = pixel_index(gid.x, gid.y);
    const auto me = S.sv_geo[gb + idx].meta;
    const auto cnt = sv_count(me);
    if (cnt == SV_NO_SURFACE || cnt == 0u) {
        return;
    }
    array<uint, SV_SLOTS> keys;
    auto blocked = 0u;
    for (auto k = 0u; k < SV_SLOTS; k = k + 1u) {
        keys[k] = 0u;
        if (k < cnt) {
            const auto s = S.sv_slot[sv_slot_at(set, k, idx)];
            keys[k] = s.x & ~SV_EDGE;
            blocked = blocked | (select(0u, 1u, as_type<float>(s.y) >= 0.0f) << k);
        }
    }
    auto edge = 0u;
    for (auto dy = -1; dy <= 1; dy = dy + 1) {
        for (auto dx = -1; dx <= 1; dx = dx + 1) {
            const auto nx = int(gid.x) + dx;
            const auto ny = int(gid.y) + dy;
            if ((dx == 0 && dy == 0) || nx < 0 || ny < 0 || nx >= int(params.width) || ny >= int(params.height)) {
                continue;
            }
            const auto ni = pixel_index(uint(nx), uint(ny));
            const auto nc = sv_count(S.sv_geo[gb + ni].meta);
            if (nc == SV_NO_SURFACE) {
                continue;
            }
            for (auto j = 0u; j < min(nc, SV_SLOTS); j = j + 1u) {
                const auto s = S.sv_slot[sv_slot_at(set, j, ni)];
                const auto nb = select(0u, 1u, as_type<float>(s.y) >= 0.0f);
                const auto key = s.x & ~SV_EDGE;
                // Neighbours shade the same lights in the same order, mostly.
                auto k = j;
                if (j >= cnt || keys[j] != key) {
                    for (k = 0u; k < cnt && keys[k] != key; k = k + 1u) {
                    }
                }
                if (k < cnt && ((blocked >> k) & 1u) != nb) {
                    edge = edge | (1u << k);
                }
            }
        }
    }
    for (auto k = 0u; k < cnt; k = k + 1u) {
        if (((edge >> k) & 1u) != 0u) {
            S.sv_slot[sv_slot_at(set, k, idx)].x = keys[k] | SV_EDGE;
        }
    }
}

float tw_peak(float3 tw) {
    return max(tw.x, max(tw.y, tw.z));
}

float3 spot_dir(float yaw, float pitch) {
    const auto cp = cos(pitch);
    return float3(sin(yaw) * cp, sin(pitch), -cos(yaw) * cp);
}

// Shared core for one point light (static lights + campfire sub-lights).
// Tuning knobs at the top of this file: LIGHT_CULL_EPS, SHADOW_SKIP_LEVELS,
// LIGHT_ATTEN_BASE, LIGHT_ATTEN_QUADRATIC. tw is the ray segment throughput.
// spec/shine add Blinn–Phong highlights when spec > 0 (diffuse/checker/glass).
// Point-light distance attenuation: inverse-square-ish falloff with a flat top
// near the light, joined smoothly.
//
// The intended shape is `min(1, 1/(BASE + q*d²))`. Written that way it has a
// *corner*: the flat top runs out to `BASE + q*d² = 1`, which with BASE = 0.5 and
// q = 0.08 is exactly d = 2.5, and the slope jumps from 0 to -0.4/unit there.
// The value is continuous, so it is easy to assume this is harmless — but the
// eye differentiates, and a slope discontinuity in an otherwise smooth gradient
// is a Mach band. The result was a hard round ring at a fixed 2.5-unit radius
// around *every* point light in every scene, independent of geometry.
//
// So express it as `1/max(1, u)` and smooth the max instead. This is the
// standard hyperbolic soft-max: it equals the sharp one when KNEE = 0, and KNEE
// buys a rounded join at the cost of dipping `sqrt(KNEE)/2` below it at the
// corner. That cost is strictly local — measured 3.7% at the ring radius, 1.2%
// one unit inside it, 0.3% in the far field — which is why the knee can be wide
// enough to hide the ring without re-lighting any scene.
//
// The far field is unchanged to well under a percent, so the CPU-side cull radius
// in `lightCull` (which inverts the sharp form) stays correct and needs no
// matching constant.
float light_atten(float d2) {
    const auto u = LIGHT_ATTEN_BASE + d2 * LIGHT_ATTEN_QUADRATIC;
    const auto e = u - 1.0;
    return 1.0 / (0.5 * (u + 1.0 + sqrt(e * e + LIGHT_ATTEN_KNEE)));
}

float3 add_point_light_raw(float3 lit, float3 hp, float3 albedo, float3 n, float3 ep, float3 pos, float3 color, float cull_r2, float inv_r2, float3 tw, float3 spot_axis, float cos_outer, float3 rd, float spec, float shine, bool shadow, float light_r, float pen_weight_scale, float no_spec) {
    const auto twm = tw_peak(tw);
    const auto ld = pos - hp;
    const auto d2 = dot(ld, ld);
    // Fog truncation: a light past the medium's visibility distance arrives
    // attenuated to under 5% (add_point_light_raw applies the light path's
    // own attenuation below), so its cull radius shrinks to that distance.
    const auto cull = fog_dims() ? min(cull_r2, fog_here().t_vis * fog_here().t_vis) : cull_r2;
    if (d2 > cull) {
        return lit;
    }
    auto ldist = sqrt(d2);
    if (ldist == 0.0) {
        ldist = 1.0;
    }
    const auto ln = ld / ldist;
    const auto ndl = dot(n, ln);
    if (ndl < 0.001) {
        return lit;
    }
    auto att = light_atten(d2);
    if (inv_r2 > 0.0) {
        const auto x = d2 * inv_r2;
        auto w = 1.0 - x * x;
        if (w < 0.0) {
            w = 0.0;
        }
        att = att * w * w;
    }
    if (cos_outer > 0.0) {
        const auto cos_theta = dot(-ln, spot_axis);
        if (cos_theta < cos_outer) {
            return lit;
        }
        const auto edge = min(0.2, 1.0 - cos_outer);
        att = att * smoothstepf(cos_outer, cos_outer + edge, cos_theta);
    }
    // The light's own path through the medium. This is what lets the cull
    // above be exact, and it is why a foggy scene dims with distance.
    if (fog_dims()) {
        att = att * exp(-fog_here().sigma * ldist);
    }
    const auto color_peak = max(color.x, max(color.y, color.z));
    if (twm * att * ndl * color_peak < LIGHT_CULL_EPS) {
        return lit;
    }
    const auto unshadowed = color * (att * ndl) * albedo;
    auto spec_contrib = float3(0.0);
    // no_spec is the authored `specular = false`. The light still lands
    // diffusely and still casts its shadow; it just grows no highlight. A
    // highlight is the mirror image of the source in the surface, so a point
    // light standing in for something broad — a bounce, a fill, the sky — draws
    // a small bright dot where the thing it stands for would spread a wide dim
    // sheen, and on anything shiny that dot is the most visible thing in frame.
    if (no_spec < 0.5 && spec > 0.0 && shine > 0.0) {
        const auto v = normalize(-rd);
        const auto h = normalize(ln + v);
        const auto ndh = max(dot(n, h), 0.0);
        spec_contrib = color * (att * ndl) * spec * pow(ndh, shine);
    }
    const auto total = unshadowed + spec_contrib;
    const auto peak = max(total.x, max(total.y, total.z));
    // Is this light's shadow worth a BVH traversal? The question is whether the
    // shadow would be *visible*, so it is asked in display space, against the
    // radiance already accumulated at this hit. A dim light landing on an
    // already-lit surface cannot darken it perceptibly no matter what occludes
    // it, while the same light against near-black is the only thing there.
    auto step_levels = display_step_levels(twm * tw_peak(ls_gate_lit(lit)), twm * peak);
    // The display-level gate is only sound while nothing downstream reads the
    // shadow record, so it is off exactly where something does: `sh_record`, the
    // primary diffuse hit with soft shadows on. Every other caller — every
    // bounce segment, the specular pass, the ghost pass — resets these
    // accumulators and never snapshots them, so there the gate is free and
    // stays armed. That is not a detail: the record is one hit per pixel and the
    // frame traces six segments per pixel, so arming it again below depth 0 took
    // shadow rays on the office-sunset atrium view from 1.06M to 605k and the
    // frame from 22.4 ms to 19.7 at 512x320, for no change a pixel can show.
    //
    // A skipped light leaves *nothing* in ShadowAux: no term in `full`, no
    // occlusion in `frac`, and no penumbra width. The gate decides that per
    // pixel against `lit`, which carries the surface texture and — this is the
    // part that matters — the shadows already drawn at this point. So its
    // contour tracks the very edges the filter exists to soften: the same faint
    // source is recorded inside another light's umbra, where `lit` is low, and
    // skipped a pixel outside it. Neighbouring pixels of one flat wall then
    // disagree about which lights the record covers, and `frac = deficit/full`
    // stops meaning the same thing at each of them — the premise the whole
    // filter rests on.
    //
    // Measured on office-sunset, looking up at the standing lamp: over a ~200 px
    // stretch of the shade's shadow the gate suppressed the only wide blocked
    // source, so `pen_px` read 0 px there against 353 px beside it, and the
    // filter drew that stretch as an unfiltered hard step with a texture-shaped
    // boundary against the softened part. This is the same failure as picking a
    // dominant light and as letting a blocked global source set the width: a
    // per-pixel *selection* upstream of a neighbourhood filter.
    //
    // Retiring it *at the primary hit* costs 3.4% on the wall frame (44.5 ->
    // 46.0 ms at 1024x640) and 0.9% on the night villa — the rays it saves there
    // are the cheap coherent ones, at ~3 ns each. Retiring it everywhere, which
    // is what this first did, cost four times that for nothing: no pixel of the
    // record below depth 0 is ever read.
    auto skip_levels = SHADOW_SKIP_LEVELS;
    if (sh_record) {
        skip_levels = 0.0;
    }
    if (gate_under.x >= 0.0 && step_levels >= skip_levels) {
        // A reflected or refracted hit lands on what the pixel already holds:
        // on lit wood with a 1% sheen, not on black. Per channel, because the
        // two can differ in colour.
        const auto base = gate_under + tw * ls_gate_lit(lit);
        const auto add = tw * total;
        step_levels = max(display_step_levels(base.x, add.x),
                          max(display_step_levels(base.y, add.y), display_step_levels(base.z, add.z)));
    }
    if (!shadow || step_levels < skip_levels) {
        return lit + total;
    }
    if (params.shadows == 0u) {
        return lit + total;
    }
    // Bounce hits with the light sampler armed, which replaces the roulette
    // below: defer this light's shadow to the one ray ls_resolve traces after
    // the loop (light_sample.h).
    if (ls_offer(total, peak, ln, ldist)) {
        return lit;
    }
    // Roulette, bounce hits only. `step_levels` is already the right importance
    // measure: it is how far this light's contribution moves the pixel in
    // display space, against what the point has accumulated so far. A light
    // that would visibly shift the pixel gets p = 1 and is traced as always;
    // a marginal one is traced sometimes and scaled up when it is.
    //
    // Dropping the light *entirely* on a miss, rather than keeping it
    // unshadowed, is what makes this unbiased and keeps it non-negative:
    // E[kept] = p * (total * V / p) + (1 - p) * 0 = total * V. Rouletting only
    // the shadow *deficit* would have lower variance but can go negative on a
    // fully blocked light, and clamping that back to zero puts the bias
    // straight back.
    auto rr = 1.0;
    if (sh_rr_on && params.bounce_shadow_rr > 0.0) {
        const auto p = clamp(step_levels / params.bounce_shadow_rr, BOUNCE_SHADOW_RR_MIN_P, 1.0);
        if (p < 1.0) {
            if (sh_rr_u01() >= p) {
                return lit;
            }
            rr = 1.0 / p;
        }
    }
    auto blk = sv_shadow(ep, ln, ldist, pos);
    if (q_on && blk.x == SQ_POSTPONE) {
        // Left out of `lit` until shadow_apply, so the gate above sees this
        // point as darker than it may be: it traces too much, never too little.
        if (q_push(ep, ln, ldist, total, light_r, pen_weight_scale)) {
            return lit;
        }
        blk = shadow_blocker_t(ep, ln, ldist);
        sv_answer(q_slot, q_key, blk);
    }
    const auto t_block = blk.x;
    // 0 behind anything opaque, GLASS_SHADOW_TRANSMIT behind a casting pane.
    const auto trans = blk.y;
    if (t_block < 0.0) {
        // Recorded even though nothing is occluded: the filter widens a penumbra
        // outward as well as inward, so a lit pixel beside a shadow has to know
        // which light it would be losing.
        shadow_aux_note(hp, total, ldist, -1.0, light_r, pen_weight_scale, 0.0);
        return lit + total * rr;
    }
    shadow_aux_note(hp, total, ldist, t_block, light_r, pen_weight_scale, 1.0 - trans);
    return lit + total * trans * rr;
}

float3 add_point_light(float3 lit, float3 hp, float3 albedo, float3 n, float3 ep, Light light, float3 tw, float3 rd, float spec, float shine, bool shadow) {
    auto axis = float3(0.0, 1.0, 0.0);
    auto cos_outer = 0.0;
    if (light.pos.w > 0.5) {
        axis = spot_dir(light.falloff.z, light.falloff.w);
        cos_outer = light.color.w;
    }
    // A light that declares no radius falls back to the global default, so
    // scenes that never mention one behave exactly as before.
    // 0 stays 0: an undeclared size is resolved from distance in shadow_aux_note,
    // where ldist is in scope.
    const auto lr = light.shape.x;
    // shape.y is 1 when the author set penumbra_blur_vote = false.
    auto vote = 1.0;
    if (light.shape.y > 0.5) {
        vote = 0.0;
    }
    // shape.z is free; shape.w is 1 when the light is excluded from specular highlights.
    return add_point_light_raw(lit, hp, albedo, n, ep, light.pos.xyz, light.color.xyz, light.falloff.x, light.falloff.y, tw, axis, cos_outer, rd, spec, shine, shadow, lr, vote, light.shape.w);
}

float2 ao_cell_frac(float fc, uint ncell) {
    if (fc <= 0.0) {
        return float2(0.0, 0.0);
    }
    const auto last = float(ncell - 1u);
    if (fc >= last) {
        return float2(last, 0.0);
    }
    const auto i = floor(fc);
    return float2(i, fc - i);
}

float2 ao_face(float comp, uint pos_face) {
    if (comp >= 0.0) {
        return float2(float(pos_face), comp * comp);
    }
    return float2(float(pos_face + 1u), comp * comp);
}

float ao_corner(uint ix, uint iy, uint iz, uint fx, uint fy, uint fz, float wx, float wy, float wz) {
    const auto base = (((iz * params.ao_ny) + iy) * params.ao_nx + ix) * 6u;
    return wx * S.ao_volume[base + fx] + wy * S.ao_volume[base + fy] + wz * S.ao_volume[base + fz];
}

float ao_sample(float3 p_in, float3 n) {
    const auto p = p_in + n * params.ao_bias;
    const auto fx = (p.x - params.ao_min.x) * params.ao_inv - 0.5;
    const auto fy = (p.y - params.ao_min.y) * params.ao_inv - 0.5;
    const auto fz = (p.z - params.ao_min.z) * params.ao_inv - 0.5;

    const auto cx = ao_cell_frac(fx, params.ao_nx);
    const auto cy = ao_cell_frac(fy, params.ao_ny);
    const auto cz = ao_cell_frac(fz, params.ao_nz);
    const auto ix0 = to_u32(cx.x);
    const auto iy0 = to_u32(cy.x);
    const auto iz0 = to_u32(cz.x);
    const auto ix1 = min(ix0 + 1u, params.ao_nx - 1u);
    const auto iy1 = min(iy0 + 1u, params.ao_ny - 1u);
    const auto iz1 = min(iz0 + 1u, params.ao_nz - 1u);
    const auto tx = cx.y;
    const auto ty = cy.y;
    const auto tz = cz.y;

    const auto fxw = ao_face(n.x, 0u);
    const auto fyw = ao_face(n.y, 2u);
    const auto fzw = ao_face(n.z, 4u);
    const auto fxi = to_u32(fxw.x);
    const auto fyi = to_u32(fyw.x);
    const auto fzi = to_u32(fzw.x);
    const auto wx = fxw.y;
    const auto wy = fyw.y;
    const auto wz = fzw.y;

    const auto c000 = ao_corner(ix0, iy0, iz0, fxi, fyi, fzi, wx, wy, wz);
    const auto c100 = ao_corner(ix1, iy0, iz0, fxi, fyi, fzi, wx, wy, wz);
    const auto c010 = ao_corner(ix0, iy1, iz0, fxi, fyi, fzi, wx, wy, wz);
    const auto c110 = ao_corner(ix1, iy1, iz0, fxi, fyi, fzi, wx, wy, wz);
    const auto c001 = ao_corner(ix0, iy0, iz1, fxi, fyi, fzi, wx, wy, wz);
    const auto c101 = ao_corner(ix1, iy0, iz1, fxi, fyi, fzi, wx, wy, wz);
    const auto c011 = ao_corner(ix0, iy1, iz1, fxi, fyi, fzi, wx, wy, wz);
    const auto c111 = ao_corner(ix1, iy1, iz1, fxi, fyi, fzi, wx, wy, wz);

    const auto c00 = c000 + (c100 - c000) * tx;
    const auto c10 = c010 + (c110 - c010) * tx;
    const auto c01 = c001 + (c101 - c001) * tx;
    const auto c11 = c011 + (c111 - c011) * tx;
    const auto c0 = c00 + (c10 - c00) * ty;
    const auto c1 = c01 + (c11 - c01) * ty;
    return c0 + (c1 - c0) * tz;
}

float2 campfire_cull(CampfireParams cf) {
    const auto range = cf.core.w;
    if (range > 0.0) {
        const auto r2 = range * range;
        return float2(r2, 1.0 / r2);
    }
    const auto peak = max(cf.color.x, max(cf.color.y, cf.color.z)) * cf.param.x * (1.0 + cf.param.z);
    if (peak > LIGHT_CULL_EPS * LIGHT_ATTEN_BASE) {
        const auto r2 = (peak / LIGHT_CULL_EPS - LIGHT_ATTEN_BASE) / LIGHT_ATTEN_QUADRATIC;
        return float2(r2, 0.0);
    }
    return float2(0.0, 0.0);
}

// Shortens a flicker offset to at most max_dist world units, keeping its
// direction so the wander only flattens at the bound instead of being scaled
// down everywhere. max_dist <= 0 means uncapped. Mirrors ClampFlickerTravel()
// in scene/campfire.go.
float3 clamp_flicker_travel(float3 off, float max_dist) {
    if (max_dist <= 0.0) {
        return off;
    }
    const auto d2 = dot(off, off);
    if (d2 <= max_dist * max_dist) {
        return off;
    }
    return off * (max_dist / sqrt(d2));
}

CampfireSample campfire_sublight(CampfireParams cf, uint j, float ts) {
    auto fs = cf.phase.z;
    if (fs <= 0.0) {
        fs = 1.0;
    }
    float3 base = {};
    float3 tint = {};
    if (j == 0u) {
        base = float3(0.22, 0.06, 0.14);
        tint = float3(1.00, 0.60, 0.28);
    } else if (j == 1u) {
        base = float3(-0.24, 0.26, -0.12);
        tint = float3(1.00, 0.80, 0.46);
    } else {
        base = float3(0.03, 0.52, 0.16);
        tint = float3(1.00, 0.92, 0.66);
    }
    base = base * fs;
    const auto ph = cf.phase.x + float(j) * 1.7;
    const auto fl = 0.6 * sin(ts * 7.0 + ph) + 0.3 * sin(ts * 13.0 + ph * 2.1) + 0.1 * sin(ts * 23.0 + ph * 3.7);
    const auto intensity = cf.param.x * (1.0 + cf.param.z * fl);
    const auto travel = clamp_flicker_travel(float3(
        cf.param.y * (0.7 * sin(ts * 9.0 + ph * 1.3) + 0.3 * sin(ts * 17.0 + ph * 2.7)),
        cf.param.y * (0.4 + 0.4 * sin(ts * 15.0 + ph)),
        cf.param.y * (0.7 * sin(ts * 11.0 + ph * 1.9) + 0.3 * sin(ts * 19.0 + ph * 0.7))
    ), cf.flame_ember.w);
    const auto pos = cf.core.xyz + base + travel;
    const auto used = max(intensity, 0.15 * cf.param.x);
    const auto col = cf.color.xyz * used * tint;
    // Same fl as the intensity, so each sub-light swells on its own beat and in
    // step with its own brightness. An undeclared radius (0) stays 0.
    const auto pulse = max(1.0 + CAMPFIRE_RADIUS_PULSE * cf.param.z * fl, CAMPFIRE_RADIUS_PULSE_MIN);
    return CampfireSample{pos, col, used, cf.phase.w * pulse};
}

// Direct diffuse lighting: ambient + point lights + campfires + baked AO.
float3 scene_ambient(float3 n) {
    const auto t = clamp(n.y * 0.5 + 0.5, 0.0, 1.0);
    // The current cell's ambient (Scene.cells[env_cell]), or Params'.
    if (FEAT_PORTAL && S.cell_n != 0u) {
        return mix(S.cells[env_cell].amb_ground.xyz, S.cells[env_cell].amb_sky.xyz, t);
    }
    return mix(params.ambient_ground.xyz, params.ambient_sky.xyz, t);
}

// scene_ambient_at is scene_ambient with a position. The position is now
// unused — the per-region ambient cubes and the probe field that both took it
// are gone (docs/live-gi.md, docs/ambient-zones.md record why). It is kept so
// the call sites read as lookups rather than constants, and so a future
// position-dependent ambient has somewhere to go.
float3 scene_ambient_at(float3 p, float3 n) {
    return scene_ambient(n);
}

// light_span returns the [start, end) range of light_grid_idx listing every
// light whose influence sphere can reach hp. A point outside the grid is beyond
// every light's cull radius, so its span is empty.
//
// The grid is conservative, so this is not an approximation: add_point_light_raw
// already returns unchanged for a light past its cull radius, and any light this
// skips would have taken that early return.
uint2 light_span(float3 hp) {
    const auto dim = params.light_grid_dim.xyz;
    const auto c = floor((hp - params.light_grid_min.xyz) * params.light_grid_inv_cell.xyz);
    if (any(c < float3(0.0)) || any(c >= float3(dim))) {
        // Outside the fine grid: the far one (lightgrid.go,
        // buildLightGridPair), whose header, offsets and indices follow it.
        if (params.table_base.w == 0u) {
            return uint2(0u, 0u);
        }
        const auto h = params.table_base.y + params.table_base.w;
        const device auto* w = &S.idx_tables[h];
        const auto fmin = as_type<float3>(uint3(w[0], w[1], w[2]));
        const auto finv = as_type<float3>(uint3(w[3], w[4], w[5]));
        const auto fdim = uint3(w[6], w[7], w[8]);
        const auto fc = floor((hp - fmin) * finv);
        if (any(fc < float3(0.0)) || any(fc >= float3(fdim))) {
            return uint2(0u, 0u);
        }
        const auto fcells = h + 9u;
        const auto fi = (to_u32(fc.z) * fdim.y + to_u32(fc.y)) * fdim.x + to_u32(fc.x);
        const auto ffirst = fcells + fdim.x * fdim.y * fdim.z + 1u;
        return uint2(ffirst + S.idx_tables[fcells + fi], ffirst + S.idx_tables[fcells + fi + 1u]);
    }
    const auto cells = params.table_base.y + params.table_base.z;
    const auto ci = (to_u32(c.z) * dim.y + to_u32(c.y)) * dim.x + to_u32(c.x);
    const auto first = params.table_base.y + params.light_grid_dim.w;
    return uint2(first + S.idx_tables[cells + ci], first + S.idx_tables[cells + ci + 1u]);
}

// wide_span is the prefix of scene-spanning lights that every lit point has to
// evaluate, because clustering them would put them in most cells anyway.
uint2 wide_span() {
    return uint2(params.table_base.y, params.table_base.y + params.table_base.z);
}

float3 shade_ghost(float3 hp, float3 alb, float3 n, float3 ep) {
    sh_record = false;
    sh_rr_on = false;
    // Faint second-pane lobe: ambient + direct light, no shadow/AO/campfire rays.
    const auto tw_skip = float3(GHOST_SHADOW_TW);
    auto lit = alb * scene_ambient_at(hp, n);
    const auto rd_skip = float3(0.0, 0.0, -1.0);
    const auto wide = wide_span();
    for (auto i = wide.x; i < wide.y; i = i + 1u) {
        lit = add_point_light(lit, hp, alb, n, ep, S.lights[S.idx_tables[i]], tw_skip, rd_skip, 0.0, 0.0, false);
    }
    const auto span = light_span(hp);
    for (auto i = span.x; i < span.y; i = i + 1u) {
        lit = add_point_light(lit, hp, alb, n, ep, S.lights[S.idx_tables[i]], tw_skip, rd_skip, 0.0, 0.0, false);
    }
    return lit;
}

// rr_seed nonzero turns on the bounce shadow roulette for this hit and seeds
// it; zero traces every shadow ray. Only bounce_gather passes a seed.
NOINLINE float3 shade_diffuse(float3 hp, float3 alb, float3 n, float3 ep, float3 tw, float3 rd, float spec, float shine, bool record, uint rr_seed) {
    shadow_aux_reset();
    sh_rr_on = rr_seed != 0u;
    sh_rr_state = rr_seed;
    ls_begin(sh_rr_on && params.bounce_shadow_rr > 0.0 && (params.bounce_flags & BOUNCE_FLAG_LIGHT_SAMPLE) != 0u);
    sh_record = record && params.soft_shadows != 0u;
    // AA taps run with bounce_allowed cleared (aa_resolve).
    sh_src = rr_seed != 0u ? SHR_BOUNCE : (!record ? (sec_first ? SHR_SEG_FIRST : SHR_SEGMENT) : (bounce_allowed ? SHR_PRIMARY : SHR_AA));
    // The pixel's own hit and, in trace_main, its first secondary diffuse hit
    // each go through their own record.
    auto sv_live = false;
    if (record && sv_dst != 0xffffffffu) {
        sv_live = true;
        sv_cur = sv_dst;
        sv_layer = 0u;
    } else if (sec_first && sv2_dst != 0xffffffffu) {
        sv_live = true;
        sv_cur = sv2_dst;
        sv_layer = 1u;
    }
    if (sv_live) {
        sv_begin(hp, surf_geo_n);
    }
    sv_on = sv_live;
    // Ahead of the lights: a postponed one needs its whole weight.
    const auto ao_on = (params.ao_enabled & AO_ENABLED) != 0u;
    if (ao_on) {
        sh_ao = ao_sample(ep, n);
        sh_ao_direct = (params.ao_enabled & AO_INDIRECT_ONLY) != 0u ? 1.0 : sh_ao;
        q_w = q_w * sh_ao_direct;
    }
    const auto ambient = alb * scene_ambient_at(hp, n);
    auto lit = ambient;
    const auto wide = wide_span();
    for (auto i = wide.x; i < wide.y; i = i + 1u) {
        lit = add_point_light(lit, hp, alb, n, ep, S.lights[S.idx_tables[i]], tw, rd, spec, shine, true);
    }
    const auto span = light_span(hp);
    for (auto i = span.x; i < span.y; i = i + 1u) {
        lit = add_point_light(lit, hp, alb, n, ep, S.lights[S.idx_tables[i]], tw, rd, spec, shine, true);
    }
    // The sampler's one shadow ray is traced after the campfire loop below
    // (ls_resolve), so the campfire's sub-lights are offered to it too.
    sv_on = false;
    if (sv_live) {
        sv_end(hp, surf_geo_n);
    }
    // FEAT_CAMPFIRE folds to false in scenes with no campfire, so the compiler
    // drops this whole loop — including the sub-light and flame-cull helpers it
    // would otherwise keep live.
    sh_src = SHR_CAMPFIRE;
    for (auto ci = 0u; FEAT_CAMPFIRE && ci < params.campfire_count; ci = ci + 1u) {
        const auto cf = S.campfires[ci];
        const auto core = cf.core.xyz;
        const auto cl = core - hp;
        const auto cd2 = dot(cl, cl);
        const auto cull = campfire_cull(cf);
        if (cd2 > cull.x) {
            continue;
        }
        // Each sub-light shadows itself. Positions are driven by scene_time(), so
        // these rays animate the campfire's cast shadows. There is no separate
        // static core light — cf.core is only the cluster anchor for culling.
        const auto ts = scene_time() * cf.param.w;
        const auto nlights = campfire_light_count(cf);
        for (auto j = 0u; j < nlights; j = j + 1u) {
            const auto sl = campfire_sublight(cf, j, ts);
            lit = add_point_light_raw(lit, hp, alb, n, ep, sl.pos, sl.col, cull.x, cull.y, tw, float3(0.0, 1.0, 0.0), 0.0, rd, spec, shine, true, campfire_light_radius(sl), campfire_steady_scale(cf, sl), 0.0);
        }
    }
    // The lights the sampler took -- the light grid's and, at a bounce hit,
    // the campfire's sub-lights -- as one traced shadow ray. The campfire used
    // to keep the roulette, which cost a second shadow ray at nearly every
    // bounce hit within a fire's reach: on the night villa's entrance hall,
    // where the salon hearth reaches the whole room, sampling it with the rest
    // took the frame from 23.57 to 22.51 ms (docs/metal-pure.md, 2026-11-09).
    lit = lit + ls_resolve(ep);
    sh_ambient = ambient;
    if (ao_on) {
        if ((params.ao_enabled & AO_INDIRECT_ONLY) != 0u) {
            // Occlusion belongs to the ambient term alone. Direct light
            // already has real shadow rays, so multiplying it by a baked
            // occlusion factor darkens a surface twice — and darkens one in
            // full light merely for being near a wall, which is the visible
            // symptom: a lit desk against a lit wall reads as though it were
            // in shadow.
            //
            // (ambient + direct) - ambient*(1 - ao) == ambient*ao + direct,
            // so the light loops above need no restructuring.
            lit = lit - ambient * (1.0 - sh_ao);
        } else {
            lit = lit * sh_ao;
        }
        // Both branches leave exactly ambient*ao of the constant in `lit`,
        // which is what a caller taking it back out has to subtract.
        sh_ambient = ambient * sh_ao;
    }
    return lit;
}

// shade_specular adds Blinn–Phong point-light highlights only (no ambient/diffuse).
NOINLINE float3 shade_specular(float3 hp, float3 n, float3 ep, float3 tw, float3 rd, float spec, float shine) {
    if (spec <= 0.0 || shine <= 0.0) {
        return float3(0.0);
    }
    sh_record = false;
    sh_src = SHR_SPECULAR;
    const auto no_diffuse = float3(0.0);
    auto lit = float3(0.0);
    const auto wide = wide_span();
    for (auto i = wide.x; i < wide.y; i = i + 1u) {
        lit = add_point_light(lit, hp, no_diffuse, n, ep, S.lights[S.idx_tables[i]], tw, rd, spec, shine, true);
    }
    const auto span = light_span(hp);
    for (auto i = span.x; i < span.y; i = i + 1u) {
        lit = add_point_light(lit, hp, no_diffuse, n, ep, S.lights[S.idx_tables[i]], tw, rd, spec, shine, true);
    }
    sh_src = SHR_CAMPFIRE;
    for (auto ci = 0u; FEAT_CAMPFIRE && ci < params.campfire_count; ci = ci + 1u) {
        const auto cf = S.campfires[ci];
        const auto core = cf.core.xyz;
        const auto cl = core - hp;
        const auto cd2 = dot(cl, cl);
        const auto cull = campfire_cull(cf);
        if (cd2 > cull.x) {
            continue;
        }
        const auto ts = scene_time() * cf.param.w;
        const auto nlights = campfire_light_count(cf);
        for (auto j = 0u; j < nlights; j = j + 1u) {
            const auto sl = campfire_sublight(cf, j, ts);
            lit = add_point_light_raw(lit, hp, no_diffuse, n, ep, sl.pos, sl.col, cull.x, cull.y, tw, float3(0.0, 1.0, 0.0), 0.0, rd, spec, shine, true, campfire_light_radius(sl), campfire_steady_scale(cf, sl), 0.0);
        }
    }
    return lit;
}

float3 jitter_dir(float3 d, float3 p, float rough) {
    if (rough <= 0.0) {
        return d;
    }
    return normalize(d + float3(
        sin(p.x * 73.1 + p.y * 17.3) * 0.5 * rough,
        sin(p.y * 91.7 + p.z * 37.1) * 0.5 * rough,
        sin(p.z * 53.3 + p.x * 61.7) * 0.5 * rough
    ));
}

float terrain_rock_weight(uint i, float3 p, float3 n) {
    const auto tr = S.terrains[i];
    return smoothstepf(tr.blend.x, tr.blend.y, 1.0 - n.y + 0.08 * perlin(p.x * 0.7, 0.0, p.z * 0.7));
}

float3 terrain_albedo(uint i, float3 p, float3 n) {
    if (!FEAT_TERRAIN) { return float3(0.5, 0.5, 0.5); }
    const auto tr = S.terrains[i];
    const auto slope = 1.0 - n.y;
    const auto j = 0.08 * perlin(p.x * 0.7, 0.0, p.z * 0.7);
    const auto rock_w = smoothstepf(tr.blend.x, tr.blend.y, slope + j);
    const auto snow_w = smoothstepf(tr.blend.z, tr.blend.w, p.y + 2.0 * j);
    auto c = texture_eval(tr.material.x, p, n, tr.color0.xyz);
    if (rock_w > 0.001) {
        c = mix3(c, texture_eval(tr.material.y, p, n, tr.color1.xyz), rock_w);
    }
    if (snow_w > 0.001) {
        c = mix3(c, texture_eval(tr.material.z, p, n, tr.color2.xyz), snow_w);
    }
    return terrain_zone_albedo(i, p, n, c);
}
