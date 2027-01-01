// post.h -- the output pass: grain, quantizing, the temporal resolve and writing pixels.
// Member functions of struct Tracer: included inside its body by tracer.metal.

// Tried and rejected: blue noise for the static pattern.
//
// The reasoning was sound and the result was not. Frozen white noise keeps its
// low-frequency energy, which no longer averages across frames and can show as
// blotching, and blue noise is what dither masks use to avoid exactly that. But
// a texture would have cost a binding (31 of 32 are in use), so the generator
// had to be analytic -- Jimenez's interleaved gradient noise -- and an analytic
// function is *periodic*, which is the one thing this filter must not be.
//
// It shows up in the measurement before the eye finds it: autocorrelation along
// a scanline went -0.655 at lag 1, correctly negative for blue noise, but then
// oscillated -- +0.577, -0.356, -0.395, +0.630 at lags 2, 3, 6, 16. That is a
// repeating pattern, not noise with a shaped spectrum. On screen it is a fine
// diagonal crosshatch: the ordered-dither look this mode exists to replace.
//
// The heavy-tail selector makes it worse than it would otherwise be. Thresholding
// a smooth deterministic function picks a periodic *subset* of pixels, so the
// sparse speckle that carries the whole character lands on a lattice.
//
// White noise it is. At this amplitude the speckle is sparse enough that
// clumping never becomes visible, which is what the worry was about.

uint grain_pcg(uint v) {
    const auto state = v * 747796405u + 2891336453u;
    const auto word = ((state >> ((state >> 28u) + 4u)) ^ state) * 277803737u;
    return (word >> 22u) ^ word;
}

float grain_u01(uint seed) {
    // Nudged off zero so the log in the Box-Muller transform stays finite.
    return max(float(grain_pcg(seed)) * (1.0 / 4294967296.0), 1e-7);
}

// Unit-variance triangular noise, from two uniforms. Used only for the chroma
// terms: they carry a small share of the variance and sit under a common-mode
// term that is a true gaussian, so the shape of the sum is set by that one. It
// saves a second Box-Muller -- a log, a sqrt and a sincos -- per pixel.
float grain_tri(uint seed) {
    return (grain_u01(seed) + grain_u01(seed ^ 0x27d4eb2fu) - 1.0) * 2.4494897;
}

// pt_grain returns the grain to add to a pixel's *linear* radiance, before the
// tonemap. That is where Monte Carlo noise actually lives, and it is why a
// firefly here gets compressed by the highlight rolloff exactly as one from the
// path tracer would.
float3 pt_grain(uint2 gid, float3 col) {
    auto frame = 0u;
    if (GRAIN_ANIMATE) {
        frame = to_u32(params.time * 60.0);
    }
    const auto seed = (gid.y * 1973u + gid.x * 9277u) ^ (frame * 26699u);

    const auto u_a = grain_u01(seed);
    const auto u_b = grain_u01(seed ^ 0x9e3779b9u);
    const auto u_h = grain_u01(seed ^ 0xc2b2ae35u);

    const auto bm_r = sqrt(-2.0 * log(u_a));
    const auto bm_a = 6.2831853 * u_b;
    const auto base_n = bm_r * cos(bm_a);
    const auto chroma_a = bm_r * sin(bm_a);

    // One draw decides whether this pixel is in the wide component, so a firefly
    // lands on all three channels at once, as a bright path would.
    auto scale = 1.0;
    if (u_h < GRAIN_HEAVY_FRAC) {
        scale = GRAIN_HEAVY_SCALE;
    }
    // Unit variance across the mixture, so GRAIN_STRENGTH means the same thing
    // whatever the tail settings are.
    const auto norm = rsqrt(mix(1.0, GRAIN_HEAVY_SCALE * GRAIN_HEAVY_SCALE, GRAIN_HEAVY_FRAC));

    const auto cw_rg = sqrt(max(1.0 - GRAIN_CHROMA_RG * GRAIN_CHROMA_RG, 0.0));
    const auto cw_b = sqrt(max(1.0 - GRAIN_CHROMA_B * GRAIN_CHROMA_B, 0.0));
    const auto chroma_b = grain_tri(seed ^ 0x165667b1u);
    const auto chroma_c = grain_tri(seed ^ 0xd3a2646cu);
    const auto unit = float3(
        cw_rg * base_n + GRAIN_CHROMA_RG * chroma_a,
        cw_rg * base_n + GRAIN_CHROMA_RG * chroma_b,
        cw_b * base_n + GRAIN_CHROMA_B * chroma_c
    );

    const auto pix_lum = dot(col, float3(0.2126, 0.7152, 0.0722));
    const auto sigma = GRAIN_STRENGTH * pow(max(pix_lum, 0.0), GRAIN_EXP);
    return unit * (sigma * scale * norm);
}

