// terrain_zone.h -- terrain zone functions.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// zone_stone_uv maps world XZ to cobble texture space (meters, optional Y rotation).
float2 zone_stone_uv(float2 xz, float angle) {
    const auto c = cos(angle);
    const auto s = sin(angle);
    return float2(xz.x * c + xz.y * s, -xz.x * s + xz.y * c);
}

float zone_cell_size(float scale) {
    if (scale <= 0.0) {
        return TERRAIN_ZONE_CELL_DEFAULT;
    }
    return scale;
}

float dist_point_segment(float2 p, float2 a, float2 b) {
    const auto ab = b - a;
    const auto denom = dot(ab, ab);
    if (denom <= 1e-12) {
        return length(p - a);
    }
    const auto t = clamp(dot(p - a, ab) / denom, 0.0, 1.0);
    return length(p - a - ab * t);
}

// point_in_polygon reports whether xz lies inside a simple polygon (CCW winding).
bool point_in_polygon(float2 xz, uint base, uint n) {
    auto winding = 0;
    for (auto i = 0u; i < n; i = i + 1u) {
        const auto v0 = S.terrain_zone_verts[base + i].pos.xy;
        const auto v1 = S.terrain_zone_verts[base + (umod(i + 1u, n))].pos.xy;
        if (v0.y <= xz.y) {
            if (v1.y > xz.y) {
                const auto cross = (v1.x - v0.x) * (xz.y - v0.y) - (xz.x - v0.x) * (v1.y - v0.y);
                if (cross > 0.0) {
                    winding = winding + 1;
                }
            }
        } else if (v1.y <= xz.y) {
            const auto cross = (v1.x - v0.x) * (xz.y - v0.y) - (xz.x - v0.x) * (v1.y - v0.y);
            if (cross < 0.0) {
                winding = winding - 1;
            }
        }
    }
    return winding != 0;
}

// Polygon weight: 1 inside, smooth fade outside over fade_width.
float zone_weight_poly(float2 xz, TerrainZone z) {
    const auto b = z.bounds;
    if (xz.x < b.x || xz.x > b.z || xz.y < b.y || xz.y > b.w) {
        return 0.0;
    }
    const auto n = z.info.y;
    if (n < 3u) {
        return 0.0;
    }
    const auto base = z.info.x;
    if (point_in_polygon(xz, base, n)) {
        return 1.0;
    }
    auto d_out = 1e9;
    for (auto j = 0u; j < n; j = j + 1u) {
        const auto a = S.terrain_zone_verts[base + j].pos.xy;
        const auto b2 = S.terrain_zone_verts[base + (umod(j + 1u, n))].pos.xy;
        const auto d = dist_point_segment(xz, a, b2);
        if (d < d_out) {
            d_out = d;
        }
    }
    const auto fade = max(z.params.x, 1e-4);
    return 1.0 - smoothstepf(0.0, fade, d_out);
}

float4 terrain_zone_pick(uint i, float2 xz) {
    // xyzw = weight, texture as f32 bits unused — return weight in x, zone index in y
    const auto tr = S.terrains[i];
    const auto zbase = tr.zones.x;
    const auto zcount = tr.zones.y;
    auto best_w = 0.0;
    auto best_idx = -1;
    for (auto zi = 0u; zi < zcount; zi = zi + 1u) {
        const auto z = S.terrain_zones[zbase + zi];
        const auto w = zone_weight_poly(xz, z);
        if (w > best_w) {
            best_w = w;
            best_idx = to_i32(zi);
        }
    }
    return float4(best_w, float(best_idx), 0.0, 0.0);
}

TerrainZone terrain_zone_at(uint i, int pick) {
    const auto tr = S.terrains[i];
    return S.terrain_zones[tr.zones.x + to_u32(pick)];
}

