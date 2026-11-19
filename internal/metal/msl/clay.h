// clay.h -- the claymation face: its SDF, the march, the normal and the
// albedo. Member functions of struct Tracer, included inside its body by
// tracer.metal. Data and constants in clay_decl.h.
//
// Everything is gated on FEAT_CLAY at the call sites (bvh.h, shade.h,
// trace.h), so a scene without a face specializes all of it away.

float3 clay_to_head_point(float3 p) {
    return float3(dot(S.clay.w2h0.xyz, p) + S.clay.w2h0.w,
                  dot(S.clay.w2h1.xyz, p) + S.clay.w2h1.w,
                  dot(S.clay.w2h2.xyz, p) + S.clay.w2h2.w);
}

float3 clay_to_head_dir(float3 d) {
    return float3(dot(S.clay.w2h0.xyz, d), dot(S.clay.w2h1.xyz, d), dot(S.clay.w2h2.xyz, d));
}

// Polynomial smooth minimum: k is the blend radius, 0 a plain min.
float clay_smin(float a, float b, float k) {
    if (k <= 0.0f) {
        return min(a, b);
    }
    const auto h = max(k - abs(a - b), 0.0f) / k;
    return min(a, b) - h * h * k * 0.25f;
}

// Round cone along +x from 0 (radius r1) to (l, 0, 0) (radius r2); Inigo
// Quilez's exact distance.
float clay_round_cone(float3 p, float l, float r1, float r2) {
    const auto l2 = l * l;
    const auto rr = r1 - r2;
    const auto a2 = l2 - rr * rr;
    const auto il2 = 1.0f / l2;
    const auto y = p.x * l;
    const auto z = y - l2;
    const auto xv = float3(0.0f, p.y, p.z) * l2;
    const auto x2 = dot(xv, xv);
    const auto y2 = y * y * l2;
    const auto z2 = z * z * l2;
    const auto k = sign(rr) * rr * rr * x2;
    if (sign(z) * a2 * z2 > k) {
        return sqrt(x2 + z2) * il2 - r2;
    }
    if (sign(y) * a2 * y2 < k) {
        return sqrt(x2 + y2) * il2 - r1;
    }
    return (sqrt(x2 * a2 * il2) + y * rr) * il2 - r1;
}

// Yarn relief at part-space point q, outward, in head units: strands laid
// side by side around the yarn axis, each running away from the axis's pole
// with a rounded profile and a diagonal ply twist along it. The relief fades
// out near the pole, where the strands would pinch together.
float clay_yarn(float3 q, uint code) {
    const auto strands = float(code & 255u);
    const auto twist = float((code >> 8u) & 15u);
    const auto axis = (code >> 12u) & 3u;
    const auto depth = float(code >> 14u) * CLAY_YARN_DEPTH_UNIT;
    // Put the yarn axis on y.
    auto a = q;
    if (axis == 1u) {
        a = float3(q.y, q.x, q.z);
    } else if (axis == 2u) {
        a = float3(q.x, q.z, q.y);
    }
    const auto r = max(length(a), 1e-6f);
    const auto rxz = length(a.xz);
    const auto phi = atan2(a.x, a.z);
    const auto theta = atan2(rxz, a.y);
    const auto s = fract(phi * strands * (0.5f / M_PI_F));
    const auto across = 2.0f * s - 1.0f;
    const auto round = sqrt(max(1.0f - across * across, 0.0f));
    const auto ply = 0.5f + 0.5f * cos(2.0f * M_PI_F * (2.0f * s + twist * theta * (2.0f / M_PI_F)));
    const auto fade = smoothstep(0.05f, 0.35f, rxz / r);
    return depth * fade * round * (0.7f + 0.3f * ply);
}

// One part's distance at head-space point p; q gets the part-space point.
// A yarned part's relief breaks the distance bound, so near it the distance
// is halved; farther out than the relief reaches it is the smooth shape's,
// short by the full depth.
float clay_part(constant ClayPart& pt, float3 p, thread float3& q) {
    const auto d = clay_part_shape(pt, p, q);
    const auto yarn = uint(pt.info.z);
    if (yarn == 0u) {
        return d;
    }
    const auto depth = float(yarn >> 14u) * CLAY_YARN_DEPTH_UNIT;
    if (d > 2.0f * depth) {
        return d - depth;
    }
    return 0.5f * (d - clay_yarn(q, yarn));
}

// One part's smooth shape: distance at head-space point p; q gets the
// part-space point.
float clay_part_shape(constant ClayPart& pt, float3 p, thread float3& q) {
    q = float3(dot(pt.m0.xyz, p) + pt.m0.w, dot(pt.m1.xyz, p) + pt.m1.w, dot(pt.m2.xyz, p) + pt.m2.w);
    const auto s = pt.size;
    switch (uint(pt.info.x) & 7u) {
    case CLAY_PART_ELLIPSOID: {
        // Quilez's bound-preserving approximation.
        const auto k0 = length(q / s.xyz);
        const auto k1 = max(length(q / (s.xyz * s.xyz)), 1e-9f);
        return k0 * (k0 - 1.0f) / k1;
    }
    case CLAY_PART_CONE:
        return clay_round_cone(q, s.x, s.y, s.z);
    case CLAY_PART_BOX: {
        const auto b = abs(q) - s.xyz + s.w;
        return length(max(b, 0.0f)) + min(max(b.x, max(b.y, b.z)), 0.0f) - s.w;
    }
    case CLAY_PART_SHELL:
        return max(abs(length(q) - s.x) - s.y, s.z - q.y);
    default: // CLAY_PART_EYE
        return length(q) - s.x;
    }
}

