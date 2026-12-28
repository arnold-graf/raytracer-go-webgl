// texture.h -- texture functions.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// Surface color and image sampling.
// Procedural materials (wood, brick, wallpaper, grass, …), portal capture
// textures, and in-world document images. texture_eval() is the main entry.

// wood_rings: 1 on the light early wood, 0 on the dark late wood. The colour
// and the relief (wood_height) both read it, so they stay lined up.
float wood_rings(float3 p) {
    const auto dist = length(float2(p.y, p.z));
    const auto g = dist * 2.2 + 0.6 * turbulence(p.x * 0.6, p.y * 1.5, p.z * 1.5, 4u);
    return 0.5 + 0.5 * sin(g * 2.0 * TEX_PI * TEX_PI);
}

float3 tex_wood(float3 p, float3 tint) {
    const auto rings = wood_rings(p);
    const auto light = float3(0.58, 0.38, 0.19);
    const auto dark = float3(0.33, 0.19, 0.09);
    const auto streak = 0.85 + 0.15 * perlin(p.x * 12.0, p.y * 2.0, p.z * 2.0);
    return mix3(dark, light, rings) * streak * tint;
}

float3 brick_palette(int i) {
    auto pal = array<float3, 6>{
        float3(0.28, 0.10, 0.07),
        float3(0.22, 0.08, 0.06),
        float3(0.34, 0.15, 0.09),
        float3(0.18, 0.09, 0.07),
        float3(0.13, 0.07, 0.06),
        float3(0.25, 0.13, 0.10)
    };
    auto idx = i;
    if (idx < 0) { idx = 0; }
    if (idx > 5) { idx = 5; }
    return pal[idx];
}

// Courses run along the wall whichever way it faces; on a floor they lie flat,
// and in a vault they run along it, so n must be the shape's own normal, without
// any bump.
BrickFrame brick_frame(float3 n) {
    const auto x = float3(1.0, 0.0, 0.0);
    const auto y = float3(0.0, 1.0, 0.0);
    const auto z = float3(0.0, 0.0, 1.0);
    const auto an = abs(n);
    if (an.x > an.y && an.x > an.z) { return BrickFrame{z, y, x}; }
    if (an.y > an.x && an.y > an.z) {
        if (n.y < 0.0 && an.x > an.z + 1e-4) { return BrickFrame{z, x, y}; }
        return BrickFrame{x, z, y};
    }
    return BrickFrame{x, y, z};
}

// brick_mask is 1 on a brick's face and falls to 0 in the mortar, further in the
// more the brick has decayed.
float brick_mask(float3 p, float fx, float fy, float decay) {
    const auto erode = 1.0 + 3.0 * decay;
    const auto ex = BRICK_MORTAR / BRICK_W * erode * (0.8 + 0.4 * perlin(p.x * 15.0, p.y * 15.0, p.z * 15.0));
    const auto ey = BRICK_MORTAR / BRICK_H * erode * (0.8 + 0.4 * perlin(p.x * 15.0 + 5.0, p.y * 15.0 + 5.0, p.z * 15.0));
    return smoothstepf(0.0, ex, fx) * smoothstepf(0.0, ex, 1.0 - fx) *
        smoothstepf(0.0, ey, fy) * smoothstepf(0.0, ey, 1.0 - fy);
}

// brick_height is the relief that goes with tex_brick: faces proud of the
// mortar, a little rough, and no two laid quite flush.
float brick_height(float3 p) {
    const auto row = floor(p.y / BRICK_H);
    const auto x = p.x + ((to_i32(row) & 1) == 1 ? BRICK_W * 0.5 : 0.0);
    const auto col = floor(x / BRICK_W);
    const auto decay = cell_rand(col, row, 4.0);
    const auto fx = fracf(x / BRICK_W);
    const auto fy = fracf(p.y / BRICK_H);
    const auto lie = 0.8 + 0.8 * ((cell_rand(col, row, 8.0) - 0.5) * fx + (cell_rand(col, row, 9.0) - 0.5) * fy);
    const auto rough = 0.12 * perlin(p.x * 34.0, p.y * 34.0, p.z * 34.0);
    // Steeper than the colour's fade into the mortar, or the edge reads as flat.
    return smoothstepf(0.1, 0.6, brick_mask(p, fx, fy, decay * decay)) * lie + rough;
}

float3 brick_bump_normal(Prim p, float3 hp, float3 n, float grazing_w) {
    const auto near = 1.0 - smoothstepf(0.015, 0.05, tex_px);
    if (near <= 0.0) {
        return n;
    }
    const auto depth = select(BRICK_BUMP_DEFAULT, p.albedo2.z, p.albedo2.z > 0.0) * grazing_w * near;
    const auto f = brick_frame(n);
    const auto q = float3(dot(hp, f.u), dot(hp, f.v), dot(hp, f.w));
    const auto eps = max(0.004, 0.5 * tex_px);
    const auto h = brick_height(q);
    const auto du = (brick_height(q + float3(eps, 0.0, 0.0)) - h) / eps;
    const auto dv = (brick_height(q + float3(0.0, eps, 0.0)) - h) / eps;
    const auto g = f.u * du + f.v * dv;
    return normalize(n - (g - n * dot(g, n)) * depth);
}

