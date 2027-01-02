// intersect.h -- intersect functions.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// Ray–primitive intersection tests.
// Analytic hit tests for spheres, boxes, cylinders, lenses, etc., including
// CSG box holes and local-space transforms. intersect() / intersect_blocker()
// are the entry points called from BVH leaf nodes.

float sphere_cut_plane_y(float center_y, float radius, float cut_off) {
    if (cut_off <= 0.0) {
        return center_y - radius;
    }
    if (cut_off >= 1.0) {
        return center_y + radius;
    }
    return center_y - radius + cut_off * (2.0 * radius);
}

float hit_sphere(Prim p, float3 ro, float3 rd) {
    const auto center = p.geo_a.xyz;
    const auto radius = p.geo_a.w;
    const auto cut_off = p.geo_b.x;
    const auto b = ro - center;
    const auto bd = dot(b, rd);
    const auto c = dot(b, b) - radius * radius;
    const auto disc = bd * bd - c;
    auto best = T_MISS;
    if (disc >= 0.0) {
        const auto sq = sqrt(disc);
        const auto y_cut = sphere_cut_plane_y(center.y, radius, cut_off);
        for (auto k = 0u; k < 2u; k = k + 1u) {
            auto t = select(-bd - sq, -bd + sq, k == 1u);
            if (t < RAY_EPSILON) {
                continue;
            }
            if (cut_off > 0.0) {
                const auto hy = ro.y + rd.y * t;
                if (hy < y_cut - 1e-6) {
                    continue;
                }
            }
            if (t < best) {
                best = t;
            }
        }
    }
    return best;
}

float hit_plane(Prim p, float3 ro, float3 rd) {
    const auto n = p.geo_a.xyz;
    const auto d = p.geo_a.w;
    const auto denom = dot(rd, n);
    if (abs(denom) < 1e-6) {
        return T_MISS;
    }
    const auto t = -(dot(ro, n) + d) / denom;
    if (t < RAY_EPSILON) {
        return T_MISS;
    }
    return t;
}

float3 slab_interval(float3 bmin, float3 bmax, float3 ro, float3 rd) {
    const auto inv = float3(1.0) / rd;
    const auto ta = (bmin - ro) * inv;
    const auto tb = (bmax - ro) * inv;
    const auto lo = min(ta, tb);
    const auto hi = max(ta, tb);
    const auto tmin = max(max(lo.x, lo.y), lo.z);
    const auto tmax = min(min(hi.x, hi.y), hi.z);
    if (tmax < tmin) {
        return float3(0.0, 0.0, 0.0); // ok = z == 0
    }
    return float3(tmin, tmax, 1.0);
}

float hit_box(Prim p, float3 ro, float3 rd) {
    const auto s = slab_interval(p.geo_a.xyz, p.geo_b.xyz, ro, rd);
    if (s.z == 0.0 || s.y < RAY_EPSILON) {
        return T_MISS;
    }
    const auto count = to_u32(p.geo_b.w);
    if (count == 0u) {
        if (s.x < RAY_EPSILON) {
            return s.y;
        }
        return s.x;
    }
    return box_holed_nearest(p, ro, rd, s.x, s.y, count);
}

// ArchFrame resolves an arched region: the coordinate across it runs from c-hw
// to c+hw; (cx, cy) is the left arc's centre and r both arcs' radius. Mirrors
// scene.archFrame.
struct ArchFrame { float c, hw, spring, cx, cy, r; };

ArchFrame arch_frame(Hole h) {
    ArchFrame f;
    const auto along_x = h.mn.w < 0.0f;
    const auto rise = abs(h.mn.w);
    const auto k = abs(h.mx.w);
    const auto lo = along_x ? h.mn.z : h.mn.x;
    const auto hi = along_x ? h.mx.z : h.mx.x;
    f.c = 0.5f * (lo + hi);
    f.hw = 0.5f * (hi - lo);
    f.spring = h.mx.y - rise;
    f.cx = k * rise - 0.5f * f.hw;
    const auto dy = 0.5f * rise - k * f.hw;
    f.cy = f.spring + dy;
    f.r = length(float2(f.cx + f.hw, dy));
    return f;
}

