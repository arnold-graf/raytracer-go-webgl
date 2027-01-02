# Scene & Object TOML Reference

How scenes and reusable objects are described in this raytracer. Scenes are
plain [TOML](https://toml.io) files that the loader in
`internal/sceneio/toml.go` decodes into a `scene.Scene`. There is no scene
editor — you hand-write these files and (optionally) hot-reload them while the
app runs.

- [Quick start](#quick-start)
- [Coordinate system & conventions](#coordinate-system--conventions)
- [Top-level structure](#top-level-structure)
- [Shared surface fields](#shared-surface-fields)
- [Per-primitive transforms](#per-primitive-transforms)
- [Primitives](#primitives)
- [Lights, flickering lights & sounds](#lights-flickering-lights--sounds)
- [Terrain & water](#terrain--water)
- [Camera & environment](#camera--environment)
- [Composing scenes: `extends`](#composing-scenes-extends)
- [Reusable objects: `[[include]]`](#reusable-objects-include)
- [Parameterized objects (templating)](#parameterized-objects-templating)
- [Hot reload](#hot-reload)
- [Enumerations (materials, textures, skies, sounds)](#enumerations)
- [Gotchas](#gotchas)

---

## Quick start

Run a scene:

```bash
go run . -scene scenes/indoor-outdoor.toml                 # interactive (Ebiten window)
go run ./cmd/preview -scene scenes/indoor-outdoor.toml -o out.png -w 900 -h 600 # headless PNG
```

A minimal scene:

```toml
[camera]
pos = [0.0, 1.6, 5.0]
yaw = 0.0
pitch = 0.0

[environment]
sky = "clear"

[[sphere]]
center = [0.0, 1.0, 0.0]
radius = 1.0
material = "diffuse"
albedo = [0.8, 0.3, 0.3]

[[plane]]
normal = [0.0, 1.0, 0.0]
d = 0.0
material = "checker"
albedo = [0.9, 0.9, 0.9]
albedo2 = [0.2, 0.2, 0.2]
```

---

## Coordinate system & conventions

- **Right-handed, Y-up.** `+Y` is up; the floor is usually `y = 0`.
- **Units are arbitrary** but treated as meters by convention (player eye height
  is ~1.3, walls a few units tall).
- **Vectors** are 3-element arrays `[x, y, z]`. Colors are also `[r, g, b]`,
  usually `0..1` but emitters/lights use values `> 1` for intensity.
- **Camera `yaw`/`pitch` are radians** (not degrees). Pitch is clamped to
  ±1.3 rad in-engine.
- **Rotation fields (`rotate_x/y/z`) are degrees.** Rotations apply in X→Y→Z
  order about a pivot.
- **Numbers:** floats are safest (`0.0`), but the decoder accepts integer
  literals in float fields too (`range = 16`).

---

## Top-level structure

A scene file is a single TOML document. These top-level keys are recognized
(all optional):

| Key | Kind | Purpose |
|-----|------|---------|
| `extends` | string | Inherit from a base scene (see [extends](#composing-scenes-extends)) |
| `[camera]` | table | Spawn pose |
| `[environment]` | table | Sky, ambient light, sun |
| `[[include]]` | array | Merge a reusable object/sub-scene |
| `[[sphere]]` | array | Sphere primitives |
| `[[plane]]` | array | Infinite planes |
| `[[box]]` | array | Axis-aligned boxes (with optional CSG holes) |
| `[[cylinder]]` | array | Finite cylinders |
| `[[rounded_cone]]` | array | Two balls and the cone that touches both: limbs, fingers, hair |
| `[[cone]]` | array | Finite cones |
| `[[torus]]` | array | Tori (ring lies flat in XZ, axis = Y) |
| `[[terrain]]` | array | Heightfield terrain (+ features & pads) |
| `[[water]]` | array | Circular water pools |
| `[[light]]` | array | Point lights |
| `[[light_flickering]]` | array | Animated flickering light cluster |
| `[[sound]]` | array | Spatial ambient emitters |
| `[fog]` | table | Volumetric fog (see [Fog](#fog-fog)) |
| `[[fog_box]]` | array | Haze in one room (see [Fog](#fog-fog)) |
| `[clay_face]` | table | clayface's SDF head (see [Clay face](#clay-face-clay_face)) |
| `[[npc]]` | array | NPC spawns (see [NPCs](#npcs-npc)) |
| `[[ring]]` | array | Flat ring in the XZ plane, square in profile: cornices, hoops |
| `[[lens]]` | array | Biconvex optical lens along +Y |
| `[[point]]` | array | Named locations (player spawn, NPC targets) |
| `[[door]]` | array | Swinging door panels, E to open; or opened by state (see [State-driven doors](#state-driven-doors)) |
| `[[portal]]` | array | Live portal: see and walk through to another opening, in this level or another (see [Portals](#portals-portal)) |
| `[[document]]` | array | Readable paper with rasterized text, E to read |
| `[[screen]]` | array | Interactable display with rasterized UI text |
| `[player]` | table | Per-scene player controller overrides (`[player.movement]`) |
| `[physics]` | table | Jolt metadata for object library files (mass in kg) |
| `[props]`, `[const]`, `[state]` | table | Parameters, derived values and reactive state (see [Parameterized objects](#parameterized-objects)) |

`schemas/scene.schema.json` is the complete, authoritative list of keys and
fields.

`[[name]]` is TOML's "array of tables": repeat the block to add more of that
kind.

---

## Shared surface fields

Every primitive (sphere, plane, box, cylinder, cone, torus, water) accepts the
same shading fields:

| Field | Type | Default | Meaning |
|-------|------|---------|---------|
| `material` | string | — (required) | One of the [materials](#materials) |
| `albedo` | `[r,g,b]` | `[0,0,0]` | Base color (or tint for a texture; emitters use `>1` for brightness) |
| `texture` | string | none | Procedural [texture](#textures) layered over `albedo` |
| `rough` | float | `0.0` | Microfacet roughness (blurs reflections/refractions) |
| `ior` | float | `1.5` | Index of refraction (glass) |
| `reflect` | float | `0.0` | `0..1` mirror reflection blended on top of a diffuse/textured surface |
| `transmit` | float | `0.0` | `0..1` glass transparency (tint from `albedo`) |
| `thin` | bool | `false` | On `glass` only: single-sheet transmission (one pass through the slab) |
| `shadow` | bool | material | Whether the primitive casts a shadow: off for `glass`, on for everything else |

Notes:
- `reflect` adds a mirror layer to an otherwise diffuse surface; it's ignored by
  materials that are already reflective/refractive (`mirror`, `metal`, `glass`,
  `emit`).
- On `glass`, `thin = true` skips the second refraction at the back face — use
  for window panes and other single-sheet geometry.
- `shadow` defaults to *off* for `glass` and *on* for every other material.
  `shadow = true` makes a glass primitive cast, at **half the darkness of a
  regular shadow** (`GLASS_SHADOW_TRANSMIT` in `internal/metal/msl/types.h`, 0.5 — it lets half
  the light past instead of all of it). That fraction is flat: it ignores the
  pane's own `transmit`, its tint and its thickness, so two panes in a row land
  on a quarter by multiplication rather than by absorption. Opaque geometry
  always wins — a wall behind a pane still blocks the light completely.
  `shadow = false` works on any material if you need opaque geometry to stop
  casting.
- **Instanced glass casts a solid shadow, not a half one.** An `instance = true`
  include is traced through a template BLAS that reports a distance and not a
  material, so the transmittance never reaches it. Nothing in `scenes/` does
  this today; if you instance a glass object with `shadow = true` and its
  shadow looks too dark, that is why.
- `texture` multiplies/tints by `albedo`; if `albedo` is omitted the texture
  shows its natural colors.

---

## Per-primitive transforms

Any primitive may be rotated in place by adding rotation fields. Rotation is
about `transform_origin` (defaults to the geometric **center**), in **degrees**,
X→Y→Z order:

```toml
[[box]]
pos = [-1.0, 0.0, -1.0]
size = [2.0, 2.0, 2.0]
material = "diffuse"
albedo = [0.8, 0.8, 0.8]
rotate_y = 30.0
transform_origin = [0.0, 0.0, 0.0]   # optional: rotate about a corner/hinge
```

Unified placement rule: `world(p) = R · (p_local − origin) + at`. For
primitives with only `rotate_*`, `at` is implicit zero and `transform_origin`
defaults to the shape's center (box midpoint, cylinder axis midpoint, etc.).

Internally the renderer intersects in the primitive's local space and maps the
normal back to world space, so rotated geometry is exact (no AABB
approximation). Omitting all three `rotate_*` leaves the primitive
axis-aligned (no transform overhead).

---

## Primitives

### Sphere
```toml
[[sphere]]
center = [0.0, 1.0, 0.0]
radius = 1.0
material = "metal"
albedo = [1.0, 0.78, 0.2]
rough = 0.06
```

### Plane (infinite)
```toml
[[plane]]
normal = [0.0, 1.0, 0.0]
d = 0.0                 # plane is  normal·x + d = 0
material = "checker"
albedo  = [0.9, 0.9, 0.9]
albedo2 = [0.1, 0.1, 0.1]  # second checker color (only for material = "checker")
```
Planes are infinite, so they're best for fully enclosed scenes or as a ground
in an outdoor scene without terrain. (In mixed indoor/outdoor scenes use boxes
for floors so they don't slice through the open world.)

### Placement: `pos`, `center`, `anchor`, `size`
Boxes, holes, cylinders, cones, documents and screens are placed the same way:

| Field | Meaning |
|-------|---------|
| `pos = [x, y, z]` | the minimum corner, or the point named by `anchor` |
| `center = [x, y, z]` | the geometric center |
| `anchor = [ax, ay, az]` | with `pos`: which point of the extent `pos` marks, per axis a fraction — 0 the minimum, 0.5 the middle, 1 the maximum (default `[0, 0, 0]`) |
| `size = [w, h, d]` | extent along +X, +Y, +Z (boxes, holes, documents, screens) |

`anchor = [0.5, 0, 0.5]` is the bottom center — the usual anchor for
furniture and anything standing on a floor. Each component may be a number or
a single-quoted expression: `pos = ['-half', 0, 'z']`.

Older files spell the same thing per axis (`pos_x`, `center_y`, `width`, …;
`pos_*` and `center_*` may be mixed across axes). That spelling still loads,
but a table uses one or the other, not both.

### Box (with optional CSG holes)
```toml
[[box]]
pos = [-4.9, 0.0, -5.9]
size = [0.4, 6.3, 11.8]
material = "diffuse"
albedo = [1.0, 1.0, 1.0]
texture = "brick"

# A real see-through opening cut through the box (constructive solid geometry).
# Make it overshoot the wall thickness so it pierces both faces cleanly.
[[box.hole]]
pos = [-5.0, 1.5, -1.0]
size = [0.6, 2.0, 2.0]
```
`[[box.hole]]` sub-tables subtract rectangular volumes from the box — used for
windows and doorways. A box may have multiple holes.

#### Arches

`arch` curves the top of a hole, or of the box itself. It is the rise: how much
of the height lies above the springing line, where the sides start to bend.

```toml
[[box]]                    # a wall
pos = [-3, 0, 0]
size = [6, 5, 0.5]
[[box.hole]]               # a round-arched doorway, 3 m to the crown
pos = [-1, -1, -1]
size = [2, 4, 3]
arch = 1.0
```

| `arch` | shape |
|---|---|
| less than half the width | a flat, segmental arch |
| half the width | a semicircle |
| more than half the width | a pointed, Gothic arch; `width * 0.866` is the equilateral one, more a lancet |

- `arch_shape = "pointed"` gives a low arch a tip as well; `"round"` insists on
  a round one. `arch_radius` sets the arcs' radius directly: larger is sharper.
- `arch_axis = "x"` or `"z"` is the direction the arch runs through. By default a
  hole takes the axis it pierces the box on, a box its thinner side.
- A long hole is a barrel vault. An arched box makes a rounded door leaf or a
  pane that fills an arched window, and with an arched hole in it a curved band;
  `scenes/objects/arch-band.toml` is that band, for any of these arches.
- Two long arched holes crossing in one box make a groin vault.
  `scenes/objects/cellar-vault.toml` is one bay of it, or a barrel vault, with an
  optional opening for a stair; `cellar-rib.toml` is the arch between two bays.
- Collision follows the curve in slices of 20 cm or less.

`scenes/preview/arches.toml` shows them all.

#### Broken walls and chipped stones

`broken` tears the top edge of a wall, as deep as it says: the highest tooth
keeps the box's full height, the lowest gap lies `broken` below it. Near the
break and in patches further down the plaster has fallen off.

```toml
[[box]]
pos = [-5, 0, 0]
size = [10, 13, 0.5]
texture = "cement"
broken = 7.0               # metres, up to the box's height
broken_lean = 0.5          # -1..1: the break slopes down to one side
broken_seed = 3            # another wall
broken_texture = "brick"   # what shows at the break, in the patches and in holes
broken_albedo = [0.85, 0.56, 0.45]
```

`chip` (0..1) cuts the corners and edges off a box at angles, which makes a
stone, a lump of masonry or a splintered beam out of it; `chip_seed` picks the
cuts. A moving body made of such a box collides with the cut shape.

A box takes one of `arch`, `broken` and `chip`. `broken` and `chip` use up hole
records, of which a level has 32768: one for a chipped box, a few dozen for a wall.

### Cylinder (finite, axis = Y)
Placed like a box footprint: `pos` is the minimum corner of the square
bounding the circular cross-section (so `anchor = [0.5, 0, 0.5]` puts `pos` on
the axis, at the bottom); `width` is the diameter; `height` is the vertical
extent. For tapering, set `width_bottom` and `width_top` (diameters).

```toml
[[cylinder]]
pos = [0.0, 0.4, 0.0]
anchor = [0.5, 0, 0.5]
width = 0.56
height = 4.0
material = "diffuse"
texture = "stone"
```

Tapered example (pine trunk):

```toml
[[cylinder]]
pos = [-0.65, 0.4, -0.65]
width_bottom = 1.3
width_top = 0.4
height = 7.2
material = "diffuse"
texture = "wood"
```

### Rounded cone (from one point to another)
```toml
[[rounded_cone]]           # a forearm
from = [0.0, 1.1, 0.0]     # centre of the first round end
to = [0.1, 0.85, -0.05]    # centre of the second
width_from = 0.09          # diameters
width_to = 0.06
material = "diffuse"
albedo = [0.8, 0.56, 0.44]
```

Two balls and the cone that touches both, as one seamless shape: limbs, fingers,
noses, locks of hair, cushions. `width` alone makes a capsule. It needs no
rotation, since `from` and `to` set its direction; `rotate_*` turns it about its
middle. Chain several by sharing an end point and its width. If one end lies
inside the other, the scene is refused: use a sphere.

### Cone (finite, axis = Y)
Placed like a cylinder footprint: `pos` is the minimum corner of the square
bounding the base disk; `width` is the base diameter; `height` is the span from
base to tip (the tip is always a point).

```toml
[[cone]]
pos = [-0.45, 4.4, -0.45]
width = 0.9
height = 0.9
material = "metal"
```

### Torus (ring in XZ plane, axis = Y)
```toml
[[torus]]
center = [0.0, 1.9, 0.0]
major = 0.8     # ring radius
minor = 0.22    # tube radius (so total height = 2*minor)
material = "metal"
albedo = [1.0, 0.6, 0.1]
```

`arc = [from, to]` keeps part of the ring, in degrees, its ends closed flat: bent
rails and pipes, handles, round mouldings. The angle counts as `rotate_y` turns
(0 = +X, 90 = -Z). With `rotate_x = 90` the ring stands upright, 0 is right and
90 is up, so `arc = [0, 180]` is a half ring standing on its ends.

### Ring (flat ring in XZ plane, axis = Y)
```toml
[[ring]]
cx = 0.0
cy = 17.0         # middle of its height
cz = 0.0
radius = 13.5     # to the middle of its wall
height = 0.9
thickness = 2.0   # the wall, here from 12.5 to 14.5
material = "diffuse"
albedo = [0.5, 0.45, 0.35]
```

A washer with a square profile: round cornices, ledges, steps, tyres. It is solid
and collides. Without `thickness` it is a hoop with no wall, which does not.
`arc` keeps part of a solid ring, as for the torus: with `rotate_x = 90`, a curved
rib or beam.

Spheres, boxes, cylinders, cones, tori and rings are accelerated by a BVH. Planes,
terrain and water are tested directly.

---

## Lights, flickering lights & sounds

### Point light
```toml
[[light]]
pos = [0.0, 4.0, 0.0]
color = [8.0, 6.0, 4.0]  # per-channel intensity (HDR, can exceed 1)
radius = 0.35            # informational (emitter size)
range = 16.0            # cull distance: beyond it the light + its shadow ray are skipped (0 = infinite)
brightness = 1.0        # scales color (folded in at load; default 1)
specular = false        # optional: no specular highlight from this light (default true)
```
`range` is the key performance/locality knob: a light with `range = 16` only
affects geometry within 16 units, so interior lights vanish (with their shadow
rays) once you walk outside.

`specular = false` drops the light from specular highlights only. It still lights
surfaces diffusely and still casts its shadow; it just grows no Blinn-Phong lobe.
Use it for a light that stands in for something broader than a point — a bounce,
a fill, a sky or moon term. A highlight is the mirror image of the source in the
surface, so a point standing in for a wall's worth of light draws a small bright
dot where there should be a wide dim sheen, and on anything shiny that dot is the
most visible thing in the frame.

### Light flickering (animated cluster)
```toml
[[light_flickering]]
center = [0.0, 0.42, 3.0]
color = [5.5, 2.7, 0.95]  # default warm [3.6,1.7,0.55] if omitted
brightness = 0.25         # default 1
range = 20.0
flicker = 0.75            # flicker depth (default 0.45)
jitter = 0.16             # positional jitter of sub-lights / "dancing shadows" (default 0.16)
max_flicker_distance = 0.2  # cap on how far a sub-light may wander from rest (0 = pinned; omit for uncapped)
speed = 1.0               # flicker speed (default 1)
seed = 0.0                # optional, for deterministic variation
lights = 3                # sub-light count (default 3)
shimmer = 0.0             # heat shimmer above a fire with flame = false, 0-1, sized by flame_scale
```
A bare `[[light_flickering]]` with just a `center` already looks like a fire (all other
fields default). Pair with `objects/campfire.toml` for logs plus light.

### Small flames (candles)
Include `objects/flame.toml` (`height`, `albedo`, `root = 0` to leave the blue root
out) where a candle burns, and give it a `[[light]]` of its own. The game sways
flames within about 9 m of the player. Any sphere or cylinder becomes part of a
flame with `flame_foot = <metres>`: how far the flame's foot lies below the part.

An object with a `[state]` must write the parts out instead, as
`freihaus/objects/candle.toml` does: switching it rebuilds its own file only,
without includes.

### Sound (spatial ambience)
```toml
[[sound]]
sound = "crickets"   # night insects
at = [-9.0, 2.7, 2.0]
gain = 0.32          # default 0.3
radius = 20.0        # default 20; audible falloff radius

[[sound]]
sound = "fan"        # old computer / server-rack hum (attach to server-rack.toml)
at = [0.05, 1.35, 0.3]
gain = 0.14
radius = 5.0
```
Ambient emitters are ray-occluded: a wall between you and the emitter muffles
it (so crickets outside go quiet indoors). Footstep sounds are derived
automatically from the surface you walk on — they are not authored here.

---

## Terrain & water

### Terrain (heightfield)
```toml
[[terrain]]
origin = [-40.0, 0.0, -40.0]
size = [80.0, 80.0]
base = 0.0
detail = 0.35          # fine noise amplitude
detail_scale = 0.12    # fine noise frequency
step = 0.28
grass = "grass"        # textures for the three height/slope bands
rock  = "stone"
snow  = "snow"
slope_lo = 0.32        # below this slope = grass; above slope_hi = rock
slope_hi = 0.68
snow_lo = 7.5          # height where snow begins/ends
snow_hi = 10.5

[[terrain.feature]]    # sculpt hills/valleys/ridges
kind = "peak"          # "peak" or "valley"
pos = [-16.0, -24.0]   # X,Z
height = 12.0
width = 11.0
steepness = 2.0
extend = [3.0, 1.0]    # optional: stretch into a ridge
angle = 0.0            # optional: rotate the feature

[[terrain.pad]]        # flatten a building site into the terrain
center = [16.0, -2.0]  # X,Z
half = [4.9, 5.9]      # inner flat half-extent
level = 0.0            # height offset above natural ground (default)
absolute = true        # set for a fixed world elevation instead
margin = 4.0           # smooth blend ring around the pad
```
Use `[[terrain.pad]]` to give buildings a flat footprint so floors don't poke
through uneven ground. By default `level` is added to the natural terrain height
at the pad center (ideal for reusable object files). Set `absolute = true` when
authoring a scene pad at a specific world elevation.

A scene may have several terrains side by side, each with its own textures. A
terrain with a `[[terrain.zone]]` of paving costs 1-3 ms more than the same stone
as its `grass` texture; `texture_normal_bump = 0.02` gives `grass = "stone_wall"`
relief, that deep. An included file passes its pads and features on to the
terrain of the scene it lands in, but not a terrain of its own: to build on a whole
level, use [`extends`](#composing-scenes-extends).

`follow_terrain = true` on an `[[include]]` sets the object on the ground; `at`'s Y
is then added to that height. With `grid_cell` set, one walks on the ground as it is
drawn, at twice that spacing; without it, at 2.5 m, which is too coarse for hollows
the size of a bomb crater (`scenes/vienna-1950/objects/bomb-crater.toml`).

### Water (circular pool or infinite ocean)
```toml
[[water]]
pos = [0.0, 8.0]       # X,Z center (ignored for infinite ocean)
radius = 5.5           # disk radius; 0 = infinite ocean to the horizon
level = -1.2           # water surface height
mask = true            # clip water over dry land (default true when radius <= 0)
material = "mirror"
albedo = [0.55, 0.70, 0.85]
ripple = 0.05
ripple_animation_speed = 0.6
ripple_direction = [1.0, 0.4]
```

Island landmasses use `[terrain.island]` to fade height to a seabed `floor`
outside `radius` over a smooth `margin`:

```toml
[terrain.island]
center = [0.0, 0.0]
radius = 70.0
margin = 45.0
floor = -12.0
```

---

## Camera & environment

```toml
[camera]
pos = [16.0, 1.6, 16.0]
yaw = 0.0      # radians
pitch = 0.02   # radians

[environment]
sky = "night_stars"             # see Skies; default "clear"
ambient_sky    = [0.035, 0.050, 0.090]  # hemispheric ambient (up)
ambient_ground = [0.018, 0.018, 0.025]  # hemispheric ambient (down)
sun_dir   = [-0.25, -0.82, 0.42]        # direction light travels; normalized at load
sun_color = [0.10, 0.13, 0.20]

# Optional visible sun/moon disc. It is drawn in the sky opposite sun_dir (the
# body sits where the light comes from), so sun_dir must be set. It is purely
# cosmetic — geometry occludes it and it appears in reflections.
[environment.sun]
color = [0.85, 0.90, 1.05]  # disc radiance (values > 1 read as bright/HDR)
size  = 4.0                 # angular diameter in degrees
glow  = 1.0                 # halo strength (omit or 0 -> 1.0; 0-ish for a bare disc)
```
The sky/ambient model is evaluated in the shader. The disc is composited
on top of the selected sky variant; the variants also have their own built-in
sun/moon glow, so for one coherent body align `sun_dir` with the variant's light
or pick a `sky` whose glow you don't mind doubling.

### Fog: `[fog]`

See `scenes/karlskirche/index.toml`, and `scenes/test/fog-shafts.toml` for the
plain test case. A homogeneous medium along camera rays, lit by the level's
lights, with their shadows. Details and costs: [docs/metal-pure.md](docs/metal-pure.md#volumetric-fog-rebuilt-2026-12-27).

```toml
[fog]
density = 0.0035              # extinction per metre; 0 or omitted = no fog
albedo  = [0.92, 0.95, 1.0]   # the medium's colour; default white
anisotropy = 0.45             # Henyey-Greenstein g, -0.95..0.95; positive = beams toward the light
attenuate_lights = true       # default; false fogs only the camera path
lights = 1                    # default; light samples per spot in the air each frame, 1-4
```

All lights count whatever `lights` is; a higher value only makes the haze settle
faster and costs shadow rays. Beams have soft edges in proportion to a light's
`radius`.

Levels joined by portals each keep their own `[fog]`, and it shows through the
portal: a hazy room looks hazy from outside the door.

For one hazy room in a clear level, use `[[fog_box]]`. It travels with its file, so an
included room brings its own air (`scenes/freihaus/gasthaus.toml`):

```toml
[[fog_box]]
pos = [-2.8, 0.06, 0.5]       # lowest corner
size = [19.3, 3.94, 8]
density = 0.06
albedo = [1.0, 0.93, 0.80]    # albedo, anisotropy and lights as in [fog]
anisotropy = 0.5
```

The haze ends sharply at the box, so let walls hide its sides. It dims the view,
not the light in the room. Up to 8 in a level together with those it links to.

### Clay face: `[clay_face]`

Pure Metal only. A sphere-traced SDF head, posed live by `cmd/clayface`
(elsewhere it shows the neutral pose). See `scenes/clayface/stage.toml` and
`plans/clayface-and-capture.md`; the face model's format is
`schemas/clayface-face.schema.json`.

```toml
[clay_face]
pos = [0.0, 1.45, 0.0]   # head origin (middle of the head)
scale = 0.25             # world units per head unit (default 0.25)
yaw = 180                # degrees; 0 faces -Z
face = "../../assets/clayface/face.toml"   # relative to this file; without it nothing is drawn
# albedo = [0.75, 0.45, 0.35]  specular = 0.25  shininess = 24  softness = 0.08
```

---

## Composing scenes: `extends`

A scene can inherit from a base scene and override parts of it:

```toml
extends = "outdoors.toml"   # path relative to this file

[environment]
sky = "sunset"
```

`extends` is used for sky-preset variants (see `scenes/outdoors-*.toml`).

**What a child can override:** `camera`, `environment`, `[[light]]` (replaces
the base's entire light list), and `[[light_flickering]]` (replaces the base's
flickering lights). It may also add `[[include]]` and `[[npc]]` blocks.

**Important limitation:** loose primitive tables (`[[sphere]]`, `[[box]]`, …)
written directly in an `extends` child are **ignored** — only overrides and
includes are applied on top of the base. To add geometry to an extended scene,
put it in a separate file and pull it in via `[[include]]`.

---

## Reusable objects: `[[include]]`

An object is just a scene file written in **local coordinates**. You drop it into
a parent scene with `[[include]]`, which merges all of its primitives after
applying an instance transform:

```toml
[[include]]
file = "objects/staircase.toml"  # path relative to the including file
at = [16.0, 0.0, -2.0]           # where transform_origin lands in the parent
rotate_y = 180.0
transform_origin = [0, 0, 0]     # stairs: pivot at bottom-front corner (file origin)
```

By default `transform_origin = "center"` (omitted in files). `at` is where the
sub-scene bounds center lands. For objects authored at file origin (stairs,
pine trees), set `transform_origin = [0, 0, 0]` on the `[[include]]`.

How it works:
- The object's geometry stays in its local space; the include attaches a
  transform: rotate about `transform_origin`, then translate so that anchor
  lands at `at`. The renderer maps rays into local space and back, so rotated
  composites are exact.
- **Includes nest.** An object can itself `[[include]]` other objects; the
  transforms compose. For example `objects/building.toml` includes
  `objects/otto-wagner-sphere-lamp.toml`, and both compose with wherever the
  building is placed.
- All primitive kinds (spheres, cylinders, cones, tori, boxes, lights,
  flickering lights, sounds) are merged and placed correctly.

Real objects live in `scenes/objects/` — `building.toml`, `staircase.toml`,
`otto-wagner-sphere-lamp.toml`, `tiled-stove-round.toml` are good examples.

### Town houses: `scenes/objects/facades/`

`house.toml` stacks a ground floor, one to six storeys and a top, each in any of
six styles: `baroque`, `biedermeier`, `historicist`, `jugendstil`, `altwien`,
`sachlich`. Its header lists the settings (sizes, bays, door, shops,
balconies, oriel, colours). A style is three files with the same `[props]`:
`<style>-ground.toml`, `<style>-storey.toml` and `<style>-crown.toml`; they share
`window`, `door`, `shopfront` and `roof.toml`.

```toml
[[include]]
file = "objects/facades/house.toml"
transform_origin = [0, 0, 0]
at = [0, 0, 0]
props = { width = 13, bays = 4, storeys = 2, ground = "historicist", s1 = "jugendstil", s2 = "sachlich", crown = "baroque" }
```

**Ways along the front.** `b1`..`b6` give a storey balconies: 0 none, 1 one (at
`balcony_bay`), 2 at every other window, 3 at every window, 4 a gallery along the
whole front. They look different in each style; `balcony_style` borrows another's.
`ledge1`..`ledge6` put a ledge under a storey's windows; 0.5 m is deep enough to
walk on. `stairs = 1` or `2` adds outside iron stairs up to that many storeys; those
storeys need `b = 4` and the house a width of 8 m or more. Keep `ground_h`,
`storey_h` and `shrink = 0` the same from house to house, so the player can jump
from one balcony to the next: the jump clears about 1.4 m up.

`scenes/preview/facade-styles.toml` shows each style, `facade-street.toml` a street.
The houses of `scenes/vienna-1950/` come from `tools/vienna1950/gen.py`, which picks
the styles by quarter. Run it again after changing the streets; do not edit
`blocks.toml` by hand.

A level holds up to 196,608 boxes, cylinders, spheres and rings together, and
32,768 holes.

---

## Parameterized objects

Objects can be parameterized so one file produces variants. Files remain **valid
TOML**; expansion is handled by `internal/sceneparam` before decode.

Pass parameters from the include with an inline `props` table (merged into
`[props]`):

```toml
[[include]]
file = "objects/otto-wagner-sphere-lamp.toml"
at = [14.5, 5.7, -2.0]
props = { stem_len = 2.0, orb_radius = 0.5 }
```

In the object file:

```toml
[props]
stem_len = 1.5
orb_radius = 0.4

[const]
orb_y = '-(stem_len + orb_radius * 0.875)'

[[cylinder]] # stem
pos = [0, '-stem_len', 0]
anchor = [0.5, 0, 0.5]
width = 0.09
height = 'stem_len'

[[sphere]]
center = [0.0, 'orb_y', 0.0]
radius = 'orb_radius'
```

Syntax:
- **`[props]`** — overridable defaults; `props` from `[[include]]` shallow-merge on top.
  Parent `[props]` are **not** inherited by nested includes — only keys listed in the
  include's `props` table are passed. Use expressions like `width = 'width'` to
  pass a parent value explicitly (evaluated in the parent env during expansion).
  Door `panel_file` loads receive the parent's resolved `[props]` unless
  `panel_file_props` is set on `[[door]]` (same semantics as `[[include]].props`).
- **`[const]`** — derived values (`half = 'width / 2'`); evaluated after merge.
- **Single-quoted strings** at use sites — expressions (`pos = ['-half', 0, 0]`,
  `albedo = 'albedo'`). Double-quoted strings and bare numbers are literals.
  Comments may follow any line, expressions included, and may contain
  apostrophes.
- **Comment directives** — `# for i in range(steps)` … `# endfor`, `# let n = i + 1`,
  `# if texture` … `# endif`.
- **String concatenation** — `+` joins when either side is a string, so loops
  can build unique ids: `id = 'id + "_stall_" + i'`.
- **Helpers** — `leg_x(i, off, r)`, `leg_z(i, off, r)`, `ring_lerp(i, n, top, bot)`,
  `floor(x)`, `hash01(seed, i)`, `book_thickness(seed, i, min, max)`,
  `book_cluster_count(seed, width, gap, min_t, max_t)`, `book_cluster_x(seed, i, width, gap, min_t, max_t)`.

Example — staircase steps:

```toml
[props]
steps = 8
run = 0.5
rise = 0.375
width = 1.6

# for i in range(steps)
[[box]]
pos = ['i * run', 0, 0]
size = ['run', '(i + 1) * rise', 'width']
# endfor
```

Files without `[props]`, `[const]`, or `# for` pass through unchanged. Parameterized
files must not contain `{{` (legacy Go templates are removed).

Include `props` are evaluated in the including file, function calls and
comparisons included (`count = 'floor(n / 2)'`, `last = 'i == cols - 1'`).
An expression that does not evaluate there and contains `(` or `=` is passed
on as text instead — that is how runtime actions such as
`on_use = 'toggle(light_on)'` reach the object that uses them.

See `plans/scene-templating-v2.md` and `scenes/objects/staircase.toml`.

### What a state may change cheaply

Using an object with a `[state]` updates it in place, in under a millisecond,
however large the level is. Parts that only some states have (a candle's flame
and light under `# if is_on`) are reserved when the level loads and hidden
while they are not there. This covers all `true`/`false` keys; up to four in one
object are tried in every combination, more than that one at a time.

Some changes still repack the whole level, which takes about 0.3 s on
Karlsplatz and shows as a hitch:

- a part with collision that comes, goes or changes shape: give flames, bulbs
  and other small parts `collision = false`, or use a `[[door]]` with
  `open_when` for something that moves
- a `[[ring]]`, a box's `holes`, arch or face textures, or a part's `shadow`
- objects placed as instances (`office-sunset`'s server room desk lamp)

- On reload the GPU scene buffers rebuild on the swap.

## Bolted doors

`bolt = 1` on a `[[door]]` bolts it on the closed leaf's +Z side, `bolt = -1`
on its -Z side (local axes, so the include's rotation turns it too). From the
other side the prompt reads "BOLTED FROM THE OTHER SIDE" and the door stays
shut; opening it from the bolt's side draws the bolt for good. Use it for
shortcuts that have to be earned: every room behind one needs a second way in.

## Lids

A `[[door]]` with `axis = "x"` or `"z"` is a lid or hatch: it swings about a
horizontal edge, and the axis turns with the object it is in. See
`scenes/freihaus/objects/trunk.toml`.

## State-driven doors

A `[[door]]` with `open_when` follows a `[state]` key instead of the player:
it opens by itself when the key turns true and closes when it turns false,
and has no use prompt. The key is found by name in whichever reactive file
declares it (the first one, if several do), so a door can follow a state that
lives in another object, e.g. a trapdoor that opens when the oven is lit:

```toml
[[door]]
id = "tub_bottom"
kind = "single"
panel_file = "tub-bottom.toml"
hinge = [0, 0.2, 0.4]
axis = "x"
open_angle = 90
open_when = "oven_on"     # [state] key of gas-range.toml
```

## Portals: `[[portal]]`

A live portal (plans/portals.md, phases 1-3) is an opening that shows, and
leads to, another portal's opening. Rays pass through it, up to three portals
deep, so the far side is seen with real parallax, lit by its own lights; a
player walking through comes out of the other end with their facing and
momentum turned to match. Nothing fades and nothing loads at the crossing.

```toml
[[portal]]
id = "tunnel_gate"
pos = [0, 0, 0]
anchor = [0.5, 0, 0.5]
width = 1.6
height = 2.4
link = "../vienna_karlsplatz_1891_night_storm.toml#karlsplatz_gate"
```

- The opening is placed like a `[[box]]` face: `width` by `height` in the local
  XY plane, facing -Z, turned about its centre by `rotate_x/y/z`; include
  transforms move it with its object. `scenes/objects/portal-gate.toml` puts
  one in a stone arch.
- `link = "#id"` joins it to another portal in the same level (a
  non-Euclidean room). `link = "level.toml#id"` (relative to the file holding
  the `[[portal]]`) joins it to a portal in another level, which is then loaded
  alongside as a **cell**: merged 2 km or more along +X from the cells before
  it, terrain included, keeping its own `[environment]` sky and ambient. The
  other level's `[camera]` is ignored; its `[[point]]`s, doors, state and
  lights all come along. Loading either level loads both.
- Going through a portal is going through its plane inside the rectangle,
  from either side. Walking into the front comes out of the other portal's
  front; walking into the back, out of its back.
- Set into a wall, a portal needs the wall open behind it, at least 0.5 m deep
  (an alcove the portal hides): the player's body reaches the wall before their
  eye reaches the opening.
- Limits: at most 8 portals and 4 cells. A level joined as a cell cannot have
  infinite `[[plane]]`s (they would cut through the other cells), nor can a
  level that loads another. Light does not pass through a portal: each side is
  lit by its own lights, and shadow rays ignore the opening. Past three
  portals deep the opening shows its `albedo` (emissive, dark violet by
  default).

## NPCs: `[[npc]]`

An NPC is a character whose animation clips drive a Jolt ragdoll (see
`docs/npc-animation.md`). It walks a patrol or toward a goal, collides with the
world, and its limbs react when pushed or hit by thrown props.

```toml
[[npc]]
rig = "data/rigs/humanoid.yaml"  # rig YAML, relative to the repo root (or absolute)
at = [-1.0, 0.0, 0.0]            # spawn; Y is the feet height (0 = ground under x,z)
speed = 1.0                      # walking speed in m/s; picks the clip blend (idle, walk, jog, sprint)
# Pick one of:
patrol = [[-1.0, 0.0, 0.0], [6.5, 0.0, 0.0]]  # closed loop of waypoints
# goal = [4.0, 0.0, 2.0]                      # walk there once and stop
```

| Field | Meaning |
| --- | --- |
| `rig` | Rig YAML. `data/rigs/humanoid.yaml` is the CC0 Quaternius humanoid. |
| `look` | What the NPC looks like: a file relative to this one, such as `people/guard.toml` (see below). Without it the rig's plain shapes are drawn. |
| `at` | Spawn position. Y is a feet height hint; `0` snaps to the ground. |
| `yaw` | Facing in degrees (0 faces -Z) when there is no patrol or goal. |
| `heading` | Walk direction in degrees; defaults to `yaw`. Without a patrol or goal the NPC walks straight along it at `speed`. |
| `speed` | m/s. `0` with a patrol or goal uses 1 m/s; `0` without one idles in place. |
| `patrol` | Waypoints walked in a loop; pathfinding routes around obstacles and up stairs. Y is a floor-height hint. |
| `goal` | A single target instead of a patrol. Setting both is an error. |
| `target_radius` | Arrival distance for waypoints (m); default 0.75, scaled up for big or fast rigs. |

#### Looks: what an NPC wears

A look is an ordinary scene file of a person standing in the rig's T-pose (feet
at Y = 0, facing -Z, arms along X), made of includes that each name the joint
they move with:

```toml
[[include]]
file = "parts/guard-head.toml"
joint = "head"
at = [0, 1.644, 0]
transform_origin = [0, 0, 0]
```

- Joints are those of the rig: `pelvis`, `spine`, `chest`, `head`, and with `_l`
  or `_r` `upperarm`, `lowerarm`, `hand`, `thigh`, `calf`, `foot`. `_l` is the
  character's own left, at -X.
- `eye_l`, `eye_r`, `lid_l` and `lid_r` hang on the head and turn about the
  origin of their file, so model an eye around [0, 0, 0] looking along -Z. NPCs
  look at the player when they come near and in view, glance around otherwise,
  and blink.
- Everything in a look must hang on a joint, and only boxes, spheres, cylinders,
  rounded cones and tori can. A look does not collide: the rig's shapes do that.
- Give parts nobody would miss the shadow of (buttons, eyes) `shadow = false`; a
  crowd has thousands of them.

`scenes/people/guard.toml` and its parts are written by `tools/people/gen.py`;
change them there. `scenes/preview/guard.toml` shows him.

Ragdolls need the Jolt world (`jolt_physics = true`, the default player config). Without it,
NPCs still animate but have no collision. `scenes/npc-test.toml` is a test
scene with stairs and a throwable office chair. `scenes/preview/humanoid.toml`
is a bright preview scene (`cmd/preview -npc-physics`).

---

## Hot reload

When you pass `-scene <file>` (and/or `-player <file>`), the app watches those
files **and everything they reach** through `extends` and `[[include]]`, and
rebuilds the scene live when any of them changes:

- Editing an included object (e.g. `objects/building.toml`) or its props in the
  parent triggers a reload — the watcher tracks the full dependency set.
- Reloads are polled a few times per second; the camera pose and feature
  toggles are preserved across a reload.
- **Bad edits are safe.** A template error, a TOML syntax error, or an unknown
  material/texture makes the reload fail; the app keeps the last good scene,
  shows a `scene reload FAILED: …` toast, and retries on the next poll. It never
  crashes on a malformed save.
- The GPU scene buffers rebuild on the swap.

Press `0` in-app to hide/show the dev HUD (fps, backend, timings); the reload
toast still appears so you get confirmation while iterating.
`wood`, `brick`, `stone`, `stone_wall`, `cement`, `marble`, `grass`, `dirt`,
`snow`, `wallpaper_navy`, `wallpaper_green`, `wallpaper_rose`, `floral_navy`,
`floral_green`, `floral_rose` (and `none`).

`floral_*` is a wallpaper of vines, leaves, buds and peonies that never overlap,
after Lingdong Huang (see the credits in `README.md`). It is drawn once, as a
seamless 2.4 m tile, when a scene first names it; like `wallpaper_*` it hangs
across x + z and up y, so it suits upright walls.

`texture_normal_map = true` gives `stone_wall`, `tiles`, `parquet_floor`, `wood`
and `brick` a relief that catches the light; the other textures ignore it. The
shape stays flat. `texture_normal_bump` sets the depth, and good values are around
0.01 (left out, `wood` uses 0.01, `brick` 0.016 and the others a very strong 1.0).
On wood the dark rings stand proud and fine fibres run along the grain; bricks
stand out of the mortar, worn ones less. `scenes/preview/wood-bump.toml` and
`scenes/preview/brick-bump.toml` show several depths side by side.

`image(path)` puts a JPEG or PNG on a box, stretched over each face: a painting, a
poster, a map. The path starts at the repo root. The file is cropped round its
middle to the shape of the face and scaled to 1024 x 1024; `albedo` tints it. Use
`texture_front`/`texture_back` for one face only. A missing file gives a dark
placeholder picture and a line in the log, not an error, so a scene can name
pictures that do not exist yet. Up to 48 different files at once.
`scenes/abtei/objects/painting.toml` is a ready-made gilt frame.

`stone_wall` is a natural rubble-stone masonry (irregular rounded stones in
greys/beiges with sandy mortar gaps). It uses triplanar projection, so it keeps
the stone pattern on walls facing any axis and blends smoothly on slanted or
curved surfaces.

## Enumerations
tint by `albedo` and cost nothing to "store". The procedural definitions are
generated on the CPU (`internal/texture`) and ported to the Metal shader.
`diffuse`, `mirror`, `metal`, `glass`, `emit`, `checker`

- `diffuse` — matte (add `reflect`/`texture` to embellish).
- `metal` — glossy reflective; tinted by `albedo`, blurred by `rough`.
- `mirror` — near-perfect reflection.
- `glass` — refraction (tint from `albedo`, `transmit`, `ior`) blended with a
  Fresnel reflection. Set `thin = true` for a single-sheet pane (one transmission).
- `emit` — light-emitting; `albedo` values `> 1` set brightness.
- `checker` — diffuse checkerboard using `albedo` + `albedo2` (planes).

### Textures
`wood`, `brick`, `stone`, `cement`, `marble`, `grass`, `dirt`, `snow`,
`wallpaper_navy`, `wallpaper_green`, `wallpaper_rose`, `floral_navy`,
`floral_green`, `floral_rose` (and `none`).

Plus `image(path)` for a picture from a file (see above). All the others are
procedural (world-space Perlin/fBm), so there are no image files — they
tint by `albedo` and cost nothing to "store". They're CPU/GPU bit-parity
matched.

### Skies
`clear`, `cloudy`, `night_stars`, `night_storm`, `sunset` (default `clear`).

### Sounds (ambient)
`crickets` (attach to trees with `[[sound]]`).

---

## Gotchas

- **Camera angles are radians, rotations are degrees.** Easy to mix up.
- **`extends` children can't add loose primitives** — only override
  camera/environment/lights/light_flickering and add includes and NPCs. Use an include for
  geometry.
- **Box holes should overshoot** the wall thickness so they pierce both faces;
  a hole flush with the face can leave a sliver.
- **Infinite planes** will slice through an open outdoor world — use boxes for
  floors/walls in mixed indoor-outdoor scenes.
- **Object files use local coordinates.** Author them around their own origin,
  then place with `at`/`rotate_*` in the include — don't bake world positions
  into the object.
- **Templated objects aren't standalone-previewable** (see the templating
  tradeoff above).
- **Light `range`** is what keeps interior lights local; without it (or with
  `0`) a light is global and you pay for its shadow rays everywhere.
