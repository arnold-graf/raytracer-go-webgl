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

// Shadow rays traced, split by who asked: PROF_SHR_BASE + one of the SHR_*
// sources (sh_src). They sum to PROF_SHADOW_RAYS. Metal only; the WGSL
// counters stop at 27.
constant uint PROF_SHR_BASE = 27u;
constant uint SHR_PRIMARY = 0u;    // the pixel's own diffuse hit, trace_main
constant uint SHR_AA = 1u;         // the own hit of an adaptive-AA tap
constant uint SHR_SEGMENT = 2u;    // a diffuse hit seen in a reflection or refraction
constant uint SHR_SPECULAR = 3u;   // highlights on mirror, metal and glass hits
constant uint SHR_BOUNCE = 4u;     // bounce hits: roulette survivors and the sampled light
constant uint SHR_CAMPFIRE = 5u;   // campfire sub-lights, whichever hit shades them
constant uint SHR_SEG_FIRST = 6u;  // SHR_SEGMENT's share at trace_main's first secondary diffuse hit
constant uint SHR_COUNT = 7u;
// How the primary hit's lights fared against shadow reuse (sv_shadow), one
// count per light that reached a shadow ray. REUSED was not traced; the rest
// were, and say why.
constant uint PROF_SV_REUSED = 34u;
constant uint PROF_SV_REFRESH = 35u;  // the pixel's tile is on its refresh frame
constant uint PROF_SV_NOHIST = 36u;   // no record of this surface last frame
constant uint PROF_SV_DYN = 37u;      // the ray crosses a box a blocker swept
constant uint PROF_SV_EDGE = 38u;     // a shifted record marked a shadow edge here
constant uint PROF_SV_NOSLOT = 39u;   // the record has no answer for this light

// Lights the secondary-hit record (layer 1) answered without a ray.
constant uint PROF_SV2_REUSED = 40u;

constant uint PROF_COUNTER_COUNT = 41u;

// profile_enabled is a bit set: bit 0 the counters above, PROF_HEAT the cost
// heatmap -- per-pixel ray casts in planes after the counters, two per layer
// (all casts, shadow casts), for the main pass and the AA pass.
constant uint PROF_COUNTERS = 1u;
constant uint PROF_HEAT = 2u;
constant uint PROF_HEAT_MAIN = 0u;
constant uint PROF_HEAT_AA = 1u;
