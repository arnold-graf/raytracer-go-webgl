// clay_decl.h -- the claymation face's data (clayface, plans/Claymation Face
// Capture — Implementation Plan.md). Namespace scope: Scene embeds ClayFace,
// so it has to be declared before struct Scene.
//
// The face is an SDF marched in its own head space, a hit kind of its own
// (HIT_KIND_CLAY) beside terrain and water: like them it lives outside the
// acceleration structures, and every ray marches it only up to the nearest hit
// found so far (bvh.h nearest_hit_max, shade.h shadow_blocker_t).

#pragma once

// Hit.kind of a face hit. 0 primitives, 1 terrain, 2 water.
constant uint HIT_KIND_CLAY = 3u;

// What the host writes at Scene.clay (internal/metal/clay.go packs it; the
// layout is asserted there and in scene.h). 368 bytes.
struct ClayFace {
    // World -> head space, an affine map with rows (xyz, translation). It
    // includes the 1 / scale of the placement, so a world ray maps to a
    // head-space ray whose direction is 1/scale long and whose t is still the
    // world t.
    float4 w2h0;
    float4 w2h1;
    float4 w2h2;
    // Head -> world rotation rows, unscaled: the normal's way back.
    float4 h2w0;
    float4 h2w1;
    float4 h2w2;
    // xyz: half extents of the head-space box the face fits in, centred on
    // the head origin. w: world units per head unit.
    float4 bounds;
    // rgb albedo; w: smooth-min softness k, in head units.
    float4 albedo;
    // x specular, y shininess, z exposure (ClayFrame.Exposure). w nonzero:
    // the face casts no shadows (RT_CLAY=noshadow, for measuring what its
    // shadow rays cost).
    float4 spec;
    // on: nonzero when the scene has a face this frame. held, keypose, boil:
    // ClayFrame's HeldFrameIndex, MouthKeypose and BoilSeed.
    uint on;
    uint held;
    uint keypose;
    uint boil;
    // ClayFrame.Weights, in internal/clay's channel order (MediaPipe's).
    float w[52];
};
static_assert(sizeof(ClayFace) == 368, "host packs 368 bytes of ClayFace");

// Channel indices the placeholder reads (internal/clay/channels.go).
constant uint CLAY_CH_CHEEK_PUFF = 6u;
constant uint CLAY_CH_JAW_OPEN = 25u;

// The sphere trace. Step scale stays under 1 because smooth-min (and later
// surface displacement) breaks the distance bound; the hit epsilon is in head
// units.
constant uint CLAY_MARCH_MAX = 128u;
constant float CLAY_STEP_SCALE = 0.9f;
constant float CLAY_HIT_EPS = 5e-4f;
// Tetrahedron normal taps, head units.
constant float CLAY_NORMAL_EPS = 1e-3f;
