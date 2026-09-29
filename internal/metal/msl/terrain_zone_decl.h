// terrain_zone_decl.h -- ported from internal/webgpu/shaders/modules/terrain_zone.wesl.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// terrain_zone.wesl — Terrain polygons with procedural cobble/stone surfaces.
// Blends albedo and perturbs normals from a 2D height field; no geometric displacement.

constant float TERRAIN_ZONE_BUMP_DEFAULT = 1.0;

constant float TERRAIN_ZONE_CELL_DEFAULT = 0.34;

constant uint TERRAIN_ZONE_FADE_GRASS = 0u;

constant uint TERRAIN_ZONE_FADE_DIRT = 1u;

// ZoneSurface is what a terrain zone contributes at a point. It is a struct
// rather than another packed vec4 because the four lanes were already spoken
// for, and because terrain_zone_pick walks the zone list — a second query just
// to fetch one more float would double that walk.
struct ZoneSurface {
    float rough;
    float reflect;
    float specular;
    float shininess;
    float reflect_blur;
};
