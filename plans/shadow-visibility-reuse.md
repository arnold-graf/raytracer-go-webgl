# Temporal reuse of shadow visibility

**Status:** plan (2026-10-03). Nothing here is built.
**Backend:** pure Metal (`internal/metal/msl`), the app's default.
**Audience:** whoever implements it, starting cold.

Shadow rays are the largest single cost in lit interiors, and almost all of
them recompute an answer that hasn't changed since the last frame. This plan
carries each pixel's per-light visibility forward and re-traces only where it
can't be trusted.

---

## Why: the measurement

Doorway of the Vienna apartment's first floor, looking out through the open
balcony doors. The camera is
`-scene scenes/outdoors-night-villa.toml -cam-x 23.1 -cam-y 11.1 -cam-z 44.5
-yaw-deg -198.2 -pitch-deg 4.18 -doors-open`, at the app's settings
(`-w 512 -h 320 -puremetal -bounce 1 -bounce-tile 2 -bounce-glass
-metalfx-bounce-quarter -pipelined`, `RAYTRACER_NO_SHADER_SPECIALIZE=1`).
These are medians of 3 interleaved rounds, loop averages; scripts and logs are
in `tmp/2026-10-03-viewcost/`.

| Switched off | Frame | Saves |
|---|---|---|
| nothing | 25.8 ms | – |
| shadows (`-shadow=false`) | 14.6 | **11.2** |
| the bounce | 15.1 | 10.7 |
| adaptive AA | 22.0 | 3.8 |
| soft shadows (filter) | 22.3 | 3.5 |
| bounce behind glass | 22.8 | 3.0 |
| reflection depth > 1 | 25.6 | 0.2 |

The shadow cost is spread over the lights that reach the view, not
concentrated in one. Removing one light at a time (diagnostic scene copies,
since deleted) saved:

| Light removed | Saves |
|---|---|
| street lamp outside the door | 3.6 ms |
| the interior pendants and lanterns | 2.9 |
| the moon | 2.8 |
| the campfire (51 m away) | 1.8 |

In the app, switching off a single interior lamp gains about 10 fps.

The WebGPU workload counters at the same pose give 789k shadow rays per frame:
4.8 per pixel, 66% of them blocked. The scene is static apart from doors, NPCs
and the campfire's jittering sub-lights. So in a still frame every one of those
rays returns exactly what it returned last frame, and walking only changes it
at disocclusions and near moving things.

[light-culling.md](../docs/light-culling.md) is the reason not to try
something else first. Culling light/cell pairs by occlusion removed 0.003% of
shadow rays, because the rays that are blocked are the ones that draw real
shadows. The waste isn't in *which* rays are traced but in tracing the same
ones every frame.

## The idea

Each primary diffuse hit evaluates its lights with one shadow ray each (the
light loop in `shade_diffuse`, gated by `SHADOW_SKIP_LEVELS`). Keep the result
of each of those rays per pixel, reproject it to the next frame with the
camera's motion, and reuse it wherever the reprojection lands on the same
surface and nothing that could change it has moved. Re-trace the rest, and
re-trace a rotating subset of everything so that an error can't persist.

A static scene and a still camera then trace almost no shadow rays after the
first few frames. The image is identical, because the reused answers *are* the
traced ones.

## Design

### What is stored, per pixel

The shadow ray returns more than a bit (`ShadowPayload` in `msl/scene.h`):
- `trans`: transmittance, since glass blockers attenuate rather than block;
- `nearest`: the nearest blocker distance, which the soft-shadow filter turns
  into the penumbra width (`pen_px` / `pen_m`).

Both must be reused, or soft shadows change. Per light slot, store:
- transmittance, quantised to 8 bits (it is 1 or 0 almost everywhere);
- nearest-blocker distance as a 16-bit float. It is only needed where
  transmittance < 1, so a blocked/unblocked pixel could drop it if memory is
  tight;
- the light's identity, so a reprojected slot is matched to the right light.

**Which lights get slots** is the main decision.

