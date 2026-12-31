// motion.h -- where surfaces and lobes were last frame, for reprojection.
// Member functions of struct Tracer: included inside its body by tracer.metal.

// pixel_ray_dir builds a normalized camera ray through fractional pixel coords
// (gx, gy) plus a sub-pixel offset (sx, sy) in 0..1.
// --- object motion --------------------------------------------------------------

// A point fixed to a primitive's geometry: what moves when a body is moved by
// rewriting its geometry rather than its transform.
float3 prim_anchor(Prim p) {
    const auto k = p.info.x;
    if (k == PRIM_CYLINDER || k == PRIM_CONE || k == PRIM_RING) {
        return float3(p.geo_a.x, p.geo_a.w, p.geo_a.y);
    }
    if (k == PRIM_PLANE) {
        return float3(0.0);
    }
    return p.geo_a.xyz;
}

// xf_to_local_point's inverse: R^T l + t.
float3 xf_to_world_point(Prim p, float3 l) {
    return xf_to_world_normal(p, l) + float3(p.xf0.w, p.xf1.w, p.xf2.w);
}

// Where hit point hp, on the surface hit landed on, was last frame: into the
// object's frame with this frame's transform and anchor, out of it with last
// frame's. hp itself for static geometry, terrain, water and the sky, and
// whenever last frame's records are not this scene's (mot_ok).
float3 hit_prev_pos(Hit hit, float3 hp) {
    if (S.mot_ok == 0u || hit.idx == 0xffffffffu || hit.kind != 0u) {
        return hp;
    }
    if (hit.inst_idx != HIT_NO_INSTANCE) {
        // An instance moves as a whole; its template does not.
        const auto l = inst_local_point(hit.inst_idx, hp);
        const auto r = S.prev_inst[hit.inst_idx];
        return float3(
            r.xf0.x * l.x + r.xf1.x * l.y + r.xf2.x * l.z,
            r.xf0.y * l.x + r.xf1.y * l.y + r.xf2.y * l.z,
            r.xf0.z * l.x + r.xf1.z * l.y + r.xf2.z * l.z) + float3(r.xf0.w, r.xf1.w, r.xf2.w);
    }
    const auto p = S.prims[hit.idx];
    const auto q = S.prev_prims[hit.idx];
    if (p.info.x != q.info.x) {
        return hp;
    }
    auto l = hp;
    if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        l = xf_to_local_point(p, hp);
    }
    l = l - prim_anchor(p) + prim_anchor(q);
    if ((q.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        return xf_to_world_point(q, l);
    }
    return l;
}

// The world-space motion trace_main recorded for this pixel.
float3 pixel_motion(uint idx) {
    return S.motion_ws != nullptr ? S.motion_ws[idx].xyz : float3(0.0);
}

// The pixel centre's ray where the primary hit is: lobe_dir0 from the camera,
// both moved through the portals in between (eye_path). ro, the start of the
// primary's last segment, is on the portal then, not at the camera.
float3 lobe_dir() {
    return FEAT_PORTAL && eye_path != 0u ? eye_dir : lobe_dir0;
}

float3 lobe_org(float3 ro) {
    return FEAT_PORTAL && eye_path != 0u ? eye : ro;
}

// The point jitter_dir seeds a primary glossy lobe from. jitter_dir's pattern
// is a function of the world point, finer than a distant pixel, so under
// MetalFX AA's jitter each frame landed on a new phase of it: a rough floor's
// reflection of the ceiling lights redrew itself every frame and flickered.
// The pixel centre's ray, met with the hit's tangent plane, lands on the same
// point every frame and stays fixed to the surface as the camera moves, which
// is what the unjittered image always had.
float3 lobe_seed(float3 ro, float3 hp, float3 n, uint depth) {
    if (depth != 0u || all(lobe_dir0 == float3(0.0))) {
        return hp;
    }
    const auto o = lobe_org(ro);
    const auto d = lobe_dir();
    const auto den = dot(d, n);
    if (abs(den) < 1.0e-4) {
        return hp;
    }
    return o + d * (dot(hp - o, n) / den);
}

