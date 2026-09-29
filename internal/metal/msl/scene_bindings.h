// scene_bindings.h -- the scene argument buffer's data fields, one per WGSL
// binding, in binding order, so the host writes buffer b's GPU address at
// offset 8*b. Generated from the @binding declarations in types.wesl; each
// field keeps the comment its binding had.

    constant Params* params;            // binding 0
    device uint* pixels;                // binding 1
    device const Prim* prims;           // binding 2
    device const Light* lights;         // binding 3
    device const Prim* blockers;        // binding 4
    device const BVHNode* bvh_nodes;    // binding 5
    device const Terrain* terrains;     // binding 6
    // Terrain bake: per terrain a heights region (1 f32 per cell, Grid[2]) then a
    // normals region (3 f32 per cell, Grid[3]) — flat so height taps read 4 bytes.
    device const float* terrain_samples; // binding 7
    device const Water* waters;         // binding 8
    device const uint* perm;            // binding 9
    device float* ao_volume;            // binding 10
    device const CampfireParams* campfires; // binding 11
    device const Hole* holes;           // binding 12
    device const uint* capture_pixels;  // binding 13
    device const TemplateRecord* inst_templates; // binding 14
    device const InstanceRecord* inst_records; // binding 15
    device atomic_uint* profile_counters; // binding 16
    // idx_tables concatenates every u32 index list the tracer walks, because Metal
    // allows a stage only 32 buffer bindings and this megakernel had used them all.
    // The regions sit at fixed bases (see params.plane_base / light_grid_base):
    //
    //   - plane indices: the infinite planes inside prims. Planes are excluded from
    //     the BVH, so rays walk this short list instead of scanning primitives.
    //   - blocker plane indices: the same for the shadow-blocker set.
    //   - light cluster grid: [wide | cell offsets | light indices]. The wide list
    //     is the scene-spanning lights every point evaluates; the rest is a CSR row
    //     table over grid cells plus the light indices it points into, so a lit
    //     point walks only the lights that reach its own cell (lightgrid.go).
    device const uint* idx_tables;      // binding 17
    device ShadowAux* shadow_aux;       // binding 18
    device const uint* document_pixels; // binding 19
    device const uint* box_face_textures; // binding 20
    device const TerrainFeature* terrain_features; // binding 21
    device const TerrainPad* terrain_pads; // binding 22
    device const float2* terrain_mip;   // binding 23
    // Adaptive AA pass-1 scratch: linear HDR color and the primary-ray hit fingerprint.
    device float4* hdr_pixels;          // binding 24
    device uint* aa_hits;               // binding 25
    device const TerrainZone* terrain_zones; // binding 26
    device const TerrainZoneVert* terrain_zone_verts; // binding 27
    // Adaptive AA work list. aa_classify appends one packed entry per pixel that
    // needs supersampling (see aa_pack_task in trace.wesl) and aa_resolve consumes
    // the list, so the expensive pass launches threads only for real work instead
    // of one per screen pixel.
    device uint* aa_list;               // binding 28
    // aa_dispatch is both the append counter and the indirect dispatch header for
    // aa_resolve: [workgroup_count_x, 1, 1, task_count]. The host resets it to
    // [0, 1, 1, 0] each frame.
    device atomic_uint* aa_dispatch;    // binding 29
