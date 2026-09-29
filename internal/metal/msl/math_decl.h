// math_decl.h -- ported from internal/webgpu/shaders/modules/math.wesl.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// Grazing-angle fade shared by water ripples and procedural normal maps. At shallow
// view angles micro-detail aliases into noise; fade it out like water ripples.
constant float SURFACE_GRAZING_FADE_START = 0.12;

constant float SURFACE_GRAZING_FADE_END = 0.42;

// The texture functions below are faithful ports of internal/texture/*.go.
constant float TEX_PI = 3.141592653589793;