// cobble_bump_normal tilts base_n by the relief of the paving at uv, bump deep,
// by the share w.
float3 cobble_bump_normal(float3 p, float3 base_n, float2 uv, float cell, float bump, float w) {
    if (w <= 0.001) {
        return base_n;
    }
    const auto grazing = surface_grazing_weight(base_n, eye_pos() - p);
    if (grazing <= 1e-5) {
        return base_n;
    }
    bump = bump * grazing;
    const auto eps = cell * 0.035;
    const auto h_u = cobble_height_2d(p, uv.x + eps, uv.y, cell) - cobble_height_2d(p, uv.x - eps, uv.y, cell);
    const auto h_v = cobble_height_2d(p, uv.x, uv.y + eps, cell) - cobble_height_2d(p, uv.x, uv.y - eps, cell);
    auto tu = normalize(float3(1.0, 0.0, 0.0));
    auto tv = normalize(cross(base_n, tu));
    tu = normalize(cross(tv, base_n));
    const auto dhd_u = h_u / (2.0 * eps);
    const auto dhd_v = h_v / (2.0 * eps);
    const auto tu_b = tu + base_n * (bump * dhd_u);
    const auto tv_b = tv + base_n * (bump * dhd_v);
    const auto bumped = normalize(cross(tv_b, tu_b));
    return normalize(mix(base_n, bumped, w));
}

float3 terrain_zone_bump_normal(float3 p, float3 base_n, float2 xz, TerrainZone z, float w) {
    auto bump = z.params.w;
    if (bump <= 0.0) {
        bump = TERRAIN_ZONE_BUMP_DEFAULT;
    }
    return cobble_bump_normal(p, base_n, zone_stone_uv(xz, z.params.z), zone_cell_size(z.params.y), bump, w);
}

// terrain_paving_normal is the relief of a terrain whose base texture is
// stone_wall (texture_normal_bump); it ends where the rock layer shows.
float3 terrain_paving_normal(uint i, float3 p, float3 base_n, float3 n) {
    const auto tr = S.terrains[i];
    if (tr.bounds1.w <= 0.0 || tr.material.x != TEX_STONE_WALL) {
        return n;
    }
    return cobble_bump_normal(p, n, p.xz, PRIM_COBBLE_CELL_DEFAULT, tr.bounds1.w, 1.0 - terrain_rock_weight(i, p, base_n));
}

float3 terrain_zone_albedo(uint i, float3 p, float3 n, float3 base) {
    const auto pick = terrain_zone_pick(i, p.xz);
    const auto w = pick.x;
    if (w <= 0.001 || pick.y < 0.0) {
        return base;
    }
    const auto z = terrain_zone_at(i, to_i32(pick.y));
    const auto uv = zone_stone_uv(p.xz, z.params.z);
    const auto cell = zone_cell_size(z.params.y);
    auto under = base;
    if (z.info.w == TERRAIN_ZONE_FADE_DIRT) {
        under = texture_eval(TEX_DIRT, p, n, float3(1.0, 1.0, 1.0));
    }
    const auto stone = tex_cobble_2d(p, uv.x, uv.y, cell) * z.albedo.xyz;
    return mix3(under, stone, w);
}

float3 terrain_zone_shade_normal(uint i, float3 p, float3 base_n) {
    const auto pick = terrain_zone_pick(i, p.xz);
    if (pick.x <= 0.001 || pick.y < 0.0) {
        return base_n;
    }
    const auto z = terrain_zone_at(i, to_i32(pick.y));
    return terrain_zone_bump_normal(p, base_n, p.xz, z, pick.x);
}

// terrain_zone_surface returns rough, reflect and specular scaled by the zone's
// fade weight; shininess and reflect_blur are widths rather than amounts, so
// they are taken as authored. Where the weight goes to zero `reflect` does too,
// and the lobe they describe disappears with it.
ZoneSurface terrain_zone_surface(uint i, float2 xz) {
    const auto pick = terrain_zone_pick(i, xz);
    if (pick.x <= 0.001 || pick.y < 0.0) {
        return ZoneSurface{0.0, 0.0, 0.0, 0.0, 0.0};
    }
    const auto z = terrain_zone_at(i, to_i32(pick.y));
    const auto w = pick.x;
    return ZoneSurface{z.surf.x * w, z.surf.y * w, z.surf.z * w, z.surf.w, z.surf2.x};
}
