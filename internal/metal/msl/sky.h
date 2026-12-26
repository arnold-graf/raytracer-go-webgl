// sky.h -- ported from internal/webgpu/shaders/modules/sky.wesl.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// sky.wesl — Background radiance when a ray misses geometry.
// Procedural sky variants (clear, cloudy, night stars, storm, sunset) plus the
// optional sun/moon disc. sky() is called from ray_color on a miss.

// The current cell's sky, sun or moon and ambient (Scene.cells[env_cell]),
// or Params' in a scene without cells: read directly at each use, which is
// what keeps this cheap for the compiler as well as at run time.
float3 body_or(float3 def) {
    const auto cells = FEAT_PORTAL && S.cell_n != 0u;
    if ((cells ? S.cells[env_cell].misc.y : params.body_enabled) != 0u) {
        return cells ? S.cells[env_cell].body_dir.xyz : params.body_dir.xyz;
    }
    return normalize(def);
}

float3 clear_sky(float3 d) {
    const auto t = clamp01(d.y * 0.5 + 0.5);
    const auto sun = max(0.0, dot(d, body_or(float3(0.4, 0.8, -0.45))));
    const auto s2 = sun * sun;
    const auto s4 = s2 * s2;
    const auto s8 = s4 * s4;
    const auto s16 = s8 * s8;
    const auto s32 = s16 * s16;
    const auto sun64 = s32 * s32;
    return float3(
        0.05 + 0.10 * t + sun64 * 3.0,
        0.07 + 0.12 * t + sun64 * 2.5,
        0.12 + 0.22 * t + sun64 * 1.5
    );
}

// cloudy_sky: overcast blue daytime with soft white/grey clouds.
float3 cloudy_sky(float3 d, float time) {
    const auto up = smoothstepf(-0.05, 0.7, d.y);
    const auto base = mix3(float3(0.72, 0.80, 0.88), float3(0.30, 0.50, 0.80), up);

    const auto drift = time * 0.04;
    const auto density = fbm(d.x * 2.4 + drift, d.y * 2.4, d.z * 2.4, 5u) * 0.5 + 0.5;
    const auto cover = smoothstepf(0.42, 0.72, density) * smoothstepf(-0.02, 0.12, d.y);
    const auto shade = fbm(d.x * 1.2 + drift, d.y * 1.2 + 9.0, d.z * 1.2, 3u) * 0.5 + 0.5;
    const auto cloud = mix3(float3(0.50, 0.53, 0.58), float3(1.05, 1.05, 1.04), shade);

    const auto col = mix3(base, cloud, cover);

    const auto sun = max(0.0, dot(d, body_or(float3(0.4, 0.85, -0.4))));
    const auto s2 = sun * sun;
    const auto s4 = s2 * s2;
    const auto s8 = s4 * s4;
    const auto glow = s8 * s8; // sun^16
    return col + float3(0.5, 0.48, 0.42) * (glow * (1.0 - 0.7 * cover));
}

// hash3 / star_field are a sin-based starfield (a frac(sin) value hash placing
// occasional bright points).
float hash3(float x, float y, float z) {
    const auto s = sin(x * 127.1 + y * 311.7 + z * 74.7) * 43758.5453;
    return s - floor(s);
}

