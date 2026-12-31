// fog.h -- volumetric haze.
// Member functions of struct Tracer: included inside its body by tracer.metal.

// --- volumetric fog ---------------------------------------------------------
// Haze is a property of a place: every level (cell) has its own air, and a
// camera ray gathers it from each level it passes through, portals included. A
// room can have air of its own (fog_box).
//
// fog_fill keeps a volume of the light in the air in front of the camera: froxels
// a few pixels wide and thicker with distance. Each frame it takes one jittered
// sample per froxel -- a random point in it, a light drawn in proportion to what
// it adds there, a random point on that light -- and averages it into what the
// same spot in the air held last frame. fog_blur smooths it, fog_march sums it along
// each quarter-resolution ray, and write_pixel composites it.
//
// Before 2026-12-27 each ray was marched on its own, with visibility at six
// fixed depths toward the lights' centres and its history tied to the surface
// behind. That drew beams as a few sharp sheets, smeared them in motion, and had
// no haze in a level seen from outside. See docs/metal-pure.md.

// The air of the level the current segment is in.
constant FogAir& fog_here() {
    return S.fog_air[FEAT_PORTAL && S.cell_n != 0u ? env_cell : 0u];
}

// Whether that air dims direct light and bounce rays, not only the camera's.
bool fog_dims() {
    return S.fog_dim != 0u && fog_here().atten != 0.0f && fog_here().sigma > 0.0f;
}

float fog_atten(float t) {
    if (S.fog_on == 0u || fog_here().sigma <= 0.0f) {
        return 1.0f;
    }
    return exp(-fog_here().sigma * min(t, fog_here().t_vis));
}

// The distance secondary rays are cut at: past it the medium has taken all but
// 5% of what they would bring.
float fog_ray_limit() {
    return fog_dims() ? fog_here().t_vis : T_MISS;
}

// Henyey-Greenstein phase, forward peaked for g > 0: beams read when looking
// toward the light.
float fog_phase(float g, float3 ln, float3 rd) {
    g = clamp(g, -0.95f, 0.95f);
    const auto ct = dot(-ln, rd);
    const auto den = max(1.0f + g * g - 2.0f * g * ct, 1.0e-4f);
    return (1.0f - g * g) / (12.566370614f * den * sqrt(den));
}

float fog_lum(float3 c) {
    return dot(c, float3(0.2126f, 0.7152f, 0.0722f));
}

// What one light adds at p seen along rd, unshadowed: radiance arriving there
// times the phase.
float3 fog_light_at(Light light, float3 p, float3 rd, FogAir air) {
    const auto ld = light.pos.xyz - p;
    const auto d2 = dot(ld, ld);
    if (d2 > min(light.falloff.x, air.t_vis * air.t_vis)) {
        return float3(0.0f);
    }
    const auto ldist = max(sqrt(d2), 1.0e-3f);
    const auto ln = ld / ldist;
    auto att = light_atten(d2);
    if (light.falloff.y > 0.0f) {
        const auto x = d2 * light.falloff.y;
        const auto w = max(1.0f - x * x, 0.0f);
        att = att * w * w;
    }
    if (light.pos.w > 0.5f) {
        const auto axis = spot_dir(light.falloff.z, light.falloff.w);
        const auto cos_outer = light.color.w;
        const auto cs = dot(-ln, axis);
        if (cs < cos_outer) {
            return float3(0.0f);
        }
        att = att * smoothstepf(cos_outer, cos_outer + min(0.2f, 1.0f - cos_outer), cs);
    }
    if (air.atten != 0.0f) {
        att = att * exp(-air.sigma * ldist);
    }
    return light.color.xyz * att * fog_phase(air.scatter.w, ln, rd);
}

