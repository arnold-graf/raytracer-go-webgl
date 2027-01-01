// thin.h -- detail finer than a pixel, under MetalFX AA.
// Member functions of struct Tracer: included inside its body by tracer.metal.
//
// A glazing bar a third of a pixel wide is hit by one jittered ray in three.
// The pixel then shows all bar or all pane, and MetalFX takes the jumps for new
// content instead of averaging them. thin_find lists the pixels whose surface
// keeps changing with the jitter; thin_fix gives each its mix of surfaces from
// a fixed set of rays, the same every frame, before MetalFX sees it.

constexpr static constant uint THIN_TAPS = 8u;
constexpr static constant uint THIN_SURFS = 4u;
constexpr static constant uint THIN_MEM = 32768u; // metal.m
// Share a new frame has in a pixel's flip score.
constexpr static constant float THIN_RATE = 0.1f;

// Whether surface id (pack_hit) is a moving body's.
bool thin_mover(uint id) {
    return S.dyn_fade != nullptr && (id & 15u) == 0u && S.dyn_fade[(id >> 4u) & 0xffffu] > 0.0f;
}

void thin_find(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto px = params.width * params.height;
    const auto idx = pixel_index(gid.x, gid.y);
    const auto luma = S.hdr_pixels[idx].w;
    const auto id = S.thin_id[S.thin_par * px + idx];
    // Where this surface was last frame.
    const auto q = int2(floor(float2(gid.xy) + 0.5f + S.taa_mv.read(gid.xy).xy));
    auto score = 0.0f;
    auto held = false;
    if (all(q >= 0) && q.x < int(params.width) && q.y < int(params.height)) {
        const auto old = (S.thin_par ^ 1u) * px + pixel_index(uint(q.x), uint(q.y));
        const auto st = S.thin_st[old];
        held = st.y < 0.0f;
        // Only a change of surface counts: lights and reflections may flicker.
        // Nor does a moving body, whose edges cross pixels by themselves.
        const auto was = S.thin_id[old];
        const auto d = was != id && !thin_mover(id) && !thin_mover(was) ? abs(luma - st.x) : 0.0f;
        score = mix(abs(st.y), d, THIN_RATE);
    }
    held = score > (held ? 0.4f : 1.0f) * S.thin_thr;
    S.thin_st[S.thin_par * px + idx] = float2(luma, held ? -score : score);
    if (!held) {
        return;
    }
    prof_inc(PROF_AA_TASKS, 1u);
    const auto g = atomic_fetch_add_explicit(&S.aa_dispatch[3], 1u, memory_order_relaxed);
    if (g >= min(S.thin_cap, S.aa_list_len)) {
        return;
    }
    S.aa_list[g] = gid.x | (gid.y << 16u);
    atomic_fetch_max_explicit(&S.aa_dispatch[0], (g + AA_RESOLVE_WG) / AA_RESOLVE_WG, memory_order_relaxed);
}

// A pixel's colour behind the haze in front of its own surface: a wall's haze
// is much thinner than the sky's, so it has to go on before the two are mixed.
float3 thin_hazed(uint2 p) {
    const auto col = S.hdr_pixels[pixel_index(p.x, p.y)].xyz;
    if (S.fog_on == 0u || S.fog_tex == nullptr) {
        return col;
    }
    const auto fog = fog_lookup(p);
    return col * fog.w + fog.xyz;
}

// The colour of surface id near pixel p: the pixel's own if it shows it, else
// the mean of its neighbours that do. w is 0 if none does.
float4 thin_near(uint2 p, uint id) {
    const auto base = S.thin_par * params.width * params.height;
    const auto own = pixel_index(p.x, p.y);
    if (S.thin_id[base + own] == id) {
        return float4(thin_hazed(p), 1.0f);
    }
    auto sum = float4(0.0f);
    for (auto y = max(p.y, 1u) - 1u; y <= min(p.y + 1u, params.height - 1u); y = y + 1u) {
        for (auto x = max(p.x, 1u) - 1u; x <= min(p.x + 1u, params.width - 1u); x = x + 1u) {
            const auto i = pixel_index(x, y);
            if (S.thin_id[base + i] == id) {
                sum += float4(thin_hazed(uint2(x, y)), 1.0f);
            }
        }
    }
    return sum.w > 0.0f ? float4(sum.xyz / sum.w, 1.0f) : sum;
}

// Shared-exponent colour, 9 bits a channel.
uint thin_pack(float3 c) {
    const auto m = max(max(c.x, c.y), max(c.z, 1.0e-6f));
    const auto e = clamp(int(ceil(log2(m))), -20, 11);
    const auto q = uint3(clamp(c * exp2(float(-e)) * 511.0f + 0.5f, float3(0.0f), float3(511.0f)));
    return q.x | (q.y << 9u) | (q.z << 18u) | (uint(e + 20) << 27u);
}

float3 thin_unpack(uint v) {
    return float3(uint3(v, v >> 9u, v >> 18u) & 511u) * (exp2(float(int(v >> 27u) - 20)) / 511.0f);
}

// thin_near, remembered. The jitter shifts all pixels alike, so in some frames
// no ray at all meets a thin bar; it then keeps the colour it last had in this
// part of the picture. Left out instead, the bars faded from far windows.
float4 thin_colour(uint2 p, uint id) {
    auto c = thin_near(p, id);
    const auto key = id * 0x9e3779b1u ^ ((p.x >> 3u) * 0x85ebca6bu) ^ ((p.y >> 3u) * 0xc2b2ae35u);
    device auto& slot = S.thin_mem[(key ^ (key >> 15u)) & (THIN_MEM - 1u)];
    if (c.w > 0.0f) {
        slot = uint2(id, thin_pack(c.xyz));
    } else {
        const uint2 m = slot;
        if (m.x == id) {
            c = float4(thin_unpack(m.y), 1.0f);
        }
    }
    return c;
}

void thin_fix(uint3 gid) {
    if (gid.x >= min(atomic_load_explicit(&S.aa_dispatch[3], memory_order_relaxed), min(S.thin_cap, S.aa_list_len))) {
        return;
    }
    const auto task = S.aa_list[gid.x];
    const auto p = uint2(task & 0xffffu, task >> 16u);
    const auto ro = params.cam_pos.xyz;
    array<uint, THIN_SURFS> ids = {};
    array<uint, THIN_SURFS> cnt = {};
    auto n = 0u;
    for (auto i = 0u; i < THIN_TAPS; i = i + 1u) {
        const auto h = nearest_hit(ro, pixel_ray_dir(float(p.x), float(p.y), (float(i) + 0.5f) / float(THIN_TAPS), aa_radical_inverse(i) + 0.5f / float(THIN_TAPS)));
        const auto id = pack_hit(h);
        auto k = 0u;
        while (k < n && ids[k] != id) {
            k = k + 1u;
        }
        if (k == n) {
            if (n == THIN_SURFS) {
                continue;
            }
            ids[k] = id;
            n = n + 1u;
        }
        cnt[k] = cnt[k] + 1u;
    }
    // A surface never seen here is left out: shading it would put the whole
    // shader into this pass, which costs more than all its rays.
    auto sum = float4(0.0f);
    for (auto k = 0u; k < n; k = k + 1u) {
        sum += thin_colour(p, ids[k]) * float(cnt[k]);
    }
    if (sum.w == 0.0f) {
        return;
    }
    S.taa_in.write(float4(sum.xyz / sum.w + fire_at(p), 1.0f), p);
}