// The face's signed distance in head units, at head-space point p: the parts
// in order, each smooth-unioned or smooth-carved into what came before. A
// part whose bounding sphere is too far to change the result is skipped
// (a union needs the part within d + k, a carve within k - d).
float clay_sdf(float3 p) {
    auto d = 1e9f;
    const auto n = min(S.clay.nparts, CLAY_PARTS_MAX);
    for (auto i = 0u; i < n; i = i + 1u) {
        constant auto& pt = S.clay.parts[i];
        const auto k = pt.info.y;
        const auto carve = uint(pt.info.x) >= 8u;
        const auto db = length(p - pt.bsphere.xyz) - pt.bsphere.w;
        if (carve ? db >= k - d : db >= d + k) {
            continue;
        }
        float3 q;
        const auto dp = clay_part(pt, p, q);
        d = carve ? -clay_smin(-d, dp, k) : clay_smin(d, dp, k);
    }
    return d;
}

// The material (palette and surface index) at head-space point p on the
// surface: the part that dominates there. An eye paints its iris and pupil
// around its gaze (-z).
uint clay_material(float3 p) {
    auto d = 1e9f;
    auto mat = 0u;
    const auto n = min(S.clay.nparts, CLAY_PARTS_MAX);
    for (auto i = 0u; i < n; i = i + 1u) {
        constant auto& pt = S.clay.parts[i];
        const auto k = pt.info.y;
        const auto carve = uint(pt.info.x) >= 8u;
        float3 q;
        const auto dp = clay_part(pt, p, q);
        const auto wins = carve ? -dp > d : dp < d;
        d = carve ? -clay_smin(-d, dp, k) : clay_smin(d, dp, k);
        if (!wins) {
            continue;
        }
        const auto m = uint(pt.info.w);
        auto idx = m & 15u;
        if ((uint(pt.info.x) & 7u) == CLAY_PART_EYE) {
            const auto c = -normalize(q).z;
            if (c > pt.size.z) {
                idx = (m >> 8u) & 15u;
            } else if (c > pt.size.y) {
                idx = (m >> 4u) & 15u;
            }
        }
        mat = idx;
    }
    return mat;
}

// hit_clay sphere-traces the face along a world ray, inside the face's
// head-space box and short of t_max. Returns the world t, or T_MISS.
float hit_clay(float3 ro, float3 rd, float t_max) {
    if (S.clay.on == 0u) {
        return T_MISS;
    }
    const auto o = clay_to_head_point(ro);
    const auto d = clay_to_head_dir(rd);
    const auto b = S.clay.bounds.xyz;
    const auto inv = 1.0f / select(d, float3(1e-12f), abs(d) < 1e-12f);
    const auto t0 = (-b - o) * inv;
    const auto t1 = (b - o) * inv;
    const auto lo = min(t0, t1);
    const auto hi = max(t0, t1);
    auto t = max(max(max(lo.x, lo.y), lo.z), RAY_EPSILON);
    const auto t_end = min(min(min(hi.x, hi.y), hi.z), t_max);
    if (t >= t_end) {
        return T_MISS;
    }
    // A head unit is bounds.w world units, and |d| = 1 / bounds.w, so a
    // head-space distance h is h * bounds.w of world t.
    const auto s = S.clay.bounds.w;
    for (auto i = 0u; i < CLAY_MARCH_MAX; i = i + 1u) {
        const auto h = clay_sdf(o + d * t);
        if (h < CLAY_HIT_EPS) {
            return t;
        }
        t = t + h * s * CLAY_STEP_SCALE;
        if (t >= t_end) {
            break;
        }
    }
    return T_MISS;
}

// The world normal at world point hp on the face: tetrahedron gradient in head
// space, rotated back.
float3 clay_normal(float3 hp) {
    const auto p = clay_to_head_point(hp);
    const auto e = CLAY_NORMAL_EPS;
    const auto k0 = float3(1.0f, -1.0f, -1.0f);
    const auto k1 = float3(-1.0f, -1.0f, 1.0f);
    const auto k2 = float3(-1.0f, 1.0f, -1.0f);
    const auto k3 = float3(1.0f, 1.0f, 1.0f);
    const auto g = k0 * clay_sdf(p + k0 * e) + k1 * clay_sdf(p + k1 * e) +
                   k2 * clay_sdf(p + k2 * e) + k3 * clay_sdf(p + k3 * e);
    const auto n = float3(dot(S.clay.h2w0.xyz, g), dot(S.clay.h2w1.xyz, g), dot(S.clay.h2w2.xyz, g));
    return normalize(n);
}