float3 tex_brick(float3 q, float3 n, float3 tint) {
    const auto f = brick_frame(n);
    const auto p = float3(dot(q, f.u), dot(q, f.v), dot(q, f.w));
    const auto brick_w = BRICK_W;
    const auto brick_h = BRICK_H;
    const auto row = floor(p.y / brick_h);
    auto x = p.x;
    if ((to_i32(row) & 1) == 1) { x = x + brick_w * 0.5; }
    const auto col = floor(x / brick_w);

    const auto pick = cell_rand(col, row, 1.0);
    const auto bright = cell_rand(col, row, 2.0);
    const auto desat = cell_rand(col, row, 3.0);
    auto decay = cell_rand(col, row, 4.0);
    decay = decay * decay;

    auto base = brick_palette(to_i32(pick * 6.0));
    base = base * (0.5 + 0.45 * bright);
    base.x = base.x * (0.88 + 0.24 * cell_rand(col, row, 5.0));
    base.y = base.y * (0.85 + 0.30 * cell_rand(col, row, 6.0));
    base.z = base.z * (0.85 + 0.30 * cell_rand(col, row, 7.0));
    const auto gg = (base.x + base.y + base.z) / 3.0;
    base = mix3(base, float3(gg, gg, gg), 0.5 * desat * decay);

    const auto mottle = 0.78 + 0.22 * fbm(p.x * 9.0 + col * 4.0, p.y * 9.0 + row * 4.0, p.z * 9.0, 3u);
    const auto grain = 0.78 + 0.22 * fbm(p.x * 40.0, p.y * 40.0, p.z * 40.0, 4u);
    const auto stain = fbm(p.x * 5.0 + col * 7.3, p.y * 5.0 + row * 3.1, p.z * 5.0, 4u);
    const auto weather = 1.0 - decay * 0.55 * smoothstepf(-0.3, 0.6, stain);
    auto face = base * (mottle * grain * weather * (1.0 - 0.3 * decay));

    const auto crack = smoothstepf(0.5, 0.72, turbulence(p.x * 9.0 + col, p.y * 9.0 + row, p.z * 9.0, 4u));
    face = face * (1.0 - 0.7 * crack * (0.25 + 0.75 * decay));

    const auto mortar_col = float3(0.20, 0.19, 0.17) * (0.75 + 0.4 * fbm(p.x * 7.0, p.y * 7.0, p.z * 7.0, 3u));

    const auto mask = brick_mask(p, fracf(x / brick_w), fracf(p.y / brick_h), decay);

    return mix3(mortar_col, face, mask) * tint;
}

float3 tex_stone(float3 p, float3 tint) {
    const auto n = 0.5 + 0.5 * fbm(p.x * 1.5, p.y * 1.5, p.z * 1.5, 5u);
    const auto light = float3(0.60, 0.58, 0.54);
    const auto dark = float3(0.34, 0.33, 0.31);
    auto c = mix3(dark, light, n);
    const auto seam = abs(perlin(p.x * 6.0, p.y * 6.0, p.z * 6.0));
    c = c * (0.7 + 0.3 * smoothstepf(0.02, 0.12, seam));
    return c * tint;
}

float3 tex_cement(float3 p, float3 tint) {
    const auto n = fbm(p.x * 4.0, p.y * 4.0, p.z * 4.0, 4u);
    const auto speck = 0.5 + 0.5 * perlin(p.x * 40.0, p.y * 40.0, p.z * 40.0);
    const auto g = 0.62 + 0.06 * n + 0.03 * (speck - 0.5);
    return float3(g, g, g * 0.99) * tint;
}

float3 tex_paper(float3 p, float3 tint) {
    const auto fiber = fbm(p.x * 18.0, p.y * 18.0, p.z * 18.0, 3u);
    const auto grain = 0.5 + 0.5 * perlin(p.x * 80.0, p.y * 80.0, p.z * 80.0);
    const auto base = float3(0.96, 0.94, 0.90);
    auto c = base * (0.92 + 0.08 * fiber);
    c = c * (0.95 + 0.05 * grain);
    return c * tint;
}

float3 tex_marble(float3 p, float3 tint) {
    const auto t = turbulence(p.x * 1.2, p.y * 1.2, p.z * 1.2, 5u);
    const auto veins = 0.5 + 0.5 * sin((p.x + p.z) * 1.5 + 6.0 * t);
    const auto base = float3(0.85, 0.85, 0.88);
    const auto vein = float3(0.18, 0.18, 0.22);
    return mix3(vein, base, pow(veins, 0.6)) * tint;
}

float3 tex_marble_2(float3 p, float3 tint) {
    const auto qx = p.x + 1.2 * fbm(p.x * 0.35, p.y * 0.35, p.z * 0.35, 4u);
    const auto qz = p.z + 1.2 * fbm(p.x * 0.35 + 5.2, p.y * 0.35, p.z * 0.35 + 1.7, 4u);

    const auto angle = fbm(p.x * 0.08, p.y * 0.08, p.z * 0.08, 3u) * TEX_PI;
    const auto coord = qx * cos(angle) + qz * sin(angle);

    const auto t1 = turbulence(qx * 0.7, p.y * 0.7, qz * 0.7, 5u);
    const auto t2 = turbulence(qx * 0.6 + 3.1, p.y * 0.6, qz * 0.6 + 2.4, 5u);
    const auto v1 = 0.5 + 0.5 * sin(coord * 1.0 + 4.0 * t1);
    const auto v2 = 0.5 + 0.5 * sin((qx * 0.6 - qz * 0.8 + p.y * 0.3) * 0.9 + 3.5 * t2);
    auto veins = min(v1, v2);

    const auto density = 0.35 + 0.65 * (0.5 + 0.5 * fbm(p.x * 0.12, p.y * 0.12, p.z * 0.12, 3u));
    veins = 1.0 - density * (1.0 - veins);

    const auto sharp = 0.45 + 0.35 * (0.5 + 0.5 * fbm(p.x * 0.25, p.y * 0.25, p.z * 0.25, 2u));
    const auto base_var = 0.95 + 0.05 * (0.5 + 0.5 * fbm(p.x * 0.2, p.y * 0.2, p.z * 0.2, 2u));
    const auto base = float3(0.85, 0.85, 0.88) * base_var;
    const auto vein = float3(0.18, 0.18, 0.22);
    return mix3(vein, base, pow(veins, sharp)) * tint;
}

float3 tex_grass(float3 p, float3 tint) {
    const auto patch_n = fbm(p.x * 0.6, p.y * 0.6, p.z * 0.6, 3u);
    const auto blade = 0.5 + 0.5 * perlin(p.x * 9.0, p.y * 9.0, p.z * 9.0);
    const auto lush = float3(0.12, 0.30, 0.08);
    const auto dry = float3(0.36, 0.34, 0.13);
    auto c = mix3(lush, dry, smoothstepf(-0.25, 0.5, patch_n));
    c = c * (0.78 + 0.22 * blade);
    return c * tint;
}

float3 tex_dirt(float3 p, float3 tint) {
    const auto n = 0.5 + 0.5 * fbm(p.x * 3.0, p.y * 3.0, p.z * 3.0, 4u);
    const auto base = float3(0.26, 0.17, 0.10);
    const auto dark = float3(0.15, 0.10, 0.06);
    return mix3(dark, base, n) * tint;
}

float3 tex_snow(float3 p, float3 tint) {
    const auto drift = 0.5 + 0.5 * fbm(p.x * 1.5, p.y * 1.5, p.z * 1.5, 3u);
    const auto sparkle = perlin(p.x * 55.0, p.y * 55.0, p.z * 55.0);
    const auto v = 0.86 + 0.10 * drift;
    auto c = float3(v * 0.97, v * 0.99, min(1.0, v * 1.04));
    if (sparkle > 0.85) { c = c * 1.12; }
    return c * tint;
}

