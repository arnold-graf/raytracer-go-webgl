// profile_decl.h -- ported from internal/webgpu/shaders/modules/profile.wesl.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// profile.wesl — Optional performance counters.
// Atomic counters read back by gpuprof and the in-game HUD (~once per second).
// When params.profile_enabled is 0 the helpers compile to no-ops at runtime.

constant uint PROF_PIXELS = 0u;

constant uint PROF_PATH_SEGS = 1u;

constant uint PROF_HIT_PRIM = 2u;

constant uint PROF_HIT_INST = 3u;

constant uint PROF_HIT_TERRAIN = 4u;

constant uint PROF_HIT_WATER = 5u;

constant uint PROF_SKY = 6u;

constant uint PROF_SHADOW_RAYS = 7u;

constant uint PROF_SHADOW_BLOCK = 8u;

constant uint PROF_TERRAIN_STEPS = 9u;

constant uint PROF_MIRROR_BOUNCES = 10u;

constant uint PROF_GLASS_BOUNCES = 11u;

constant uint PROF_DIFFUSE_REFL = 12u;

constant uint PROF_PRI_HIT_PRIM = 13u;

constant uint PROF_PRI_HIT_INST = 14u;

constant uint PROF_PRI_HIT_TERRAIN = 15u;

constant uint PROF_PRI_HIT_WATER = 16u;

constant uint PROF_PRI_SKY = 17u;

constant uint PROF_BVH_STEPS = 18u;

constant uint PROF_PRIM_TESTS = 19u;
// High-water mark of the ray-tree work stack, not a sum: written with atomicMax.
// MAX_SEGS in trace.wesl is sized from this, so it can be justified by
// measurement instead of by counting worst cases on paper.
constant uint PROF_MAX_SEGS = 20u;
// Adaptive-AA classification, counted once per pixel in analyze_edge. TASKS is
// how many pixels the resolve pass will trace an extra ray for; GEOM and SHADE
// say which detector claimed them, and overlap when a pixel is flagged on one
// axis by each.
constant uint PROF_AA_TASKS = 21u;

constant uint PROF_AA_GEOM = 22u;

constant uint PROF_AA_SHADE = 23u;
// Indirect rays cast by the diffuse bounce (key 8). Zero when it is off, so the
// counter doubles as a check that the toggle reached the shader.
constant uint PROF_BOUNCE_RAYS = 24u;
// Pixels whose reprojection found no history this frame, and of those, the ones
// spatial reuse found a neighbour for. Together they say whether a disocclusion
// fix is aimed at a band or at half the screen.
constant uint PROF_BOUNCE_NOHIST = 25u;

constant uint PROF_BOUNCE_REUSE = 26u;

constant uint PROF_COUNTER_COUNT = 27u;
