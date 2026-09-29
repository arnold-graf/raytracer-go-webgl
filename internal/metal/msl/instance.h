// instance.h -- ported from internal/webgpu/shaders/modules/instance.wesl.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

// instance.wesl — Instanced geometry (trees, NPCs, …).
// Converts ray origins, directions, hit points, and normals between world
// space and an instance's local template space for TLAS/BLAS traversal.

float3 inst_local_origin(uint i, float3 ro) {
    const auto r = S.inst_records[i];
    const auto v = ro - float3(r.xf0.w, r.xf1.w, r.xf2.w);
    return float3(dot(r.xf0.xyz, v), dot(r.xf1.xyz, v), dot(r.xf2.xyz, v));
}

float3 inst_local_dir(uint i, float3 rd) {
    const auto r = S.inst_records[i];
    return float3(dot(r.xf0.xyz, rd), dot(r.xf1.xyz, rd), dot(r.xf2.xyz, rd));
}

// inst_local_point maps a world hit point into the template's local space.
float3 inst_local_point(uint i, float3 wp) {
    return inst_local_origin(i, wp);
}

// inst_world_normal rotates a template-space normal to world space.
float3 inst_world_normal(uint i, float3 ln) {
    const auto r = S.inst_records[i];
    return normalize(float3(
        r.xf0.x * ln.x + r.xf1.x * ln.y + r.xf2.x * ln.z,
        r.xf0.y * ln.x + r.xf1.y * ln.y + r.xf2.y * ln.z,
        r.xf0.z * ln.x + r.xf1.z * ln.y + r.xf2.z * ln.z
    ));
}
