# Plan: Wool Hair for the Clay Face

## Status: PROPOSED (2026-11-15)

A follow-up to [clayface-and-capture.md](clayface-and-capture.md), best placed at
the start of M6 (the clay look). Nothing here is built yet.

## Goal

Give the clay head hair that looks like stringy wool or yarn, the way a small
stop-motion puppet's hair is made: a few dozen to a hundred thick, slightly
twisted strands glued to the scalp. It should read clearly at the app's 512×320,
cast shadows onto the face, move with the head, and "boil" between held frames
like handled puppet fur.

Not the goal: realistic hair, fine fibres, or a hair simulation.

## Scale decides the look

The head is about 23 cm wide and about 200 px across on screen. A realistic 2 mm
yarn strand would be under 2 px wide and would shimmer under MetalFX. Puppet
hair should be fewer, bolder locks, in line with the "chunky geometry" rule for
scene objects:

- 50–150 strands, 4–6 mm thick (0.016–0.024 head units at the stage's 0.25 m
  per head unit).
- Some strands plied: two or three twisted around each other.
- Each strand 6–12 segments long, with a per-strand seeded curl, length, colour
  and thickness variation.

## Options considered

| Approach | Looks like | Cost | Shader change |
| --- | --- | --- | --- |
| More SDF parts in `face.toml` | Sculpted clay hair: a few big blended locks, not stringy | Adds to the face's march, already the expensive part (+5.6 ms in M4) | None |
| Domain repetition over the scalp in the SDF (each scalp cell holds one strand; evaluate the 3×3 nearest cells) | Many strands at constant cost | Every ray near the head marches it; thin strands alias | Yes |
| **Chains of existing analytic primitives** (cylinders or cones, spheres at the joints) | Stringy wool; real shadows onto the face | Hardware-traced through the acceleration structure like any prop | **None** |
| Metal curve primitives (`MTLAccelerationStructureCurveGeometryDescriptor`) | Smooth curved strands | Cheapest at high strand counts | Yes, plus acceleration-structure work |

**Recommendation:** primitive chains first. The renderer already has
`PRIM_CYLINDER`, `PRIM_CONE` and `PRIM_SPHERE`, transformed primitives, and
pose-only updates (`TouchTransforms`), which the ragdoll NPCs use for moving
bodies. A strand in front of the face also makes those pixels cheaper, because the
face's march stops at the nearest primitive hit. Move to curve primitives only
if the strand count or the per-frame update cost outgrows the analytic path.

## Design

### Authoring: a `[hair]` section in `face.toml`

Data, like the rest of the face, so hair is retuned without a shader compile:

```toml
[hair]
seed = 7
material = "wool"            # a [materials] entry; per-strand jitter around it
strands = 90
scalp = { centre = [0, 0.35, 0.05], radius = 0.42, rim = 0.25 }  # where roots go
length = [0.25, 0.45]        # head units, per-strand range
thickness = [0.016, 0.024]
segments = 8
curl = 0.4                   # 0 straight, 1 tight
droop = 0.6                  # how much the strand falls along gravity
ply = 2                      # strands twisted per lock (1 = single)
```

Roots are scattered over the scalp patch (on the cranium ellipsoid, or projected
onto the face SDF on the CPU), deterministic for a given seed. Each strand is a
chain of control points grown from its root: outward along the scalp normal, then
falling, with seeded curl.

### Generation and motion

- **Rigid with the head:** strands live in head space and move with
  `Frame.Head`, as the face parts do. Real puppet hair is glued and stiff; it
  moves when the animator touches it.
- **Fur boil:** on every held frame (M5's clock), nudge each control point by a
  small seeded offset (hash of strand, point and `HeldFrameIndex`), of about
  0.002–0.005 head units. This is the crawl seen in stop-motion fur (King Kong,
  1933; Fantastic Mr. Fox). Like the surface boil, it must offset rather than
  re-roll, so it crawls instead of flickering.
- **Optional sway (later):** a short verlet chain stepped at 12 Hz, so hanging
  locks lag the head a little. The cable plan's PBD solver
  ([cable-primitive.md](cable-primitive.md)) is the natural source if both get
  built. Leave it out of the first version.

### Rendering

- Each segment becomes a cylinder (or a cone, for a taper) between consecutive
  control points, with a sphere at each joint to hide gaps. The primitives are
  regenerated per held frame, not per display tick.
- The hair is hit kind 0 (primitives), so shadows, bounce and AO come from the
  renderer as they do for any prop.
- **Ply twist (later, needs a shader change):** a diagonal stripe bump in the
  shading normal around each strand's axis, plus a little per-strand albedo noise.
  This is the one part of the yarn look primitives cannot give on their own.

### Mirroring and replay

Hair is part of the face model, so `clay.Mirror` needs nothing extra: the head
pose is mirrored and the hair follows it. The boil seed comes from
`HeldFrameIndex`, so replays stay bit-identical.

## Risks and open questions

| Risk | Mitigation |
| --- | --- |
| How many moving primitives the renderer updates per held frame: 100 strands × 8 segments + joints is about 1,700, more than the ragdolls | First step: a static hair set on the stage, measured with `gpuprof -ab-env` (hair on/off), then the same set updated every 5th frame |
| Strands cutting into the face | Grow roots from the face's surface on the CPU (evaluate the face model's SDF there) and keep the first segment along the normal |
| Thin strands shimmer under MetalFX | Keep strands ≥ 4 px wide on screen; thicker and fewer is the look anyway |
| Hair hides the brows, which carry expression | Keep the hairline above the brow points; `scalp.rim` controls it |

## Steps

1. Static prototype: a hand-placed handful of cylinder chains on the stage scene,
   measured for cost and checked for the look.
2. `[hair]` in `face.toml`, the generator in `internal/clay`, and packing the
   strands as dynamic primitives through clayrender; the schema updated.
3. Boil on the held-frame clock (needs M5).
4. Ply-twist shading, if the look wants it.
5. Optional sway.
