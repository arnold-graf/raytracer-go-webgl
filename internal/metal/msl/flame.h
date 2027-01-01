// flame.h -- flame functions.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

bool campfire_flame_enabled(CampfireParams cf) {
    return cf.phase.y > 0.5;
}

float campfire_flame_scale(CampfireParams cf) {
    const auto s = cf.phase.z;
    if (s <= 0.0) {
        return 1.0;
    }
    return s;
}

// The flame's flicker signal, in [-0.9, 0.9], driving its emission gain. ts is
// raw animation time; the fire's speed is applied here.
float flame_flicker(CampfireParams cf, float ts) {
    const auto anim = ts * cf.param.w;
    const auto ph = cf.phase.x;
    return 0.6 * sin(anim * 7.0 + ph) + 0.3 * sin(anim * 13.0 + ph * 2.1);
}

float flame_density_at(float3 p, CampfireParams cf, float ts) {
    const auto scale = campfire_flame_scale(cf);
    const auto base = cf.core.xyz;
    const auto local = p - base;
    const auto ly = local.y - FLAME_BASE_Y * scale;
    if (ly < 0.0 || ly > FLAME_HEIGHT * scale * 1.1) {
        return 0.0;
    }
    const auto h = clamp01(ly / (FLAME_HEIGHT * scale));
    const auto radial = length(float2(local.x, local.z));
    // Taper toward a narrow tip instead of a flat circular cap.
    const auto radius_at = mix((FLAME_RAD_BASE + h * FLAME_RAD_GROWTH) * scale, FLAME_RAD_TIP * scale, h * h);
    const auto envelope = smoothstepf(radius_at, radius_at * 0.2, radial);
    if (envelope <= 0.0) {
        return 0.0;
    }
    const auto vert = smoothstepf(0.0, 0.08, h) * (1.0 - smoothstepf(FLAME_TOP_FADE_START, FLAME_TOP_FADE_END, h));
    const auto ph = cf.phase.x;
    const auto anim = ts * cf.param.w;
    const auto nx = local.x * 3.4 + ph + anim * 0.85;
    const auto ny = ly * 5.2 - anim * 2.3;
    const auto nz = local.z * 3.4 + ph * 1.37 + anim * 0.65;
    const auto turb = turbulence(nx, ny, nz, 4u);
    const auto noise = fbm(nx * 0.9, ny * 1.1, nz * 0.9, 3u);
    const auto shape = mix(noise, turb, 0.5);
    const auto carve = smoothstepf(0.12, 0.48, shape + 0.22 * turb);
    const auto tip_wisp = 1.0 - smoothstepf(FLAME_TIP_WISP_START, 1.0, h) * 0.45;
    return envelope * vert * carve * tip_wisp;
}

float3 flame_color_at(float3 p, CampfireParams cf) {
    const auto scale = campfire_flame_scale(cf);
    const auto base = cf.core.xyz;
    const auto ly = p.y - base.y - FLAME_BASE_Y * scale;
    const auto h = clamp01(ly / (FLAME_HEIGHT * scale));
    float3 col = {};
    if (h < 0.35) {
        col = mix(cf.flame_ember.xyz, cf.flame_mid.xyz, h / 0.35);
    } else if (h < 0.75) {
        col = mix(cf.flame_mid.xyz, cf.flame_tip.xyz, (h - 0.35) / 0.4);
    } else {
        col = mix(cf.flame_tip.xyz, cf.flame_ash.xyz, (h - 0.75) / 0.25);
    }
    return col;
}

