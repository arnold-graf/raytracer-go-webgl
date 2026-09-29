// shade_decl.h -- ported from internal/webgpu/shaders/modules/shade.wesl.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// PENUMBRA_LIGHT_RADIUS is the size an *undeclared* light is assumed to have, at
// PENUMBRA_LIGHT_REF_DIST away. A true point light casts a geometrically hard
// shadow at any distance, which is what makes CG shadows read as CG.
//
// It is an angle, not a length. A fixed length is wrong in a way that only shows
// up at range: 5 cm is a fair guess for a lamp three metres off, and the same
// 5 cm on a moon 230 units away is a point source, so every shadow it casts is
// razor hard. That is what made a night scene read as harsh — the sun that had
// been carrying the frame was gone, and what remained were distant lights all
// modelled as pinpricks. The scene even drew a moon sphere of radius 30 beside a
// light modelled at 0.05, a 600x mismatch.
//
// Resolving it as `RADIUS * ldist / REF_DIST` makes the assumption "this light
// subtends about this angle", which is what an unspecified source really is.
// Penumbra width then works out at roughly `angle * blocker_distance`,
// independent of how far the light is — the physically right behaviour, and the
// reason a real overcast sky softens everything while a real bare bulb does not.
//
// A scene that declares `radius` on the light overrides this entirely, in world
// units; see packLight in scene.go.
//
// ---- This is the knob for overall shadow softness. ----
//
// Penumbra width is linear in it (`pen = radius * t_block / gap`), so doubling
// it doubles every soft edge in every scene. Edit here and restart — the shader
// relinks from these modules at startup, so no Go rebuild is needed.
//
// Lowering it does two things at once, which is why it is the right knob rather
// than SHADOW_SOFTEN_MAX_PX: shadows get tighter *and* the contact-hardening
// gradient gets more legible, because more of the width range lands below
// shadow_radius()'s knee where it is reproduced faithfully instead of being
// compressed. Measured on one office frame, over the wall a cone lamp casts
// onto — "spread" is the ratio of gather radius between the near and far ends
// of that one shadow, so 1.00x means the whole shadow is blurred identically:
//
//   radius   median blur   spread
//   0.35        27 px       1.10x   (whole wall in deep penumbra)
//   0.15        23          1.22x
//   0.05        16          1.52x   <- current
//   0.03        12          1.72x
//   0.02         9          1.90x   (about as tight as the old clamped look)
//
// Per-light override: the transport exists (Light.shape.x, 0 = use this value),
// but nothing writes it yet. See packLight in scene.go for why scene.Light.Radius
// is not it.
constant float PENUMBRA_LIGHT_RADIUS = 0.05;

// The distance at which PENUMBRA_LIGHT_RADIUS is taken literally. Together they
// define the assumed half-angle: 0.05 / 3.0 is about one degree, close to what
// the sun and moon actually subtend. Lights nearer than this get a smaller
// source and sharper shadows, further ones a larger source and softer shadows.
constant float PENUMBRA_LIGHT_REF_DIST = 3.0;

// Ceiling on the *undeclared* radius, in world units. A declared radius ignores
// this entirely.
//
// The angular rule above is unbounded, so a bright light far from what it lights
// becomes an area source the scene never asked for. The office atrium's second
// light sits 278 units from the ceiling and declares no radius, which resolved
// to 4.6 units -- a lamp about as tall as the atrium. What it cast was a faint
// shadow (blocking ~15% of the light) asking for a 25 px penumbra, sitting among
// beam shadows asking for 5. The filter rendered that correctly and it still
// read as a defect: a straight-edged polygon of blurred ground whose outline
// could be read straight off the radius field, with the beam shadows visibly
// changing width as they crossed it.
//
// The fix is a ceiling, not a change to the rule, because the rule is right in
// the case it was written for. Its motivating scene turned out not to be at risk
// at all: on the night office frame a cap of 0.01 -- 460x tighter than the
// default resolves there -- changes exactly one byte, because no undeclared
// light drives that frame.
//
// This is a fallback, and a fallback is allowed to be conservative. A scene that
// wants a genuinely broad source should say so on the light, which is both
// cheaper to reason about and local to the scene that needs it.
constant float PENUMBRA_LIGHT_MAX_RADIUS = 0.5;

constant float PENUMBRA_EPS = 1e-3;

struct CampfireSample {
    float3 pos;
    packed_float3 col;               // The instantaneous intensity this sample was built with. Only the penumbra
                                     // width arbitration uses it, to divide the flicker back out; see
                                     // shadow_aux_note.
    float intensity;                 // The emitter size this instant, after the flicker's width pulse. 0 keeps
                                     // the "scene declared no size" meaning; see campfire_light_radius.
    float radius;
};

// How much of the flicker signal swells and shrinks the emitter. A fire that
// flares is physically a bigger source, so its penumbras widen with it; as it
// settles the source narrows and the shadow edges tighten again.
constant float CAMPFIRE_RADIUS_PULSE = 0.5;
// Floor on that multiplier, so a fire authored with flicker > 1 cannot invert
// the emitter or collapse it to a point.
constant float CAMPFIRE_RADIUS_PULSE_MIN = 0.3;
