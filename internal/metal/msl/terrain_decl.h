// terrain_decl.h -- declarations for terrain.h.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// Heightfield terrain and water surfaces.
// Hybrid LOD: coarse baked grid for the mid field, full analytic height (with
// fBm) in the near band keyed on camera distance. Ray marching samples
// terrain_height, which blends the two over the configured fade band.

// ---- Hybrid LOD (coarse bake + analytic near band) ----
// island1.z encodes hybrid on/off; island1.y is the outer near-band radius (m).
constant float HYBRID_LOD_THRESHOLD = 0.5;

// ---- Analytic height field ----
constant uint TERRAIN_FBM_OCTAVES = 4u;

constant float TERRAIN_FEATURE_DEFAULT_STEEPNESS = 2.0;

constant float TERRAIN_FEATURE_DEFAULT_EXTEND = 1.0;

constant float TERRAIN_ISLAND_DEFAULT_MARGIN_FRAC = 0.5;

// ---- Normals ----
constant float TERRAIN_NORMAL_FINITE_DIFF_EPS = 0.05;

constant uint TERRAIN_NORMAL_STRIDE = 3u; // vec3 components per baked normal sample

// ---- Heightfield ray march (hit_terrain_fine) ----
constant uint TERRAIN_MARCH_MAX_ITER = 256u;

constant uint TERRAIN_MARCH_REFINE_ITERS = 10u;

constant float TERRAIN_MARCH_SHADOW_STEP_SCALE = 2.0;

constant float TERRAIN_MARCH_STEP_ABOVE_FRAC = 0.7;

constant float TERRAIN_MARCH_STEP_MAX_MULT = 20.0;

constant float TERRAIN_REFINE_REMAIN_ABOVE = 0.02;

// ---- Shadow-ray early out ----
constant float TERRAIN_SHADOW_UPWARD_EPS = 1e-4;

// ---- Mip pyramid empty-space walk (hit_terrain_mip) ----
// Pyramid level the march takes over at. Not 0: opening 8 m cells into 4 m ones
// saves march steps but no time.
constant uint TERRAIN_MIP_LEAF = 1u;

// Level the walk starts on; it climbs from there as it leaves parents.
constant uint TERRAIN_MIP_START = 2u;

// A cell whose min/max differ by no more than this is flat: twice the 1 mm
// margin buildCoarse adds on each side, and rounding.
constant float TERRAIN_FLAT_RANGE = 2.1e-3;

constant uint TERRAIN_MIP_WALK_GUARD_MAX = 8192u;

constant float TERRAIN_MIP_SEGMENT_EPS = 1e-4;

constant float TERRAIN_MIP_HYBRID_BOUNDS_PAD_FRAC = 0.5; // fraction of fBm amplitude

constant float TERRAIN_MIP_DDA_HUGE_T = 1e30;

constant float TERRAIN_MIP_DDA_RD_EPS = 1e-9;

// ---- Near-band segment test (terrain_seg_near) ----
constant float TERRAIN_SEG_NEAR_DOT_EPS = 1e-12;

// ---- Water surfaces ----
constant float WATER_RAY_HORIZON_EPS = 1e-6;

constant float WATER_SHORELINE_HEIGHT_FLOOR = -1e10;

constant float WATER_FLAT_NORMAL_RIPPLE_EPS = 1e-5;
// Ripple LOD: full strength within NEAR m, flat by FAR m (horizontal distance to camera).
constant float WATER_LOD_NEAR_M = 20.0;

constant float WATER_LOD_FAR_M = 500.0;

constant float WATER_RIPPLE_FREQ_NEAR = 2.5;

constant float WATER_RIPPLE_FREQ_FAR = 0.4;
// Second Perlin sample offset (decorrelates X/Z ripple components).
constant float WATER_PERLIN_U_OFFSET = 7.0;

constant float WATER_PERLIN_V_OFFSET = 3.0;