// Whether this primary glossy lobe is traced from the pixel centre
// (Scene.taa_stable bit 4): held out for refl_blur, and wide enough that the
// blur hides the sub-pixel variation it gives up. Traced from the jittered
// hit, the mirror ray sampled the reflected scene -- a light grid, finer than
// a pixel -- at a new place every phase, and the blur of a few such samples
// still swung frame to frame.
bool lobe_from_centre(uint depth, float blur) {
    if (depth != 0u || (S.taa_stable & 4u) == 0u || all(lobe_dir0 == float3(0.0)) || !refl_chan_on()) {
        return false;
    }
    // The radius refl_radius_px gives a lobe whose image is as far behind the
    // surface as the surface is from the camera.
    const auto focal_px = 0.5 * float(params.width) / max(params.aspect * params.fov_scale, 1e-6);
    return 0.5 * REFL_SPREAD * blur * focal_px >= TAA_LOBE_CENTRE_MIN_PX;
}

// The same for the transmitted lobe (refr_blur, a glass `transmit_blur`): the
// refracted ray enters where the pixel centre's ray meets the pane.
bool refr_from_centre(uint depth, float blur) {
    if (depth != 0u || (S.taa_stable & 4u) == 0u || all(lobe_dir0 == float3(0.0)) || !refr_chan_on()) {
        return false;
    }
    const auto focal_px = 0.5 * float(params.width) / max(params.aspect * params.fov_scale, 1e-6);
    return 0.5 * REFR_SPREAD * blur * focal_px >= TAA_LOBE_CENTRE_MIN_PX;
}

// A normal-mapped primary hit's shading normal at the pixel centre's point on
// its tangent plane, or zero: not normal-mapped, or MetalFX AA's centre is not
// in use (Scene.taa_stable bit 4). A normal map (parquet, tiles, cobbles;
// terrain zones' bump) bends the normal below a pixel, so the jittered hit's
// changed with the phase wherever a groove crossed the pixel.
float3 centre_normal(Hit hit, float3 ro, float3 hp, float3 n) {
    if ((S.taa_stable & 4u) == 0u || all(lobe_dir0 == float3(0.0))) {
        return float3(0.0);
    }
    if (hit.kind == 0u) {
        if ((S.prims[hit.idx].info.w & PRIM_FLAG_TEXTURE_NORMAL_MAP) == 0u) {
            return float3(0.0);
        }
    } else if (hit.kind != 1u) {
        return float3(0.0);
    }
    return surface_at(hit, lobe_org(ro), lobe_dir(), lobe_seed(ro, hp, n, 0u)).n;
}

// The distance lobe_compatible's plane test takes the lobe's surface to be
// along the pixel centre's ray: the hit's, or for a centre-traced lobe where
// that ray meets the hit's tangent plane.
float lobe_record_depth(float3 ro, float3 rd, float3 hp, float3 n, float t, uint depth, float blur, bool centre) {
    if (centre) {
        return distance(lobe_seed(ro, hp, n, depth), lobe_org(ro));
    }
    return FEAT_PORTAL && eye_path != 0u ? distance(hp, eye) : t;
}

// The origin, incoming direction and normal a primary glossy lobe reflects
// with: the jittered hit's, or the pixel centre's on the hit's tangent plane,
// with its normal there (cn when the caller has it, else centre_normal):
// reflected off the jittered hit's bumped normal, whether a phase landed in a
// plank's groove decided whether the mirror ray found a ceiling light.
void lobe_ray(Hit hit, float3 ro, float3 rd, float3 hp, float3 n, float3 ep, uint depth, float blur, float3 cn,
              thread float3& o, thread float3& d, thread float3& ln) {
    o = ep;
    d = rd;
    ln = n;
    if (blur > 0.0 && lobe_from_centre(depth, blur)) {
        o = ep + (lobe_seed(ro, hp, n, depth) - hp);
        d = lobe_dir();
        if (all(cn == float3(0.0))) {
            cn = centre_normal(hit, ro, hp, n);
        }
        if (any(cn != float3(0.0))) {
            ln = cn;
        }
    }
}