// The share of a light that reaches p, from a random point on the light: a beam
// past an edge is then as soft as the light is large.
float fog_visibility(Light light, float3 p, uint seed) {
    const auto z = 2.0f * grain_u01(seed ^ 0x9e3779b9u) - 1.0f;
    const auto a = 6.2831853f * grain_u01(seed ^ 0x7f4a7c15u);
    const auto on = float3(sqrt(max(1.0f - z * z, 0.0f)) * float2(cos(a), sin(a)), z);
    const auto ld = light.pos.xyz + on * resolved_light_radius(light.shape.x, length(light.pos.xyz - p)) - p;
    const auto ldist = length(ld);
    if (ldist < 1.0e-3f) {
        return 1.0f;
    }
    const auto blk = blocker_bvh_any_hit(p, ld / ldist, ldist);
    return blk.x < 0.0f ? 1.0f : blk.y;
}

// One random estimate of the light in the air at p. Lights are drawn in
// proportion to what they add unshadowed and each drawn one is shadowed, so all
// of them count, none leaks through a wall, and there is no line where one
// light's turn ends and another's begins.
float3 fog_sample(float3 p, float3 rd, FogAir air, uint seed) {
    const auto n = clamp(uint(air.rays), 1u, FOG_MAX_RAYS);
    auto total = 0.0f;
    auto pick = int4(-1);
    auto u = float4(grain_u01(seed), grain_u01(seed ^ 0x51ed270bu), grain_u01(seed ^ 0xb5297a4du),
                    grain_u01(seed ^ 0x68e31da4u));
    const uint2 spans[2] = {wide_span(), light_span(p)};
    for (auto s = 0u; s < 2u; s = s + 1u) {
        for (auto i = spans[s].x; i < spans[s].y; i = i + 1u) {
            const auto idx = to_i32(S.idx_tables[i]);
            const auto w = fog_lum(fog_light_at(S.lights[idx], p, rd, air));
            if (w <= 0.0f) {
                continue;
            }
            total = total + w;
            const auto q = w / total;
            for (auto j = 0u; j < n; j = j + 1u) {
                if (u[j] < q) {
                    pick[j] = idx;
                    u[j] = u[j] / q;
                } else {
                    u[j] = (u[j] - q) / max(1.0f - q, 1.0e-6f);
                }
            }
        }
    }
    auto sum = float3(0.0f);
    for (auto j = 0u; j < n; j = j + 1u) {
        if (pick[j] < 0) {
            continue;
        }
        const auto l = fog_light_at(S.lights[pick[j]], p, rd, air);
        const auto y = fog_lum(l);
        if (y > 0.0f) {
            sum = sum + l * (total / y) * fog_visibility(S.lights[pick[j]], p, seed + 7919u * (j + 1u));
        }
    }
    return sum / float(n);
}

// Where the ray o + t * d is inside a box, as a span of t (empty: x >= y). grow
// widens the box by that many metres.
float2 fog_box_span(constant FogBox& B, float3 o, float3 d, float grow) {
    const auto lo = float3(dot(B.r0.xyz, o) + B.r0.w, dot(B.r1.xyz, o) + B.r1.w, dot(B.r2.xyz, o) + B.r2.w);
    auto ld = float3(dot(B.r0.xyz, d), dot(B.r1.xyz, d), dot(B.r2.xyz, d));
    ld = select(ld, float3(1.0e-7f), abs(ld) < 1.0e-7f);
    const auto e = 1.0f + grow * float3(length(B.r0.xyz), length(B.r1.xyz), length(B.r2.xyz));
    const auto x = (-e - lo) / ld;
    const auto y = (e - lo) / ld;
    const auto n = min(x, y);
    const auto f = max(x, y);
    return float2(max3(n.x, n.y, n.z), min3(f.x, f.y, f.z));
}