// quantize_rgb reduces dithered 0..255 RGB to a retro color depth. mode 1 is
// classic 15-bit (5-5-5); mode 2 is crush — 24 levels per channel with heavy dither.
float3 quantize_rgb(float3 rgb, uint mode) {
    if (mode == 3u || mode == COLOR_QUANT_GRAIN) {
        return rgb;
    }
    if (mode == 0u) {
        return rgb;
    }
    if (mode == 1u) {
        const auto q = floor(rgb * 31.0 / 255.0 + 0.5);
        return q * (255.0 / 31.0);
    }
    const auto q = floor(rgb * 23.0 / 255.0 + 0.5);
    return q * (255.0 / 23.0);
}

// taa_post: after MetalFX AA, the dither and quantization write_pixel left
// out, applied to the resolved frame in place.
// MetalFX's linear result at frame pixel p: the texel itself, or under
// RT_TAA_2X the mean of the 2x2 block it covers.
float3 taa_res_at(int2 p) {
    p = clamp(p, int2(0), int2(to_i32(params.width) - 1, to_i32(params.height) - 1));
    if (S.taa_scale < 2u) {
        return max(S.taa_res.read(uint2(p)).xyz, float3(0.0));
    }
    const auto q = uint2(p) * 2u;
    const auto s = S.taa_res.read(q).xyz + S.taa_res.read(q + uint2(1, 0)).xyz +
                   S.taa_res.read(q + uint2(0, 1)).xyz + S.taa_res.read(q + uint2(1, 1)).xyz;
    return max(s * 0.25, float3(0.0));
}

// The G-buffer debug view (key 6): one channel of the primary hit through the
// pixel centre, written over the finished frame after every other pass. It
// traces its own ray, so it shows the scene's geometry, not any pass's
// record of it, and costs nothing while off.
//   1 albedo, as shaded (textures included);
//   2 normal, facing the camera, as 0.5 + 0.5 * n;
//   3 depth, log-scaled from 0.1 (white) to 1000 units (black);
//   4 motion, last frame's position minus this one in pixels, as
//     0.5 + mv / 16 in red and green, its length / 8 in blue.
void gbuf_show(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto ro = params.cam_pos.xyz;
    const auto dir = pixel_ray_dir(float(gid.x), float(gid.y), 0.5, 0.5);
    const auto hit = nearest_hit(ro, dir);
    auto c = float3(0.0f);
    if (hit.idx != 0xffffffffu) {
        const auto hp = ro + dir * hit.t;
        const auto sf = surface_at(hit, ro, dir, hp);
        auto n = float3(sf.n);
        n = select(n, -n, dot(n, dir) > 0.0f);
        if (S.gbuf_view == 1u) {
            c = saturate(float3(sf.alb));
        } else if (S.gbuf_view == 2u) {
            c = 0.5f + 0.5f * n;
        } else if (S.gbuf_view == 3u) {
            c = float3(1.0f - saturate(log(max(hit.t, 0.1f) / 0.1f) / log(1.0e4f)));
        } else {
            const auto prev = fx_reproject(hit_prev_pos(hit, hp));
            auto mv = float2(0.0f);
            if (prev.z > 0.0f) {
                mv = prev.xy - (float2(gid.xy) + 0.5f);
            }
            c = float3(saturate(0.5f + mv / 16.0f), saturate(length(mv) / 8.0f));
        }
    } else if (S.gbuf_view == 4u) {
        // Sky: rotation-only motion of a distant point.
        const auto prev = fx_reproject(ro + dir * 1.0e5f);
        auto mv = float2(0.0f);
        if (prev.z > 0.0f) {
            mv = prev.xy - (float2(gid.xy) + 0.5f);
        }
        c = float3(saturate(0.5f + mv / 16.0f), saturate(length(mv) / 8.0f));
    }
    const auto rgb = uint3(round(c * 255.0f));
    S.pixels[pixel_index(gid.x, gid.y)] = rgb.x | (rgb.y << 8u) | (rgb.z << 16u) | (255u << 24u);
}