// --- wallpaper (port of internal/texture/wallpaper.go) ----------------------

float wp_line(float d, float w) { return 1.0 - smoothstepf(w, w + 0.010, d); }

float wp_dot(float x, float y, float r) {
    return 1.0 - smoothstepf(r, r + 0.012, length(float2(x, y)));
}

float wp_ring(float x, float y, float cx, float cy, float rx, float ry, float t) {
    const auto q = length(float2((x - cx) / rx, (y - cy) / ry));
    return 1.0 - smoothstepf(t, t + 0.20, abs(q - 1.0));
}

float wp_fill(float x, float y, float cx, float cy, float rx, float ry) {
    const auto q = length(float2((x - cx) / rx, (y - cy) / ry));
    return 1.0 - smoothstepf(0.86, 1.02, q);
}

float wp_band(float x, float lo, float hi) {
    return smoothstepf(lo - 0.03, lo + 0.03, x) * (1.0 - smoothstepf(hi - 0.03, hi + 0.03, x));
}

float2 wp_rot(float x, float y, float a) {
    const auto c = cos(a);
    const auto s = sin(a);
    return float2(x * c - y * s, x * s + y * c);
}

float wp_iris(float mx, float ly) {
    auto g = 0.0;
    g = max(g, wp_ring(mx, ly, 0.0, 0.085, 0.052, 0.150, 0.18));
    const auto r0 = wp_rot(mx - 0.012, ly - 0.03, -0.62);
    g = max(g, wp_ring(r0.x, r0.y, 0.105, 0.0, 0.120, 0.046, 0.22));
    g = max(g, wp_fill(mx, ly, 0.0, -0.085, 0.030, 0.060));
    g = max(g, wp_line(mx, 0.010) * wp_band(ly, -0.40, -0.10));
    return g;
}

float wp_leaves(float mx, float ly) {
    const auto r0 = wp_rot(mx - 0.035, ly + 0.085, -0.52);
    return wp_ring(r0.x, r0.y, 0.105, 0.0, 0.230, 0.034, 0.20);
}

float wp_motif(float fu, float fv) {
    const auto mx = abs(fu - 0.5);
    const auto ly = fv - 0.5;
    auto g = 0.0;
    const auto sx = 0.5 * sin(TEX_PI * fv);
    const auto d = abs(mx - sx);
    g = max(g, wp_line(d, 0.013));
    g = max(g, 0.55 * wp_line(abs(d - 0.040), 0.005));
    g = max(g, wp_dot(mx, abs(ly) - 0.5, 0.034));
    g = max(g, wp_iris(mx, ly));
    g = max(g, wp_leaves(mx, ly));
    if (g > 1.0) { g = 1.0; }
    return g;
}

float3 tex_wallpaper(float3 p, float3 tint, uint tex) {
    auto bg = float3(0.052, 0.073, 0.145);
    auto ink = float3(0.45, 0.36, 0.18);
    if (tex == TEX_WALLPAPER_GREEN) {
        bg = float3(0.058, 0.110, 0.085);
        ink = float3(0.46, 0.39, 0.22);
    } else if (tex == TEX_WALLPAPER_ROSE) {
        bg = float3(0.160, 0.060, 0.078);
        ink = float3(0.48, 0.36, 0.19);
    }
    const auto u = (p.x + p.z) / 0.55;
    const auto v = p.y / 0.775;
    const auto g = wp_motif(fracf(u), fracf(v)) * 0.68;
    const auto bgm = bg * (0.96 + 0.06 * (0.5 + 0.5 * fbm(p.x * 3.1, p.y * 3.1, p.z * 3.1, 3u)));
    const auto inkm = ink * (0.88 + 0.12 * (0.5 + 0.5 * perlin(p.x * 5.0 + 11.0, p.y * 5.0, p.z * 5.0)));
    return mix3(bgm, inkm, g) * tint;
}

// The floral wallpaper (internal/texture/floral.go, which draws the tile and
// mirrors the palettes), hung like tex_wallpaper: across x + z, up y.
float3 tex_floral(float3 p, float3 tint, uint tex) {
    auto bg = float3(0.050, 0.071, 0.142);
    auto vine = float3(0.47, 0.37, 0.18);
    auto leaf = float3(0.20, 0.30, 0.25);
    auto petal = float3(0.45, 0.21, 0.17);
    if (tex == TEX_FLORAL_GREEN) {
        bg = float3(0.048, 0.095, 0.072);
        vine = float3(0.47, 0.39, 0.20);
        leaf = float3(0.24, 0.36, 0.20);
        petal = float3(0.62, 0.50, 0.34);
    } else if (tex == TEX_FLORAL_ROSE) {
        bg = float3(0.145, 0.052, 0.068);
        vine = float3(0.50, 0.37, 0.19);
        leaf = float3(0.30, 0.31, 0.19);
        petal = float3(0.62, 0.38, 0.34);
    }
    constexpr sampler smp(address::repeat, filter::linear, mip_filter::linear);
    const auto lod = log2(max(tex_px * (FLORAL_SIZE / FLORAL_TILE), 1.0));
    const auto c = S.floral.sample(smp, float2(p.x + p.z, -p.y) / FLORAL_TILE, level(lod));
    const auto tone = 0.55 + 0.45 * c.w;
    return (bg * (1.0 - c.x - c.y - c.z) + vine * c.x + (leaf * c.y + petal * c.z) * tone) * tint;
}

float3 stone_wall_palette(int i) {
    auto pal = array<float3, 6>{
        float3(0.80, 0.79, 0.76),
        float3(0.78, 0.73, 0.62),
        float3(0.64, 0.63, 0.60),
        float3(0.72, 0.66, 0.54),
        float3(0.74, 0.71, 0.66),
        float3(0.55, 0.54, 0.52)
    };
    auto idx = i;
    if (idx < 0) { idx = 0; }
    if (idx > 5) { idx = 5; }
    return pal[idx];
}