// Whether a camera ray can meet any haze: always from inside some, else only
// through one of Scene.fog_gate that begins nearer than `far`, the first thing
// the ray cannot pass (negative: not known). Saves the clear part of the frame its
// rays. fog_fill passes no `far`: haze behind a wall is kept ready for when the
// camera comes round it.
bool fog_ahead(float3 o, float3 d, float far) {
    if (S.fog_gate_n == FOG_GATES_ALL) {
        return true;
    }
    // Two columns' width around it, so the volume's edge has its neighbours.
    const auto spread = 4.0f * float(S.fog_tile) * params.fov_scale / float(params.height);
    for (auto i = 0u; i < S.fog_gate_n; i = i + 1u) {
        constant auto& B = S.fog_gate[i];
        const auto lo = float3(dot(B.r0.xyz, o) + B.r0.w, dot(B.r1.xyz, o) + B.r1.w, dot(B.r2.xyz, o) + B.r2.w);
        const auto dist = length(lo / float3(length(B.r0.xyz), length(B.r1.xyz), length(B.r2.xyz)));
        const auto s = fog_box_span(B, o, d, 0.1f + spread * dist);
        if (s.y > max(s.x, 0.0f) && (far < 0.0f || s.x < far)) {
            return true;
        }
    }
    return false;
}

// What the air leaves of light from distance t (a miss: from beyond the haze).
float fog_clear(float3 o, float3 d, float t) {
    constant auto& air = S.fog_air[cell_of(o)];
    auto tau = air.sigma > 0.0f ? air.sigma * min(t, air.t_vis) : 0.0f;
    for (auto i = 0u; i < S.fog_box_n; i = i + 1u) {
        const auto s = fog_box_span(S.fog_box[i], o, d, 0.0f);
        tau = tau + (S.fog_air[CELL_MAX + i].sigma - air.sigma) * max(min(s.y, t) - max(s.x, 0.0f), 0.0f);
    }
    return exp(-max(tau, 0.0f));
}

// Adds the stretch t0..t1 of a camera ray, o its start, through one level: its air,
// cut where the ray passes through haze boxes.
void fog_stretch(thread FogPath& P, float3 o, float3 d, float t0, float t1) {
    const auto cell = cell_of(o);
    auto cur = t0;
    while (P.n < FOG_SEGS) {
        auto a = t1;
        auto b = t1;
        auto air = cell;
        if (P.n + 2u < FOG_SEGS) {
            for (auto i = 0u; i < S.fog_box_n; i = i + 1u) {
                const auto s = fog_box_span(S.fog_box[i], o, d, 0.0f);
                const auto in = max(t0 + s.x, cur);
                const auto out = min(t0 + s.y, t1);
                if (out > in + 1.0e-3f && in < a) {
                    a = in;
                    b = out;
                    air = CELL_MAX + i;
                }
            }
        }
        if (a > cur) {
            P.o[P.n] = o + d * (cur - t0);
            P.d[P.n] = d;
            P.t0[P.n] = cur;
            P.t1[P.n] = a;
            P.air[P.n] = cell;
            P.n = P.n + 1u;
        }
        if (a >= t1) {
            return;
        }
        P.o[P.n] = o + d * (a - t0);
        P.d[P.n] = d;
        P.t0[P.n] = a;
        P.t1[P.n] = b;
        P.air[P.n] = air;
        P.n = P.n + 1u;
        cur = b;
        if (cur >= t1) {
            return;
        }
    }
}