float2 flame_bounds_t(float3 ro, float3 rd, CampfireParams cf, float max_t) {
    const auto scale = campfire_flame_scale(cf);
    const auto center_y = (FLAME_BASE_Y + FLAME_HEIGHT * 0.5) * scale;
    const auto center = cf.core.xyz + float3(0.0, center_y, 0.0);
    // Sphere must enclose the full tapered volume (height + widest radial extent).
    const auto half_h = FLAME_HEIGHT * 0.5 * scale;
    const auto max_rad = (FLAME_RAD_BASE + FLAME_RAD_GROWTH) * scale;
    const auto radius = sqrt(half_h * half_h + max_rad * max_rad) + 0.08;
    const auto oc = ro - center;
    const auto b = dot(oc, rd);
    const auto c = dot(oc, oc) - radius * radius;
    const auto disc = b * b - c;
    if (disc < 0.0) {
        return float2(-1.0, -1.0);
    }
    const auto sq = sqrt(disc);
    auto t0 = -b - sq;
    auto t1 = -b + sq;
    if (t0 < RAY_EPSILON) {
        t0 = RAY_EPSILON;
    }
    if (t1 > max_t) {
        t1 = max_t;
    }
    if (t1 <= t0) {
        return float2(-1.0, -1.0);
    }
    return float2(t0, t1);
}

// hazed: dimmed by the air between ro and each flame.
float3 accumulate_flame(float3 ro, float3 rd, float max_t, float ts, bool hazed) {
    auto accum = float3(0.0, 0.0, 0.0);
    const auto n = params.campfire_count;
    for (auto ci = 0u; ci < n; ci = ci + 1u) {
        const auto cf = S.campfires[ci];
        if (!campfire_flame_enabled(cf)) {
            continue;
        }
        const auto bounds = flame_bounds_t(ro, rd, cf, max_t);
        if (bounds.x < 0.0) {
            continue;
        }
        const auto span = bounds.y - bounds.x;
        const auto step_len = span / float(FLAME_MARCH_STEPS);
        auto pos = ro + rd * (bounds.x + step_len * 0.5);
        auto own = float3(0.0);
        const auto flick_gain = 0.85 + 0.25 * flame_flicker(cf, ts) * cf.param.z;
        for (auto s = 0u; s < FLAME_MARCH_STEPS; s = s + 1u) {
            const auto d = flame_density_at(pos, cf, ts);
            if (d > 0.002) {
                const auto col = flame_color_at(pos, cf);
                own = own + col * d * step_len * flick_gain * FLAME_BRIGHTNESS;
            }
            pos = pos + rd * step_len;
        }
        if (hazed && any(own != float3(0.0))) {
            own = own * fog_clear(ro, rd, 0.5 * (bounds.x + bounds.y));
        }
        accum = accum + own;
    }
    return accum;
}

float heat_column_strength(float3 p, CampfireParams cf) {
    const auto scale = campfire_flame_scale(cf);
    const auto base = cf.core.xyz;
    const auto ly = p.y - base.y;
    if (ly < -0.25 * scale || ly > HEAT_TOP * scale) {
        return 0.0;
    }
    const auto radial = length(float2(p.x - base.x, p.z - base.z));
    const auto hnorm = clamp01((ly + 0.3 * scale) / (HEAT_TOP * scale));
    const auto radius_at = (0.12 + hnorm * 0.55) * scale;
    const auto radial_w = smoothstepf(radius_at, radius_at * 0.2, radial);
    const auto vert_w = smoothstepf(0.0, 0.15, ly + 0.25) * (1.0 - smoothstepf(0.9, 1.0, hnorm));
    return radial_w * vert_w;
}