// arch_span is slab_interval for an arched region, given that interval: the
// part below the springing line joined to the part under both arcs. They touch
// and their union is convex, so one span covers it. A call of its own, so the
// code stays out of hit_box in every leaf loop. Mirrors scene.AABB.span.
NOINLINE float3 arch_span(Hole h, float3 s, float3 ro, float3 rd) {
    const auto f = arch_frame(h);
    const auto along_x = h.mn.w < 0.0f;
    const auto u = (along_x ? ro.z : ro.x) - f.c;
    const auto du = along_x ? rd.z : rd.x;
    auto l = s.xy;
    const auto dh = f.spring - ro.y;
    if (rd.y > 0.0f) {
        l.y = min(l.y, dh / rd.y);
    } else if (rd.y < 0.0f) {
        l.x = max(l.x, dh / rd.y);
    } else if (dh < 0.0f) {
        l.y = -T_MISS;
    }
    auto a = s.xy;
    const auto qa = du * du + rd.y * rd.y;
    const auto oy = ro.y - f.cy;
    for (auto i = 0; i < 2; i++) {
        const auto ox = i == 0 ? u - f.cx : u + f.cx;
        if (qa < 1e-12f) {
            if (ox * ox + oy * oy > f.r * f.r) { a.y = -T_MISS; }
            continue;
        }
        // Distance of the line from the centre, not the raw discriminant:
        // that loses a flat arch's large radius in f32.
        const auto tc = -(ox * du + oy * rd.y) / qa;
        const auto px = ox + tc * du;
        const auto py = oy + tc * rd.y;
        const auto d2 = f.r * f.r - (px * px + py * py);
        if (d2 <= 0.0f) { a.y = -T_MISS; continue; }
        const auto half_t = sqrt(d2 / qa);
        a.x = max(a.x, tc - half_t);
        a.y = min(a.y, tc + half_t);
    }
    const auto lok = l.y > l.x;
    const auto aok = a.y > a.x;
    if (lok && aok) { return float3(min(l.x, a.x), max(l.y, a.y), 1.0f); }
    if (lok) { return float3(l, 1.0f); }
    if (aok) { return float3(a, 1.0f); }
    return float3(0.0f);
}

// One cut of a stone: it keeps what has dot(w, q) <= lim, q in half extents from
// the box's middle. Returns (w, lim). Mirrors scene.Chip.plane.
float4 chip_plane(uint seed, float depth, uint i) {
    const auto h = bounce_hash(seed * 97u + i);
    const auto r = float4(float(h & 255u), float((h >> 8u) & 255u), float((h >> 16u) & 255u), float(h >> 24u)) / 255.0f;
    if (i < 8u) {
        auto w = 0.35f + 0.65f * r.xyz;
        w /= w.x + w.y + w.z;
        w = select(-w, w, bool3((i & 1u) != 0u, (i & 2u) != 0u, (i & 4u) != 0u));
        return float4(w, 1.0f - depth * (0.35f + 0.65f * r.w));
    }
    const auto s = (i & 1u) != 0u ? 1.0f : -1.0f;
    const auto a = depth * (r.x - 0.5f) * 1.2f;
    const auto b = depth * (r.y - 0.5f) * 1.2f;
    const auto lim = 1.0f - depth * 0.5f * r.z;
    const auto axis = (i - 8u) / 2u;
    return axis == 0u ? float4(s, a, b, lim) : axis == 1u ? float4(b, s, a, lim) : float4(a, b, s, lim);
}

uint chip_seed(Hole h) { return to_u32(OUTLINE_CHIP - h.mx.w + 0.5f); }

// slab_interval for a stone. Mirrors scene.AABB.chipSpan.
NOINLINE float3 chip_span(Hole h, float3 s, float3 ro, float3 rd) {
    const auto inv = 2.0f / (h.mx.xyz - h.mn.xyz);
    const auto o = (ro - 0.5f * (h.mn.xyz + h.mx.xyz)) * inv;
    const auto d = rd * inv;
    const auto seed = chip_seed(h);
    for (auto i = 0u; i < 14u; i++) {
        const auto p = chip_plane(seed, h.mn.w, i);
        const auto num = p.w - dot(p.xyz, o);
        const auto den = dot(p.xyz, d);
        if (den > 0.0f) {
            s.y = min(s.y, num / den);
        } else if (den < 0.0f) {
            s.x = max(s.x, num / den);
        } else if (num < 0.0f) {
            return float3(0.0f);
        }
    }
    return s.y > s.x ? float3(s.xy, 1.0f) : float3(0.0f);
}

float broken_height(uint base, uint cell) {
    const auto rec = S.holes[base + 1u + cell / 8u];
    const auto k = cell & 7u;
    return k < 4u ? rec.mn[k] : rec.mx[k - 4u];
}

// broken_walk goes along the ray from t to where it is in the wall (solid) or
// out of it, at the earliest t itself, and returns tmax if it never is. The wall
// is a grid of columns, each with a height of its own.
NOINLINE float broken_walk(Hole h, uint base, float3 ro, float3 rd, float t, float tmax, bool solid) {
    const auto g = S.holes[base].mx;
    const auto along_z = g.z > 0.5f;
    const auto n = int2(int(g.x), int(g.y));
    const auto lo = along_z ? h.mn.zx : h.mn.xz;
    const auto cell = ((along_z ? h.mx.zx : h.mx.xz) - lo) / float2(n);
    const auto o = ((along_z ? ro.zx : ro.xz) - lo) / cell;
    const auto d = (along_z ? rd.zx : rd.xz) / cell;
    auto c = clamp(int2(floor(o + d * (t + 1e-4f))), int2(0), n - 1);
    const auto step = int2(d.x > 0.0f ? 1 : -1, d.y > 0.0f ? 1 : -1);
    for (auto i = 0; i < n.x + n.y + 2; i++) {
        const auto edge = select((float2(c + max(step, int2(0))) - o) / d, float2(T_MISS), abs(d) < 1e-7f);
        const auto next = min(min(edge.x, edge.y), tmax);
        const auto top = broken_height(base, uint(c.y * n.x + c.x));
        const auto y = ro.y + rd.y * t;
        if ((y < top) == solid) { return t; }
        if (solid ? rd.y < 0.0f : rd.y > 0.0f) {
            const auto tc = (top - ro.y) / rd.y;
            if (tc <= next) { return max(tc, t); }
        }
        t = max(t, next);
        if (t >= tmax) { break; }
        if (edge.x < edge.y) { c.x += step.x; } else { c.y += step.y; }
        if (c.x < 0 || c.y < 0 || c.x >= n.x || c.y >= n.y) { break; }
    }
    return tmax;
}

