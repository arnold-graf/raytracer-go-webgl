// math.h -- ported from internal/webgpu/shaders/modules/math.wesl.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// math.wesl — Small math helpers and procedural noise.
// clamp/mix/smoothstep utilities plus Perlin noise, fbm, and turbulence shared
// by procedural textures, terrain blending, and the cloudy/storm sky.

float clamp01(float x) {
    return clamp(x, 0.0, 1.0);
}

float3 mix3(float3 a, float3 b, float t) {
    return a + (b - a) * t;
}

// ── Display transfer ─────────────────────────────────────────────────────────
// Lives here rather than in trace.wesl because the shading code needs it too:
// deciding whether a light is worth a shadow ray is a question about the pixel
// the viewer ends up seeing, not about linear radiance.

float tonemap_channel(float x) {
    return clamp01((x * (2.51 * x + 0.03)) / (x * (2.43 * x + 0.59) + 0.14));
}

float gamma_encode(float x) {
    if (x <= 0.0) {
        return 0.0;
    }
    if (x >= 1.0) {
        return 1.0;
    }
    return pow(x, 1.0 / 2.2);
}

float3 tonemap(float3 c) {
    return float3(
        gamma_encode(tonemap_channel(c.x)),
        gamma_encode(tonemap_channel(c.y)),
        gamma_encode(tonemap_channel(c.z))
    );
}

// display_levels maps one linear radiance channel to its 0..255 output level.
float display_levels(float x) {
    return gamma_encode(tonemap_channel(x)) * 255.0;
}

// display_step_levels is how far the output moves, in 8-bit levels, when `add`
// is layered on top of an already accumulated `base`.
//
// Both arguments are linear radiance. The tonemap is steeply compressive, so the
// same linear increment is worth many levels against black and a small fraction
// of a level in a highlight — which is exactly the information a fixed linear
// threshold throws away.
float display_step_levels(float base, float add) {
    return display_levels(base + add) - display_levels(base);
}

float smoothstepf(float e0, float e1, float x) {
    const auto t = clamp01((x - e0) / (e1 - e0));
    return t * t * (3.0 - 2.0 * t);
}

float surface_grazing_weight(float3 surface_n, float3 to_camera) {
    return smoothstepf(
        SURFACE_GRAZING_FADE_START,
        SURFACE_GRAZING_FADE_END,
        abs(dot(normalize(surface_n), normalize(to_camera)))
    );
}

float fracf(float x) {
    return x - floor(x);
}

// Exact port of internal/texture/noise.go: Ken Perlin's reference 3D noise over
// the uploaded permutation table, so GPU procedural textures match the CPU
// (modulo f32 vs f64 rounding) rather than approximating with value noise.
float p_fade(float t) {
    return t * t * t * (t * (t * 6.0 - 15.0) + 10.0);
}

float p_lerp(float t, float a, float b) {
    return a + t * (b - a);
}

float p_grad(int h, float x, float y, float z) {
    const auto hh = h & 15;
    auto u = x;
    if (hh >= 8) { u = y; }
    auto v = z;
    if (hh < 4) {
        v = y;
    } else if (hh == 12 || hh == 14) {
        v = x;
    }
    auto ru = u;
    if ((hh & 1) != 0) { ru = -u; }
    auto rv = v;
    if ((hh & 2) != 0) { rv = -v; }
    return ru + rv;
}

float perlin(float px, float py, float pz) {
    const auto xi = to_i32(floor(px)) & 255;
    const auto yi = to_i32(floor(py)) & 255;
    const auto zi = to_i32(floor(pz)) & 255;
    const auto x = px - floor(px);
    const auto y = py - floor(py);
    const auto z = pz - floor(pz);
    const auto u = p_fade(x);
    const auto v = p_fade(y);
    const auto w = p_fade(z);

    const auto a = to_i32(S.perm[to_u32(xi)]) + yi;
    const auto aa = to_i32(S.perm[to_u32(a)]) + zi;
    const auto ab = to_i32(S.perm[to_u32(a + 1)]) + zi;
    const auto b = to_i32(S.perm[to_u32(xi + 1)]) + yi;
    const auto ba = to_i32(S.perm[to_u32(b)]) + zi;
    const auto bb = to_i32(S.perm[to_u32(b + 1)]) + zi;

    return p_lerp(w,
        p_lerp(v,
            p_lerp(u, p_grad(to_i32(S.perm[to_u32(aa)]), x, y, z), p_grad(to_i32(S.perm[to_u32(ba)]), x - 1.0, y, z)),
            p_lerp(u, p_grad(to_i32(S.perm[to_u32(ab)]), x, y - 1.0, z), p_grad(to_i32(S.perm[to_u32(bb)]), x - 1.0, y - 1.0, z))),
        p_lerp(v,
            p_lerp(u, p_grad(to_i32(S.perm[to_u32(aa + 1)]), x, y, z - 1.0), p_grad(to_i32(S.perm[to_u32(ba + 1)]), x - 1.0, y, z - 1.0)),
            p_lerp(u, p_grad(to_i32(S.perm[to_u32(ab + 1)]), x, y - 1.0, z - 1.0), p_grad(to_i32(S.perm[to_u32(bb + 1)]), x - 1.0, y - 1.0, z - 1.0))));
}