float3 tex_stone_wall_2d(float3 p, float u_in, float v_in, float cell) {
    const auto cs = max(cell, 1e-4);
    const auto u = u_in / cs;
    const auto v = v_in / cs;
    const auto cu = floor(u);
    const auto cv = floor(v);
    const auto fu = u - cu;
    const auto fv = v - cv;

    auto f1 = 1.0e9;
    auto f2 = 1.0e9;
    auto ox = 0.0;
    auto oy = 0.0;
    for (auto j = -1; j <= 1; j = j + 1) {
        for (auto i = -1; i <= 1; i = i + 1) {
            const auto cx = cu + float(i);
            const auto cy = cv + float(j);
            const auto px = float(i) + cell_rand(cx, cy, 11.0);
            const auto py = float(j) + cell_rand(cx, cy, 12.0);
            const auto dx = px - fu;
            const auto dy = py - fv;
            const auto d = sqrt(dx * dx + dy * dy);
            if (d < f1) {
                f2 = f1;
                f1 = d;
                ox = cx;
                oy = cy;
            } else if (d < f2) {
                f2 = d;
            }
        }
    }
    const auto edge = f2 - f1;

    const auto pick = cell_rand(ox, oy, 1.0);
    const auto bright = cell_rand(ox, oy, 2.0);
    auto base = stone_wall_palette(to_i32(pick * 6.0));
    base = base * (0.62 + 0.55 * bright);
    base.x = base.x * (0.94 + 0.12 * cell_rand(ox, oy, 5.0));
    base.y = base.y * (0.94 + 0.12 * cell_rand(ox, oy, 6.0));
    base.z = base.z * (0.92 + 0.14 * cell_rand(ox, oy, 7.0));

    const auto mottle = 0.84 + 0.16 * fbm(p.x * 7.0 + ox * 3.0, p.y * 7.0 + oy * 3.0, p.z * 7.0, 4u);
    const auto grain = 0.90 + 0.10 * fbm(p.x * 32.0, p.y * 32.0, p.z * 32.0, 3u);
    const auto relief = 1.0 - 0.18 * smoothstepf(0.05, 0.5, f1);
    auto face = base * (mottle * grain * relief);

    const auto mortar_col = float3(0.40, 0.37, 0.31) * (0.78 + 0.30 * fbm(p.x * 6.0, p.y * 6.0, p.z * 6.0, 3u));

    const auto mask = smoothstepf(0.02, 0.12, edge);
    return mix3(mortar_col, face, mask);
}

// cobble_height_2d is a flat cobblestone height field: raised stone plateaus with
// recessed mortar. Unlike stone_wall_height_2d there is no dome at each cell
// center (that reads as "pimples" when used as a terrain normal map).
float cobble_height_2d(float3 p, float u_in, float v_in, float cell) {
    const auto cs = max(cell, 1e-4);
    const auto u = u_in / cs;
    const auto v = v_in / cs;
    const auto cu = floor(u);
    const auto cv = floor(v);
    const auto fu = u - cu;
    const auto fv = v - cv;

    auto f1 = 1.0e9;
    auto f2 = 1.0e9;
    auto ox = 0.0;
    auto oy = 0.0;
    for (auto j = -1; j <= 1; j = j + 1) {
        for (auto i = -1; i <= 1; i = i + 1) {
            const auto cx = cu + float(i);
            const auto cy = cv + float(j);
            const auto px = float(i) + cell_rand(cx, cy, 11.0);
            const auto py = float(j) + cell_rand(cx, cy, 12.0);
            const auto dx = px - fu;
            const auto dy = py - fv;
            const auto d = sqrt(dx * dx + dy * dy);
            if (d < f1) {
                f2 = f1;
                f1 = d;
                ox = cx;
                oy = cy;
            } else if (d < f2) {
                f2 = d;
            }
        }
    }
    const auto edge = f2 - f1;
    const auto mask = smoothstepf(0.02, 0.12, edge);
    const auto wear = 0.03 * (cell_rand(ox, oy, 13.0) - 0.5);
    return mask * (0.94 + wear);
}

float3 tex_cobble_2d(float3 p, float u_in, float v_in, float cell) {
    const auto cs = max(cell, 1e-4);
    const auto u = u_in / cs;
    const auto v = v_in / cs;
    const auto cu = floor(u);
    const auto cv = floor(v);
    const auto fu = u - cu;
    const auto fv = v - cv;

    auto f1 = 1.0e9;
    auto f2 = 1.0e9;
    auto ox = 0.0;
    auto oy = 0.0;
    for (auto j = -1; j <= 1; j = j + 1) {
        for (auto i = -1; i <= 1; i = i + 1) {
            const auto cx = cu + float(i);
            const auto cy = cv + float(j);
            const auto px = float(i) + cell_rand(cx, cy, 11.0);
            const auto py = float(j) + cell_rand(cx, cy, 12.0);
            const auto dx = px - fu;
            const auto dy = py - fv;
            const auto d = sqrt(dx * dx + dy * dy);
            if (d < f1) {
                f2 = f1;
                f1 = d;
                ox = cx;
                oy = cy;
            } else if (d < f2) {
                f2 = d;
            }
        }
    }
    const auto edge = f2 - f1;

    const auto pick = cell_rand(ox, oy, 1.0);
    const auto bright = cell_rand(ox, oy, 2.0);
    auto base = stone_wall_palette(to_i32(pick * 6.0));
    base = base * (0.62 + 0.55 * bright);
    base.x = base.x * (0.94 + 0.12 * cell_rand(ox, oy, 5.0));
    base.y = base.y * (0.94 + 0.12 * cell_rand(ox, oy, 6.0));
    base.z = base.z * (0.92 + 0.14 * cell_rand(ox, oy, 7.0));

    const auto mottle = 0.84 + 0.16 * fbm(p.x * 7.0 + ox * 3.0, p.y * 7.0 + oy * 3.0, p.z * 7.0, 4u);
    const auto grain = 0.90 + 0.10 * fbm(p.x * 32.0, p.y * 32.0, p.z * 32.0, 3u);
    auto face = base * (mottle * grain);

    const auto mortar_col = float3(0.40, 0.37, 0.31) * (0.78 + 0.30 * fbm(p.x * 6.0, p.y * 6.0, p.z * 6.0, 3u));

    const auto mask = smoothstepf(0.02, 0.12, edge);
    return mix3(mortar_col, face, mask);
}

