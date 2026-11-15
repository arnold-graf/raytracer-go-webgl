// clay.h -- the claymation face: its SDF, the march and the normal. Member
// functions of struct Tracer, included inside its body by tracer.metal. Data
// and constants in clay_decl.h.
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

// The face's signed distance in head units, at head-space point p.
//
// M0 placeholder: a cranium and a jaw sphere, blended by smooth-min. jawOpen
// drops the jaw, cheekPuff swells it. M5 replaces this with the face.
float clay_sdf(float3 p) {
    const auto k = S.clay.albedo.w;
    const auto jaw = S.clay.w[CLAY_CH_JAW_OPEN];
    const auto puff = S.clay.w[CLAY_CH_CHEEK_PUFF];
    const auto cranium = length(p - float3(0.0f, 0.15f, 0.0f)) - 0.5f;
    const auto jaw_c = float3(0.0f, -0.3f - 0.2f * jaw, -0.12f);
    const auto jaw_d = length(p - jaw_c) - 0.32f * (1.0f + 0.25f * puff);
    return clay_smin(cranium, jaw_d, k);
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