// The face of the torn top nearest to p: (normal, distance).
NOINLINE float4 broken_face(Hole h, uint base, float3 p) {
    auto best = float4(0.0f, 0.0f, 0.0f, T_MISS);
    const auto sides = float4(face_axis(h.mn.xyz, float3(h.mx.x, T_MISS, h.mx.z), p));
    best = sides;
    const auto g = S.holes[base].mx;
    const auto along_z = g.z > 0.5f;
    const auto n = int2(int(g.x), int(g.y));
    const auto lo = along_z ? h.mn.zx : h.mn.xz;
    const auto cell = ((along_z ? h.mx.zx : h.mx.xz) - lo) / float2(n);
    const auto q = ((along_z ? p.zx : p.xz) - lo) / cell;
    const auto c = clamp(int2(floor(q)), int2(0), n - 1);
    const auto dt = abs(p.y - broken_height(base, uint(c.y * n.x + c.x)));
    if (dt < best.w) { best = float4(0.0f, 1.0f, 0.0f, dt); }
    for (auto a = 0; a < 2; a++) { // the steps to the next columns
        const auto r = int(round(q[a]));
        if (r <= 0 || r >= n[a]) { continue; }
        auto l = c; l[a] = r - 1;
        auto m = c; m[a] = r;
        const auto hl = broken_height(base, uint(l.y * n.x + l.x));
        const auto hm = broken_height(base, uint(m.y * n.x + m.x));
        const auto dist = abs(q[a] - float(r)) * cell[a];
        if (dist < best.w && p.y > min(hl, hm) - 1e-4f && p.y < max(hl, hm) + 1e-4f) {
            const auto s = hl > hm ? 1.0f : -1.0f;
            best = float4((a == 0) != along_z ? float3(s, 0.0f, 0.0f) : float3(0.0f, 0.0f, s), dist);
        }
    }
    return best;
}

// hole_span returns the ray's parametric span inside hole `i`, as
// slab_interval does: (enter, exit, hit). z == 0 or exit <= enter means the ray
// misses the hole.
float3 hole_span(uint i, float3 ro, float3 rd) {
    const auto hole = S.holes[i];
    const auto s = slab_interval(hole.mn.xyz, hole.mx.xyz, ro, rd);
    if (FEAT_ARCH && hole.mx.w != 0.0f && s.z != 0.0f) {
        return arch_span(hole, s, ro, rd);
    }
    return s;
}

// box_holed_nearest performs the CSG difference of the box span [tmin,tmax]
// minus each hole's span, returning the nearest surface >= RAY_EPSILON.
//
// This walks forward with scalars instead of materializing the solid segment
// list. The obvious port of scene.Box.Intersect keeps four dynamically indexed
// array<f32, 8> locals (the segment list plus a scratch copy), and on Metal a
// dynamically indexed local array is backed by thread scratch memory and pins
// the kernel's per-thread allocation. That cost is charged to *every* box test
// in the tracer because this is inlined into hit_box, which runs in every BVH
// leaf — even though the office scene subtracts only three holes in total.
// Removing the arrays measured 11.7 ms -> 10.1 ms on the office-sunset suite,
// a ~14% frame-time win for geometry that is almost never present.
//
// The walk: start at the box entry, then repeatedly step over any hole span
// containing the current t. Each step lands on that hole's far wall, which is
// itself solid material, so `count` passes always converge.
float box_holed_nearest(Prim p, float3 ro, float3 rd, float tmin, float tmax, uint count) {
    auto start = to_u32(p.geo_a.w);
    auto torn = false;
    const auto own = start;
    const auto base = start + count; // a broken top's material and heights
    if (FEAT_BROKEN && S.holes[start].mx.w <= OUTLINE_CHIP) {
        if (S.holes[start].mx.w <= OUTLINE_BROKEN) {
            torn = true;
        } else {
            const auto cs = chip_span(S.holes[start], float3(tmin, tmax, 1.0f), ro, rd);
            if (cs.z == 0.0f || cs.y < RAY_EPSILON) {
                return T_MISS;
            }
            tmin = cs.x;
            tmax = cs.y;
        }
        start = start + 1u;
        count = count - 1u;
    } else if (FEAT_ARCH && S.holes[start].mx.w < 0.0f) { // the box's own arched top
        const auto os = hole_span(start, ro, rd);
        if (os.z == 0.0f || os.y < RAY_EPSILON) {
            return T_MISS;
        }
        tmin = os.x;
        tmax = os.y;
        start = start + 1u;
        count = count - 1u;
    }
    auto t = max(tmin, RAY_EPSILON);
    auto stepped = false;

    const auto passes = FEAT_BROKEN && torn ? 2u * count + 2u : count;
    for (auto step_i = 0u; step_i < passes; step_i = step_i + 1u) {
        auto moved = false;
        if (FEAT_BROKEN && torn) { // the air over the break, like one more hole
            const auto tb = broken_walk(S.holes[own], base, ro, rd, t, tmax, true);
            if (tb > t) {
                t = tb;
                stepped = true;
                if (t >= tmax) { break; }
            }
        }
        for (auto hi = 0u; hi < count; hi = hi + 1u) {
            const auto hs = hole_span(start + hi, ro, rd);
            if (hs.z == 0.0 || hs.y <= hs.x) {
                continue;
            }
            if (t >= hs.x && t < hs.y) {
                t = hs.y;
                moved = true;
                stepped = true;
            }
        }
        if (!moved) {
            break;
        }
    }
    if (t >= tmax) {
        return T_MISS;
    }

    // Stepping over a hole lands on its far wall, and a box entry at or after
    // the epsilon is itself a surface: either way t is what the ray hits.
    if (stepped || tmin >= RAY_EPSILON) {
        return t;
    }

    // The ray origin is inside solid material, so the first surface ahead is
    // wherever this solid run ends: the nearest hole entry, else the far wall.
    auto exit_t = tmax;
    if (FEAT_BROKEN && torn) {
        exit_t = broken_walk(S.holes[own], base, ro, rd, t, tmax, false);
    }
    for (auto hi = 0u; hi < count; hi = hi + 1u) {
        const auto hs = hole_span(start + hi, ro, rd);
        if (hs.z == 0.0 || hs.y <= hs.x) {
            continue;
        }
        if (hs.x > t && hs.x < exit_t) {
            exit_t = hs.x;
        }
    }
    return exit_t;
}