float3 tex_cobble(float3 p, float3 n, float3 tint) {
    const auto cell = 0.34;
    auto w = abs(n);
    w = w * w * w * w;
    const auto sum = w.x + w.y + w.z;
    if (sum <= 0.0) {
        return tex_cobble_2d(p, p.x, p.y, cell) * tint;
    }
    const auto x_proj = tex_cobble_2d(p, p.z, p.y, cell) * w.x;
    const auto y_proj = tex_cobble_2d(p, p.x, p.z, cell) * w.y;
    const auto z_proj = tex_cobble_2d(p, p.x, p.y, cell) * w.z;
    return (x_proj + y_proj + z_proj) / sum * tint;
}

float3 tex_stone_wall(float3 p, float3 n, float3 tint, float cell) {
    auto w = abs(n);
    // Sharpen the weights so box-like surfaces stay crisp near edges while still
    // blending smoothly on curved geometry.
    w = w * w * w * w;
    const auto sum = w.x + w.y + w.z;
    if (sum <= 0.0) {
        return tex_stone_wall_2d(p, p.x, p.y, cell) * tint;
    }

    // Project by dominant normal: Z-facing walls use XY, X-facing walls use ZY,
    // and horizontal surfaces use XZ.
    const auto x_proj = tex_stone_wall_2d(p, p.z, p.y, cell) * w.x;
    const auto y_proj = tex_stone_wall_2d(p, p.x, p.z, cell) * w.y;
    const auto z_proj = tex_stone_wall_2d(p, p.x, p.y, cell) * w.z;
    return (x_proj + y_proj + z_proj) / sum * tint;
}

float3 parquet_palette(int i) {
    auto pal = array<float3, 5>{
        float3(0.58, 0.42, 0.24),
        float3(0.52, 0.38, 0.22),
        float3(0.54, 0.40, 0.26),
        float3(0.48, 0.34, 0.20),
        float3(0.46, 0.32, 0.18)
    };
    auto idx = i;
    if (idx < 0) { idx = 0; }
    if (idx > 4) { idx = 4; }
    return pal[idx];
}

// Herringbone plank UVs: 45° rotation, then n×1 / 1×n L-pairs
// (Blindman67 / SO 44081551). fu along the plank, fv across.
float4 parquet_herringbone(float u, float v, float plank_len, float plank_wid) {
    const auto n = plank_len / plank_wid;
    const auto px = u / plank_wid;
    const auto py = v / plank_wid;
    const auto i = floor(px);
    const auto j = floor(py);
    const auto period = n * 2.0;
    auto r = i + j;
    r = r - period * floor(r / period);
    if (r < n) {
        const auto sx = i - r;
        return float4(sx, j, (px - sx) / n, py - j);
    }
    const auto k = r - n;
    const auto sy = j - k;
    return float4(i, sy, (py - sy) / n, px - i);
}

float4 parquet_plank_uv(float u, float v, float plank_len, float plank_wid) {
    const auto ru = (u + v) * PARQUET_SQRT2_HALF;
    const auto rv = (-u + v) * PARQUET_SQRT2_HALF;
    return parquet_herringbone(ru, rv, plank_len, plank_wid);
}

float parquet_plank_mask(float fu, float fv, float plank_len, float plank_wid) {
    const auto mx = PARQUET_MORTAR / plank_len;
    const auto my = PARQUET_MORTAR / plank_wid;
    return smoothstepf(0.0, mx, fu) * smoothstepf(0.0, mx, 1.0 - fu) *
        smoothstepf(0.0, my, fv) * smoothstepf(0.0, my, 1.0 - fv);
}

float3 parquet_wood_grain(float3 p, float col, float row, float fu, float fv, float plank_len, float plank_wid) {
    const auto along = (col + fu) * plank_len;
    const auto across = (row + fv) * plank_wid;

    const auto pick = cell_rand(col, row, 1.0);
    const auto bright = cell_rand(col, row, 2.0);
    auto base = parquet_palette(to_i32(pick * 5.0));
    base = base * (0.72 + 0.45 * bright);
    base.x = base.x * (0.94 + 0.12 * cell_rand(col, row, 5.0));
    base.y = base.y * (0.92 + 0.14 * cell_rand(col, row, 6.0));
    base.z = base.z * (0.90 + 0.16 * cell_rand(col, row, 7.0));

    const auto g = along * 4.5 + 0.55 * turbulence(along * 0.7, across * 10.0 + col * 2.0, row * 1.3 + p.y, 4u);
    const auto rings = 0.5 + 0.5 * sin(g * 2.0 * TEX_PI * TEX_PI);
    const auto light = float3(0.62, 0.46, 0.28);
    const auto dark = float3(0.36, 0.24, 0.13);
    auto face = mix3(dark, light, rings) * base;
    const auto streak = 0.88 + 0.12 * fbm(along * 18.0, across * 6.0 + p.x, p.z * 3.0, 4u);
    const auto mottle = 0.92 + 0.08 * fbm(p.x * 8.0 + col * 2.0, p.y * 8.0, p.z * 8.0 + row * 2.0, 3u);
    return face * (streak * mottle);
}

float3 tex_parquet_floor_2d(float3 p, float u_in, float v_in, float plank_len, float plank_wid) {
    const auto uv = parquet_plank_uv(u_in, v_in, plank_len, plank_wid);
    const auto col = uv.x;
    const auto row = uv.y;
    const auto fu = uv.z;
    const auto fv = uv.w;
    const auto mask = parquet_plank_mask(fu, fv, plank_len, plank_wid);
    const auto face = parquet_wood_grain(p, col, row, fu, fv, plank_len, plank_wid);
    const auto gap_col = float3(0.20, 0.17, 0.13) * (0.82 + 0.28 * fbm(p.x * 12.0, p.y * 12.0, p.z * 12.0, 3u));
    return mix3(gap_col, face, mask);
}

float parquet_height_2d(float u_in, float v_in, float plank_len, float plank_wid) {
    const auto uv = parquet_plank_uv(u_in, v_in, plank_len, plank_wid);
    const auto fu = uv.z;
    const auto fv = uv.w;
    const auto mask = parquet_plank_mask(fu, fv, plank_len, plank_wid);
    const auto col = uv.x;
    const auto row = uv.y;
    const auto along = (col + fu) * plank_len;
    const auto across = (row + fv) * plank_wid;
    const auto grain = 0.03 * perlin(along * 28.0, across * 5.0, col + row * 0.7);
    return mask * (0.94 + grain);
}

float2 parquet_dims(float plank_len) {
    const auto ratio = PARQUET_PLANK_WID / PARQUET_PLANK_LEN;
    return float2(plank_len, plank_len * ratio);
}

