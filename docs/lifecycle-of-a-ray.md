# The lifecycle of a ray

**Audience:** anyone curious how a frame of this renderer comes to be:
engineers new to graphics, designers, and readers who know what a ray tracer
is but not what this one does. No shader knowledge is assumed; terms are
explained where they first appear. The last section maps each stage to the
code for those who want to go further.

**Scope:** the pure-Metal backend as the game runs it by default (updated
2026-11-16): 512×320 pixels, soft shadows, shadow reuse, the traced diffuse
bounce denoised by MetalFX, light sampling at bounce hits, and MetalFX
temporal anti-aliasing. Two things a scene can opt into, fog and the clay
face, get a paragraph each. The WGSL renderer (removed 2026-12-27) and opt-in
experiments are left out.

---

## One pixel, one thirtieth of a second

Pick a pixel. Ours looks into the office atrium, at the big tree standing in
the light court of the cubicle pavilion. In roughly 27 milliseconds the GPU
has to decide what colour that pixel is, and do the same for the other
163,839 pixels in the frame, all at once.

A **ray tracer** answers that question by working backwards from the eye.
Light in the real world leaves a lamp, bounces around the room, and a tiny
fraction of it ends up in your eye. Simulating that forwards would waste
nearly all the work on light nobody sees. So we shoot a ray *from* the
camera, through the pixel, into the scene, find what it hits, and then ask:
how much light arrives at that point, and how much of it leaves towards the
eye?

Almost everything below elaborates that question. The whole frame is a
relay of passes, each a small program run on the GPU for every pixel (or
every block of pixels):

```mermaid
flowchart LR
    A[Camera ray<br/>per pixel] --> B[Nearest hit]
    B --> C[Material:<br/>reflect, refract,<br/>or shade]
    C --> D[Direct light<br/>+ shadow rays]
    D --> E[Bounce light<br/>quarter resolution]
    E --> F[Denoise<br/>MetalFX]
    F --> G[Soften shadows]
    G --> H[Anti-alias<br/>MetalFX, over frames]
    H --> I[Tone map<br/>and display]
```

## 1. Birth: the camera ray

The camera is a **pinhole**: a position, a direction it faces, and a field of
view. Each pixel corresponds to one point on an imaginary screen in front of
the pinhole, and the ray for that pixel starts at the camera and points
through that point. Neighbouring pixels get almost parallel rays; the edge
pixels splay out to the field of view.

The GPU runs one small program, a **thread**, per pixel, in tiles of 8×8.
Every thread does the same thing on different data, which is what GPUs are
built for. The threads cannot talk to each other while they trace, so each
pixel's story is told independently until the filter passes near the end.

## 2. Finding what the ray hits

The scene is made of simple shapes: boxes, spheres, cylinders, cones, rings,
plus infinite planes, terrain and water. Our office alone holds about 9,000
boxes and 4,000 cylinders. Testing a ray against every one of them, for every
pixel, would be hopeless.

