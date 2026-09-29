// flame_decl.h -- ported from internal/webgpu/shaders/modules/flame.wesl.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// flame.wesl — Procedural volumetric campfire flames and heat shimmer.

constant float FLAME_BASE_Y = -0.40;

constant float FLAME_HEIGHT = 1.4;

constant float FLAME_BRIGHTNESS = 6.0;

constant uint FLAME_MARCH_STEPS = 20u;

constant float SHIMMER_STRENGTH = 0.05;

constant float HEAT_TOP = 3.0;

constant float FLAME_RAD_BASE = 0.10;

constant float FLAME_RAD_GROWTH = 0.38;

constant float FLAME_RAD_TIP = 0.04;

constant float FLAME_TOP_FADE_START = 0.55;

constant float FLAME_TOP_FADE_END = 1.0;

constant float FLAME_TIP_WISP_START = 0.65;
