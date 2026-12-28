// texture_decl.h -- declarations for texture.h.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

constant float PARQUET_PLANK_LEN = 0.40;

constant float PARQUET_PLANK_WID = 0.10;

constant float PARQUET_MORTAR = 0.004;

constant float PARQUET_SQRT2_HALF = 0.7071067811865476;

constant float PRIM_TEXTURE_BUMP_DEFAULT = 1.0;
constant float BRICK_BUMP_DEFAULT = 0.016; // metres from mortar to brick face
constant float BRICK_W = 0.5;
constant float BRICK_H = 0.22;
constant float BRICK_MORTAR = 0.05;

// A brick wall's own axes: u runs along the courses, v across them.
struct BrickFrame {
    float3 u;
    float3 v;
    float3 w;
};

constant float WOOD_BUMP_DEFAULT = 0.01;  // metres from late wood to early wood
constant float WOOD_FIBRE_DEPTH = 0.12;   // of that
constant float WOOD_FIBRE_FREQ = 90.0;    // per metre across the grain

constant float PRIM_COBBLE_CELL_DEFAULT = 0.34;