float cyl_cap(float3 ro, float3 rd, float cx, float cz, float radius, float y) {
    const auto t = (y - ro.y) / rd.y;
    if (t <= RAY_EPSILON) {
        return T_MISS;
    }
    const auto hx = ro.x + rd.x * t;
    const auto hz = ro.z + rd.z * t;
    const auto dd = (hx - cx) * (hx - cx) + (hz - cz) * (hz - cz);
    if (dd <= radius * radius) {
        return t;
    }
    return T_MISS;
}

// A cylinder whose cap lanes both hold 2 (cylinderRound, scenepack) is a
// rounded cone: a ball of r0 on ymin, a ball of r1 under ymax and the cone that
// touches both.
bool is_round_cone(Prim p) {
    return p.geo_b.z > 1.5;
}

// scene/roundcone.go in f32: the ray is rebased to its closest point to the
// middle, or a limb a few centimetres thick seen from far off drowns in the
// square of the distance.
float hit_round_cone(Prim p, float3 ro, float3 rd) {
    const auto r0 = p.geo_a.z;
    const auto r1 = p.geo_b.y;
    const auto l = p.geo_b.x - r1 - (p.geo_a.w + r0);
    const auto s = (r0 - r1) / l;
    if (l <= 0.0 || abs(s) >= 1.0) {
        return T_MISS;
    }
    auto o = ro - float3(p.geo_a.x, p.geo_a.w + r0, p.geo_a.y);
    const auto dd = dot(rd, rd);
    const auto ts = dot(float3(0.0, 0.5 * l, 0.0) - o, rd) / dd;
    o += rd * ts;
    const auto tmin = RAY_EPSILON - ts;
    const auto slack = 1e-3 * max(r0, r1);
    const auto lo = r0 * s;
    const auto hi = l + r1 * s;
    auto best = T_MISS;
    // The cone between the balls, then each ball beyond its tangent circle.
    // The parts meet tangentially, so the slack only lets in points that are on
    // the surface anyway, and no ray slips between.
    const auto ic = 1.0 / sqrt(1.0 - s * s);
    const auto A = (r0 - s * o.y) * ic;
    const auto B = -s * ic * rd.y;
    for (auto part = 0; part < 3; part++) {
        auto a = dd;
        auto b = 0.0f;
        auto c = 0.0f;
        if (part == 0) {
            a = rd.x * rd.x + rd.z * rd.z - B * B;
            b = o.x * rd.x + o.z * rd.z - A * B;
            c = o.x * o.x + o.z * o.z - A * A;
        } else {
            const auto e = part == 1 ? o : o - float3(0.0, l, 0.0);
            const auto r = part == 1 ? r0 : r1;
            b = dot(e, rd);
            c = dot(e, e) - r * r;
        }
        const auto q = b * b - a * c;
        if (q < 0.0 || abs(a) < 1e-12) {
            continue;
        }
        const auto sq = sqrt(q);
        for (auto k = 0; k < 2; k++) {
            const auto t = (k == 0 ? -b - sq : -b + sq) / a;
            const auto y = o.y + rd.y * t;
            const auto on = part == 0 ? y >= lo - slack && y <= hi + slack
                          : part == 1 ? y <= lo + slack : y >= hi - slack;
            if (on && t >= tmin && t < best) {
                best = t;
            }
        }
    }
    return best < T_MISS ? best + ts : T_MISS;
}