float3 heat_shimmer_dir(float3 ro, float3 rd, float ts, float occlude_t, bool occluded) {
    auto out = rd;
    const auto n = params.campfire_count;
    for (auto ci = 0u; ci < n; ci = ci + 1u) {
        const auto cf = S.campfires[ci];
        if (!campfire_flame_enabled(cf)) {
            continue;
        }
        const auto base = cf.core.xyz;
        const auto to_base = base - ro;
        const auto t_ray = dot(to_base, rd);
        if (t_ray < 0.0) {
            continue;
        }
        // Skip shimmer when scene geometry blocks the path to this heat column.
        if (occluded && occlude_t < t_ray - RAY_EPSILON) {
            continue;
        }
        const auto closest = ro + rd * t_ray;
        const auto strength = heat_column_strength(closest, cf);
        if (strength <= 0.0) {
            continue;
        }
        const auto ph = cf.phase.x;
        const auto anim = ts * cf.param.w;
        const auto nx = (closest.x - base.x) * 2.8 + anim * 1.4 + ph;
        const auto ny = (closest.y - base.y) * 3.5 - anim * 2.0;
        const auto nz = (closest.z - base.z) * 2.8 + anim * 0.85 + ph * 1.2;
        const auto eps = 0.07;
        const auto gx = fbm(nx + eps, ny, nz, 3u) - fbm(nx - eps, ny, nz, 3u);
        const auto gy = fbm(nx, ny + eps, nz, 3u) - fbm(nx, ny - eps, nz, 3u);
        const auto gz = fbm(nx, ny, nz + eps, 3u) - fbm(nx, ny, nz - eps, 3u);
        auto tangent = normalize(cross(float3(0.0, 1.0, 0.0), rd));
        if (length(tangent) < 0.001) {
            tangent = float3(1.0, 0.0, 0.0);
        }
        const auto bitangent = normalize(cross(rd, tangent));
        const auto distort = tangent * gx * 1.2 + bitangent * gy * 1.2 + float3(0.0, gz * 0.35, 0.0);
        const auto amp = SHIMMER_STRENGTH * strength * (0.6 + 0.4 * cf.param.z);
        out = normalize(out + distort * amp);
    }
    return out;
}

// The hot air over fires that have no volumetric flame (Campfire.Shimmer): how
// far, in pixels, the finished picture at p is displaced. Applied after MetalFX
// (taa_post), which would average a bent primary ray's wobble away; and it costs
// no second ray. Things in front of the plume neither move nor are pulled into
// it.
float2 heat_haze(uint2 p) {
    auto out = float2(0.0);
    if (!FEAT_CAMPFIRE) {
        return out;
    }
    const auto ro = params.cam_pos.xyz;
    const auto rd = pixel_ray_dir(float(p.x), float(p.y), 0.5f, 0.5f);
    for (auto ci = 0u; ci < params.campfire_count; ci = ci + 1u) {
        const auto cf = S.campfires[ci];
        if (cf.phase.y >= 0.0f) {
            continue;
        }
        const auto scale = campfire_flame_scale(cf);
        const auto t = dot(cf.core.xyz - ro, rd);
        if (t <= 0.0f) {
            continue;
        }
        const auto at = ro + rd * t;
        const auto strength = heat_column_strength(at, cf) * -cf.phase.y;
        if (strength <= 0.0f || !heat_behind(p, t + scale)) {
            continue;
        }
        const auto anim = scene_time() * cf.param.w;
        const auto q = (at - cf.core.xyz) * (HAZE_FREQ / scale) + float3(cf.phase.x, -anim * HAZE_RISE * HAZE_FREQ, anim);
        const auto bend = float2(fbm(q.x, q.y, q.z, 2u), 0.6f * fbm(q.x + 19.0f, q.y, q.z + 7.0f, 2u));
        const auto px = float(params.height) * 0.5f * scale / (params.fov_scale * t);
        out = out + bend * (strength * HAZE_BEND * px);
    }
    const auto from = clamp(float2(p) + 0.5f + out, float2(0.0), float2(params.width - 1u, params.height - 1u));
    for (auto ci = 0u; ci < params.campfire_count && any(out != float2(0.0)); ci = ci + 1u) {
        const auto cf = S.campfires[ci];
        if (cf.phase.y < 0.0f && !heat_behind(uint2(from), dot(cf.core.xyz - ro, rd) + campfire_flame_scale(cf))) {
            out = float2(0.0);
        }
    }
    return out;
}

// Whether pixel p and those around it show only things beyond distance t: the
// edge of a nearer thing is blended into its neighbours.
bool heat_behind(uint2 p, float t) {
    const int2 step[5] = {int2(0, 0), int2(2, 0), int2(-2, 0), int2(0, 2), int2(0, -2)};
    for (auto i = 0; i < 5; i = i + 1) {
        const auto q = clamp(int2(p) + step[i], int2(0), int2(to_i32(params.width) - 1, to_i32(params.height) - 1));
        const auto d = primary_ray_t(uint2(q));
        if (d >= 0.0f && d <= t) {
            return false;
        }
    }
    return true;
}