// The air along the camera ray of fog_tex texel q, stretch by stretch, to what
// stopped it: glass and up to two portals are passed. trace_main found the way
// (Scene.fog_way), so nothing is traced here -- a pass with a ray query in it is
// several times slower even for the pixels that never use it.
FogPath fog_path(float3 ro, float3 dir, uint2 q) {
    const auto way = S.fog_way[q.y * S.fog_w + q.x];
    FogPath P;
    P.n = 0u;
    P.t_end = min(way.x, S.fog_far);
    auto o = ro;
    auto d = dir;
    auto t = 0.0f;
    const auto path = as_type<uint>(way.w);
    if (FEAT_PORTAL && path != 0u) {
        const auto hops = path > 15u ? 2u : 1u;
        for (auto i = 0u; i < hops && t < P.t_end; i = i + 1u) {
            constant auto& L = S.portals[((path >> (4u * (hops - 1u - i))) & 15u) - 1u];
            const auto t1 = i == 0u ? way.y : way.z;
            const auto p = o + d * (t1 - PORTAL_STEP - t);
            fog_stretch(P, o, d, t, min(t1, P.t_end));
            d = float3(dot(L.r0.xyz, d), dot(L.r1.xyz, d), dot(L.r2.xyz, d));
            o = float3(dot(L.r0.xyz, p) + L.r0.w, dot(L.r1.xyz, p) + L.r1.w, dot(L.r2.xyz, p) + L.r2.w) + d * PORTAL_STEP;
            t = t1;
        }
    }
    if (P.t_end > t) {
        fog_stretch(P, o, d, t, P.t_end);
    }
    return P;
}

// Slice boundary s lies fog_slice_t(s) from the camera; fog_slice_of undoes it.
float fog_slice_t(float s) {
    return S.fog_far * (exp(FOG_SLICE_K * s / float(S.fog_vd)) - 1.0f) / (exp(FOG_SLICE_K) - 1.0f);
}
float fog_slice_of(float t) {
    return float(S.fog_vd) / FOG_SLICE_K * log(1.0f + t / S.fog_far * (exp(FOG_SLICE_K) - 1.0f));
}

// A froxel's w: which air it holds (fog_air index + 1) and how many frames are in
// it; 0 is an empty froxel.
float fog_tag(uint air, float len) {
    return float(air + 1u) * FOG_TAG + len;
}

float4 fog_load(device const half4* vol, uint i) {
    const auto v = float4(vol[i]);
    return float4(v.xyz / FOG_HALF, v.w);
}
half4 fog_pack(float4 v) {
    return half4(float4(min(v.xyz * FOG_HALF, 65000.0f), v.w));
}

// One slice of the volume read bilinearly at c, from the froxels that hold
// `want`'s air (index + 1): sums and, in wsum, their weight. w is the history length.
float4 fog_slice_at(uint set, float2 c, int z, uint want, thread float& wsum) {
    const auto dim = int3(int(S.fog_vw), int(S.fog_vh), int(S.fog_vd));
    const auto vol = S.fog_vol + set * S.fog_vw * S.fog_vh * S.fog_vd;
    const auto c0 = floor(c);
    const auto f = c - c0;
    auto sum = float4(0.0f);
    wsum = 0.0f;
    for (auto k = 0; k < 4; k = k + 1) {
        const auto e = int2(k & 1, k >> 1);
        const auto b = clamp(int3(int2(c0) + e, z), int3(0), dim - 1);
        const auto v = fog_load(vol, uint((b.z * dim.y + b.y) * dim.x + b.x));
        if (uint(v.w / FOG_TAG) != want) {
            continue;
        }
        const auto w = (e.x == 1 ? f.x : 1.0f - f.x) * (e.y == 1 ? f.y : 1.0f - f.y);
        sum = sum + float4(v.xyz, v.w - FOG_TAG * float(want)) * w;
        wsum = wsum + w;
    }
    return sum;
}

// The volume read trilinearly at c (froxel centres at whole numbers), from the
// froxels that hold `want`'s air (index + 1; 0 takes the nearest froxel alone
// and returns its air). w is the mean history length, 0 if there was nothing to read.
float4 fog_vol_at(uint set, float3 c, thread uint& want) {
    if (want == 0u) {
        const auto dim = int3(int(S.fog_vw), int(S.fog_vh), int(S.fog_vd));
        const auto b = clamp(int3(floor(c + 0.5f)), int3(0), dim - 1);
        const auto v = fog_load(S.fog_vol + set * S.fog_vw * S.fog_vh * S.fog_vd, uint((b.z * dim.y + b.y) * dim.x + b.x));
        want = uint(v.w / FOG_TAG);
        return want == 0u ? float4(0.0f) : float4(v.xyz, v.w - FOG_TAG * float(want));
    }
    const auto z = floor(c.z);
    auto wa = 0.0f;
    auto wb = 0.0f;
    const auto a = fog_slice_at(set, c.xy, int(z), want, wa);
    const auto b = fog_slice_at(set, c.xy, int(z) + 1, want, wb);
    const auto w = mix(wa, wb, c.z - z);
    return w > 1.0e-3f ? mix(a, b, c.z - z) / w : float4(0.0f);
}