float3 tex_parquet_floor(float3 p, float3 n, float3 tint, float plank_len) {
    const auto dims = parquet_dims(plank_len);
    auto w = abs(n);
    w = w * w * w * w;
    const auto sum = w.x + w.y + w.z;
    if (sum <= 0.0) {
        return tex_parquet_floor_2d(p, p.x, p.y, dims.x, dims.y) * tint;
    }
    const auto x_proj = tex_parquet_floor_2d(p, p.z, p.y, dims.x, dims.y) * w.x;
    const auto y_proj = tex_parquet_floor_2d(p, p.x, p.z, dims.x, dims.y) * w.y;
    const auto z_proj = tex_parquet_floor_2d(p, p.x, p.y, dims.x, dims.y) * w.z;
    return (x_proj + y_proj + z_proj) / sum * tint;
}

float2 tiles_size(Prim p) {
    auto w = p.albedo2.x;
    auto h = p.albedo2.y;
    if (w <= 0.0) { w = 1.0; }
    if (h <= 0.0) { h = 1.0; }
    return float2(w, h);
}

float tiles_height_2d(float2 size, float u_in, float v_in) {
    const auto fu = fract(u_in / size.x);
    const auto fv = fract(v_in / size.y);
    const auto edge = min(min(fu, 1.0 - fu), min(fv, 1.0 - fv));
    const auto mask = smoothstepf(0.02, 0.08, edge);
    const auto col = floor(u_in / size.x);
    const auto row = floor(v_in / size.y);
    const auto relief = 1.0 - 0.08 * cell_rand(col, row, 3.0);
    return mask * relief;
}

float prim_pattern_scale(Prim p, float fallback) {
    if (p.info.z == TEX_TILES) {
        return fallback;
    }
    const auto s = p.albedo2.x;
    if (s <= 0.0) {
        return fallback;
    }
    return s;
}

float prim_texture_normal_bump(Prim p) {
    const auto b = p.albedo2.z;
    if (b <= 0.0) {
        return PRIM_TEXTURE_BUMP_DEFAULT;
    }
    return b;
}

// wood_height is the relief of worn boards: the dark late wood is harder and
// stands proud, and fine fibres run along the grain (X). fibre_w fades the
// fibres out before they get smaller than a pixel.
float wood_height(float3 p, float fibre_w) {
    auto h = 1.0 - wood_rings(p);
    if (fibre_w > 0.0) {
        h = h + fibre_w * WOOD_FIBRE_DEPTH * perlin(p.x * 6.0, p.y * WOOD_FIBRE_FREQ, p.z * WOOD_FIBRE_FREQ);
    }
    return h;
}

// wood_bump_normal tilts n by the relief's slope along the surface. Wood is a
// solid texture, so unlike the 2D patterns below this works on any shape.
// (An exact slope from Perlin derivatives was no faster than these samples.)
float3 wood_bump_normal(Prim p, float3 hp, float3 n, float grazing_w) {
    const auto ring_w = 1.0 - smoothstepf(0.02, 0.06, tex_px);
    if (ring_w <= 0.0) {
        return n;
    }
    const auto depth = select(WOOD_BUMP_DEFAULT, p.albedo2.z, p.albedo2.z > 0.0) * grazing_w * ring_w;
    const auto fibre_w = 1.0 - smoothstepf(0.002, 0.006, tex_px);
    const auto t = normalize(cross(n, select(float3(1.0, 0.0, 0.0), float3(0.0, 1.0, 0.0), abs(n.x) > 0.7)));
    const auto b = cross(n, t);
    const auto eps = max(0.002, 0.5 * tex_px);
    const auto h = wood_height(hp, fibre_w);
    const auto dt = (wood_height(hp + t * eps, fibre_w) - h) / eps;
    const auto db = (wood_height(hp + b * eps, fibre_w) - h) / eps;
    return normalize(n - (t * dt + b * db) * depth);
}

float prim_texture_height(Prim p, float u, float v) {
    if (p.info.z == TEX_STONE_WALL) {
        const auto cell = prim_pattern_scale(p, PRIM_COBBLE_CELL_DEFAULT);
        return cobble_height_2d(float3(0.0, 0.0, 0.0), u, v, cell);
    }
    if (p.info.z == TEX_TILES) {
        return tiles_height_2d(tiles_size(p), u, v);
    }
    if (p.info.z == TEX_PARQUET_FLOOR) {
        const auto plank_len = prim_pattern_scale(p, PARQUET_PLANK_LEN);
        const auto dims = parquet_dims(plank_len);
        return parquet_height_2d(u, v, dims.x, dims.y);
    }
    return 0.0;
}

// prim_texture_bump_normal perturbs base_n from the procedural texture height field
// (flat cobble for stone_wall, tile relief for tiles, grain for wood, joints for brick). Opt in via PRIM_FLAG_TEXTURE_NORMAL_MAP.
// grazing_w fades bump at shallow view angles (see surface_grazing_weight in math.h).
float3 prim_texture_bump_normal(Prim p, float3 hp, float3 base_n, float grazing_w) {
    if ((p.info.w & PRIM_FLAG_TEXTURE_NORMAL_MAP) == 0u) {
        return base_n;
    }
    const auto tex = p.info.z;
    if (tex != TEX_STONE_WALL && tex != TEX_TILES && tex != TEX_PARQUET_FLOOR && tex != TEX_WOOD && tex != TEX_BRICK) {
        return base_n;
    }
    if (grazing_w <= 1e-5) {
        return base_n;
    }
    if (tex == TEX_WOOD) {
        return wood_bump_normal(p, hp, base_n, grazing_w);
    }
    if (tex == TEX_BRICK) {
        return brick_bump_normal(p, hp, base_n, grazing_w);
    }
    auto bump = prim_texture_normal_bump(p) * grazing_w;
    auto eps = 0.006;
    if (tex == TEX_STONE_WALL) {
        eps = prim_pattern_scale(p, PRIM_COBBLE_CELL_DEFAULT) * 0.035;
    } else if (tex == TEX_PARQUET_FLOOR) {
        eps = prim_pattern_scale(p, PARQUET_PLANK_LEN) * 0.035;
    }
    auto u = hp.x;
    auto v = hp.y;
    auto tu = float3(1.0, 0.0, 0.0);
    auto tv = float3(0.0, 1.0, 0.0);
    const auto n = base_n;
    if (abs(n.z) >= 0.5) {
        // +Z / -Z faces use XY
    } else if (abs(n.x) > abs(n.y)) {
        u = hp.z;
        v = hp.y;
        tu = float3(0.0, 0.0, select(-1.0, 1.0, n.x > 0.0));
        tv = float3(0.0, 1.0, 0.0);
    } else {
        u = hp.x;
        v = hp.z;
        tu = float3(1.0, 0.0, 0.0);
        tv = float3(0.0, 0.0, select(-1.0, 1.0, n.y > 0.0));
    }
    const auto dhd_u = (prim_texture_height(p, u + eps, v) - prim_texture_height(p, u - eps, v)) / (2.0 * eps);
    const auto dhd_v = (prim_texture_height(p, u, v + eps) - prim_texture_height(p, u, v - eps)) / (2.0 * eps);
    auto tu_b = tu + base_n * (bump * dhd_u);
    auto tv_b = tv + base_n * (bump * dhd_v);
    tu_b = normalize(tu_b);
    tv_b = normalize(tv_b);
    return normalize(cross(tv_b, tu_b));
}