float hit_cylinder(Prim p, float3 ro, float3 rd) {
    if (is_round_cone(p)) {
        return hit_round_cone(p, ro, rd);
    }
    const auto cx = p.geo_a.x;
    const auto cz = p.geo_a.y;
    const auto r0 = p.geo_a.z;
    const auto ymin = p.geo_a.w;
    const auto ymax = p.geo_b.x;
    auto r1 = p.geo_b.y;
    if (r1 == 0.0) {
        r1 = r0;
    }
    const auto h = ymax - ymin;
    if (h <= 0.0) {
        return T_MISS;
    }
    const auto alpha = (r1 - r0) / h;
    const auto px = ro.x - cx;
    const auto pz = ro.z - cz;
    const auto A = r0 + alpha * (ro.y - ymin);
    const auto B = alpha * rd.y;
    const auto a = rd.x * rd.x + rd.z * rd.z - B * B;
    const auto b = 2.0 * (px * rd.x + pz * rd.z - A * B);
    const auto cc = px * px + pz * pz - A * A;
    auto best = T_MISS;
    if (abs(a) > 1e-12) {
        const auto disc = b * b - 4.0 * a * cc;
        if (disc >= 0.0) {
            const auto sq = sqrt(disc);
            auto t = (-b - sq) / (2.0 * a);
            if (t >= RAY_EPSILON) {
                const auto hy = ro.y + rd.y * t;
                if (hy >= ymin && hy <= ymax && t < best) {
                    best = t;
                }
            }
            t = (-b + sq) / (2.0 * a);
            if (t >= RAY_EPSILON) {
                const auto hy = ro.y + rd.y * t;
                if (hy >= ymin && hy <= ymax && t < best) {
                    best = t;
                }
            }
        }
    }
    if (abs(rd.y) > 1e-6) {
        if (p.geo_b.z < 0.5) {
            const auto tb = cyl_cap(ro, rd, cx, cz, r0, ymin);
            if (tb < best) { best = tb; }
        }
        if (p.geo_b.w < 0.5) {
            const auto tt = cyl_cap(ro, rd, cx, cz, r1, ymax);
            if (tt < best) { best = tt; }
        }
    }
    return best;
}

float hit_cone(Prim p, float3 ro, float3 rd) {
    const auto cx = p.geo_a.x;
    const auto cz = p.geo_a.y;
    const auto rbase = p.geo_a.z;
    const auto ybase = p.geo_a.w;
    const auto ytip = p.geo_b.x;
    const auto h = ytip - ybase;
    if (h <= 0.0) {
        return T_MISS;
    }
    const auto k = rbase / h;
    const auto ey = ro.y - ytip;
    const auto dx = rd.x;
    const auto dy = rd.y;
    const auto dz = rd.z;
    const auto ox = ro.x - cx;
    const auto oz = ro.z - cz;
    const auto a = dx * dx + dz * dz - dy * dy * k * k;
    const auto b = ox * dx + oz * dz - ey * dy * k * k;
    const auto cc = ox * ox + oz * oz - ey * ey * k * k;

    auto best = T_MISS;
    const auto disc = b * b - a * cc;
    if (disc >= 0.0 && abs(a) > 1e-12) {
        const auto sq = sqrt(disc);
        const auto t0 = (-b - sq) / a;
        const auto hy0 = ro.y + dy * t0;
        if (t0 >= RAY_EPSILON && hy0 >= ybase && hy0 <= ytip) {
            best = t0;
        }
        const auto t1 = (-b + sq) / a;
        const auto hy1 = ro.y + dy * t1;
        if (t1 >= RAY_EPSILON && hy1 >= ybase && hy1 <= ytip && t1 < best) {
            best = t1;
        }
    }

    // Base disk cap — only when geo_b.y marks capped cones.
    if (p.geo_b.y > 0.5 && abs(dy) > 1e-6) {
        const auto tc = (ybase - ro.y) / dy;
        if (tc >= RAY_EPSILON && tc < best) {
            const auto hx = ro.x + dx * tc;
            const auto hz = ro.z + dz * tc;
            const auto dd = (hx - cx) * (hx - cx) + (hz - cz) * (hz - cz);
            if (dd <= rbase * rbase) {
                best = tc;
            }
        }
    }
    return best;
}

float torus_poly(float a4, float a3, float a2, float a1, float a0, float t) {
    return ((a4 * t + a3) * t + a2) * t * t + a1 * t + a0;
}