// Where a point in front of the camera was in last frame's volume. Points beyond
// a portal are given where they appear to be, straight ahead: a portal moves the
// air behind it as rigidly as anything else in view.
// d is the point's offset from last frame's camera.
bool fog_was_at(float3 d, thread float3& c) {
    const auto pz = dot(d, S.fog_prev[1].xyz);
    if (pz <= 1.0e-4f) {
        return false;
    }
    const auto u = dot(d, S.fog_prev[2].xyz) / pz / (params.aspect * params.fov_scale);
    const auto v = dot(d, S.fog_prev[3].xyz) / pz / params.fov_scale;
    if (abs(u) > 1.0f || abs(v) > 1.0f) {
        return false;
    }
    const auto px = float2((u * 0.5f + 0.5f) * float(params.width), (0.5f - v * 0.5f) * float(params.height));
    c = float3(px / float(S.fog_tile), fog_slice_of(length(d))) - 0.5f;
    return c.z < float(S.fog_vd);
}

// One column of the volume.
void fog_fill(uint3 gid) {
    if (S.fog_on == 0u || S.fog_vol == nullptr || gid.x >= S.fog_vw || gid.y >= S.fog_vh) {
        return;
    }
    const auto tile = float(S.fog_tile);
    const auto ro = params.cam_pos.xyz;
    const auto seed = (gid.x * 73856093u) ^ (gid.y * 19349663u);
    // Low-discrepancy in time, so a froxel's samples spread over it evenly.
    const auto ph = float(S.fog_frame & 1023u);
    const auto j = fract(float2(grain_u01(seed), grain_u01(seed ^ 0x2545f491u)) + ph * float2(0.7548777f, 0.5698403f));
    const auto at = float2(gid.xy) * tile;
    // Along one of the column's pixels whose way the frame has recorded.
    const auto q = min((gid.xy * S.fog_tile + uint2(j * tile)) / S.fog_res, uint2(S.fog_w, S.fog_h) - 1u);
    const auto dir = primary_ray(q * S.fog_res).xyz;
    const auto mid = pixel_ray_dir(at.x, at.y, 0.5f * tile, 0.5f * tile);
    const auto set = S.fog_frame & 1u;
    const auto layer = S.fog_vw * S.fog_vh;
    if (!fog_ahead(ro, mid, -1.0f)) {
        for (auto z = 0u; z < S.fog_vd; z = z + 1u) {
            S.fog_vol[(set * S.fog_vd + z) * layer + gid.y * S.fog_vw + gid.x] = half4(0.0h);
        }
        return;
    }
    const auto P = fog_path(ro, dir, q);
    const auto step = ro - S.fog_prev[0].xyz;
    const auto moved = length(step);
    // With the camera at rest every froxel is where it was, and reads only itself.
    auto c_far = float3(0.0f);
    const auto still = moved < 1.0e-6f && fog_was_at(mid, c_far) &&
                       all(abs(c_far.xy - float2(gid.xy)) < 1.0e-2f);
    // The run the ray is in, out of P: thread memory is slow to read per froxel.
    auto seg = 0u;
    const auto runs = P.n;
    const auto t_end = P.t_end;
    auto run_o = P.o[0];
    auto run_d = P.d[0];
    auto run_t0 = P.t0[0];
    auto run_t1 = P.t1[0];
    auto run_air = P.air[0];
    auto run_sigma = runs != 0u ? S.fog_air[run_air].sigma : 0.0f;
    // Slice boundary z and the middle after it: fog_slice_t by its own recurrence.
    const auto grow = exp(FOG_SLICE_K / float(S.fog_vd));
    const auto scale = S.fog_far / (exp(FOG_SLICE_K) - 1.0f);
    auto e = 1.0f;
    for (auto z = 0u; z < S.fog_vd; z = z + 1u, e = e * grow) {
        const auto t_mid = scale * (e * sqrt(grow) - 1.0f);
        const auto zs = seed ^ (z * 83492791u);
        const auto t = scale * (e * exp(FOG_SLICE_K / float(S.fog_vd) * fract(grain_u01(zs) + ph * 0.6180340f)) - 1.0f);
        while (seg + 1u < runs && t >= run_t1) {
            seg = seg + 1u;
            run_o = P.o[seg];
            run_d = P.d[seg];
            run_t0 = P.t0[seg];
            run_t1 = P.t1[seg];
            run_air = P.air[seg];
            run_sigma = S.fog_air[run_air].sigma;
        }
        // Behind a surface, or in clear air, there is no new sample: the froxel
        // keeps what it had, so the haze is there when the camera moves round.
        const auto air_here = t < t_end && run_sigma > 0.0f;
        auto tag = air_here ? run_air + 1u : 0u;
        auto was = float4(0.0f);
        auto c = float3(0.0f);
        if (S.fog_reset != 0u) {
        } else if (still) {
            const auto v = fog_load(S.fog_vol, ((set ^ 1u) * S.fog_vd + z) * layer + gid.y * S.fog_vw + gid.x);
            const auto had = uint(v.w / FOG_TAG);
            if (had != 0u && (tag == 0u || tag == had)) {
                tag = had;
                was = float4(v.xyz, v.w - FOG_TAG * float(had));
            }
        } else if (fog_was_at(step + mid * t_mid, c)) {
            // Hidden froxels read one of the eight, drawn by its weight: always the
            // nearest would drag the haze along with the camera.
            const auto n = float3(grain_u01(zs ^ S.fog_frame), grain_u01(zs ^ S.fog_frame ^ 0x51ed270bu),
                                  grain_u01(zs ^ S.fog_frame ^ 0xb5297a4du)) - 0.5f;
            was = fog_vol_at(set ^ 1u, tag == 0u ? c + n : c, tag);
        }
        auto out = float4(0.0f);
        // Every other slice each frame, the same ones in every column so that the
        // whole group skips together; a froxel with nothing in it cannot wait.
        const auto fresh = air_here && (((z + S.fog_frame) & 1u) == 0u || was.w < 2.0f);
        if (fresh) {
            const auto p = run_o + run_d * (t - run_t0);
            const auto l = fog_sample(p, run_d, S.fog_air[run_air], zs ^ (S.fog_frame * 2654435761u));
            const auto keep = 0.5f * FOG_STAB_ANGLE * t_mid / max(moved, 1.0e-6f);
            const auto len = min(was.w + 1.0f, clamp(keep, FOG_STAB_MOVE, FOG_STAB));
            out = float4(mix(was.xyz, l, 1.0f / len), fog_tag(run_air, len));
        } else if (was.w > 0.0f) {
            out = float4(was.xyz, fog_tag(tag - 1u, air_here ? was.w : max(was.w - 0.25f, 0.5f)));
        }
        if (!fxq_finite(out.xyz)) {
            out = float4(0.0f);
        }
        S.fog_vol[(set * S.fog_vd + z) * layer + gid.y * S.fog_vw + gid.x] = fog_pack(out);
    }
}