float star_field(float3 d, float scale, float time) {
    const auto x = d.x * scale;
    const auto y = d.y * scale;
    const auto z = d.z * scale;
    const auto ix = floor(x);
    const auto iy = floor(y);
    const auto iz = floor(z);
    const auto h = hash3(ix, iy, iz);
    if (h < 0.94) {
        return 0.0;
    }
    const auto jx = hash3(ix + 1.3, iy, iz);
    const auto jy = hash3(ix, iy + 5.1, iz);
    const auto jz = hash3(ix, iy, iz + 2.7);
    const auto dx = x - ix - jx;
    const auto dy = y - iy - jy;
    const auto dz = z - iz - jz;
    const auto d2 = dx * dx + dy * dy + dz * dz;
    const auto bright = (h - 0.94) / 0.06;
    auto twinkle = 1.0;
    // Half the stars twinkle: two incommensurate sines with random rates and
    // phases, so each fades in and out at its own irregular interval.
    if (hash3(ix, iy + 3.7, iz + 9.2) < 0.5) {
        const auto f1 = 0.4 + 1.8 * hash3(ix + 4.1, iy, iz + 6.3);
        const auto f2 = f1 * (1.3 + 0.9 * hash3(ix + 8.9, iy + 2.2, iz));
        const auto p1 = 6.2832 * hash3(ix + 7.7, iy + 1.9, iz);
        const auto p2 = 6.2832 * hash3(ix, iy + 8.3, iz + 4.4);
        const auto w = 0.5 + 0.25 * sin(time * f1 + p1) + 0.25 * sin(time * f2 + p2);
        twinkle = w * w;
    }
    return bright * bright * twinkle * max(0.0, 1.0 - d2 * 16.0);
}

// night_stars_sky: deep-blue gradient with a sparse starfield.
float3 night_stars_sky(float3 d, float time) {
    const auto up = smoothstepf(0.0, 0.7, d.y);
    auto base = mix3(float3(0.020, 0.030, 0.060), float3(0.004, 0.008, 0.022), up);
    if (d.y > 0.0) {
        const auto s = star_field(d, 90.0, time);
        base = base + float3(s, s, s * 1.08);
    }
    const auto moon = max(0.0, dot(d, body_or(float3(-0.3, 0.85, -0.4))));
    const auto m2 = moon * moon;
    const auto m4 = m2 * m2;
    const auto m8 = m4 * m4;
    return base + float3(0.10, 0.12, 0.16) * (m8 * m8);
}

// night_storm_sky: dramatic moonlit storm clouds.
float3 night_storm_sky(float3 d, float time) {
    const auto moon_color = float3(0.62, 0.70, 0.92);
    const auto moon_dir = body_or(float3(0.08, 0.42, -0.90));
    const auto g = clamp01(dot(d, moon_dir));
    const auto g2 = g * g;
    const auto g4 = g2 * g2;
    const auto g8 = g4 * g4;
    const auto broad = g8;      // g^8 halo
    const auto core = g8 * g8;  // g^16 disc

    const auto base = mix3(float3(0.018, 0.026, 0.045), float3(0.005, 0.009, 0.020), smoothstepf(0.0, 0.8, d.y));
    const auto sky_glow = base + moon_color * (0.7 * broad + 1.2 * core);

    const auto drift = time * 0.025;
    const auto n = turbulence(d.x * 1.8 + drift, d.y * 1.8 + 3.0, d.z * 1.8, 6u);
    const auto cover = smoothstepf(0.06, 0.26, n);

    const auto cloud = float3(0.012, 0.017, 0.030) + moon_color * (0.16 * broad);

    return mix3(sky_glow, cloud, cover);
}

// sunset_sky: warm horizon fading to deep blue, dark rim-lit clouds.
float3 sunset_sky(float3 d, float time) {
    const auto warm = float3(1.20, 0.45, 0.18);
    const auto mid = float3(0.55, 0.28, 0.42);
    const auto zen = float3(0.08, 0.10, 0.26);
    auto base = mix3(warm, mid, smoothstepf(-0.05, 0.28, d.y));
    base = mix3(base, zen, smoothstepf(0.18, 0.75, d.y));

    const auto sun_dir = body_or(float3(0.30, 0.05, -0.95));
    const auto sd = clamp01(dot(d, sun_dir));
    const auto sd2 = sd * sd;
    const auto sd4 = sd2 * sd2;
    const auto sd8 = sd4 * sd4;
    const auto disc = sd8 * sd8 * sd8; // tight sun disc/glow
    base = base + float3(1.6, 0.9, 0.4) * (disc + 0.25 * sd8);

    const auto drift = time * 0.03;
    const auto density = fbm(d.x * 2.1 + drift, d.y * 2.1 + 5.0, d.z * 2.1, 5u) * 0.5 + 0.5;
    const auto cover = smoothstepf(0.4, 0.7, density) * smoothstepf(-0.03, 0.15, d.y);
    const auto rim = smoothstepf(0.38, 0.52, density) * (0.25 + 0.75 * sd4);
    auto cloud = float3(0.08, 0.05, 0.09);
    cloud = cloud + float3(1.4, 0.65, 0.28) * rim;

    return mix3(base, cloud, cover);
}