float hit_torus(Prim p, float3 ro, float3 rd) {
    const auto center = p.geo_a.xyz;
    const auto bigR = p.geo_a.w;
    const auto smR = p.geo_b.x;
    const auto e0 = ro - center;
    const auto dd = dot(rd, rd);
    const auto ed0 = dot(e0, rd);
    const auto ee0 = dot(e0, e0);
    const auto rad = bigR + smR;
    const auto disc = ed0 * ed0 - dd * (ee0 - rad * rad);
    if (disc < 0.0) {
        return T_MISS;
    }
    // March only the chord through the bounding sphere, with the origin rebased
    // to the chord entry: a fixed window from the ray origin missed every torus
    // more than a few units away, and a far origin makes the quartic
    // ill-conditioned in f32.
    const auto sq = sqrt(disc);
    const auto t1 = (-ed0 + sq) / dd;
    if (t1 < RAY_EPSILON) {
        return T_MISS;
    }
    const auto ts = max((-ed0 - sq) / dd, 0.0);
    const auto e = e0 + rd * ts;
    const auto ed = dot(e, rd);
    const auto ee = dot(e, e);
    const auto R2 = bigR * bigR;
    const auto r2 = smR * smR;
    const auto a4 = dd * dd;
    const auto a3 = 4.0 * dd * ed;
    const auto a2 = 2.0 * dd * (ee - r2 - R2) + 4.0 * ed * ed + 4.0 * R2 * rd.y * rd.y;
    const auto a1 = 4.0 * ed * (ee - r2 - R2) + 8.0 * R2 * e.y * rd.y;
    const auto a0 = (ee - r2 - R2) * (ee - r2 - R2) - 4.0 * R2 * (r2 - e.y * e.y);
    const auto stepw = (t1 - ts) / 64.0;
    // A partial ring's flat ends (scene.Torus.arcEnd), then only the roots
    // inside its arc.
    const auto cos_half = p.geo_b.w;
    const auto mid = p.geo_b.yz;
    auto best = T_MISS;
    if (cos_half > -1.0) {
        for (auto i = 0; i < 2; i++) {
            const auto s = sqrt(max(1.0 - cos_half * cos_half, 0.0)) * (i == 0 ? 1.0 : -1.0);
            const auto al = float2(mid.x * cos_half - mid.y * s, mid.y * cos_half + mid.x * s);
            const auto out = float2(-al.y, al.x);
            const auto dn = dot(rd.xz, out);
            if (abs(dn) < 1e-9) { continue; }
            const auto t = -dot(e0.xz, out) / dn;
            const auto h = e0 + rd * t - float3(al.x, 0.0, al.y) * bigR;
            if (t > RAY_EPSILON && t < best && dot(h, h) <= r2) { best = t; }
        }
    }
    auto prev = torus_poly(a4, a3, a2, a1, a0, 0.0);
    for (auto i = 1u; i <= 64u; i = i + 1u) {
        const auto t = float(i) * stepw;
        const auto v = torus_poly(a4, a3, a2, a1, a0, t);
        if (prev * v < 0.0) {
            auto lo = t - stepw;
            auto hi = t;
            for (auto j = 0u; j < 16u; j = j + 1u) {
                const auto m = (lo + hi) * 0.5;
                if (torus_poly(a4, a3, a2, a1, a0, m) * prev < 0.0) {
                    hi = m;
                } else {
                    lo = m;
                }
            }
            const auto tr2 = ts + (lo + hi) * 0.5;
            if (tr2 > RAY_EPSILON) {
                const auto h = e0.xz + rd.xz * tr2;
                if (cos_half <= -1.0 || dot(h, mid) >= cos_half * length(h)) {
                    return min(tr2, best);
                }
            }
        }
        prev = v;
    }
    return best;
}

// A solid ring centred on the origin: the wall from radius - w to radius + w,
// h up and down. arc keeps a part of it with flat ends: the direction of its
// middle in xz, as long as 2 + the cosine of half its sweep; 0 keeps it all.
float hit_washer(float3 ro, float3 rd, float radius, float w, float h, float2 arc) {
    const auto arc_l = length(arc);
    const auto part = arc_l > 0.0;
    const auto mid = part ? arc / arc_l : float2(1.0, 0.0);
    const auto cos_half = arc_l - 2.0;
    // The slab first: most rays under a dome never cross a cornice's height.
    const auto iy = 1.0 / (abs(rd.y) > 1e-9 ? rd.y : 1e-9);
    const auto ta = (-h - ro.y) * iy;
    const auto tb = (h - ro.y) * iy;
    const auto t0 = min(ta, tb);
    const auto t1 = max(ta, tb);
    if (t1 < RAY_EPSILON) { return T_MISS; }
    const auto a = dot(rd.xz, rd.xz);
    const auto b = dot(ro.xz, rd.xz);
    const auto rr = dot(ro.xz, ro.xz);
    const auto ro2 = (radius + w) * (radius + w);
    const auto ri2 = (radius - w) * (radius - w);
    auto best = T_MISS;
    // Top and bottom.
    for (auto k = 0u; k < 2u; k = k + 1u) {
        const auto t = k == 0u ? t0 : t1;
        const auto d2 = rr + t * (2.0 * b + t * a);
        if (t >= RAY_EPSILON && t < best && d2 <= ro2 && d2 >= ri2 &&
            (!part || dot(ro.xz + rd.xz * t, mid) >= cos_half * sqrt(d2))) { best = t; }
    }
    // Outer and inner wall, between them.
    if (a > 1e-12) {
        for (auto k = 0u; k < 2u; k = k + 1u) {
            const auto disc = b * b - a * (rr - (k == 0u ? ro2 : ri2));
            if (disc < 0.0) { break; }
            const auto sq = sqrt(disc);
            const auto n = (-b - sq) / a;
            const auto f = (-b + sq) / a;
            const auto lim = cos_half * (k == 0u ? radius + w : radius - w);
            if (n >= RAY_EPSILON && n >= t0 && n <= t1 && (!part || dot(ro.xz + rd.xz * n, mid) >= lim)) { best = min(best, n); }
            if (f >= RAY_EPSILON && f >= t0 && f <= t1 && (!part || dot(ro.xz + rd.xz * f, mid) >= lim)) { best = min(best, f); }
        }
    }
    if (part) {
        const auto s = sqrt(max(1.0 - cos_half * cos_half, 0.0));
        for (auto k = 0u; k < 2u; k = k + 1u) {
            const auto sk = k == 0u ? s : -s;
            const auto al = float2(mid.x * cos_half - mid.y * sk, mid.y * cos_half + mid.x * sk);
            const auto n = float2(-al.y, al.x);
            const auto v = dot(rd.xz, n);
            if (abs(v) < 1e-12) { continue; }
            const auto t = -dot(ro.xz, n) / v;
            const auto u = dot(ro.xz + rd.xz * t, al);
            if (t >= RAY_EPSILON && t < best && t >= t0 && t <= t1 && u >= radius - w && u <= radius + w) { best = t; }
        }
    }
    return best;
}