// Smooths the volume across the view for fog_march: a froxel's own samples are few,
// and what noise they leave is as big as the froxel, which reads as blotches. Each
// froxel is weighed by the samples behind it and mixes only with the same air. The
// result goes to sets of its own: the history itself stays unblurred, or it would
// spread a little further every frame.
void fog_blur(uint3 gid, uint from, uint to, int2 step) {
    if (S.fog_on == 0u || S.fog_vol == nullptr || gid.x >= S.fog_vw || gid.y >= S.fog_vh) {
        return;
    }
    const auto dim = int2(int(S.fog_vw), int(S.fog_vh));
    const auto layer = S.fog_vw * S.fog_vh;
    const auto here = int2(gid.xy);
    for (auto z = 0u; z < S.fog_vd; z = z + 1u) {
        const auto src = S.fog_vol + (from * S.fog_vd + z) * layer;
        const auto v = float4(src[gid.y * S.fog_vw + gid.x]);
        auto out = v;
        const auto air = uint(v.w / FOG_TAG);
        if (air != 0u) {
            const auto len = v.w - FOG_TAG * float(air);
            auto w = FOG_BLUR[0] * len;
            auto sum = v.xyz * w;
            for (auto i = 1; i <= FOG_BLUR_R; i = i + 1) {
                for (auto s = -1; s <= 1; s = s + 2) {
                    const auto q = here + step * (i * s);
                    if (any(q < int2(0)) || any(q >= dim)) {
                        continue;
                    }
                    const auto n = float4(src[uint(q.y) * S.fog_vw + uint(q.x)]);
                    if (uint(n.w / FOG_TAG) != air) {
                        continue;
                    }
                    const auto nw = FOG_BLUR[i] * (n.w - FOG_TAG * float(air));
                    sum = sum + n.xyz * nw;
                    w = w + nw;
                }
            }
            out = float4(sum / max(w, 1.0e-6f), v.w);
        }
        S.fog_vol[(to * S.fog_vd + z) * layer + gid.y * S.fog_vw + gid.x] = half4(out);
    }
}
void fog_blur_h(uint3 gid) { fog_blur(gid, S.fog_frame & 1u, 2u, int2(1, 0)); }
void fog_blur_v(uint3 gid) { fog_blur(gid, 2u, 3u, int2(0, 1)); }