// celestial_body returns the additive radiance of the configured sun/moon disc
// along view direction d: a soft-limbed disc plus a falloff halo. It is composed
// on top of every sky variant, so it also shows up in reflections. The body is
// purely cosmetic (it does not light the scene).
//
// A procedural moon texture (craters) would slot in here: build a tangent frame
// around body_dir and map d's offset within the disc to a uv in [-1,1], then
// modulate the disc color by a noise-based crater function (the fbm/value-noise
// helpers above are already available).
float3 celestial_body(float3 d) {
    // The current cell's body (Scene.cells[env_cell]), or Params'.
    const auto cells = FEAT_PORTAL && S.cell_n != 0u;
    if ((cells ? S.cells[env_cell].misc.y : params.body_enabled) == 0u) {
        return float3(0.0, 0.0, 0.0);
    }
    const auto body_dir = cells ? S.cells[env_cell].body_dir.xyz : params.body_dir.xyz;
    const auto cos_a = dot(d, body_dir); // d and body_dir are unit vectors
    const auto cr = cells ? as_type<float>(S.cells[env_cell].misc.z) : params.body_cos_radius;

    // Disc with a soft limb: full intensity inside ~0.9R, fading to 0 at the
    // edge R. Working in cosine space avoids a per-pixel acos.
    const auto cr_inner = cos(acos(clamp(cr, -1.0, 1.0)) * 0.9);
    const auto disc = smoothstepf(cr, cr_inner, cos_a);

    // Halo: a soft glow reaching ~3 disc-radii out, scaled by body_glow. The
    // steep power keeps it concentrated near the limb so the disc size still
    // reads clearly.
    const auto cr_halo = cos(acos(clamp(cr, -1.0, 1.0)) * 3.5);
    auto halo = clamp01((cos_a - cr_halo) / max(1.0e-4, 1.0 - cr_halo));
    halo = halo * halo * halo * halo * (cells ? as_type<float>(S.cells[env_cell].misc.w) : params.body_glow) * 0.6;

    return (cells ? S.cells[env_cell].body_color.xyz : params.body_color.xyz) * (disc + halo);
}

// sky dispatches on the selected variant (params.sky), then adds the celestial
// body on top.
float3 sky(float3 d) {
    float3 base = {};
    // An AA tap that sees the night skies is never reused: their stars
    // twinkle every frame. The cloudy and sunset skies only drift (0.03-0.04
    // noise units a second), which over the reuse refresh period
    // (AA_REUSE_REFRESH, a quarter second) moves a tap far less than one
    // output step, so those taps are reused like any other.
    // The current cell's sky (Scene.cells[env_cell]), or Params'.
    const auto sky_id = FEAT_PORTAL && S.cell_n != 0u ? S.cells[env_cell].misc.x : params.sky;
    tap_volatile = tap_volatile || sky_id == 2u || sky_id == 3u;
    switch (sky_id) {
        case 1u: { base = cloudy_sky(d, scene_time()); break; }
        case 2u: { base = night_stars_sky(d, scene_time()); break; }
        case 3u: { base = night_storm_sky(d, scene_time()); break; }
        case 4u: { base = sunset_sky(d, scene_time()); break; }
        default: { base = clear_sky(d); break; }
    }
    return base + celestial_body(d);
}