// taa_post's dithered colour (0..255), held at last frame's while it stays
// within taa_hyst quantization steps of it (Scene.taa_hold). Per pixel and by
// value alone, so a real change -- a moving object, a lamp -- passes at once.
// A moving pixel (motion >= TAA_HYST_MOTION_PX) passes and refreshes the hold.
float3 taa_hysteresis(uint idx, float3 rgb, float motion_px) {
    if (S.taa_hold == nullptr || S.taa_hyst <= 0.0f || params.color_quant == 3u) {
        return rgb;
    }
    if (motion_px >= TAA_HYST_MOTION_PX) {
        S.taa_hold[idx] = float4(rgb, 1.0f);
        return rgb;
    }
    auto step = 1.0f;
    if (params.color_quant == 1u) {
        step = 255.0f / 31.0f;
    } else if (params.color_quant == 2u) {
        step = 255.0f / 23.0f;
    }
    const auto h = S.taa_hold[idx];
    const auto d = abs(rgb - h.xyz);
    if (h.w > 0.0f && max(d.x, max(d.y, d.z)) < S.taa_hyst * step) {
        return h.xyz;
    }
    S.taa_hold[idx] = float4(rgb, 1.0f);
    return rgb;
}

// taa_res_at between pixels.
float3 taa_res_between(float2 p) {
    const auto f = floor(p);
    const auto w = p - f;
    const auto i = int2(f);
    return mix(mix(taa_res_at(i), taa_res_at(i + int2(1, 0)), w.x),
               mix(taa_res_at(i + int2(0, 1)), taa_res_at(i + int2(1, 1)), w.x), w.y);
}

void taa_post(uint3 gid) {
    if (gid.x >= params.width || gid.y >= params.height) {
        return;
    }
    const auto idx = pixel_index(gid.x, gid.y);
    // MetalFX's linear result: write_pixel's grain and tonemap, here.
    const auto haze = heat_haze(gid.xy);
    const auto hazy = any(haze != float2(0.0));
    const auto lin = hazy ? taa_res_between(float2(gid.xy) + haze) : taa_res_at(int2(gid.xy));
    auto lit = lin;
    if (params.color_quant == COLOR_QUANT_GRAIN) {
        lit = max(lin + pt_grain(gid.xy, lin), float3(0.0));
    }
    auto t = tonemap(lit);
    // Contrast-adaptive sharpening (CAS-style, display space), scaled by this
    // pixel's motion, so a still frame is left as MetalFX resolved it: what
    // MetalFX loses in motion is history-resampling blur, which sets in at any
    // speed (docs/metal-pure.md, MetalFX AA).
    auto motion_px = length(S.taa_mv.read(gid.xy).xy);
    const auto sharp = S.taa_sharp * saturate(motion_px / TAA_SHARP_MOTION_PX);
    if (sharp > 0.0) {
        const auto g = int2(gid.xy) + int2(round(haze));
        const auto tn = tonemap(taa_res_at(g + int2(0, -1)));
        const auto ts = tonemap(taa_res_at(g + int2(0, 1)));
        const auto tw = tonemap(taa_res_at(g + int2(-1, 0)));
        const auto te = tonemap(taa_res_at(g + int2(1, 0)));
        const auto mn = min(t, min(min(tn, ts), min(tw, te)));
        const auto mx = max(t, max(max(tn, ts), max(tw, te)));
        const auto amp = sqrt(saturate(min(mn, 1.0 - mx) / max(mx, float3(1e-4))));
        const auto w = -amp * (sharp / 5.0);
        t = saturate((t + w * (tn + ts + tw + te)) / (1.0 + 4.0 * w));
    }
    auto rgb = clamp(t * 255.0, float3(0.0), float3(255.0));
    if (params.color_quant == 1u) {
        // A full quantization step of ordered dither. write_pixel's +-3 levels
        // is a partial dither that leaned on the render's own noise to cross
        // the 8-level steps; MetalFX has taken that noise out, and the partial
        // dither alone left smooth gradients posterized.
        const auto n = bayer_offset(gid.xy, 1u) / 6.0;
        rgb = clamp(rgb + float3(n * (255.0 / 31.0) * TAA_POST_DITHER), float3(0.0), float3(255.0));
    } else if (params.color_quant != 3u) {
        rgb = clamp(rgb + float3(bayer_offset(gid.xy, params.color_quant)), float3(0.0), float3(255.0));
    }
    if (hazy) {
        motion_px = max(motion_px, TAA_HYST_MOTION_PX);
    }
    if (S.fog_on != 0u && distance(params.cam_pos.xyz, S.fog_prev[0].xyz) >= FOG_WALK) {
        // The haze in front of a pixel changes as the camera walks, though the sky
        // behind it stands still: held, its slow gradients froze into bands.
        motion_px = max(motion_px, TAA_HYST_MOTION_PX);
    }
    rgb = taa_hysteresis(idx, rgb, motion_px);
    rgb = quantize_rgb(rgb, params.color_quant);
    const auto r = to_u32(floor(rgb.x));
    const auto g = to_u32(floor(rgb.y));
    const auto b = to_u32(floor(rgb.z));
    S.pixels[idx] = r | (g << 8u) | (b << 16u) | (255u << 24u);
}