float3 tex_tiles_2d(float2 size, float u_in, float v_in) {
    const auto fu = fract(u_in / size.x);
    const auto fv = fract(v_in / size.y);
    const auto col = floor(u_in / size.x);
    const auto row = floor(v_in / size.y);
    const auto edge = min(min(fu, 1.0 - fu), min(fv, 1.0 - fv));
    const auto mask = smoothstepf(0.02, 0.08, edge);
    const auto bright = cell_rand(col, row, 2.0);
    auto base = float3(0.75, 0.73, 0.70) * (0.85 + 0.2 * bright);
    const auto mottle = 0.88 + 0.12 * fbm(col * 3.1, row * 2.7, col + row, 3u);
    const auto face = base * mottle;
    const auto mortar_col = float3(0.28, 0.27, 0.25) * (0.8 + 0.25 * fbm(col * 5.0, row * 5.0, 0.0, 3u));
    return mix3(mortar_col, face, mask);
}

float3 tex_tiles(Prim p, float3 hp, float3 n, float3 tint) {
    const auto size = tiles_size(p);
    auto w = abs(n);
    w = w * w * w * w;
    const auto sum = w.x + w.y + w.z;
    if (sum <= 0.0) {
        return tex_tiles_2d(size, hp.x, hp.y) * tint;
    }
    const auto x_proj = tex_tiles_2d(size, hp.z, hp.y) * w.x;
    const auto y_proj = tex_tiles_2d(size, hp.x, hp.z) * w.y;
    const auto z_proj = tex_tiles_2d(size, hp.x, hp.y) * w.z;
    return (x_proj + y_proj + z_proj) / sum * tint;
}

float3 texture_eval_surface(Prim p, float3 lp, float3 ln, float3 tint) {
    const auto tex = p.info.z;
    if (tex == TEX_TILES) {
        return tex_tiles(p, lp, ln, tint);
    }
    if (tex == TEX_STONE_WALL) {
        const auto cell = prim_pattern_scale(p, PRIM_COBBLE_CELL_DEFAULT);
        return tex_stone_wall(lp, ln, tint, cell);
    }
    if (tex == TEX_PARQUET_FLOOR) {
        const auto plank_len = prim_pattern_scale(p, PARQUET_PLANK_LEN);
        return tex_parquet_floor(lp, ln, tint, plank_len);
    }
    return texture_eval(tex, lp, ln, tint);
}

float3 texture_eval(uint tex, float3 p, float3 n, float3 tint) {
    if (tex == TEX_NONE || is_image(tex)) { return tint; }
    if (tex == TEX_WOOD) { return tex_wood(p, tint); }
    if (tex == TEX_BRICK) { return tex_brick(p, n, tint); }
    if (tex == TEX_STONE) { return tex_stone(p, tint); }
    if (tex == TEX_CEMENT) { return tex_cement(p, tint); }
    if (tex == TEX_MARBLE) { return tex_marble(p, tint); }
    if (tex == TEX_MARBLE_2) { return tex_marble_2(p, tint); }
    if (tex == TEX_GRASS) { return tex_grass(p, tint); }
    if (tex == TEX_DIRT) { return tex_dirt(p, tint); }
    if (tex == TEX_SNOW) { return tex_snow(p, tint); }
    if (tex == TEX_STONE_WALL) { return tex_stone_wall(p, n, tint, PRIM_COBBLE_CELL_DEFAULT); }
    if (tex == TEX_PARQUET_FLOOR) { return tex_parquet_floor(p, n, tint, PARQUET_PLANK_LEN); }
    if (tex == TEX_TILES) { return tex_tiles_2d(float2(1.0, 1.0), p.x, p.y) * tint; }
    if (tex == TEX_PAPER) { return tex_paper(p, tint); }
    if (tex >= TEX_FLORAL_NAVY && tex <= TEX_FLORAL_ROSE) { return tex_floral(p, tint, tex); }
    return tex_wallpaper(p, tint, tex);
}

bool is_document(uint tex) {
    return tex >= TEX_DOCUMENT_BASE && tex < TEX_DOCUMENT_BASE + TEX_DOCUMENT_COUNT;
}

bool is_image(uint tex) {
    return tex >= TEX_IMAGE_BASE && tex < TEX_IMAGE_BASE + TEX_IMAGE_COUNT;
}

bool is_capture(uint tex) {
    return tex >= TEX_CAPTURE_BASE && tex < TEX_CAPTURE_BASE + TEX_CAPTURE_COUNT;
}

// Box face indices match texture.BoxFace* (+X, -X, +Y, -Y, +Z, -Z).
int box_face_index(float3 n) {
    const auto an = abs(n);
    if (an.z >= an.x && an.z >= an.y) {
        if (n.z >= 0.0) { return 4; }
        return 5;
    }
    if (an.x >= an.y) {
        if (n.x >= 0.0) { return 0; }
        return 1;
    }
    if (n.y >= 0.0) { return 2; }
    return 3;
}