float hit_ring(Prim p, float3 ro, float3 rd) {
    const auto cx = p.geo_a.x;
    const auto cz = p.geo_a.y;
    const auto radius = p.geo_a.z;
    const auto cy = p.geo_a.w;
    auto height = p.geo_b.x;
    if (height <= 0.0) {
        height = 0.03;
    }
    const auto band_half = height * 0.5;
    const auto ymin = cy - band_half;
    const auto ymax = cy + band_half;
    if (p.geo_b.y > 0.0) { return hit_washer(ro - float3(cx, cy, cz), rd, radius, p.geo_b.y * 0.5, band_half, p.geo_b.zw); }
    auto shell = RING_SHELL;
    const auto min_shell = radius * 0.02;
    if (shell < min_shell) {
        shell = min_shell;
    }

    auto best = T_MISS;
    const auto ox = ro.x - cx;
    const auto oz = ro.z - cz;
    const auto a = rd.x * rd.x + rd.z * rd.z;
    if (a > 1e-12) {
        const auto b = 2.0 * (ox * rd.x + oz * rd.z);
        const auto cc = ox * ox + oz * oz - radius * radius;
        const auto disc = b * b - 4.0 * a * cc;
        if (disc >= 0.0) {
            const auto sq = sqrt(disc);
            for (auto k = 0u; k < 2u; k = k + 1u) {
                const auto t = (select(-sq, sq, k == 1u) - b) / (2.0 * a);
                if (t < RAY_EPSILON || t >= best) {
                    continue;
                }
                const auto y = ro.y + rd.y * t;
                if (y < ymin - 1e-6 || y > ymax + 1e-6) {
                    continue;
                }
                const auto px = ro.x + rd.x * t;
                const auto pz = ro.z + rd.z * t;
                const auto d = sqrt((px - cx) * (px - cx) + (pz - cz) * (pz - cz));
                if (abs(d - radius) <= shell) {
                    best = t;
                }
            }
        }
    }

    if (abs(rd.y) > 1e-6) {
        for (auto k = 0u; k < 2u; k = k + 1u) {
            const auto yp = select(ymin, ymax, k == 1u);
            const auto t = (yp - ro.y) / rd.y;
            if (t < RAY_EPSILON || t >= best) {
                continue;
            }
            const auto px = ro.x + rd.x * t;
            const auto pz = ro.z + rd.z * t;
            const auto d = sqrt((px - cx) * (px - cx) + (pz - cz) * (pz - cz));
            if (abs(d - radius) <= shell) {
                best = t;
            }
        }
    }
    return best;
}

float lens_sphere_cap(float3 ro, float3 rd, float cy, float radius, bool neg_facing) {
    const auto oc = float3(ro.x, ro.y - cy, ro.z);
    const auto b = dot(oc, rd);
    const auto c = dot(oc, oc) - radius * radius;
    const auto disc = b * b - c;
    if (disc < 0.0) {
        return T_MISS;
    }
    const auto sq = sqrt(disc);
    auto best = T_MISS;
    for (auto k = 0u; k < 2u; k = k + 1u) {
        const auto t = (select(-sq, sq, k == 1u) - b);
        if (t < RAY_EPSILON || t >= best) {
            continue;
        }
        const auto py = ro.y + rd.y * t;
        if (neg_facing) {
            if (py > cy + 1e-6) {
                continue;
            }
        } else if (py < cy - 1e-6) {
            continue;
        }
        best = t;
    }
    return best;
}