// One quarter-resolution texel of the result: the volume summed along the ray.
void fog_march(uint3 gid) {
    if (S.fog_on == 0u || S.fog_tex == nullptr || gid.x >= S.fog_w || gid.y >= S.fog_h) {
        return;
    }
    const auto p = min(gid.xy * max(S.fog_res, 1u), uint2(params.width - 1u, params.height - 1u));
    const auto pr = primary_ray(p);
    // Through a pane, however far the ray gets.
    const auto pane = primary_glass(p);
    const auto far = pane ? -1.0f : pr.w;
    if (!fog_ahead(params.cam_pos.xyz, pr.xyz, far)) {
        S.fog_tex[gid.y * S.fog_w + gid.x] = float4(0.0f, 0.0f, 0.0f, 1.0f);
        return;
    }
    const auto P = fog_path(params.cam_pos.xyz, pr.xyz, gid.xy);
    const auto col = (float2(p) + 0.5f + primary_jit(p)) / float(S.fog_tile) - 0.5f;
    const auto set = 3u; // fog_blur_v's
    auto acc = float3(0.0f);
    auto T = 1.0f;
    // What the pixel itself is dimmed by: the air before the pane, if there is one.
    // Behind it ray_color dims what comes through (fog_clear).
    const auto t_dim = pane ? pr.w : T_MISS;
    auto dim = 1.0f;
    for (auto s = 0u; s < P.n; s = s + 1u) {
        const auto run_air = P.air[s];
        const auto run_t1 = P.t1[s];
        const auto air = S.fog_air[run_air];
        if (air.sigma <= 0.0f) {
            continue;
        }
        const auto want = run_air + 1u;
        auto l = float3(0.0f);
        auto t = P.t0[s];
        // The two slices around the last sample. A ray stays in its column, so the
        // next step needs one new slice, not two.
        auto za = -100;
        auto a0 = float4(0.0f);
        auto a1 = float4(0.0f);
        auto w0 = 0.0f;
        auto w1 = 0.0f;
        for (auto k = 0u; k <= S.fog_vd && t < run_t1; k = k + 1u) {
            auto tn = min(fog_slice_t(floor(fog_slice_of(t) + 1.0e-3f) + 1.0f), run_t1);
            if (t < t_dim) {
                tn = min(tn, t_dim);
            }
            const auto cz = fog_slice_of(0.5f * (t + tn)) - 0.5f;
            const auto z0 = int(floor(cz));
            if (z0 != za) {
                if (z0 == za + 1) {
                    a0 = a1;
                    w0 = w1;
                } else {
                    a0 = fog_slice_at(set, col, z0, want, w0);
                }
                a1 = fog_slice_at(set, col, z0 + 1, want, w1);
                za = z0;
            }
            const auto w = mix(w0, w1, cz - float(z0));
            if (w > 1.0e-3f) {
                l = mix(a0.xyz, a1.xyz, cz - float(z0)) / w;
            }
            const auto a = exp(-air.sigma * (tn - t));
            acc = acc + T * (1.0f - a) / air.sigma * air.scatter.xyz * l;
            T = T * a;
            dim = t < t_dim ? T : dim;
            t = max(tn, t + 1.0e-4f);
        }
        if (s + 1u == P.n && P.t_end >= S.fog_far && P.air[s] < CELL_MAX) {
            // Past the volume: the same air, as far as anything can be seen.
            const auto a = exp(-air.sigma * max(air.t_vis - S.fog_far, 0.0f));
            acc = acc + T * (1.0f - a) / air.sigma * air.scatter.xyz * l;
            T = T * a;
        }
    }
    S.fog_tex[gid.y * S.fog_w + gid.x] = float4(acc, pane ? dim : T);
}