// bayer_offset returns a per-pixel dither nudge in 0..255 space before quantize.
float bayer_offset(uint2 gid, uint quant_mode) {
    auto bayer = array<uint, 16>{
        0u, 8u, 2u, 10u,
        12u, 4u, 14u, 6u,
        3u, 11u, 1u, 9u,
        15u, 7u, 13u, 5u
    };
    if (quant_mode == COLOR_QUANT_GRAIN) {
        // The grain is the dither: it already breaks up the quantization banding
        // the bayer pattern exists to hide.
        return 0.0;
    }
    const auto bayer_idx = (gid.y & 3u) * 4u + (gid.x & 3u);
    const auto n = float(bayer[bayer_idx]) / 16.0 - 0.5;
    if (quant_mode == 2u) {
        return n * (255.0 / 23.0) * 1.5;
    }
    return n * 6.0;
}

// Whether flames are kept apart from the pixel's colour, to go over the haze.
bool fire_shown() {
    return FEAT_CAMPFIRE && S.fog_on != 0u && S.fire != nullptr && params.campfire_count != 0u;
}

float3 fire_at(uint2 p) {
    return fire_shown() ? float3(S.fire[pixel_index(p.x, p.y)].xyz) : float3(0.0);
}

void write_pixel(uint2 gid, float3 col) {
    // Fog last, on the pixel's final radiance: one bilinear read of the
    // quarter-resolution in-scatter. Every writer of the frame goes through
    // here (main, the AA resolve, the soft-shadow pass), so the fog cannot be
    // applied twice or skipped at one of them.
    if (S.fog_on != 0u && S.fog_tex != nullptr) {
        const auto fog = fog_lookup(gid);
        col = col * fog.w + fog.xyz + fire_at(gid);
    }
    if (S.taa_on != 0u) {
        // MetalFX AA in linear light: the colour as traced, before grain,
        // tonemap, dither and quantization, which taa_post applies to the
        // resolved frame. Applied before it, MetalFX averaged the dither
        // away as noise and resolved an already-posterized frame.
        S.taa_in.write(float4(col, 1.0), gid);
        return;
    }
    auto lit = col;
    if (params.color_quant == COLOR_QUANT_GRAIN) {
        lit = max(col + pt_grain(gid, col), float3(0.0, 0.0, 0.0));
    }
    const auto toned = tonemap(lit);
    float3 rgb = {};
    if (params.color_quant == 3u) {
        rgb = clamp(toned * 255.0, float3(0.0), float3(255.0));
    } else {
        const auto bdt = bayer_offset(gid, params.color_quant);
        rgb = clamp(toned * 255.0 + float3(bdt), float3(0.0), float3(255.0));
    }
    rgb = quantize_rgb(rgb, params.color_quant);
    const auto r = to_u32(floor(rgb.x));
    const auto g = to_u32(floor(rgb.y));
    const auto b = to_u32(floor(rgb.z));
    S.pixels[pixel_index(gid.x, gid.y)] = r | (g << 8u) | (b << 16u) | (255u << 24u);
}