float hit_lens(Prim p, float3 ro, float3 rd) {
    const auto cx = p.geo_a.x;
    const auto cy = p.geo_a.y;
    const auto cz = p.geo_a.z;
    const auto aperture = p.geo_a.w;
    const auto r_front = p.geo_b.x;
    const auto r_back = p.geo_b.y;
    auto thickness = p.geo_b.z;
    if (thickness <= 0.0) {
        thickness = 0.004;
    }
    if (aperture <= 0.0 || r_front <= 0.0 || r_back <= 0.0) {
        return T_MISS;
    }
    const auto half_t = thickness * 0.5;
    const auto y_front = cy - half_t + r_front;
    const auto y_back = cy + half_t - r_back;
    auto best = T_MISS;
    const auto t_front = lens_sphere_cap(ro, rd, y_front, r_front, true);
    const auto t_back = lens_sphere_cap(ro, rd, y_back, r_back, false);
    for (auto k = 0u; k < 2u; k = k + 1u) {
        const auto t = select(t_front, t_back, k == 1u);
        if (t >= best) {
            continue;
        }
        const auto px = ro.x + rd.x * t;
        const auto py = ro.y + rd.y * t;
        const auto pz = ro.z + rd.z * t;
        const auto dx = px - cx;
        const auto dz = pz - cz;
        if (dx * dx + dz * dz > aperture * aperture + 1e-9) {
            continue;
        }
        (void)(py);
        best = t;
    }
    return best;
}

// xf_to_local_point maps a world point into a transformed primitive's local
// space: inv * (w - t). The world->local rotation rows live in xf0..xf2.xyz and
// the translation in their .w lanes. Mirrors scene.Transform.LocalRay.
float3 xf_to_local_point(Prim p, float3 w) {
    const auto d = w - float3(p.xf0.w, p.xf1.w, p.xf2.w);
    return float3(dot(p.xf0.xyz, d), dot(p.xf1.xyz, d), dot(p.xf2.xyz, d));
}

// xf_to_local_dir rotates a world direction into local space (no translation).
// Rotation is orthonormal so length is preserved and the hit parameter t is
// identical in both spaces.
float3 xf_to_local_dir(Prim p, float3 w) {
    return float3(dot(p.xf0.xyz, w), dot(p.xf1.xyz, w), dot(p.xf2.xyz, w));
}

// xf_to_world_normal rotates a local normal back to world space using the
// local->world rotation (= inv transpose, whose columns are the inv rows).
float3 xf_to_world_normal(Prim p, float3 ln) {
    return float3(
        p.xf0.x * ln.x + p.xf1.x * ln.y + p.xf2.x * ln.z,
        p.xf0.y * ln.x + p.xf1.y * ln.y + p.xf2.y * ln.z,
        p.xf0.z * ln.x + p.xf1.z * ln.y + p.xf2.z * ln.z
    );
}

// thin_glass_exit_t returns the distance from ro along rd to the far side of a
// thin glass slab, given t_enter on the near side. Boxes use the AABB span;
// other primitives fall back to a small offset past the entry hit.
float thin_glass_exit_t(Prim p, float3 ro, float3 rd, float t_enter) {
    auto lro = ro;
    auto lrd = rd;
    if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        lro = xf_to_local_point(p, ro);
        lrd = xf_to_local_dir(p, rd);
    }
    if (p.info.x == PRIM_BOX) {
        const auto s = slab_interval(p.geo_a.xyz, p.geo_b.xyz, lro, lrd);
        if (s.z != 0.0) {
            if (s.y > t_enter + RAY_EPSILON) {
                return s.y;
            }
            if (s.x > t_enter + RAY_EPSILON) {
                return s.x;
            }
        }
    }
    return t_enter + 0.002;
}

float hit_prim(Prim p, float3 ro, float3 rd) {
    auto lro = ro;
    auto lrd = rd;
    if ((p.info.w & PRIM_FLAG_TRANSFORMED) != 0u) {
        lro = xf_to_local_point(p, ro);
        lrd = xf_to_local_dir(p, rd);
    }
    const auto kind = p.info.x;
    if (FEAT_PRIM_SPHERE && kind == PRIM_SPHERE) {
        return hit_sphere(p, lro, lrd);
    }
    if (FEAT_PRIM_PLANE && kind == PRIM_PLANE) {
        return hit_plane(p, lro, lrd);
    }
    if (FEAT_PRIM_BOX && kind == PRIM_BOX) {
        return hit_box(p, lro, lrd);
    }
    if (FEAT_PRIM_CYLINDER && kind == PRIM_CYLINDER) {
        return hit_cylinder(p, lro, lrd);
    }
    if (FEAT_PRIM_CONE && kind == PRIM_CONE) {
        return hit_cone(p, lro, lrd);
    }
    if (FEAT_PRIM_RING && kind == PRIM_RING) {
        return hit_ring(p, lro, lrd);
    }
    if (FEAT_PRIM_LENS && kind == PRIM_LENS) {
        return hit_lens(p, lro, lrd);
    }
    if (!FEAT_PRIM_TORUS) {
        return T_MISS;
    }
    return hit_torus(p, lro, lrd);
}

float intersect(uint idx, float3 ro, float3 rd) {
    return hit_prim(S.prims[idx], ro, rd);
}

float intersect_blocker(uint idx, float3 ro, float3 rd) {
    return hit_prim(S.blockers[idx], ro, rd);
}