// How far the haze in front of pixel p goes: to its surface, or the volume's end.
float fog_depth(uint2 p) {
    const auto t = primary_ray_t(p);
    return t < 0.0f ? S.fog_far : min(t, S.fog_far);
}

// The fog's bilinear read for a full-resolution pixel: the texel grid covers
// the frame at one sample per 2x2 pixels, so a pixel centre sits at
// (px + 0.5) / 2 - 0.5 in texel coordinates. Texels that reached another depth
// count for almost nothing: a sky pixel with a roof's short, thin haze over it
// kept its full brightness, and drew a bright line round every building.
float4 fog_lookup(uint2 px) {
    const auto here = fog_depth(px);
    const auto res = max(to_i32(S.fog_res), 1);
    const auto fw = to_i32(S.fog_w);
    const auto fh = to_i32(S.fog_h);
    const auto uv = (float2(px) + 0.5f) / float(res) - 0.5f;
    const auto b0 = int2(floor(uv));
    const auto f = uv - floor(uv);
    auto sum = float4(0.0f);
    auto total = 0.0f;
    for (auto dy = 0; dy <= 1; dy = dy + 1) {
        for (auto dx = 0; dx <= 1; dx = dx + 1) {
            const auto b = clamp(b0 + int2(dx, dy), int2(0), int2(fw - 1, fh - 1));
            // The pixel fog_march traced for this texel.
            const auto q = min(uint2(b * res), uint2(params.width - 1u, params.height - 1u));
            const auto there = fog_depth(q);
            const auto off = (there - here) / max(min(there, here), 1.0e-3f);
            const auto w = ((dx == 1 ? f.x : 1.0f - f.x) * (dy == 1 ? f.y : 1.0f - f.y) + 1.0e-3f) / (FOG_EDGE + off * off);
            sum = sum + S.fog_tex[b.y * fw + b.x] * w;
            total = total + w;
        }
    }
    return sum / total;
}
