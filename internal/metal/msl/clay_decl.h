// clay_decl.h -- the claymation face's data (clayface,
// plans/clayface-and-capture.md). Namespace scope: Scene embeds ClayFace, so
// it has to be declared before struct Scene.
//
// The face is an SDF marched in its own head space, a hit kind of its own
// (HIT_KIND_CLAY) beside terrain and water: like them it lives outside the
// acceleration structures, and every ray marches it only up to the nearest hit
// found so far (bvh.h nearest_hit_max, shade.h shadow_blocker_t).
//
// The SDF is a list of generic parts the host evaluates from face.toml every
// frame (internal/clay/face.go): which parts exist and how they combine is
// data, so sculpting and retuning the face never recompiles this shader.

#pragma once

// Hit.kind of a face hit. 0 primitives, 1 terrain, 2 water.
constant uint HIT_KIND_CLAY = 3u;

// Part types (ClayPart.info.x mod 8) and ops (info.x / 8); internal/clay
// numbers them the same.
constant uint CLAY_PART_ELLIPSOID = 1u; // size.xyz radii
constant uint CLAY_PART_CONE = 2u;      // round cone along +x: size.x length, .y radius at 0, .z at the end
constant uint CLAY_PART_BOX = 3u;       // size.xyz half extents, .w rounding
constant uint CLAY_PART_SHELL = 4u;     // sphere shell size.x radius, .y half thickness, kept where y > size.z
constant uint CLAY_PART_EYE = 5u;       // sphere size.x radius looking down -z; .y, .z cos of iris and pupil radii
constant uint CLAY_OP_CARVE = 1u;

// One part. 96 bytes.
struct ClayPart {
    // Head space -> part space rows (xyz, translation). Rigid.
    float4 m0;
    float4 m1;
    float4 m2;
    float4 size;
    // x: type + 8 * op. y: smooth blend radius (head units). z: yarn, 0 for
    // a smooth surface, else strands + 256 * twist + 4096 * axis + 16384 *
    // depth in CLAY_YARN_DEPTH_UNIT steps (an exact integer in a float). w:
    // palette indices, base + 16 * iris + 256 * pupil.
    float4 info;
    // Head-space bounding sphere: centre, radius.
    float4 bsphere;
};

constant uint CLAY_PARTS_MAX = 40u;
// Yarn depth is packed in steps of this many head units.
constant float CLAY_YARN_DEPTH_UNIT = 0.0005f;
constant uint CLAY_PALETTE = 16u;

// What the host writes at Scene.clay (internal/metal/clay.go packs it; the
// layout is asserted there and in scene.h). 4736 bytes.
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
    // Unused since the parts carry their own materials (rgb, w).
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
    // nparts: how many of parts are in use.
    uint nparts;
    uint pad0;
    uint pad1;
    uint pad2;
    // Material colours (rgb).
    float4 palette[16];
    // Material surfaces, same index: x reflection (0..1, a mirror lobe on
    // the diffuse base), y specular strength, z shininess, w roughness of
    // the reflection.
    float4 surface[16];
    ClayPart parts[40];
    // ClayFrame.Weights, in internal/clay's channel order (MediaPipe's).
    // The geometry does not read them (the host applied them to the parts);
    // they are here for surface effects.
    float w[52];
};
static_assert(sizeof(ClayPart) == 96, "host packs 96-byte ClayParts");
static_assert(sizeof(ClayFace) == 4736, "host packs 4736 bytes of ClayFace");

// The sphere trace. Step scale stays under 1 because smooth-min, the
// ellipsoids' approximate distance (and later surface displacement) break
// the distance bound; the hit epsilon is in head units.
constant uint CLAY_MARCH_MAX = 128u;
constant float CLAY_STEP_SCALE = 0.9f;
constant float CLAY_HIT_EPS = 5e-4f;
// Tetrahedron normal taps, head units.
constant float CLAY_NORMAL_EPS = 1e-3f;