| Option | How | Trade-off |
|---|---|---|
| A (recommended to start; K = 12 since 2026-12-28, see below) | A fixed number of slots, K = 8 (a pixel in the doorway sees 4–6 lights), each keyed by global light index. A light beyond K is always traced. | Robust to the light grid changing between frames and to the pixel moving into another grid cell. Lookup is a short linear scan. About K × 4 bytes per pixel. |
| B | A bitmask indexed by position in the pixel's light-grid span. | Compact, but wrong whenever the reprojected pixel came from a different grid cell, so every cell crossing must re-trace. |

Start with A. Store it as its own double-buffered set of buffers (this frame
writes one, reads last frame's), allocated like the `sf_*` buffers added for
the soft-shadow filter (`metal.m`, `msl/scene.h`). Keep it out of `ShadowAux`:
the filter work showed that record's 288-byte stride is what makes reads
expensive.

### Reprojection and validation

There is prior art in this backend:
- `fxq_stab` reprojects through last frame's camera (`fx_prev_*` in `Scene`);
- `shadow_same_surface` is the plane-prediction same-surface test.

The packed `sf_geo` buffer (normal + depth per pixel, from `shadow_pack`) is
exactly last frame's geometry if it is double-buffered. Per pixel:

1. Reproject the primary hit into last frame's image.
2. Validate against `sf_geo[prev]`: normal and depth (plane prediction, as the
   filter does). Use nearest-pixel fetch, not bilinear: visibility doesn't
   interpolate.
3. On success, take last frame's slots as candidates.

### When to re-trace a light anyway

A pixel re-traces a light (ignores the stored slot) when any of these hold:

- **No valid reprojection:** disocclusion, entering view, a surface mismatch.
- **Rotating refresh:** 1 pixel in N per frame, on a 4×4 or blue-noise
  pattern, so every pixel re-traces every N frames. Start with N = 8. This is
  what bounds the damage of anything the invalidation below misses.
- **The light moved or changed shape:** flickering lights
  (`[[light_flickering]]`, the campfire) jitter their position every frame, so
  they are always traced. An interactive light switched on has no valid slot
  and is traced. Switching one off needs nothing.
- **Dynamic geometry nearby:** a door leaf, NPC body or physics crate moving
  this frame or last. The safe rule: pixels whose shadow ray toward any light
  *could* cross the moving body's swept bounds. Cheaper, and enough to start:
  pixels within the body's projected screen bounds, plus pixels whose stored
  nearest blocker is near that body. Both need the dynamic bodies' world
  bounds in a small buffer; the door manager has them (`DynamicBodies`).
- **Penumbra edges:** where the stored transmittance differs between
  neighbours. The soft-shadow filter's widths come from the nearest-blocker
  distances there, and an edge is also where a subpixel shift flips the answer.
  Re-tracing a 1-pixel band along every edge costs little and keeps edges
  exact in motion.
- **Glass:** a stored transmittance strictly between 0 and 1 means something
  translucent is on the ray. Re-trace it until it's known not to be costly.

### Where it plugs in

- `shade_diffuse` in `msl/trace.h`, for the **primary hit only** (depth 0,
  `RAYSEG_THRU` included so diffuse surfaces behind clear glass are covered).
  Before tracing a light's shadow ray, look up the slot; if it is valid and no
  re-trace rule fires, use the stored transmittance and nearest blocker. After
  tracing, write the slot.
- Reflection and refraction branches, bounce hits and AA taps keep tracing in
  the first version. Bounce-hit shadows were measured at 1.3 ms here and are
  already gated by `-bounce-shadow-rr`.
- Everything downstream (`frac`, `full`, `pen_px` in `ShadowAux`, the
  soft-shadow filter, the AA resolve) sees the same inputs it sees today.

### Register pressure

`trace_main` is a megakernel, and adding live state to `shade_diffuse` can
cost occupancy across every ray. Measure that before measuring anything else
([megakernel-optimization.md](../docs/megakernel-optimization.md),
`shader-specialization.md` (removed)).

If it costs, move the decision out: a small pass before `trace_main` writes
one per-pixel bitmask of "lights to trace", and `shade_diffuse` only tests a
bit.

## Stages

1. **Still frames.** Slots, reprojection (identity when still), rotating
   refresh. Nothing dynamic yet: `-doors-open` scenes are static once open.
   - Check: after warm-up, a still frame is **bit-identical** to today's with
     the bounce off (`gpuprof -bounce 0 -dump`; MetalFX isn't deterministic,
     so compare with it off).
   - Check: shadow-ray count drops by roughly (N−1)/N.
2. **Motion.** Validation, disocclusion, penumbra-edge band.
   - Measure with `-cam-vel 0,0,-0.16` (sprint) and `-cam-yaw-vel 4` (turn).
   - Report the motion penalty as |moving − a full-trace render at the same
     pose|, not as absolute error.
   - Then walk it in the app: static dumps can't see crawl.
3. **Dynamic invalidation.** Doors, NPCs, flickering lights.
   - Needs a gpuprof switch that toggles a door mid-run (e.g.
     `-door-toggle-at <frame>`, beside the existing `-doors-open`) to test a
     shadow sweeping across a floor.
4. **Optional:** the same lookup for AA taps that land on the centre pixel's
   surface, and for bounce hits that land on a surface with a valid slot.

## Measuring

- A/B against a binary built before the change, interleaved, at least 3
  rounds. Loop averages, not best-of.
- Poses:
  - the doorway above;
  - the office floor
    (`-scene scenes/office-sunset/index.toml -cam-x 45 -cam-y 201.4 -cam-z 14.0
    -yaw-deg -359.8 -pitch-deg -0.86`);
  - the villa street
    (`-cam-x 24.9 -cam-y 5.9 -cam-z 42.7 -yaw-deg 98.7 -pitch-deg 4.70`).
- Each pose still, sprinting and turning.
- Add a shadow-rays-traced counter to the pure backend, or reuse the WebGPU
  `-profile` counters. Without a ray count, a faster frame might just be a
  smaller one.

**Expected:** most of the ~11 ms of shadow cost at the doorway in a still
frame, which is when the frame budget matters most. Walking, perhaps half, set
by N and by how much of the view is disoccluded or near an edge.

## Risks

- **Stale shadows from something the invalidation misses.** The rotating
  refresh bounds it to N frames: 8 frames is 0.13 s at 60 fps. A moving shadow
  caster nobody registered as dynamic would show it.
- **Light identity across hot reloads** (the scene's light list changes):
  clear all slots on scene load or reload, as the bounce history already is.
- **Memory:** about 32 bytes × 2 sets per pixel. Trivial at 512×320, still
  small at the 1024 max.
- **Megakernel occupancy:** see above. It is the most likely reason this
  doesn't pay.

## Related work done alongside (2026-10-03)

- **Soft-shadow filter reads (done).** `shadow_pack` packs each pixel's filter
  inputs into small per-pixel buffers (`sf_geo`, `sf_pen`, `sf_r`, `sf_frac`,
  `sf_frac_h`), so a 61-tap gather no longer strides through 288-byte
  `ShadowAux` records. Doorway 25.5 → 23.75 ms, frame byte-identical with the
  bounce off. `sf_geo` is the last-frame geometry this plan wants, once
  double-buffered.
- **Guard band sized from motion (not started).** The quarter-res bounce
  traces a 16-texel margin on every side, 35% extra samples, even standing
  still: 2.0 ms at the doorway. Content only enters from the sides the camera
  moves or turns toward, so the margin could be sized per side from camera
  velocity, and be zero when still.
- **AA taps (not started).** About half the taps (17% of pixels) are
  "shading" taps that re-trace every light. Stage 4 above covers them.

## Slots: 8 to 12 (2026-12-28)

A light past the last slot is re-traced by every pixel every frame, so a room
falls off a cliff when one more lamp reaches it, walls and floors in between or
not. A hall in Karlsgasse 4 had 10 lights a pixel; lamps added on another floor and
in the next yard took the share without a slot from 16.5% to 22.8% and the frame
from 18.8 to 21 ms, with the same picture. `gpuprof -profile` prints that share as
"no slot": look there first when a furnished room gets slower.

12 slots brought it to 19.6 ms; 16 were no faster. Cost: 21 MB more at 512x320.
The edge marks moved from the record's 8 spare bits into the top bit of each
slot's key (`SV_EDGE`), so the count can grow again without a new layout.