Instead the shapes are organised into a **bounding volume hierarchy (BVH)**:
a tree of nested boxes. The root box contains the whole scene, its children
split it into regions, and so on down to boxes that hold a handful of shapes.
A ray tests the big boxes first and only descends into the ones it actually
passes through, so it touches a few dozen boxes instead of thousands of
shapes. Apple's ray-tracing API walks this tree for us (in dedicated
hardware on M3 and later; on the M2 we measure on, on the GPU's ordinary
cores); our code only supplies the exact test for each kind of shape ("does
this ray hit this cylinder, and where?").

Repeated objects, such as the pavilion's cubicle clusters, are stored once and
placed many times (**instancing**): the tree holds one copy of a cluster's
geometry and a list of where its copies stand. The planes, terrain and water,
which have no edges for a box to bound, are tested separately.

So is the **clay face**, when a scene has one: a head described not by shapes
but by a *distance function*, a formula that says how far any point is from
the surface. The ray creeps along by that distance until it touches
(**sphere tracing**), and the result competes with the tree's nearest hit.

There are two kinds of question a ray can ask the tree:

- **Nearest hit:** what is the *first* thing along this ray? Camera rays,
  reflections and refractions ask this.
- **Any hit:** is there *anything* between here and there? Shadow rays only
  need a yes or no, so they can stop at the first obstacle they find, which
  makes them much cheaper.

## 3. The ray tree: what the surface does to the ray

When the ray hits something, the material decides what happens next.

| Surface | What happens |
|---|---|
| Nothing (sky) | The ray picks up the sky's colour, plus the sun or moon disc. Done. |
| Emissive (a lamp, a neon ring) | The surface's own glow is added. Done. |
| Mirror or metal | One reflected ray continues, tinted by the metal's colour. |
| Glass | It splits: part reflects, part refracts (bends through). The split follows the **Fresnel** equations, which is why a window reflects strongly at a grazing angle and is nearly clear head-on. |
| Matte (most things) | Lit directly (section 4). A glossy finish, such as polished marble, additionally sends off a reflected ray. |

Each continuing ray carries a **throughput**: how much of its eventual light
still reaches the pixel. A ray that has bounced off a dim metal and passed
through two panes of glass carries only a fraction of the original weight.
Once a branch can contribute less than a set threshold it is dropped,
because nobody could see the difference. The pending rays wait on a small
stack (at most six at a time; the busiest scene we have measured needs five),
so a pixel's rays form a little tree rather than a single line.

Blurry reflections are expensive, because blur means averaging many slightly
different directions. Two tricks keep them affordable. Within each 2×2 block
of pixels only one, the "lead", traces a rough surface's reflection; the
other three borrow it when the blur is wide enough that nobody can tell. And
the reflection is traced sharp and blurred afterwards, in screen space, by an
amount that matches the surface's roughness and distance.

## 4. Lighting a surface: direct light and shadow rays

When the ray lands on a matte surface (in our example, a leaf on the tree's
crown) we need the light arriving there. It comes in three parts.

**Ambient.** A gentle, constant fill authored per scene ("the sky is bluish,
the ground is warm"), modulated by a pre-baked **ambient occlusion** volume
that darkens creases and corners. It stops anything from going pitch black.
When the traced bounce (section 5) is on, the bounce replaces most of this
guess with measured light.

**Direct light from each lamp.** The scene keeps a 3D grid over all lights,
listing for every cell the lights that can reach it, so a point only
considers lamps in range. For each lamp the shader computes how much light
would arrive if nothing were in the way: brightness falls off with distance,
spotlights only light inside their cone, and a surface facing away from the
lamp gets nothing.

**Shadows.** Then comes the expensive question: *is* anything in the way? To
find out, the shader fires a **shadow ray** from the surface towards the lamp.
If it hits something first, the lamp's light is blocked; if it passes through
glass, it is dimmed instead. Our tree pixel sits within reach of several
ceiling panels, uplights and the two spotlights in the tree bed, and each one
can need its own shadow ray.

Shadow rays are most of the ray traffic in a lit interior. In the court-tree
view, without the savings below, a frame would cast over a million of them,
about six per pixel. Three ideas keep that in check:

1. **Skip shadows nobody would see.** Before tracing, the shader asks
   whether this lamp's shadow could visibly change the pixel at all, measured
   in the final 0–255 display levels against the light already gathered. A
   faint lamp on an already bright surface cannot, so its shadow ray is
   skipped. (At the camera's own hit, with soft shadows on, every lamp is
   still traced, because the shadow filter below needs the full record.)
2. **Remember last frame's answers (shadow reuse).** In a still scene, the
   shadow ray from this point to that lamp gives the same answer frame after
   frame. Each pixel stores the answers for up to eight lamps, carries them to
   the next frame by working out where the same point now lands on screen, and
   only re-traces when something could have changed: the point is new, a
   moving object crossed the ray's path, or a shadow edge passes nearby. Every
   tile also re-traces everything once in eight frames, so no stale answer can
   survive for long. In the court view this removes more than half of all
   shadow rays.
3. **Pick one lamp at bounce hits.** See section 5.

**Soft shadows.** A real lamp has a size, so its shadow has a soft edge (the
**penumbra**) that widens the further the shadow falls from the object that
casts it. Tracing many shadow rays per lamp to capture that would be costly.
Instead the camera's hit records, per pixel, how much light was blocked and
how far away the blocker was. After all pixels are traced, a filter pass
blurs each shadow edge across the screen by exactly the width physics says
the penumbra should have: narrow where a chair leg meets the floor, wide
where the crown's shadow lands on the slab far above it.

## 5. The bounce: light that arrives indirectly

Direct light alone looks harsh: the underside of a deck lit only by the
ambient constant reads as flat and grey. In reality it glows with light that
has bounced off the floor below. Capturing that **indirect light** is what
makes the pavilion's slabs, the shaded side of the crown and the corners of
the restrooms look right.

The renderer traces **one bounce**:

1. **Gather, at quarter resolution.** For each 2×2 block of pixels, one
   sample point fires a ray in a random direction away from the surface,
   favouring directions close to the surface's normal (cosine weighting,
   which matches how a matte surface receives light). That is about 18,000
   rays a frame, including a margin just outside the screen so the edges have
   history when the camera turns.
2. **Shade the bounce hit.** Wherever that ray lands (say, the floor under
   the tree) the shader computes the *direct* light there, exactly as in
   section 4, and sends it back as the light this bounce delivers.
3. **Light sampling.** At that bounce hit, tracing a shadow ray to every lamp
   in reach would be wasteful: the result is going to be averaged and
   smoothed anyway. So the shader offers every lamp worth a shadow to a
   lottery, with each lamp's chance proportional to how much light it would
   deliver unshadowed, and traces only the winner's shadow. The winner's
   contribution is then scaled up to stand in for all the candidates. On
   average this gives exactly the same answer as tracing every lamp (the
   estimate is **unbiased**), it costs one shadow ray however many lamps
   there are, and, because each lamp's chance matches its brightness, no
   single draw can come out wildly too bright. In the court view it saves
   about 6 ms per frame (33 → 27 ms) with no visible change.

One random ray per four pixels is a very noisy estimate: on its own it looks
like grain. Turning it into smooth light is the job of the next passes.

**Denoising.** Apple's **MetalFX** temporal denoiser blends each frame's
noisy estimate with what it saw in previous frames, using motion to line the
frames up. Two passes of our own help it. One detects when the lighting
itself changed (a lamp switched on), so old history is dropped instead of
smeared. The other keeps a longer running average where the view is steady.
Finally the quarter-resolution light is scaled up to full resolution,
borrowing only from samples on the same surface so it does not bleed across
edges, and multiplied by the surface's own colour. The surface colour was
taken out before denoising so the denoiser only has to smooth light, not
texture.

## 6. Edges: anti-aliasing over time

A single ray per pixel makes jagged edges: a pixel is either the railing or
the floor behind it, never a mix. Rather than tracing several rays per pixel
in one frame, the renderer spreads them over many frames. Each frame the
camera ray passes through a slightly different point inside its pixel,
following a fixed 32-frame pattern, so over time every pixel samples its
whole area. MetalFX's **temporal anti-aliasing** then blends each frame with
the frames before it, using depth and motion (including that of moving
objects) to line them up, and the edge comes out as a smooth mix.

The bounce's sample points follow the same offset, so the indirect light does
not flicker with it. Dither and quantisation (section 7) run only after
MetalFX, which would otherwise average the dither away as noise.

Key 7 switches to the older **adaptive anti-aliasing**: a classification
pass finds pixels on an edge (a jump in brightness, or a different object
from the neighbours) and only those trace an extra ray within the frame.
It needs no history from earlier frames, so motion cannot smear it.

## 7. The final pixel

**Fog, if the scene asks for it.** A scene with a `[fog]` table fills the air
with a thin medium. A separate pass, at quarter resolution, walks each camera
ray through it, adding light the fog scatters towards the eye (with shadows,
so lamps cast visible beams) and dimming what lies behind. The result is laid
over the pixel before anything below. No shipped scene uses it yet.

Everything so far is **linear light**: physical quantities that can be far
brighter than a screen can show (a sunlit pane, a bare bulb). Two steps turn
that into a displayable colour:

- **Tone mapping** compresses the range with a filmic curve (an ACES-style
  fit) that rolls highlights off gently instead of clipping them, then
  applies display gamma.
- **Quantisation** reduces each channel to 8 bits, with a small ordered
  dither so smooth gradients do not band. The retro colour modes (key 5)
  quantise much further on purpose.

The packed pixel is written to the frame, which is handed to the window.
When the GPU needs more than a sixtieth of a second per frame, MetalFX
**frame interpolation** can synthesise an in-between frame from depth and
motion, so motion stays smooth at a lower render rate.

Meanwhile the CPU is already preparing the next frame (camera, physics,
anything that moved) and queues it before this one is finished, so the GPU can
go straight on. That is **pipelining**.

## A frame in numbers

The court-tree view of office-sunset, 512×320, on the game's default settings
as they were on 2026-10-06 (adaptive AA then, not MetalFX AA; not re-measured
since):

| | per frame |
|---|---|
| Pixels, one camera ray each | 163,840 |
| Bounce rays (quarter resolution plus margin) | ~18,000 |
| Shadow rays actually traced | ~377,000 (about 2.3 per pixel) |
| Shadow rays without reuse and light sampling | ~1,050,000 |
| GPU time | ~27 ms |

Most of the frame's cost is not the camera rays, nor even the bounce rays,
but the shadow rays the lamps ask for: that is where reuse and light sampling
pay. A lamp is cheap to place and expensive to light by, which is why the
pavilion's lamps have short, deliberate ranges.

## Where each stage lives

For readers who want to follow along in the code (`internal/metal/msl/`
unless noted):

| Stage | Where |
|---|---|
| Pass order and which passes run | `internal/metal/pure.go` (`chain`), `internal/metal/kernels.go` (`enabledChain`) |
| Camera ray, per-pixel entry point | `trace_main.h`: `trace_main`, `pixel_ray_dir` |
| Nearest hit and the hardware BVH | `bvh.h`: `rt_nearest`; shape tests in `intersect.h` |
| The ray tree and materials | `trace.h`: `ray_color`; stack size `MAX_SEGS` in `trace_decl.h` |
| Direct light, the gate, shadow rays | `shade.h`: `shade_diffuse`, `add_point_light_raw`, `shadow_blocker_t` |
| Shadow reuse | `shade.h`: `sv_*`; host side `internal/metal/shadowreuse.go`; [plan](../plans/shadow-visibility-reuse.md) |
| Soft-shadow filter | `shadow_filter.h`: `shadow_pack`, `shadow_radius_*`, `shadow_soften_*`; [soft-shadows.md](soft-shadows.md) |
| Bounce gather and resolve | `metalfx.h`: `bounce_quarter`; `trace.h`: `bounce_gather`; `bounce.h`: `bounce_resolve`; [metal-pure.md](metal-pure.md) |
| Light sampling at bounce hits | `light_sample.h`, `light_sample_decl.h` |
| Clay face (sphere tracing) | `clay.h`, `clay_decl.h`; host side `internal/metal/clay.go`, `internal/clay` |
| MetalFX anti-aliasing | jitter in `trace_main.h`: `trace_main`; `metalfx.h`: `fi_gbuffer`; `post.h`: `taa_post`; the scaler in `metal.m`; [metal-pure.md](metal-pure.md#metalfx-aa-2026-101314) |
| Adaptive anti-aliasing (key 7) | `aa.h`: `aa_classify`, `aa_resolve`, `supersample_edge` |
| Fog | `fog.h`: `fog_march`; host side `internal/metal/fog.go`; [metal-pure.md](metal-pure.md#volumetric-fog-2026-10-19-temporal-fix-2026-11-05) |
| Tone mapping and output | `math.h`: `tonemap`; `post.h`: `write_pixel`, `taa_post` |

Related reading: [metal-pure.md](metal-pure.md) (what runs today, and how it
got there), [restir-gi.md](restir-gi.md) (an opt-in alternative for the
bounce), [soft-shadows.md](soft-shadows.md). [ray-tracing.md](ray-tracing.md),
`bvh-traversal.md` (removed) and [light-culling.md](light-culling.md)
describe the WGSL renderer that came before.
