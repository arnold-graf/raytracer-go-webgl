// light_sample_decl.h -- bounce-hit light sampling. Pure Metal only; there is no
// WGSL counterpart. Functions in light_sample.h, state in tracer_state.h.
//
// A bounce hit is shaded like any diffuse hit: every light in reach is evaluated
// and, where its shadow would visibly matter, tested with a shadow ray. The
// roulette in add_point_light_raw (BOUNCE_SHADOW_RR_MIN_P in types.h) already
// drops some of those rays, but it decides each light on its own, so its cost
// floors at a quarter of every light in reach: a bounce hit in a well-lit room
// still traced several.
//
// The light sampler replaces that with one shadow ray per bounce hit, however
// many lights reach it. Every light the display-level gate would trace is
// *offered* to a one-slot reservoir instead, weighted by its unshadowed peak, and
// kept with probability w / wsum (weighted reservoir sampling: one pass, no list).
// After the loop only the kept light is traced, and it stands in for all of them,
// scaled by wsum / w:
//
//   E[estimate] = sum_i (w_i / W) * total_i * V_i * (W / w_i) = sum_i total_i * V_i
//
// which is exactly what tracing every light computes, so it is unbiased. Because
// the weight is the light's own peak, `total_i * W / w_i` never exceeds W per
// channel: the estimate is bounded by the candidates' unshadowed sum, so a rare
// light cannot be amplified into a firefly the way the roulette's 1/p can.
// Lights the gate already leaves unshadowed are added directly, as before, and
// the deferred candidates count as already landed for that gate (ls_gate_lit),
// so its decisions match the full loop's.
//
// Measured at 512x320, pure Metal, bounce on, in one process with -ab-env
// (2026-10-06): office-sunset court tree 33.0 -> 27.0 ms, L0 office 23.3 ->
// 20.6 ms; judged visually imperceptible in the app.
//
// Switch: BOUNCE_FLAG_LIGHT_SAMPLE in params.bounce_flags, from
// View.BounceLightSample (key L in the app) unless RT_BOUNCE_LS=0. With
// -bounce-shadow-rr 0 every light is traced exactly, sampler or not.

#pragma once