// perlin restricted to the y=0 plane (terrain fBm, water ripples). With py=0
// the fade weight v is exactly 0, so the four y=1 corner gradients drop out
// algebraically: same result as perlin(px, 0, pz) with half the table fetches.
float perlin_xz(float px, float pz) {
    const auto xi = to_i32(floor(px)) & 255;
    const auto zi = to_i32(floor(pz)) & 255;
    const auto x = px - floor(px);
    const auto z = pz - floor(pz);
    const auto u = p_fade(x);
    const auto w = p_fade(z);

    const auto a = to_i32(S.perm[to_u32(xi)]);
    const auto aa = to_i32(S.perm[to_u32(a)]) + zi;
    const auto b = to_i32(S.perm[to_u32(xi + 1)]);
    const auto ba = to_i32(S.perm[to_u32(b)]) + zi;

    return p_lerp(w,
        p_lerp(u, p_grad(to_i32(S.perm[to_u32(aa)]), x, 0.0, z), p_grad(to_i32(S.perm[to_u32(ba)]), x - 1.0, 0.0, z)),
        p_lerp(u, p_grad(to_i32(S.perm[to_u32(aa + 1)]), x, 0.0, z - 1.0), p_grad(to_i32(S.perm[to_u32(ba + 1)]), x - 1.0, 0.0, z - 1.0)));
}

float fbm_xz(float x, float z, uint octaves) {
    auto sum = 0.0;
    auto amp = 1.0;
    auto freq = 1.0;
    auto norm = 0.0;
    for (auto i = 0u; i < octaves; i = i + 1u) {
        sum = sum + amp * perlin_xz(x * freq, z * freq);
        norm = norm + amp;
        amp = amp * 0.5;
        freq = freq * 2.0;
    }
    if (norm == 0.0) { return 0.0; }
    return sum / norm;
}

float fbm(float x, float y, float z, uint octaves) {
    auto sum = 0.0;
    auto amp = 1.0;
    auto freq = 1.0;
    auto norm = 0.0;
    for (auto i = 0u; i < octaves; i = i + 1u) {
        sum = sum + amp * perlin(x * freq, y * freq, z * freq);
        norm = norm + amp;
        amp = amp * 0.5;
        freq = freq * 2.0;
    }
    if (norm == 0.0) { return 0.0; }
    return sum / norm;
}

float turbulence(float x, float y, float z, uint octaves) {
    auto sum = 0.0;
    auto amp = 1.0;
    auto freq = 1.0;
    auto norm = 0.0;
    for (auto i = 0u; i < octaves; i = i + 1u) {
        sum = sum + amp * abs(perlin(x * freq, y * freq, z * freq));
        norm = norm + amp;
        amp = amp * 0.5;
        freq = freq * 2.0;
    }
    if (norm == 0.0) { return 0.0; }
    return sum / norm;
}

// cell_rand is a bit-exact port of internal/texture/texture.go's integer hash,
// so brick walls match the CPU. u32 wrap-around arithmetic is identical on both
// sides (unlike the old frac(sin*43758) hash, which diverged under f32).
float cell_rand(float c, float r, float seed) {
    auto h = to_u32(to_i32(c)) * 0x27d4eb2du + to_u32(to_i32(r)) * 0x9e3779b1u + to_u32(to_i32(seed)) * 0x85ebca6bu;
    h = h ^ (h >> 15u);
    h = h * 0x2c1b3c6du;
    h = h ^ (h >> 13u);
    h = h * 0x297a2d39u;
    h = h ^ (h >> 16u);
    return float(h >> 8u) / 16777216.0;
}