float2 box_face_uv(float3 lp, float3 ln, float3 bmin, float3 bmax) {
    const auto face = box_face_index(ln);
    const auto dx = bmax.x - bmin.x;
    const auto dy = bmax.y - bmin.y;
    const auto dz = bmax.z - bmin.z;
    if (dx <= 0.0 || dy <= 0.0 || dz <= 0.0) {
        return float2(-1.0, -1.0);
    }
    auto u = 0.0;
    auto v = 0.0;
    if (face == 4) {
        u = (lp.x - bmin.x) / dx;
        v = 1.0 - (lp.y - bmin.y) / dy;
    } else if (face == 5) {
        u = 1.0 - (lp.x - bmin.x) / dx;
        v = 1.0 - (lp.y - bmin.y) / dy;
    } else if (face == 0) {
        u = 1.0 - (lp.z - bmin.z) / dz;
        v = 1.0 - (lp.y - bmin.y) / dy;
    } else if (face == 1) {
        u = (lp.z - bmin.z) / dz;
        v = 1.0 - (lp.y - bmin.y) / dy;
    } else if (face == 2) {
        u = 1.0 - (lp.x - bmin.x) / dx;
        v = 1.0 - (lp.z - bmin.z) / dz;
    } else if (face == 3) {
        u = (lp.x - bmin.x) / dx;
        v = 1.0 - (lp.z - bmin.z) / dz;
    } else {
        return float2(-1.0, -1.0);
    }
    return float2(clamp(u, 0.0, 1.0), clamp(v, 0.0, 1.0));
}

uint box_face_texture(uint prim_idx, float3 ln) {
    const auto face = box_face_index(ln);
    if (face < 0) {
        return TEX_NONE;
    }
    return S.box_face_textures[prim_idx * 6u + to_u32(face)];
}

float3 sample_capture(uint tex, float u, float v, float3 tint) {
    if (params.capture_loaded == 0u) {
        return tint;
    }
    const auto w = params.capture_w;
    const auto h = params.capture_h;
    if (w == 0u || h == 0u) {
        return tint;
    }
    const auto slot = tex - TEX_CAPTURE_BASE;
    const auto xi = min(to_u32(u * float(w)), w - 1u);
    const auto yi = min(to_u32(v * float(h)), h - 1u);
    const auto idx = slot * w * h + yi * w + xi;
    const auto px = S.capture_pixels[idx];
    const auto r = float(px & 255u) / 255.0;
    const auto g = float((px >> 8u) & 255u) / 255.0;
    const auto b = float((px >> 16u) & 255u) / 255.0;
    return float3(r * tint.x, g * tint.y, b * tint.z);
}

float2 document_face_uv(float3 lp, float3 ln, float3 bmin, float3 bmax) {
    const auto an = abs(ln);
    if (an.z < an.x || an.z < an.y) {
        return float2(-1.0, -1.0);
    }
    const auto u = (lp.x - bmin.x) / (bmax.x - bmin.x);
    const auto v = 1.0 - (lp.y - bmin.y) / (bmax.y - bmin.y);
    return float2(clamp(u, 0.0, 1.0), clamp(v, 0.0, 1.0));
}

float3 sample_document(uint tex, float u, float v, float3 tint) {
    if (params.document_loaded == 0u) {
        return tex_paper(float3(u * 10.0, v * 10.0, 0.0), tint);
    }
    const auto slot = tex - TEX_DOCUMENT_BASE;
    const auto w = DOCUMENT_TEX_W;
    const auto h = DOCUMENT_TEX_H;
    const auto xi = min(to_u32(u * float(w)), w - 1u);
    const auto yi = min(to_u32(v * float(h)), h - 1u);
    const auto idx = slot * w * h + yi * w + xi;
    const auto px = S.document_pixels[idx];
    const auto r = float(px & 255u) / 255.0;
    const auto g = float((px >> 8u) & 255u) / 255.0;
    const auto b = float((px >> 16u) & 255u) / 255.0;
    return float3(r * tint.x, g * tint.y, b * tint.z);
}

float3 texture_eval_document(uint tex, float3 lp, float3 ln, float3 bmin, float3 bmax, float3 tint) {
    const auto uv = document_face_uv(lp, ln, bmin, bmax);
    if (uv.x < 0.0) {
        return tex_paper(lp, tint);
    }
    const auto ink = sample_document(tex, uv.x, uv.y, float3(1.0, 1.0, 1.0));
    const auto grain = tex_paper(lp, float3(1.0, 1.0, 1.0));
    return ink * (0.98 + 0.02 * grain);
}

float3 texture_eval_box(uint prim_idx, float3 lp, float3 ln, float3 bmin, float3 bmax, uint fallback_tex, float3 tint) {
    auto tex = box_face_texture(prim_idx, ln);
    if (tex == TEX_NONE) {
        tex = fallback_tex;
    }
    if (tex == TEX_NONE) {
        return tint;
    }
    const auto uv = box_face_uv(lp, ln, bmin, bmax);
    if (uv.x < 0.0) {
        return tint;
    }
    if (is_capture(tex)) {
        if (params.capture_loaded == 0u) {
            return tint;
        }
        return sample_capture(tex, uv.x, uv.y, float3(1.0, 1.0, 1.0));
    }
    if (is_image(tex)) {
        constexpr sampler smp(address::clamp_to_edge, filter::linear, mip_filter::linear);
        const auto d = bmax - bmin;
        const auto lod = log2(max(tex_px * IMAGE_SIZE / max(max(d.x, d.y), d.z), 1.0));
        return S.images.sample(smp, uv, tex - TEX_IMAGE_BASE, level(lod)).xyz * tint;
    }
    if (is_document(tex)) {
        return texture_eval_document(tex, lp, ln, bmin, bmax, tint);
    }
    const auto p = S.prims[prim_idx];
    if (tex == TEX_TILES) {
        return tex_tiles(p, lp, ln, tint);
    }
    if (tex == TEX_STONE_WALL) {
        const auto cell = prim_pattern_scale(p, PRIM_COBBLE_CELL_DEFAULT);
        return tex_stone_wall(lp, ln, tint, cell);
    }
    if (tex == TEX_PARQUET_FLOOR) {
        const auto plank_len = prim_pattern_scale(p, PARQUET_PLANK_LEN);
        return tex_parquet_floor(lp, ln, tint, plank_len);
    }
    return texture_eval(tex, lp, ln, tint);
}

// plane_albedo applies the analytic checker pattern (matching Plane.AlbedoAt)
// before any procedural texture is layered on top. Uses world X/Z, so it works
// for planes, boxes, and other finite primitives with MAT_CHECKER.
float3 plane_albedo(Prim p, float3 hp) {
    if (p.info.y == MAT_CHECKER) {
        const auto cx = to_i32(floor(hp.x + 0.5));
        const auto cz = to_i32(floor(hp.z + 0.5));
        if (((cx + cz) & 1) != 0) {
            return p.albedo2.xyz;
        }
    }
    return p.albedo.xyz;
}
