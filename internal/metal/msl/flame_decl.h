// flame_decl.h -- declarations for flame.h.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// Procedural volumetric campfire flames and heat shimmer.

constant float FLAME_BASE_Y = -0.40;

constant float FLAME_HEIGHT = 1.4;

constant float FLAME_BRIGHTNESS = 6.0;

constant uint FLAME_MARCH_STEPS = 20u;

constant float SHIMMER_STRENGTH = 0.05;

constant float HEAT_TOP = 3.0;

// heat_haze: the furthest it moves a pixel, as a share of the plume's scale,
// and its noise in cells a scale and scales a second.
constant float HAZE_BEND = 0.18;

constant float HAZE_FREQ = 4.0;

constant float HAZE_RISE = 1.5;

constant float FLAME_RAD_BASE = 0.10;

constant float FLAME_RAD_GROWTH = 0.38;

constant float FLAME_RAD_TIP = 0.04;

constant float FLAME_TOP_FADE_START = 0.55;

constant float FLAME_TOP_FADE_END = 1.0;

constant float FLAME_TIP_WISP_START = 0.65;
