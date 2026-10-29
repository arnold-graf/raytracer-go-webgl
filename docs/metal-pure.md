# The pure-Metal backend

**Status:** built, at parity with the naga Metal backend, **~5% faster** on an
identical image, pipelined in the game. **The game's default backend since
2026-10-03** (`-backend puremetal`; without a ray-tracing capable Mac, and with
no `-backend` given, it falls back to `auto`). `-puremetal` in `gpuprof`.

MetalFX on the whole frame **failed its gate** (below) and has been removed.
MetalFX on the diffuse bounce alone, gathered at quarter resolution, is this
backend's bounce denoiser (`RAYTRACER_METALFX=3`, the default; `=0` is SVGF).
**Only this backend has it.** The naga Metal and WebGPU backends ignore
`RAYTRACER_METALFX` and always run the full-resolution SVGF bounce, and so does
the game under `-backend auto`, `metal` or `webgpu`. The same goes for frame interpolation and
ReSTIR GI.

**Removed experiments.** Everything below still describes what was tried and
measured, but the code is gone. `git show <commit>:<path>` brings back any file.

| Experiment | Flags | Why it went | Section |
|---|---|---|---|
| Our own accumulator in front of MetalFX (`fx_quarter_history`) | – | MetalFX filtered less when handed a quieter input, and history fed into it ghosted. Last in `3957c2f2` | [Hot spots, swim…](#quarter-resolution-bounce-hot-spots-swim-and-our-own-accumulator) |
| Noise-driven ray target | `RT_FXQ_NOISE` | No frame budget: the night villa ran nearly every sample at 4× rays (+14 ms). Last in `3957c2f2` | [Rays where the bounce is noisy](#quarter-resolution-rays-where-the-bounce-is-noisy) |
| Two running means split by frequency (`fxq_blend`, `fxq_split`) | `RT_FXQ_BAND` | Replaced by MetalFX alone with decorrelated samples, then `fxq_stab`. Last in `3957c2f2` | [Two running means](#quarter-resolution-two-running-means-split-by-frequency) |

The rest went on 2026-10-02 and last existed in commit `b09388ca`:

| Experiment | Flags | Why it went | Section |
|---|---|---|---|
| MetalFX on the whole frame (denoiser + TAA, trace_main's `FX_MODE` variant) | `RAYTRACER_METALFX=1`, `-metalfx`, `RT_FX_BYPASS`, `RT_FX_EXPOSURE` | Failed its gate: 3× worse fidelity than SVGF, and a second trace_main compile at every startup and specialization | [MetalFX denoising](#metalfx-denoising-built-measured-failed-its-gate) |
| MetalFX temporal AA alone | `RAYTRACER_AA_TEMPORAL`, `-taa` | Needed the same `FX_MODE` compile; never adopted | [Spatial and temporal AA](#spatial-and-temporal-aa-separately) |
| MetalFX on the full-resolution bounce | `RAYTRACER_METALFX=2`, `-metalfx-bounce` | Superseded by the quarter-resolution mode | [Bounce only](#bounce-only-the-scope-was-not-the-problem) |
| World-space irradiance cache | `RT_FXQ_CACHE`, `RT_FXQ_DETAIL`, `RT_FXQ_SEED`, `RT_FXQ_LIFE`, `RT_FXQ_STATS`, `RT_FXQ_DUMP` | Looked worse in the app; opt-in since 2026-10-01 | [World-space cache](#a-world-space-irradiance-cache-after-solari-bevy-0-17) |
| SVGF temporal gradients, guard band, quarter gather | `RT_SVGF_GRAD`, `RT_SVGF_GUARD`, `RT_SVGF_QUARTER`, `RT_SVGF_Q_LEN` | SVGF still sparkled, ghosted and ran slower than MetalFX in the app | [SVGF takes over…](#svgf-takes-over-the-quarter-paths-strengths-2026-10-02-removed) |

What stays in pure Metal: plain SVGF (`RAYTRACER_METALFX=0`, at parity with
WGSL), the quarter-resolution MetalFX bounce with `fxq_grad` and `fxq_stab`,
ReSTIR GI on that bounce (opt-in, `RT_GI`; [restir-gi.md](restir-gi.md)), and
frame interpolation.

## The quarter-resolution bounce today (2026-10-03, light sampling 2026-10-06)

The sections below are a lab notebook in date order, and several describe
designs that were later removed. This is what runs now, per frame, with the
bounce on (key 8; the game starts with it on since 2026-10-03):

| Pass | What it does | Settings (defaults) |
|---|---|---|
| `trace_main` | Full resolution: primary hit, direct light, reflections, the `ShadowAux` record. No gather in this mode. | |
| `fxq_grad` | Replays one kept sample per 4×4 tile from last frame; the difference is pure lighting change. | `RT_FXQ_GRAD=0` turns it off |
| `bounce_quarter` | One sample per 2×2 block (always the top-left pixel), cosine rays, spread 1. Builds the low-resolution G-buffer. Also traces stand-ins for emissive or glass holes, and a guard band off-screen. Each bounce hit traces one shadow ray, for a light picked by its contribution (`light_sample.h`, since 2026-10-06). | `RAYTRACER_BOUNCE_RAYS` (1), `RT_FXQ_GUARD` (16), `RT_FXQ_RES` (4), `RT_FXQ_SPREAD` (1), `RAYTRACER_BOUNCE_GLASS` (1), light sampling: key L / `RAYTRACER_BOUNCE_LS` (1), `RT_BOUNCE_LS=0` forces off |
| `gi_temporal`, `gi_pair`, `gi_spatial`, `gi_dup` | ReSTIR GI on the quarter samples. Off unless `RT_GI` is set. | see [restir-gi.md](restir-gi.md) |
| MetalFX | Temporal denoiser at quarter resolution, 1:1 (no upscale). | |
| `fxq_stab` | Running mean of MetalFX's answer per texel; the gradient cuts its history. | `RT_FXQ_STAB` (16), `RT_FXQ_STAB_MOVE` (8), `RT_FXQ_STAB_CLAMP` (1) |
| `bounce_resolve` | Upsamples 2×, only from samples on the same surface (`fx_quarter_upsample`), remodulates albedo, adds to the frame. | |
| `fi_gbuffer`, frame interpolator | Interpolated frames, on automatically when the GPU takes more than 16.7 ms per frame. | key 3 |

**Audience:** whoever edits shaders next, and whoever decides when to flip the
default.

---

## What it is

The same megakernel and filter chain as [metal-backend.md](metal-backend.md),
with the shader written in MSL instead of generated from WGSL:

| | naga backend (`-metal`) | pure backend (`-puremetal`) |
|---|---|---|
| shader source | `shaders/modules/*.wesl` | `internal/metal/msl/*.{h,metal}` |
| build | link.sh → naga → mslpatch → mslbind | `internal/metal/genpure.sh`: `xcrun metal`, nothing else |
| buffers | 30 bind slots per kernel, at the 31 limit | one argument buffer, `struct Scene` |
| traversal | Apple's intersector, spliced in | Apple's intersector, written in place |
| packer, buffers, acceleration structures, refit | shared | shared |

Everything outside the shader is the same code: `webgpu.Packer`, `mtl_alloc`
and `mtl_write`, the acceleration-structure build and refit in `metal.m`. The
backend is a second mode of `internal/metal`, not a second package, so the refit
lessons in [metal-backend.md](metal-backend.md) apply unchanged.

**The msl/ files are the source now.** Editing a `.wesl` changes the WGSL and
naga backends and not this one. Until the default flips, a shader change is made
twice.

## Parity

Against the naga Metal backend, through the same `gpuprof` path so frame
sequencing is identical:

| | pixels differing by ≥8 | max |
|---|---|---|
| office-sunset colonnade | 0 | 0 |
| colonnade, `-bounce 2` | 0 | 0 |
| outdoors-night-villa | 1 | 8 |
| villa, `-bounce 2` | 3 | 9 |
| default.toml | 0 | 0 |
| server room, `-bounce 2` | 0 | 0 |

Before the intersector went in, the port ran the software BVH and was compared
against the **WGSL** backend instead -- same algorithm on both sides, so any
difference had to be a porting bug. The colonnade came out bit-exact. That
two-step order is what made the porting bugs findable: each comparison had one
variable.

A trap in that comparison, worth knowing before reusing it: `gpuprof`'s WGSL
path renders one more frame before dumping than the Metal path does. With the
temporal bounce on, the two dumps are a frame of history apart and differ by
~5%. Pass the Metal side one more `-frames` to line them up.

## Cost

Interleaved, three rounds, 512×320, `pack + accel + dispatch + readback`:

| | naga | pure, straight port | pure, now |
|---|---|---|---|
| colonnade | 15.7–15.9 ms | 14.7–14.8 ms | 14.9–15.1 ms |
| villa | 12.2–12.4 ms | 11.3–11.4 ms | |

On a bit-identical frame, so this is not a smaller frame. The straight port was
7% faster; carrying the MetalFX code, even compiled out, it is 5%. Neither
figure is attributed further. The candidates for the first are what the pure
build does not carry: naga threads every buffer and every private global through
every call as a parameter, and backs each runtime array with a bounds check
against a size table. The ~2% residual since is unexplained: the function
constant below removes the MetalFX code from the ordinary pipeline, and gating
the tag inheritance as well changed nothing measurable. The pre-FX sources were
not snapshotted, so it has not been A/B'd.

## Pipelining

`SetPipelined(true)`, the WebGPU backend's scheme: `Render` submits this frame
and returns the previous one, so the GPU renders while the game updates and
draws. Enabled in `main.go` for both Metal backends; off for tests, `gpuprof`
and preview, which want same-frame results.

The ordering is the safety argument. `Render` **collects frame N−1 before
packing frame N**: the buffers are shared storage written in place, and a refit
updates acceleration structures in place, so nothing may be written while the
previous frame can still read it. The overlap this buys is the GPU against the
rest of the game loop, not against packing -- packing overlapping too would need
double-buffered uploads.

`gpuprof -pipelined -cpu-ms N` stands in for the game loop with a sleep:

| CPU between frames | synchronous | pipelined |
|---|---|---|
| 5 ms | 21.5 ms | **15.1 ms** |
| 10 ms | 26.9 ms | **15.1 ms** |

The saving is min(CPU time, GPU time) per frame. What the game actually spends
on the CPU per frame has not been measured, so the in-game number is not known.
A drained pipelined frame is bit-identical to a synchronous one.

### Moving bodies get their own acceleration structure (2026-10-06)

Pipelining hides the GPU behind the game loop, not behind `Render`'s own CPU
work, and that work used to scale with the whole scene whenever anything moved.
Holding a bottle in office-sunset cost, per frame, with the GPU idle:

| | pack | accel sync | frame |
|---|---|---|---|
| nothing moving | 0.1 ms | 0 | |
| holding a bottle (app, `RAYTRACER_FRAME_LOG=1`) | 2.9 ms | 3.5 ms | 27.6 ms at 19.8 ms GPU |

A transform update refit the whole software BVH on the CPU, re-uploaded every
primitive, blocker and node, rebuilt the leaf lists of every Metal structure,
refit all of them and waited for it. The pure shaders never read the software
BVH, so all of it bought nothing but the refit of the one moved body.

Now (`Packer.SetMetalTracing`, on for the pure backend only):

- the packer skips the CPU BVH refit and uploads only the moved primitives, as
  offset writes (`Frame.Writes`, `mtl_write_at`);
- dynamic bodies' primitives live in a structure of their own, the last
  geometry and blocker BLAS under an identity instance after every placement
  (`webgpu.AccelPackSplit`). `rt_nearest` maps that instance, one past
  `inst_count`, to "no template";
- a transform-only frame bounds just those primitives (`AccelDynamicLeaves`)
  and refits that pair and the two top levels (`mtl_accel_refit_slot`). The
  static structure is built once per scene change and left alone. A body that
  gains or loses a primitive falls back to a full build;
- shadow reuse's invalidation reads moved boxes from the dynamic structure as
  it did from the static one (`svMoved`).

gpuprof with the server room's cupboard doors swinging (`-door-toggle-at 1`,
60 frames, means over all frames):

| | pack | accel | still scene |
|---|---|---|---|
| before | 2.53 ms | 3.48 ms | 0.13 / 0 |
| after | 0.67 ms | 1.19 ms | 0.13 / 0 |

A bounce-off frame mid-swing is bit-identical before and after (0 of 163,840
pixels). What remains of the accel time is mostly the synchronous wait on the
small refit's command buffer; encoding it into the frame's own command buffer
would remove that, and double-buffering the uploads would overlap the rest with
the GPU. The naga backend keeps the old path.

## MetalFX denoising: built, measured, failed its gate

[metal-transition.md](metal-transition.md) milestone 0: replace the bounce's
temporal and a-trous filters and adaptive AA with `MTLFXTemporalDenoisedScaler`
at 1:1, and keep it only if it beats them **in motion** at a cost worth paying.

(Removed 2026-10-02; see the table at the top. It was `gpuprof -puremetal
-metalfx` and `RAYTRACER_METALFX=1` in the game.)

### Result

Colonnade view, backing away at walking pace, 16×16 low-frequency RMS in linear
radiance (`tmp/ghost_stat.py`), against a **pipeline-neutral ground truth**: 64
raw, jittered, unfiltered frames averaged -- a supersampled render that favours
no reconstruction method.

| | still | moving | ghosting | cost |
|---|---|---|---|---|
| today (SVGF + adaptive AA), 2 rays | **0.90** | **1.01** | +12% | 17.7 ms |
| MetalFX, 2 rays | 4.11 | 4.08 | −1% | 16.2 ms |
| MetalFX, 4 rays | 3.09 | 3.21 | +4% | 18.5 ms |

MetalFX has essentially **no ghosting** -- the moving error equals the still
error -- and loses on fidelity by 3× at equal cost. It fails the gate.

The ground truth matters to that verdict. Measured against a reference rendered
by today's own pipeline, MetalFX looked 7× worse; that reference shares today's
supersampled AA and is biased toward it on every edge in the frame.

### Why it loses

- **It removes energy at the ray counts this renderer can afford.** On the
  floor, its input is unbiased (−0.19%) and its output 4.3% dark. The loss tracks
  noise exactly -- no stochastic bounce −0.2%, 2 rays −4.3%, 8 rays −0.3% -- so
  it is outlier rejection clamping the 2-ray bounce's bright tail, which is real
  light. Fixed exposure and describing the floor as pure diffuse both leave it.
- **It darkens small bright features and silhouettes.** The worst blocks are the
  sunlit opening (29 levels dark) and the column bases against the floor. A
  fixed exposure of 0.3 helps (highlight −20, RMS 2.69), but a fixed value would
  be wrong at night, so auto stays.
- **It processes the whole frame, and only one term is noisy.** This explains
  the *blur*, and only the blur -- see the next section. It was first written
  down as the structural reason for the whole loss, and the bounce-only
  experiment showed that was wrong: the error is the denoiser on the bounce.

### Bounce only: the scope was not the problem

(Removed 2026-10-02, superseded by quarter resolution.) Tried 2026-09-28: the
denoiser on the diffuse bounce alone, in place of its
SVGF filters (`RAYTRACER_METALFX=2`, `gpuprof -metalfx-bounce`). `fx_bounce_in`
hands it the held-out raw bounce with its own albedo and normal where the
temporal kernel would have run, and `bounce_resolve` adds its output back. No
jitter, so everything else is the ordinary frame: with the bounce off it is
bit-identical to the normal path.

Colonnade against a ground truth built in the same batch; errors are the usual
low-frequency RMS, light is mean radiance against the ground truth:

| | still | backing | turning | light, frame / floor | sharpness | cost |
|---|---|---|---|---|---|---|
| 1 ray, SVGF | **1.02** | **2.71** | **3.35** | −0.3% / −1.3% | 1.36 | **16.8 ms** |
| 1 ray, MetalFX | 7.22 | 7.77 | 7.31 | −4.6% / **−11.2%** | 1.26 | 18.9 ms |
| 2 rays, SVGF | **0.90** | **1.01** | 3.10 | −0.1% / −0.5% | 1.36 | **17.5 ms** |
| 2 rays, MetalFX | 3.25 | 3.54 | 3.13 | −1.8% / −4.7% | 1.34 | 20.1 ms |

Scope fixed the blur: sharpness came back to within 1.5% of SVGF at 2 rays,
against 1.13 when the denoiser filtered the whole frame. It did not fix the
error, which barely moved (3.25 against 4.11 whole-frame at 2 rays). The error
belongs to the denoiser on a low-sample signal: its outlier rejection removes
real light, **11% of the floor at 1 ray**, the game's default. And it is
slower, because it needs every pixel gathered -- half rate would feed it zeros
-- and its passes cost more than the SVGF kernels they replace.

**That table was first read as "SVGF wins on every measure except turning", and
the reading was wrong.** Played, this mode has almost no motion artifacts with
the bounce on, where the SVGF bounce ghosts, at about the same perceived
quality. The table says so too, once the error motion *adds* is separated from
the constant bias every MetalFX column carries (its light loss):

| error added by motion | backing | turning |
|---|---|---|
| 1 ray, SVGF | +1.69 | +2.33 |
| 1 ray, MetalFX | +0.55 | **+0.09** |
| 2 rays, SVGF | +0.11 | +2.20 |
| 2 rays, MetalFX | +0.29 | **−0.12** |

So the trade is: **no ghosting**, against a static light loss (4.7% on the floor
at 2 rays, 11% at 1) and cost. Absolute error against a ground truth mixes the
two and hides the one that matters most in play -- worth remembering for any
temporal method.

Cost, split (colonnade, interleaved):

| | SVGF half-rate (today) | SVGF, every pixel | MetalFX |
|---|---|---|---|
| 1 ray | 16.7 ms | 17.6 ms (+0.9) | 18.9 ms (+1.3 more) |
| 2 rays | 17.4 ms | 18.8 ms (+1.4) | 20.1 ms (+1.3 more) |

Half of it is gathering every pixel: MetalFX cannot take half-rate input,
because skipped tiles would reach it as zeros. Part of the rest was running the
MetalFX variant of `trace_main`, built for whole-frame reconstruction (jitter,
surface replacement, a full G-buffer). The mode now runs the ordinary
`trace_main` and `fx_bounce_in` builds depth and motion from `ShadowAux` --
without jitter the hit is `cam + dir × depth` exactly. Same quality, **+1.8 /
+2.4 ms** over today at 1 / 2 rays instead of +2.2 / +2.7.

The structural way to close the rest: gather the bounce at quarter resolution
with a rotating 2×2 sample position, and let MetalFX upscale it 2× -- the
rotation is exactly the jitter its temporal upscaling expects, the scaler costs
0.62 ms at 256×160 against 1.12 at 512×320, and irradiance is the one term
that is low-frequency enough to live at quarter resolution. Remodulating with
full-resolution albedo keeps texture detail sharp. The risk is light bleeding
about a pixel across silhouettes, since the upscaler sees only low-resolution
edges.

### Quarter resolution: ghost-free at today's cost

Built 2026-09-28 (`RAYTRACER_METALFX=3`, `gpuprof -metalfx-bounce-quarter`).

- **The gather moved out of `trace_main`** into `bounce_quarter`, one thread per
  2×2 block. Gathering one pixel in four inside `trace_main` would leave every
  SIMD group waiting on its gathering lanes (per-pixel half rate saved 13% where
  per-tile saved 37%, [diffuse-bounce.md](diffuse-bounce.md)). It rebuilds the
  hit from `ShadowAux` -- `cam + dir × depth`, shading normal, albedo -- and
  writes the low-resolution G-buffer in the same pass.
- **The sampled pixel rotated** through (0,0), (1,1), (1,0), (0,1) by frame; its
  offset from the low-resolution pixel's centre, ±0.25, is what MetalFX was told
  as jitter. The camera ray is not jittered. (Replaced; see the revision below.)
- **Colour is irradiance, albedo white**; `bounce_resolve` remodulates with
  full-resolution albedo.
- A second denoiser instance, 256×160 → 512×320, on its own quarter-resolution
  inputs, which the host swaps into the scene's G-buffer slots in this mode.
- `bounce_quarter` traces, so it is a tracing kernel with intersection tables.
  Declared as a plain one, `rt` was null, every bounce ray missed, and the whole
  bounce rendered as sky -- with no error anywhere.

Colonnade, ground truth from the same session, scene checked unchanged:

| | still | motion adds: backing / turning | floor light | sharpness | cost |
|---|---|---|---|---|---|
| 1 ray, SVGF (today) | **1.02** | +1.69 / +2.33 | −1.3% | 1.36 | 16.5 ms |
| 1 ray, MetalFX full-res | 7.37 | +0.61 / +0.11 | −11.2% | 1.24 | 18.5 ms |
| 1 ray, MetalFX quarter | 4.56 | **+0.21 / −0.27** | −3.2% | 1.39 | 16.7 ms |
| 2 rays, SVGF | **0.90** | +0.11 / +2.20 | −0.5% | 1.36 | 17.3 ms |
| 2 rays, MetalFX full-res | 3.31 | +0.40 / −0.04 | −4.7% | 1.32 | 19.7 ms |
| 2 rays, MetalFX quarter | 4.16 | **+0.18 / −0.14** | −1.2% | 1.44 | **17.1 ms** |

**Cost is at parity with today** (+0.2 / −0.2 ms), against +2.0 / +2.4 for full
resolution, and the motion penalty stays near zero. It also **loses far less
light** than full resolution -- 3% of the floor at 1 ray against 11%: denoising
irradiance under white albedo evidently triggers less outlier rejection than
denoising albedo-weighted radiance.

The still error is higher than both, and it is **all at contact edges**: the
eight worst blocks sit around the column bases, up to 32 levels dark; SVGF's
worst block anywhere is 3.8. That is the predicted bleed. Where a column meets
the floor, irradiance changes sharply, and the upscaler reconstructs it from
quarter-resolution edges, so the plinths come out duller and flatter than the
ground truth -- visible at 3× zoom, subtle at native size.

In the app it read worse than the numbers: contact detail reappeared up close
but **fuzzed constantly**, and walking back and forth in the office (45.8,
201.4, 10.9, yaw 2.4) drew artifacts along the top and bottom of the frame.

### Quarter resolution, revised: denoise 1:1, upsample per surface

Both of those, and the contact-edge loss, came from asking MetalFX to
*upscale* from a sparse rotating sample. Each output pixel got a fresh sample
one frame in four. At a contact edge the rotating sample alternated between
plinth and floor and the accumulator never settled (the fuzz). Under fast
parallax three quarters of every pixel had to come from history. Two changes:

- **Fixed sample, 1:1 denoise, our own upsample.** `bounce_quarter` always
  gathers the top-left pixel of its block (told jitter +0.25, constant), and
  the quarter scaler now runs 256×160 → 256×160. `fx_quarter_upsample` in
  `bounce_resolve` does the 2×: a tent over the 3×3 nearest block samples, each
  admitted only if `shadow_same_surface` -- the penumbra filter's plane
  prediction -- puts it on this pixel's surface. Every block sample is a real
  full-resolution pixel, so its `ShadowAux` record is its geometry exactly; no
  extra G-buffer. A floor pixel only ever takes floor samples. With nothing
  admitted (a sliver narrower than a block), it falls back to the plain tent.
- **Stand-in surfaces for holes.** The top-of-frame artifact in the office was
  not an edge effect: it was a **dark rim round every ceiling light** in motion.
  Emissive panels (and glass, mirrors) have no bounce, so the quarter image had
  zero colour and far depth there, and MetalFX's history resampling bled the
  zeros into the ceiling whenever the camera moved. `bounce_quarter` now traces
  such samples' primary ray itself and gathers irradiance at that surface, so the
  hole is just more ceiling. Nothing reads it back (`bounce_resolve` adds no
  bounce to those pixels, and the upsample skips samples without a record).
  Only sky stays a hole.

Office walk at that pose, 1 ray, mean |moving − still at the same pose| in
levels (top 24 rows / bottom 24 rows / whole frame):

| | backing | forwards |
|---|---|---|
| SVGF | 2.23 / 3.36 / 1.31 | 1.44 / 1.28 / 1.12 |
| quarter, rotating (before) | 2.09 / 0.99 / 1.23 | 1.97 / 0.80 / 1.27 |
| quarter, revised | **1.37 / 1.38 / 0.77** | **0.94 / 1.00 / 0.72** |

Still-camera flicker at the colonnade (per-pixel std over 8 frames, levels):
SVGF mean 0.28, worst 16-px block 2.92; revised quarter **0.20 / 1.57**. Cost:
16.95 ms against SVGF's 16.63 (three interleaved runs each), so +0.3 ms, where
the rotating version was at parity. The stand-in rays and the nine-tap upsample
are the difference.

### What building it established, which stays useful

Most of this is how to feed MetalFX at all, and each item cost a wrong result to
find:

- **It needs its own temporal bookkeeping.** Borrowing the bounce filter's froze
  the sampler -- identical samples every frame, which no temporal accumulator can
  average -- and zeroed the previous camera the motion vectors reproject
  through: the packer writes both only while that filter is on.
- **The jitter MetalFX is told is the negative of the ray's offset.** The header
  is ambiguous and a still frame cannot tell; in motion the positive sign left the
  worst block 57 levels off against 14.
- **Glass needs surface replacement and the transparency overlay together.**
  Replacement alone ("store what the viewer sees": the most visible surface down
  the transmission chain, at its virtual distance) sharpened everything behind
  the panes but erased their reflections -- a second surface the one-slot G-buffer
  cannot hold. Reflections of glass anywhere on that chain (`RAYSEG_FXOVER`) are
  deterministic, so they go to the overlay and bypass the denoiser. Depth-1-only
  rules missed the curtain wall, which is glass seen through glass.
- **Adaptive sampling still matters**: with FX's own previous camera, it took
  moving error 6.08 → 4.71.

### Spatial and temporal AA, separately

(Temporal AA removed 2026-10-02 along with the whole-frame mode; spatial AA
is unchanged.) Two independent switches (pure-Metal backend for the temporal
one):

| | game | gpuprof |
|---|---|---|
| spatial: adaptive supersampling (`aa_classify` / `aa_resolve`) | `RAYTRACER_AA_SPATIAL=0\|1`, key 7 at runtime | `-aa` |
| MetalFX AA: jittered primary rays resolved by a 1:1 `MTLFXTemporalScaler` (reads `fi_gbuffer`'s depth and motion) | default in the app (`RAYTRACER_AA=own` / `off` to start elsewhere), key 7 cycles own / mfx / off | `-mfxaa`, `-ab-env AA=own,mfx,off` |
| temporal: MetalFX's plain temporal scaler, no denoiser | `RAYTRACER_AA_TEMPORAL=0\|1` | `-taa` |

Spatial defaults on, except under the denoiser (`RAYTRACER_METALFX=1` /
`-metalfx`), which has always run without it; setting it explicitly overrides
that. The denoiser does its own temporal AA and wins over `-taa`. The HUD shows
`AA[7]` and `TAA` (on / off / denoiser).

In temporal mode the bounce keeps its own filters and sampling; only the primary
ray is jittered. With **both** on, `aa_resolve` also writes its supersampled
edge to `hdr_pixels`, which is what MetalFX reads -- before this it wrote only
the display buffer, and the spatial pass would have been silently discarded
(race-free: each task is its own pixel, and `supersample_edge` reads only its
own pixel's HDR). The taps are shifted by the frame's jitter so the supersample
stays centred on the jittered sample; the jitter is zero with MetalFX off, which
keeps that path bit-identical.

Colonnade, 512×320, `-bounce 2`, interleaved:

| none | spatial | temporal | both |
|---|---|---|---|
| 13.8 ms | 17.3 ms | 14.4–14.7 ms | 18.2 ms |

MetalFX off is still bit-exact against the naga backend, spatial-only is
bit-exact against the default, and the denoiser renders exactly as before.

### Function constants

(Removed 2026-10-02: no remaining mode needs `FX_MODE`, so trace_main is
compiled once again.) MetalFX mode was `FX_MODE`, a function constant (`msl/scene.h`), and `trace_main`
gets a second pipeline with it set (with its own intersection tables, which are
per pipeline). Branching on `fx_on` alone removed the work but not the cost --
the overlay accumulator and replacement state stayed live across `ray_color`'s
segment loop and took the ordinary frame from 14.7 to 15.2 ms. This is Metal's
native form of the `FEAT_*` compile-out in
[shader-specialization.md](shader-specialization.md), done at pipeline creation
from one source. Metal refuses to build a pipeline from any function that
references a function constant without specializing it, so every kernel is
created through `newFunctionWithName:constantValues:`.

Diagnostics (removed with it): `RT_FX_BYPASS=1` presented MetalFX's input unfiltered (the
ground truth is 64 of these averaged); `RT_FX_EXPOSURE=<v>` replaces auto
exposure.

### Quarter resolution: bounce hot spots, swim, and our own accumulator

Reported in the app (2026-09-29, `RAYTRACER_BOUNCE_RAYS=2`):
- **Hot spots:** direct bounce light reads weaker than in WebGPU (villa door,
  inside).
- **Swim:** bright bounce-lit areas never settle when standing still (office
  colonnade, 45.6, 201.3, 27.5, yaw −182.5).
- **Floor:** walking over an indirectly lit floor looks worse than WebGPU
  (45, 201.4, 14.0, yaw −359.8).

`tmp/fxq_ab.py` measures all three at those poses.

**Hot spots: confirmed, and caused by MetalFX's outlier rejection.** At the
villa door, the bounce's brightest 10% of pixels keep 32% of a converged
reference, against 45% under WebGPU. 8 rays instead of 2 changes nothing
(32%), so the loss is not noise but rejection.

**Swim: not reproduced offline.** Not with pipelining, frame interpolation,
the animation clock advancing (the sunset sky's clouds drift), or sub-pixel
camera drift. At the colonnade, over 48 still frames, quarter mode's
low-frequency swim is *below* SVGF's everywhere: 0.47 vs 0.67 levels in the
brightest 2%.

**Floor: offline, the interior is cleaner than SVGF**, which shows streaks
even standing still. The remaining error is a band along the edges nearest
the camera (bottom and right at that pose), in any direction of motion. The
jitter MetalFX is told (+0.25, −0.25, 0) makes no difference, so it is
large-parallax and new-to-view edge behaviour, not an offset.

**Our own accumulator in front of MetalFX (removed).**
SVGF's reprojection on the quarter lattice (`fx_quarter_history`), with the
history kept in the sample pixels' ShadowAux records.
- **Hot spots:** restored to WebGPU's level (44% vs 45%).
- **Swim:** lower in the bright areas (0.43 vs 0.55).
- **Grain:** per-pixel shimmer *rises* (0.42 → 0.66 levels).
- **Floor:** the walking penalty rises (0.45 → 0.72), as a diagonal smear.

Handed a quieter input, MetalFX evidently filters less, and a 32-frame running
mean is noisier per pixel than what MetalFX reaches alone. Fetching history
from the nearest sample instead of bilinearly was worse (1.13), so the smear
is lag, not resampling blur. In the app it calmed the column tops a little,
but added swim on the floor and ghosting on moving objects: MetalFX was being
handed old light. Removed.

### Quarter resolution: rays where the bounce is noisy

In the app the swim was on the column shafts just under the capitals, and the
ceiling beside them (45.6–46.3, 201.3, 27.5–35.2). The capital shades that spot
from the sun and the sky, so it is lit only by the rare bounce ray that reaches
the sunlit floor: each sample is mostly luck. The per-pixel swim map shows it
there and nowhere else; frame interpolation has no effect on it.

The accumulator's history is kept, but only to *measure*. Per quarter sample,
reprojected like SVGF's, we keep the running mean and per-ray variance of the
bounce luminance (in the sample pixel's `bounce_hist`).
- **Ray count:** each frame the sample gets enough rays for its relative noise
  to be about `RT_FXQ_NOISE` (opt-in, e.g. 0.2; see the cost correction
  below). That is between the base count and 4× it, capped at
  `BOUNCE_MAX_RAYS`.
- **No ghosting:** MetalFX still gets a fresh sample every frame, so nothing
  old reaches it.
- **Where it doesn't apply:** new-to-view samples, stand-ins and the margin
  keep their own counts.

At the capitals (46.3, 201.3, 35.2, yaw −169.3, pitch 15.13), detrended swim
over 48 still frames with the clock running, in the 2% of pixels that swim
most with the target off:

| | column tops | whole frame |
|---|---|---|
| SVGF | 0.46 | 0.17 |
| quarter, off | 1.32 | 0.17 |
| target 0.5 | 1.07 | 0.21 |
| target 0.3 | 0.84 | 0.19 |
| target 0.2 | 0.75 | 0.13 |
| target 0.1 | 0.68 | 0.13 |

At the colonnade and floor poses, target 0.2 against off:
- swim 0.24 → 0.16
- per-pixel grain 0.39 → 0.27
- walking-floor penalty 0.26 → 0.22, so no ghosting

Villa hot spots are unchanged (31% vs 32%), as expected: that loss was never
noise.

**The target has a floor** (`FXQ_NOISE_FLOOR`, 0.1 linear irradiance). Judged
purely relative to the sample's own level, almost everything in a dark scene is
noisy, and the night villa paid +0.6–1.1 ms for noise a few display levels
deep. With the floor: +0.5–1.0 ms there (about 19 ms, against WebGPU's 27.1),
and the column tops are unchanged (0.74).

**Cost correction: those timings were wrong, and the target is now off by
default.** They were gpuprof's "best of N". For an adaptive feature, that is
an early frame from before the history has four frames and the target starts
adding rays. The steady-state loop average (`-cpu-ms 0.001` prints it) tells
another story, with `RAYTRACER_BOUNCE_TILE=2` and bounce 2:

| | villa door | office capitals |
|---|---|---|
| SVGF (pure Metal) | 24.7 ms | 16.0 ms |
| quarter, no guard, no target | 18.0 | 15.6 |
| quarter + guard 16 | 19.0 | 15.9 |
| quarter + guard + target 0.2 | **33.0** | **18.8** |

The night villa's bounce is noisy nearly everywhere: many small lights, and
shadow rays that roulette skips. So nearly every sample ran at 4× rays. A
per-sample target has no notion of a frame budget. To come back, it needs one:
scale every sample's extra rays so that last frame's total demand fits a fixed
share of the base cost.

### Quarter resolution: a guard band

The edge band above was what entered the view with no MetalFX history. The
quarter image is now wider than the screen by `RT_FXQ_GUARD` blocks per side
(default 16 quarter pixels, 32 full-resolution pixels; 0 turns it off).
- **Margin blocks** have no ShadowAux record, so `bounce_quarter` traces their
  primary ray itself, as it does for stand-ins.
- **Margin gather:** one ray and no new-to-view boost. The margin is never
  shown; it only has to have been averaging by the time it crosses in.
- **New-to-view is now "outside last frame's image, margin included"**, so the
  reactive mask and the boost apply only to what the margin could not catch.

Office floor pose (45, 201.4, 14.0), bounce 2, mean |moving − still| in the
8 pixels along each edge:

| | bottom | right | top | left | interior |
|---|---|---|---|---|---|
| backing, no guard | 2.01 | 1.68 | 0.45 | 0.48 | 0.64 |
| backing, guard 8 | 1.45 | 0.93 | 0.34 | 0.36 | 0.66 |
| backing, guard 16 | **0.33** | **0.56** | 0.36 | 0.45 | 0.66 |
| strafing, no guard | 1.01 | 1.84 | 0.28 | 0.45 | 0.64 |
| strafing, guard 16 | **0.17** | **0.71** | 0.24 | 0.18 | 0.68 |
| forwards, no guard | 1.28 | 1.35 | 0.40 | 0.36 | 0.68 |
| forwards, guard 16 | **0.37** | **0.40** | 0.23 | 0.26 | 0.69 |

The edges now match or beat the interior. Cost: +0.6 ms (17.7 against 17.1,
interleaved). The margin gathered at the full ray count with the boost cost
+1.5 ms.

### Quarter resolution: two running means, split by frequency

The noise-driven ray target is removed; its slots in ShadowAux now hold this.
The goal: match the WebGPU (SVGF) bounce, still and in motion, at a lower cost.
`tmp/bq_bench.py` measures that at three poses:
- the villa door (−0.0, 5.6, −5.8)
- the office capitals (46.3, 201.3, 35.2)
- the office floor (45, 201.4, 14.0)

All runs at bounce 2, tile 2, times as steady-state pipelined averages. Pure
SVGF stands in for WebGPU (parity).

MetalFX is good in motion and bad at two things: rare bright samples (the
capitals swim, and outlier rejection dims the villa's bounce hot spots), and
long accumulation. A reprojected running mean is the reverse. Feeding the mean
*into* MetalFX ghosted, so the two now run side by side, both from the same
raw samples:

- `fxq_blend` (after MetalFX) keeps two 64-frame means per quarter sample,
  reprojected with SVGF's geometry test (`fx_quarter_history`): one of the raw
  samples, one of MetalFX's output.
  - **Band:** both are clamped into a band around this frame's MetalFX answer
    (`RT_FXQ_BAND`, factor 1 + band, default 1).
  - **Bite:** a clamp that bites cuts the history to a quarter, so a real
    lighting change re-converges instead of ghosting.
  - **Storage:** only ShadowAux's history fields survive from frame to frame.
    The raw mean lives in the sample pixel's record; the MetalFX mean lives in
    its block partner's (`fxq_partner`).
- `fxq_split` combines them by frequency:
  `out = mean(MetalFX) × blur(mean(raw)) / blur(mean(MetalFX))`, with a 7×7
  tent over samples on the same surface (normals within ~35°, depth within
  10%).
  - **Detail:** fine detail comes from the averaged MetalFX output, which is
    spatially clean.
  - **Energy:** patch-scale brightness comes from the raw mean, which keeps
    what MetalFX rejects.
  - **Swim:** it cancels, because MetalFX's own wobble appears in both.

The steps that did not work, in order:

| | ms villa / caps / floor | villa hot | swim / tops | motion back (whole/edge) | motion fwd |
|---|---|---|---|---|---|
| SVGF (WebGPU parity) | 25.0 / 16.0 / 20.9 | 0.48 | 0.10 / 0.29 | 0.86 / 3.77 | 0.55 / 0.32 |
| quarter, MetalFX only | 19.2 / 16.2 / 18.7 | 0.32 | 0.24 / 1.69 | 0.52 / 0.31 | 0.56 / 0.42 |
| raw mean shown, blended by history length | 19.1 / 16.2 / 18.6 | 0.49 | 0.25 / 0.67 | 1.34 / 1.14 | 1.20 / 0.98 |
| split on this frame's MetalFX (7×7) | 19.4 / 16.2 / 18.6 | 0.48 | 0.15 / 0.93 | 0.79 / 0.90 | 0.63 / 0.44 |
| **split on MetalFX's mean (current)** | **19.8 / 16.4 / 18.6** | **0.47** | **0.10 / 0.39** | **0.76 / 0.89** | 0.60 / 0.41 |

Why each step failed:
- **Raw mean shown directly:** grainy. 64 frames of 2 rays still leave each
  sample its own residual noise, reshuffled by every step.
- **Split on this frame's MetalFX:** kept MetalFX's swim below the blur scale.
  Shrinking the blur traded that for grain (radius 1: tops 0.74, motion back
  1.07).
- **Other knobs that changed nothing:** a wider band, and a looser surface test
  for the blur.

"Hot" is the share of a converged reference's brightest 10% of bounce light
that survives. Swim is the detrended std over 48 still frames with the clock
running. Motion is |walking − still at that pose|.

Against SVGF, the current version:
- **Matches:** bounce energy and whole-frame swim.
- **Beats:** walking backwards (SVGF's edge band is gone).
- **Is slightly behind:** the column tops (0.39 vs 0.29) and walking forwards.
- **Speed:** 21% faster at the villa, 11% on the floor, even at the capitals.

In the app: "the villa looks good and is very fast, and very few PT artefacts."

### Temporal gradients: history that knows when the light changed

> **Today (2026-10-03):** the two means this section feeds were removed. The
> gradient is still on. It now cuts `fxq_stab`'s history and, with `RT_GI`,
> the confidence of ReSTIR's temporal reservoirs.

In the app the two means lagged when the lighting changed: a door opening, the
torch. `RT_FXQ_BAND=0` (MetalFX alone) removed the lag and brought back
MetalFX's own artifacts (flicker while walking, speckle beside the hearth).
- **Why the means lagged:** they only dropped history when they left a
  factor-2 band around MetalFX. A band cannot tell a moderate real change from
  noise.
- **The fix, A-SVGF's temporal gradient on the quarter lattice:**
  - **Keep one sample per tile:** in each 4×4 tile of samples,
    `bounce_quarter` keeps one sample whole, rotating by frame: its point,
    normal and albedo, the pixel and frame that seeded its directions, its ray
    count, and its luminance.
  - **Replay it:** next frame, `fxq_grad` traces exactly that sample again
    (`bounce_frame_replay`).
  - **Why that is exact:** with nothing changed the result is bit for bit the
    same, whatever the camera did, so the difference is pure lighting change
    with no noise in it.
  - **Response:** `fxq_blend` takes the largest relative change in the tile
    and its 8 neighbours, ramps it from 5% to 30%, and pulls both means toward
    MetalFX's current answer by that much, shortening their history with it.

Lag after a sudden change (shadows toggled at frame 60, `-step-shadow`; mean
|frame − the method's own converged frame|, capitals, `tmp/lag_test.py`):

| | 1 frame | 6 | 24 | 39 |
|---|---|---|---|---|
| SVGF | 5.51 | 4.87 | 3.10 | 2.11 |
| two means, no gradients | 6.15 | 5.69 | 4.29 | 3.40 |
| **two means + gradients** | **2.31** | **1.49** | **0.88** | **0.62** |
| MetalFX only | 3.86 | 2.04 | 0.44 | 0.14 |

**Everything else is unchanged:** stills, swim and walking are identical,
because static light measures exactly zero. At the capitals, a sprint-speed
walk is 0.62 against MetalFX-only's 0.80, so camera motion alone does not lag.
`RT_FXQ_GRAD=0` turns the gradients off.

**First version sparkled beside every fire.** Campfire flicker (and the sky's
clouds) are driven by the animation clock, so replayed at the new time they
measured as change every frame. History was cut to almost nothing, and the
raw two-ray samples showed through as sparkle.

Two fixes:
- **Replay at the traced clock.** Every clock read now goes through
  `scene_time()`, and the replay passes the traced sample's time. Animation
  cancels out; a door, the torch or a light switched on still register,
  because they change the scene itself.
- **A floor on history.** A measured change pulls the means to MetalFX's
  answer but leaves at least 8 frames of history
  (`FXQ_GRAD_MIN_LEN`), so a real change cannot sparkle either.

With animation out of the measurement, the ramp could be made steep: full
response at a 10% change (`FXQ_GRAD_LO`/`HI` 0.02/0.1, from 0.05/0.3).

Beside the villa hearth (−4.4, 5.6, −3.8, yaw 90.9), 48 frames with the clock
running:

| | per-pixel std | swim |
|---|---|---|
| MetalFX only | 2.40 | 2.20 |
| two means, no gradients | 1.53 | 1.37 |
| two means + gradients | 1.53 | 1.37 |

The gradient version now matches the no-gradient version exactly beside the
fire.

The lag test settles slower than the version that sparkled (4.50 / 3.19 / 1.59
/ 1.14 at 1 / 6 / 24 / 39 frames). It still beats SVGF at every point. What
remains is not the old light. The means snap to MetalFX's answer at once, and
MetalFX's answer is dimmer than their converged one, because they keep the
energy MetalFX rejects. The tail is them re-accumulating it: the new light
appears immediately, then brightens over about a second.

The benchmark is unchanged: stills, swim, brightness and walking are identical.

**Cost, and a concurrent encoder.** The replay is a small latency-bound
dispatch (one thread per tile). Behind a barrier it cost 1.2–1.5 ms, double
what its rays predict.
- **Double-buffered slots** (by frame parity) remove any dependency between
  the replay and the gather.
- **`mtl_kernel_overlap_next`** puts the pair in a concurrent compute encoder
  of its own, with no barrier between them.
- **Result:** 0–0.5 ms.
- **Caution:** the whole chain on a concurrent encoder (barriers after every
  other dispatch) crashed inside the driver, in
  `AGX…insertIndirectTGOptKernel`, at the indirect `aa_resolve` dispatch on the
  M2 Max. Keep concurrency to explicit pairs.

### A world-space irradiance cache (after Solari, Bevy 0.17)

(Removed 2026-10-02. Opt-in since 2026-10-01 because it looked worse in the
app; see "Back to MetalFX alone" below.)

The two screen-space means were slower (the 7×7 split read whole ShadowAux
records, about 1.5 ms) and ghosted when panning. Under rotation their bilinear
history fetch left diagonal streaks. Motion tests had only walked in straight
lines, so rotation was never measured; `bq_bench.py` now pans (1.5° per frame)
and a 6°-per-frame pan is checked by eye.

What Solari's write-up contributed:
- **The long memory goes in world space, not in screen space.** Their
  per-pixel history is short and their hash-grid cache carries the stability.
  It costs them about 0.2 ms.
- **Not taken:** ReSTIR GI. It needs a heavy denoiser (they use DLSS-RR), and
  by their own account it still trails behind animated lights.

The design replaces `fxq_blend`/`fxq_split` and the two means:
- **The grid.** Cells are keyed by position, one of six normal directions,
  and a size level. A cell is about 8 px wide at its distance, snapped to
  powers of two. Linear probing up to 8 slots, 2^17 cells of 80 bytes, freed
  after 60 frames unused.
- **`bounce_quarter` splats** every sample's raw irradiance into its cell with
  float atomics, the margin and stand-ins included, so cells are warm before
  they scroll into view.
- **`fxq_cache_mark` (after MetalFX)** splats MetalFX's answer into the same
  cell, and the tile's measured change (temporal gradients).
- **`fxq_cache_update` (per cell)** keeps a running mean of up to 512 raw
  samples. A measured change cuts it, and a full change restarts it from
  this frame's in-cell average of a dozen or more samples, never from one
  sample. Alongside it keeps this frame's MetalFX average.
- **`fxq_cache_resolve`** outputs
  `cache × (1 + detail·(clamp(MetalFX / MetalFX's cell average) − 1))`.
  - **Interpolation:** bilinear between the four nearest cell centres in the
    surface's plane.
  - **Why not point lookups:** four points half a cell apart showed the grid,
    and each cell's mean moving as one crawled through the dither in blocks.
  - **Detail:** `RT_FXQ_DETAIL`, default 0.5.
  - **Off:** `RT_FXQ_CACHE=0` turns the cache off.

Nothing in it follows the camera, and MetalFX's detail carries no history, so
there is nothing to smear.

| | ms villa / caps / floor | hot | swim / tops | motion back / fwd | pan caps / hearth | lag 1 / 6 / 39 frames |
|---|---|---|---|---|---|---|
| SVGF (WebGPU parity) | 24.8 / 16.1 / 21.1 | 0.48 | 0.10 / 0.73 | 0.86 / 0.55 | 0.93 / 0.38 | 5.51 / 4.87 / 2.11 |
| MetalFX only | 19.5 / 16.4 / 19.1 | 0.32 | 0.24 / 0.77 | 0.52 / 0.57 | 0.79 / 0.26 | 3.86 / 2.04 / 0.14 |
| two means + gradients (replaced) | 20.2 / 14.8 / 17.5* | 0.47 | 0.10 / 0.28 | 0.76 / 0.60 | 0.66 / 0.25, smears | 4.50 / 3.19 / 1.14 |
| **cache, detail 0.5** | **19.9 / 16.6 / 19.3** | **0.48** | 0.20 / **0.54** | **0.63** / 0.70 | **0.66 / 0.21**, clean | **1.76 / 0.98 / 0.22** |

(*different run, not interleaved. The first three rows' times are the
interleaved runs; tops uses the 2026-09-30 mask, built from SVGF's frames.)

Summary:
- **Better than SVGF:**
  - speed (−20% villa, −9% floor, level at the capitals);
  - bounce brightness equal;
  - walking backwards;
  - panning, with no streaks in a fast pan;
  - lag after a lighting change, by a factor of 3 to 10.
- **Worse than SVGF:**
  - whole-frame swim (0.20 vs 0.10);
  - walking forwards;
  - beside the fire. The fire's real flicker passes through the cache more
    than through SVGF, whose temporal filter smooths it. The frame-to-frame
    difference shows smooth regional change, not sparkle.
- **Cost:** 0.2–0.4 ms over MetalFX alone, against the means' 1.5 ms.

**Level blending.** Snapping each cell to one power-of-two size left a line
across the floor where the size doubles. The cells just inside it were young
and dark, and the line kept its distance from the camera, so walking forwards
it walked with you as a dark arc. Seen only in consecutive frames
(`tmp/2026-09-30-frontoffice/sheet-*.png`): the error metrics averaged it
away.

Now each sample splats into the two levels either side of its ideal size
(`fxq_cache_lod`, a continuous log2), and the resolve blends the two levels'
bilinear lookups by the fraction. The arc is gone.

Against a single level at detail 0.5, the cost is the same (19.9 / 16.1 /
19.0 ms):
- **Better:** swim 0.17 (was 0.20), column tops 0.48 (was 0.54), hearth
  1.78 / 1.41 (was 2.10 / 1.76).
- **Worse:** walking backwards at the bottom edge 0.99 (was 0.77); pan 0.73
  (was 0.66); lag 1.99 / 1.10 / 0.32 (was 1.76 / 0.98 / 0.22), because the
  coarser level carries more history.

### Back to MetalFX alone, with decorrelated samples (2026-09-30)

**The cache is now opt-in (`RT_FXQ_CACHE=1`).** In the app it looked worse
than MetalFX alone in motion: a mottle that crawled while walking and took
seconds to settle. Two things were found before it was set aside:
- **NaN poisoning.** The app starts with bounce off (key 8). Quarter mode ran
  anyway, with 0 rays, so `bounce_gather` returned NaN. The NaNs filled the
  cache before bounce was ever switched on, and a NaN cell never recovers.
  Fixed: the bounce modes need rays, non-finite samples never reach a cell,
  and the cache is cleared when the mode switches on.
- **Its converged cells are too noisy to show directly.** Two still runs that
  differ only in random seed disagree by 2.2% per cell on average and ~10% at
  p99 (`RT_FXQ_DUMP`). Moving shifts each pixel's weight between cells and
  size levels, and that fixed per-cell error then crawls. Seeding a new cell
  from the other level (`RT_FXQ_SEED`) cut young cells from ~10% to ~1–2% of
  what was shown, but motion error only by ~10%. Solari keeps its cache one
  bounce away from the screen, where cell noise averages out.

**MetalFX alone had two problems left:** flicker in fast motion and swim at
the shaded column tops. `tmp/fs_bench.py` measures both:
- **Flicker:** the second temporal difference, minus a bounce-off run along
  the same path. Sprint (0.16/frame), turns at 4°/frame.
- **Swim:** as in `bq_bench.py`.

What the probes showed:
- **Twice the rays did not reduce flicker** (1.11 → 1.19), so it is not
  sample noise.
- **Rotating the sample through its 2×2 block**, now that the upsample is our
  own: flicker −8%, swim at the tops +26%. Not kept.
- **The cause was the coherence tile.** At spread 0.15, neighbouring
  quarter-resolution samples share most of their ray directions, so their
  error is correlated across 2×2 patches. MetalFX takes a correlated patch
  for signal and keeps it.
- **The fix:** quarter mode now uses spread 1 (`fxView`; `RT_FXQ_SPREAD`
  overrides it).

| | sprint | turn | colonnade turn | swim | tops |
|---|---|---|---|---|---|
| SVGF | 0.58 | 1.79 | 5.53 | 0.101 | 0.673 |
| MetalFX alone, spread 0.15 | 1.11 | 1.40 | 6.92 | 0.243 | 0.768 |
| cache | 0.79 | 2.21 | 8.06 | 0.164 | 0.466 |
| **MetalFX alone, spread 1** | **0.76** | **1.07** | **6.64** | **0.168** | **0.556** |

Other checks on the spread change:
- **Cost:** the same, 19.0 / 16.5 / 19.5 ms against 19.0 / 16.4 / 19.4
  (floor, caps, villa), medians of 5 interleaved runs.
- **Still accuracy and hot-spot energy:** unchanged against fresh
  references.
- **Lag after a lighting change:** unchanged; settles by about frame 38.

### A longer memory after MetalFX: `fxq_stab` (on by default, 2026-10-01)

A running mean of MetalFX's answer per quarter-resolution texel. It
reprojects bilinearly through last frame's texels on the same surface and
writes what `fx_quarter_upsample` reads.

**Settings** (env, host side):
- `RT_FXQ_STAB`: frames of history standing still. Default 16; 0 turns the
  stabilizer off.
- `RT_FXQ_STAB_MOVE`: frames of history while a texel moves a texel or more
  per frame. Default 8.
- `RT_FXQ_STAB_CLAMP`: radius of the still clamp. Default 1, which holds
  history to the 3×3 range of MetalFX's answer around it.
- `RT_FXQ_STAB_MCLAMP=1`: puts the clamp back while moving. Off by default.
- A change measured by the temporal gradients cuts the history.

**Swim:** what it was built for. Column-top swim at the capitals dropped
from 0.556 to 0.193, against SVGF's 0.673.

**Flicker walking forwards.** In the app it read as a dark/bright switch
from frame to frame, and only walking forwards. Per-pixel metrics could not
see it; region-level pulsing could (`tmp/pulse.py`: the second temporal
difference of 64×80-pixel patch means, as % of the bounce, bounce-off run
subtracted):
- **How big:** sprinting forwards in the front office, MetalFX alone pulsed
  4.72% against SVGF's 1.70%, and 8.18% on the floor nearest the camera.
  Backwards they were level.
- **How it moved:** SVGF's patches drift (lag-1 correlation of successive
  changes +0.70). MetalFX's jump independently (−0.14).
- **What it isn't:** a fixed exposure changed nothing, and at
  `RT_FXQ_RES=1` it stayed, so it is neither auto-exposure nor the 2×2
  lattice.
- **What it is:** history clamped to a 3×3 neighbourhood of 2-ray samples,
  which is a different range every frame. Forwards, the history is resampled
  under magnification every frame. With the clamp, the stabilizer only took
  the pulse to 3.64%.
- **Fix:** no clamp in motion and 8 frames of history there.

| | pulse fwd / back | floor fwd | penalty moving / +5 / +30 frames |
|---|---|---|---|
| SVGF | 1.70 / 3.14% | 0.78% | 0.40 / 0.36 / 0.20 |
| MetalFX alone | 4.72 / 3.26% | 8.18% | 0.29 / 0.18 / 0.09 |
| **+ `fxq_stab` defaults** | **1.61 / 2.49%** | **0.86%** | 0.32 / 0.26 / 0.11 |

**Costs:**
- A little more trailing in motion, and slower settling once standing.
- Lag after a lighting change: at 12 frames, 1.41 against MetalFX's 0.84
  (still clamp on) or 2.41 (off). The gradient fires on the change's first
  frame only, and the history then averages MetalFX's own catch-up.

### Bounce resolution and glass (2026-10-01)

**`RT_FXQ_RES`:** full-resolution pixels per bounce sample.
- 4 (2×2, the default), 2 (2×1) or 1.
- Office floor: 19.5 / 22.6 / 29.4 ms.
- Every kernel is dispatched over the full-resolution grid, so at 2 and 1 the
  off-screen margin is dropped (`fx_guard` 0).
- The upsample interpolates only along an axis that has blocks.

**`RAYTRACER_BOUNCE_GLASS=1` (`gpuprof -bounce-glass`, pure Metal only):**
- The camera ray keeps the primary role through clear glass (`RAYSEG_THRU`,
  carried only by glass transmissions not held out as a lobe).
- The first diffuse surface behind the pane gets the ShadowAux record, the
  ambient swap and the gather. It is remodulated by albedo × the panes'
  transmission and stored at its distance from the camera.
- Front office, error against a converged reference behind the partitions:
  quarter 7.7 → 5.0, SVGF 7.6 → 4.1.

### MetalFX quarter is the app default (2026-10-02)

The app now starts with `RAYTRACER_METALFX=3`, `RAYTRACER_BOUNCE_RAYS=2`,
`RAYTRACER_BOUNCE_TILE=2` and `RAYTRACER_BOUNCE_GLASS=1`. These take effect
under `-backend puremetal` only. Since 2026-10-03 that is the game's default
backend, the bounce starts on, and `RAYTRACER_BOUNCE_RAYS` defaults to 1.
- Judged in the app, the SVGF path below sparkled, ghosted and ran slower.
  MetalFX was far ahead on all three, which the averaged 512×320 metrics
  failed to show. Sparkle lives in the brightest few pixels.
- Why SVGF lost: our SVGF is missing real SVGF's per-pixel variance (it uses
  history length instead), so a firefly keeps itself through the luminance
  edge-stop. It has no outlier rejection before accumulation, a long window
  (alpha 0.05, cap 32), and runs every filter pass at full resolution.
- `RAYTRACER_METALFX=0` brings SVGF back.

### SVGF takes over the quarter path's strengths (2026-10-02, removed)

The direction was to make SVGF the quality path and give it what made the
MetalFX path good. It was on by default in commit `0988b795` and removed the
same day: in the app SVGF still sparkled, ghosted and ran slower than MetalFX.
Every metric below improved, and none of them saw that, because they averaged
over the frame. The glass-leak fix at the end stays: the quarter-resolution
MetalFX mode uses it.

**`RT_SVGF_GRAD`, temporal gradients:**
- `trace_main` keeps one gather per 8×8 tile (`svgf_grad_keep`), and
  `bounce_grad` replays it before the next `trace_main`. `bounce_temporal`
  cuts history by `fxq_grad_change`.
- Recovery after a lighting change is about 4× faster (colonnade: k6
  4.88 → 1.44, k39 2.11 → 0.52). It has no effect on still, motion, flicker
  or swim.
- Cost: +0.7 ms (office floor), +1.0 ms (villa).

**`RT_SVGF_GUARD`, guard band:**
- `svgf_guard` keeps a quarter-res history over the screen plus 16 texels
  (32 px) in `fxq_hist`. `bounce_temporal` falls back to it for content that
  enters from off-screen.
- `bounce_reproject`'s z is *distance*, not view depth. That mistake made the
  first version a no-op.
- Front office, backing up: edge error 3.3–4.9 → 1.1–1.2 (MetalFX 0.6–1.0).
  Turning: 1.56 → 0.84 (MetalFX 0.07).
- Cost: +1.0 to 1.5 ms.

**`RT_SVGF_QUARTER`, quarter-res gather:**
- `svgf_quarter` gathers once per 2×2 block into `svgf_q`. `svgf_qup` does a
  same-surface upsample into ShadowAux, and `trace_main` does not gather.
- The fastest path: office floor 17.0 ms (SVGF full 21.0, MetalFX 18.7); villa
  18.0 / 24.6 / 20.0.
- It keeps small-feature light that MetalFX smears (beam pose).
- Cost in quality: still noise is 0.117 (full-res SVGF 0.051), and there is
  about 10% more bounce light near bright areas.
- `=2` rotates the sample pixel through the block. It measured worse.
- **Still noise, fixed by history weight (`RT_SVGF_Q_LEN`, default 0.5):**
  - Cause: `bounce_temporal` counted each frame's upsampled value as a whole
    sample. Half-rate full SVGF gains one 2-ray sample per pixel every
    second frame. The quarter gather gained one every frame, worth 2 rays
    shared by 4 pixels. The 0.05 alpha floor then held 10 rays per pixel
    instead of 40, and the a-trous luminance stop (`4/sqrt(len+1)`) was
    about 2× too tight.
  - Fix: a quarter frame adds `svgf_q_len` to the length, and alpha is
    `max(floor × step, step/(len+step))`. At 0.5 the window in frames is half-rate SVGF's.
  - Still flicker (frame-to-frame, `tmp/qnoise.py`): office 0.121 → 0.060
    (full SVGF 0.049); villa 0.025 → 0.012 (0.010). 0.25 gives 0.029 /
    0.006 but doubles the window.
  - Lag after a lighting change (caps, k6/k24): 0.88/0.43 → 0.92/0.50, still
    under full SVGF's 1.19/0.68.
  - Motion flicker (sprint/turn): 0.42/1.41 → 0.38/1.43 (full 0.39/1.44).
    Brightness unchanged.

**Glass leak, both quarter modes (kept for MetalFX's):**
- Cause: the quarter modes rebuilt the gather point as camera + dir × depth.
  Glass that bends rays (the slatted partition, office [38.3, 201.5, 5.8] yaw
  −40.2 pitch 6.70) put it in the wrong place, which gave bright and dark
  streaks.
- Fix: sample pixels behind glass gather in `ray_color` at the true hit
  (`thru_here` / `thru_gathered`). `bounce_quarter` and `svgf_quarter` use
  `aux.bounce` when `aux.bounce_len >= 0`. Depth behind glass is
  plane-projected.
- Pixels more than 8 levels too bright: 11.5% → 1.3%, which matches full-res
  SVGF.

### Per-scene specialization, and a compiler that does not finish

`FEAT_*` are now function constants 1..11 (msl/types.h). They are set from
the packed frame's `Features` (the WGSL path's `featuresFor`), and every pure
pipeline and both intersection functions are rebuilt with them.
- **The first version rebuilt on the render thread, and froze the app in the
  office.** Pipelines for a new constant set take 20–30 s to compile cold (the
  OS caches them afterwards). With campfire compiled *out* (mask `0x7f8`), the
  compiler ran for over a minute at full CPU without finishing.
- **Now:**
  - the rebuild runs on a background queue and is swapped in at the start of
    a frame; until then frames render on the current pipelines;
  - within a scene the mask only widens;
  - campfire is never compiled out;
  - primitive kinds stay in unless `RT_SPECIALIZE_PRIMS` is set;
  - `RAYTRACER_NO_SHADER_SPECIALIZE` turns it off.
- **Output:** identical (bounce off, byte for byte). Quarter mode is not
  bit-deterministic run to run, because MetalFX isn't.
- **Gain:** office floor 18.9 → 17.9 ms; villa unchanged (it uses every
  feature).

## MetalFX AA (2026-10-13/14)

Key **7** cycles own AA → MetalFX AA → none. MetalFX AA is the app's
startup default on the pure backend since 2026-10-26 (`RAYTRACER_AA=own` or
`off` starts on the others; other backends start on own AA). `gpuprof
-mfxaa` or `-ab-env AA=own,mfx,off`. Pure backend only.

### What runs

- **Jitter.** `trace_main` and `fi_gbuffer` shoot primary rays through a
  32-frame Halton (2, 3) offset (`Scene.taa_jitter`). MetalFX is told it
  negated. Glossy lobes are seeded from the pixel centre's point, and the
  output quantization has hysteresis (see "Shimmer under the jitter" below).
- **Depth and motion.** `fi_gbuffer` writes them, the motion jitter-free and
  including object motion (below).
- **Linear input.** `write_pixel` stores the linear colour into `taa_in`
  (RGBA16Float). MetalFX is told an exposure of 1.0: the tonemapper takes
  radiance as it is.
- **2× output.** An `MTLFXTemporalScaler` resolves to twice the frame size.
- **`taa_post`.** Box-filters 2×2 back down, then applies grain, tonemap,
  ordered dither and 15-bit quantization, plus motion-adaptive sharpening.

The dither runs at a full quantization step (`TAA_POST_DITHER`): the old
±3-level dither leaned on render noise to cross the 8-level steps, and
MetalFX removes that noise.

### What it fixed along the way

- **Dithered input.** MetalFX first took the finished, dithered, quantized
  frame. It averaged the dither away as noise, and a missed quantize turned
  gradients posterized. Now dither and quantization run only in `taa_post`.
- **Bounce flashing.** `bounce_quarter` rebuilt its sample point along the
  unjittered ray from the jittered hit's depth: a different point every frame.
  Indirect-lit walls flashed: 4.0% frame-to-frame change against 0.17% with no
  AA, now 1.3%. It now rebuilds the point along the jittered ray. Its motion,
  `fxq_stab`'s sample position and the quarter denoiser's jitter all include
  the offset.

### Softness in motion

Measured as the sharpness a moving frame keeps against the same pose held
still until it converges (`-ab-dump-settle`, `tmp/2026-10-13-mfxaa/soft.py`).
Atrium entrance / ground floor:

| tried | result |
|---|---|
| 1× output, first working version | **79% / 90%** |
| bounce off (noise) | same |
| linear vs tonemapped input | same |
| jitter 8 / 16 / 32 | 77–81%; 32 slightly best |
| jitter or motion vector sign flipped, zeroed motion | worse: inputs are right |
| reactive mask by motion | no sharper, further from the settled frame |
| speed 0.25–2°/frame, walking | the same ~80% at any speed |
| **2× output, box-filtered down** | **89–94% against the 1× settled frame**; still frames lose 3–5% |
| **+ motion-adaptive sharpening 0.25** (`RT_TAA_SHARP`) | **97–100%**; 0.5 overshoots |

Two findings decided it:

- **The loss is at every edge, not just glass.** Difference maps against the
  settled frame put it on edges everywhere, not behind glass or in
  reflections.
- **It does not depend on speed.** It is the blur MetalFX's per-frame history
  resampling compounds, and it sets in at any motion. History at twice the
  resolution halves it, for +0.4 ms.

### Moving objects (2026-10-14)

Motion vectors used to describe camera motion only. A thrown object read as
still, and ghosted. Now:

- **History of the scene.** The host copies the prims and the instance
  records into `prev_prims` and `prev_inst` at the end of every frame.
- **Where a hit was.** `hit_prev_pos` follows a hit back through last frame's
  transform or geometry. That covers transformed bodies, bodies moved by
  rewriting geometry, and instances.
- **One motion per pixel.** `trace_main` stores `prev - hp` per pixel in
  `motion_ws`. Every temporal pass can reproject `hp + motion`; `fi_gbuffer`
  is the first. `RT_OBJ_MV=0` turns this off.

**Background reactivity in the swept box: off since 2026-10-16.**
`RT_TAA_DYN_BG` makes pixels reactive where they lie in a box that moved
objects swept this frame (`sv_dyn`) and see the static background. The idea
was that their history holds the object where it no longer is. It defaulted to
0.5 from 2026-10-14, on this measurement (a chair sliding at 3 m/s, against
the settled frame):

| reactivity | RMS |
|---|---|
| 0 | 4.34 |
| 0.5 | 2.75 |
| 1 | 3.21, the box visibly unantialiased |

That run had one block order, and the first block in a process is worse.

**What it cost.** Every background pixel in the box took half its colour from
the frame's jittered sample. A thrown chair or a swinging door then had heat
shimmer around it until the body slept, settling included. Around a chair
creeping at 2 cm/s:

| | change around the chair |
|---|---|
| box at 0.5 | 0.70% (2.3% of pixels >10%) |
| off | 0.17% (0.13%) |
| chair held still | 0.02% |

**Re-measured, with both orders and a twin of each block** as the noise floor.
A chair thrown at 10 m/s, RMS against the settled frame:

| | RMS |
|---|---|
| off | 1.88 / 1.83 |
| box at 0.5 | 1.93 / 1.81 |

At 4 m/s every variant scored 1.60-1.74, and the first block was always the
worse one. No ghost is visible in the frames: the object's motion vectors
already carry it.

**Tried: reactivity only on the trail.**

- Each pixel recorded whether its hit was on a mover, and a background pixel
  was reactive only where last frame's pixel had been.
- **First version:** worse on thin objects. Under the jitter a still chair's
  spokes are hit on some phases and missed on others, so their outline was
  flagged every frame (0.43-1.52%).
- **Weighted by the mover's screen speed:** the creeping chair's shimmer
  went, but the 10 m/s trail was no better than with no reactivity (2.00 /
  1.83).
- Removed. Reactivity on the object itself never made a difference.

`gpuprof -move-body @x,y,z:vx,vy,vz` slides the dynamic body nearest that
point on its own clock. gpuprof's animation clock does not run unless
`-time-step` is set. The harness is in [profiling.md](profiling.md).

### The bounce trail behind a moving object (2026-10-14, open; causes found 2026-10-17)

**The symptom.** With the camera still, the indirect light behind a thrown or
sliding object visibly "computes" as the object moves. Nothing tried so far
has fixed it, and every attempt is reverted. What it established:

**The harness.**

- **Scene.** A chair slides across the front-office floor at 4 m/s, about
  2 m from the camera: `-ab-views "ffc:45.5,201.8,8,-90,-40" -move-body
  "@37.5,200.9,65.7:0,0,4:10.15,0,-60.03"`. The floor there is lit mostly
  indirectly.
- **App settings.** `-bounce 1 -bounce-tile 2 -bounce-glass
  -metalfx-bounce-quarter`, `-warmup 300`.
- **Score.** RMS in display levels against the same pose held still
  (`-ab-dump-mean 0 -ab-dump-settle 96`), over the floor the chair just
  crossed (`tmp/2026-10-14-objmv/region.py … 0 85 210 150`).
- **Result.** About 2.3 while moving, 0.5 with the chair standing still.

The difference map shows horizontal streaks along the chair's path.

**What the trail is.**

| test | band RMS | conclusion |
|---|---|---|
| bounce off, chair moving | **0.00** | the trail is entirely bounce light |
| bounce on, chair moving | 1.8–2.4 | |
| bounce on, chair still | 0.5 | |

**What it is not.**

- **Lost history (disocclusion).** `fxq_stab` seeded a texel that failed
  reprojection from converged neighbours on its surface. No effect in any
  test once block order was controlled.
- **Sample noise.** 16, 64 and 128 rays near the object made the band
  slightly worse: 2.51, 2.59, 2.68 against 2.31 off.
- **History near the object's current position.** Texels within one swept box
  size of `sv_dyn` were made reactive for the quarter denoiser and capped in
  `fxq_stab` history. Even with no history at all and 128 rays there, the band
  stayed at 2.2–2.4.
- **Where the streaks actually are.** Along the path the chair left 5–30
  frames ago, outside any box this frame swept: that box only spans one
  frame's movement.

**Widening the region failed.** Widening it to 3 and 6 box sizes, to reach
the path, made the band far worse and the frame very expensive:

| reach | settings | band RMS | frame time |
|---|---|---|---|
| 3 | no history, 128 rays | 10.6 | 87 ms |
| 3 | reactive 0.5, 4-frame history, 64 rays | 9.7 | 58 ms |
| 6 | no history, 128 rays | 19.8 | 120 ms, one watchdog kill |

Shorter history near the object at the default 16 rays only traded the
streaks for a cloudy mottle.

**Suspected and unverified: a bias in the gather above 16 rays.** No-history
gathers at 64–128 rays should be noisy but unbiased. They landed 10–20 levels
from the converged frame, and at reach 1 the error grew with the ray count.
`BOUNCE_MAX_RAYS` is 16, and nothing above it was ever exercised. Check before
anything that gathers more: a still view at 1 ray against 16, 64 and 128 rays,
all with long history, should converge to the same image.

**Measurement traps hit along the way.** All are fixed in gpuprof and noted
in [profiling.md](profiling.md).

- **Block order biased every early result.** The first block was dumped while
  the bounce was still converging. Seeding first looked 32–84% better this
  way, and its "no blobs" crop was the same artifact.
- **The body jumped at the first block.** It kept moving through the
  warm-up, then jumped back to its start.
- **The settled reference was one frame ahead** of the moving dump.
- **The body did not move at all** at first: gpuprof's animation clock is
  frozen by default.

**What this means for a world-space cache.** The trail is lag, not lost
history. In screen space the only cure for lag is a shorter memory, and at 1–2
rays per quarter texel that means noise. A world-space cell gathers every
pixel that sees it, dozens of samples a frame, so it can afford a memory of a
few frames and still be smooth.

The 2026-09-30 cache failed because it was shown directly: per-cell error
crawled in motion ([above](#back-to-metalfx-alone-with-decorrelated-samples-2026-09-30)).
Used instead as a short-memory guide that pulls `fxq_stab`'s history where the
two disagree, or one bounce away as Solari does, it would not be on screen.
That is the next candidate, after the high-ray-count check.

### The trail, measured and steered: paired replay (2026-10-15)

**Where the trail was.** With `fxq_stab` off entirely (`RT_FXQ_STAB=0`), the
band still scored 2.10 against 2.34: about 90% of the trail sat in the quarter
denoiser's own history. Nothing above touched that history, which is why none
of it moved the band.

**What runs now** (on by default, `RT_FXQ_PAIR=0` turns it off):

- **Records.** `bounce_quarter` keeps every on-screen quarter texel's sample
  whole: point, normal, rays and clock, as `fxq_grad` does for one per tile.
- **Replay.** `fxq_pairs` runs before `bounce_quarter` and replays last
  frame's records against the new scene. With the same rays and clock, new
  equals old wherever nothing changed.
- **Ratio.** It is taken over a 9x9 Gaussian window (`FXQ_PAIR_R` 4), with
  each texel's own change clamped to a factor of 2.
- **Denoiser.** It drives the quarter denoiser's reactive mask, |ratio - 1|
  x `FXQ_PAIR_REACT` (1000; both constants in trace_decl.h).
- **`fxq_stab`.** It rescales `fxq_stab`'s history by the ratio.

Results on the harness:

| reactive gain | band | frame, moving | frame, still |
|---|---|---|---|
| off | 2.34 | 1.78 | 0.54 |
| 1 | 2.23 | 1.64 | 0.44 |
| 10 | 1.87 | 1.55 | 0.44 |
| **100** | **1.59** | **1.49** | **0.44** |

Window radius 2 scores 1.74; 6 and 8 plateau. It costs about 1.1 ms.

**Tried and not kept.**

- **Rescaling `fxq_stab` alone.** The band did not move: the lag was in the
  denoiser, not in `fxq_stab`.
- **A box window without a clamp.** One 1-ray sample that crossed the object
  carried its whole window, and showed as square blocks.
- **Replaying only within 2 box sizes of a moved object**
  (removed). Half the cost, and the same band score, but
  artifacts in the app. At the edge of the replayed region a window holds few
  samples, and the region jumps every frame with `sv_dyn`. The single-frame
  band score could not see either.
- **Every other texel** (removed). Nothing saved once the
  replay was restricted.

### The trail has two causes (2026-10-17)

**The test scene.** `scenes/test/bounce-trail.toml` is the indirect-shadow
room with a dynamic block (0.8 x 1.4 x 0.8 m) in place of the pillar. One
spot, high on the east wall, lights the white west wall and the ceiling and
passes 2 m over the block's path. The floor is lit only by bounce, and the
block can change nothing but its own indirect shadow: no direct light, no
direct shadow, nothing else moving. The first version had a narrow spot close
to the wall; the floor was nearly black and the trail barely visible.

**The switch.** `RT_TRAIL_AB` (bits, read every frame): 1 makes primary rays
skip the dynamic bodies, 2 makes bounce rays (`bounce_ray_hit`) skip them. It
works through instance masks: the dynamic bodies' instance in the geometry
structure has mask `RT_MASK_DYN`, everything else `RT_MASK_STATIC`, and
`rt_nearest` traces with `ray_mask`.

- **1** removes disocclusion: nothing is ever uncovered, but the bounce still
  changes. The block is not drawn.
- **2** removes the change: the floor's bounce is what it would be without
  the block, but newly uncovered floor still starts from the block's history.
- **3** removes both.

**Harness.**

```sh
gpuprof -scene scenes/test/bounce-trail.toml -puremetal -bounce 1 -bounce-tile 2 \
  -bounce-glass -metalfx-bounce-quarter -w 512 -h 320 -quant 3 -warmup 300 \
  -frames 30 -ab-rounds 1 -ab-views "trail:2.6,3.0,4.2,44,-34" \
  -move-body "@-1.8,0.7,2.5:0,0,-4" -ab-dump-mean 0 -ab-dump-settle 96 \
  -ab-env RT_TRAIL_AB=0,2,3,00,02,03 -ab-dump DIR
```

- `-frames` is set per speed so the block always travels 2 m and ends at
  z = 0.5 (120 at 1 m/s, 30 at 4, 12 at 10).
- Each variant order runs both ways, with twins.
- **Score:** `tmp/trail_score.py DIR trail 60 60 460 300 <variants>` with
  `TRAIL_EXCLUDE=200,90,280,155`. That is RMS in display levels over the
  floor, the block's own pixels excluded, against the settled pose. It also
  writes a red/green diff image per variant.

**Result.** Each cell is the mean of both orders and twins:

| `RT_TRAIL_AB` | 1 m/s | 4 m/s | 10 m/s |
|---|---|---|---|
| block standing still (noise floor) | | 0.5 | |
| 0, shipped | 0.85 | 1.33 | 1.78 |
| 1, primary skips | 1.04 | 1.79 | 2.34 |
| 2, bounce skips | 0.57 | 0.81 | 1.09 |
| **3, both** | | **0.54** | **0.56** |

- **The larger part is real change and lag**, as concluded on 2026-10-14. The
  block's indirect shadow moves, and the quarter denoiser follows it late: a
  dark smear where the shadow was, a bright patch where it is arriving.
- **The rest is disocclusion.** Floor the block just uncovered inherits the
  block's history, a dark smear directly behind it. The 2026-10-14 seeding
  test missed it because it seeded `fxq_stab`, while the history lives in the
  quarter denoiser. It only shows once the larger part is gone.
- **With both removed, the moving frame is at the noise floor**, even at
  10 m/s.
- **1 scoring worse than 0 is unexplained.** A likely cause is that the late
  shadow under the block becomes visible once the block is not drawn.
  Unverified.

**What a fix needs, one remedy per cause.**

1. Bounce rays skip moving bodies, and history-free proxy occlusion (the
   bodies' Jolt boxes and capsules) gives back the contact darkening. A body
   that falls asleep fades back in as an occluder.
2. The bounce input (`bounce_quarter`'s surface) comes from behind moving
   bodies, so the surface there keeps a continuous history. The body's own
   pixels get their bounce separately, without long history.

**Trap hit:** `pure.metallib` is embedded in every binary. A gpuprof built
before `genpure.sh` runs the old library silently. Variant 3 first scored
exactly like 0, and the reversed order gave the same numbers by slot.

### The fix, and the flicker it left on the body's own II (2026-10-19)

**Shipped (18cf45dd).** Bounce rays skip moving bodies (`dynfade.go`,
`RT_DYN_SKIP=0` off); `fx_quarter` gets the static surface behind them; a
second MetalFX denoiser (`fxm_*`) takes the bodies' own G-buffer and
`bounce_resolve` reads it for their pixels. On `bounce-trail` the floor
behind a block moving at 4 and 10 m/s is at the noise floor: with nothing
else moving the outer floor reads 0.1-0.16 levels RMS between consecutive
frames, and it was 2.1-2.9 through the old single-denoiser path with the
block's trail removed by hand.

**The flicker that stayed.** On the block's own pixels -- the layer the
second denoiser is alone responsible for -- consecutive moving frames churn
at ~2.6 levels RMS (10 m/s), against 0.1 on the floor and ~0.5 for the same
body standing still. Two measured parts:

- **Texel-class flips at the silhouette.** `bounce_quarter` classified a
  texel by the top-left pixel's *own* primary hit: with the jitter and the
  body's sub-texel march, a boundary texel's top-left lands on the body one
  frame and on the floor the next, and the texel's content in both denoisers
  flipped with it -- 2x2-pixel chunky swaps of ~90 display levels at the body's
  edge. That is why the split's edges churn worse than the old single-image
  path's (band 73-77 against 8-45 in the first measurement).
- **1-ray texel gathers, redrawn every frame.** `bounce_seed` XORs the frame
  (`bounce_temporal` is on wherever a temporal filter follows), and the seed
  is world-anchored, so a *marching* body's texels re-seed anyway; the input
  to the movers' denoiser redraws every frame, and its memory is MetalFX's
  own.

**The fix (this commit): `fxq_texel_mover`** classifies the texel by its
block's *coverage* -- any of its kx by ky pixels on a mover makes the texel a
mover texel -- and the body is taken from the coverage pixel that moved most
(`mpix`): its own ray, depth, normal, albedo and its own
`pixel_motion`-carried correspondence (`own_prev`), which both the movers'
G-buffer (`fxq_write_mov`) and its motion vector follow. A texel's class and
content now change only when the body truly arrives or leaves.

**Tried and not kept: stab's memory over the movers.** Feeding
`fxq_stab`'s reprojected running mean the movers' image (`fxm_out`) for
mover texels, and reading the movers' pixels from that history, measured
*worse* than the raw read: ~3.0-3.2 against ~1.9-2.4 on late pairs, with an
extra history multiplier (1-8x) changing almost nothing. The underlying
per-texel field is spatially noisy (the gathered inputs redraw every frame),
and the correspondence marches, so re-sampling the noisy accumulated field at
the marched position re-rolls spatial noise every frame -- temporal memory
cannot quiet it, and MetalFX's own answer (which averages the same input
with rejection machinery of its own) is the better of the two.

**Numbers** (block's dark core, pooled over pairs, projection-anchored;
`tmp/2026-10-19-flicker`):

| body's core churn | old (one denoiser) | before the fix | coverage fix |
|---|---|---|---|
| 4 m/s | 4.48 | 2.70 | **2.40** (late pairs 2.59 -> 2.23) |
| 10 m/s | 4.38 | - | **2.62** |
| settled-look RMS (vs the block's own converged look) | 3.91 | 7.30 | 6.80 |

The mover-denoiser frame keeps its +1.3 ms cost on moving frames and 0 when
nothing moves.

### The stop flash (2026-10-19)

**What it is.** When a body stops, its surface's indirect illumination
flashes bright for a frame or two and settles over the next ~15: on
bounce-trail the block's dark core jumped 23 -> 41 against a converged 27
display levels, one frame after the stop. The old single-denoiser path (a
body's pixels as ordinary texels) does not do this; it settles smoothly
(28.2, 27.9, 27.6...). The flash is the split's handover, and it is two
things stacked.

**1. The stab's behind-bleed.** While the body runs, its covered texels'
`fxq_stab` history is the static surface behind it (the floor past the
block), converged at its own bright level; reading the stab column at those
texels back for the *body's* pixels the frame the class switches would put
the floor's II on the body. The class switch needs announcing.

- The mover class rides in the stab history's `prev.w`, as bits
  (`FXQ_PREV_VALID` 1, `FXQ_PREV_MOVER` 2): the class is kept even where the
  texel has no correspondence, so a body over sky still counts.
- Only the frame the movers' layer switches on or off is a handover
  (`Scene.fxq_mov_was`, last frame's `fxq_behind`). In between, fx_* holds the
  static scene at a body's texels both sides of a class flip, so its history
  is good there and announcing it only throws that away. Turning on, the
  handover texels are this frame's movers; turning off -- the stop, when
  nothing moves any more and the coverage test has nothing to see -- last
  frame's, read from the class bit.
- There `bounce_quarter` writes the static denoiser's reactive mask to 1, and
  `fxq_stab` refuses history across the switch: turning on, mover texels
  start over; turning off, nothing borrows from last frame's mover slots --
  the normal/depth tests already reject most of those borrows, but not where
  the body sits flush against a parallel surface.

**2. The II level deficit, which the switch uncovers.** The steady indirect
level the denoisers hold at rest *decays with the noise of the per-frame
redrawn input*: MetalFX's temporal memory rejects the tail of a noisy
draw distribution, and its per-frame exposure estimate (log-luminance
average) sits below the mean by half the variance. Measured on the same
body, pose, camera, 64 frames of warm-up, one frame dumped
(`tmp/2026-10-19-flicker` sweeps; the block's face interior, display median
-> linear):

| rays a texel | exposure ON | exposure OFF | difference |
|---|---|---|---|
| 1 | 21.0 (0.0106) | 44.3 (0.0314) | the exposure loses ~65% |
| 2 | 43.4 (0.0305) | 53.6 (0.0410) | ~25% |
| 16 | 58.3 (0.0461) | 59.6 (0.0475) | ~3%, converged |

The floor's steady shows the same shape (57, 115, 135, 141, 152 display at
1/2/4/8/16 rays), stab on or off. So a body's stop both (a) leaks its own
stab's bright history and (b) replaces the *decayed* steady with freshly
gathered, full-level estimates -- and the pop that comes from (b) does not
go away on its own, it decays *back* into the deficit.

**What runs now:**

- `RT_FXQ_EXP=0` (the default, `=` 1 puts it back): the quarter denoisers
  are created with `autoExposureEnabled = NO`. Their inputs are raw scene
  linear, not the 16-bit-exposed content the exposure was made for, and the
  reversible-tonemap experiment had already found nothing in the HDR range
  to protect.
- `RT_FXQ_HANDOVER` bits (default **5**): 1 the class-switch announce above,
  4 the stab's cross-class refusal; both together beat either alone, and
  2 (a one-frame 16-ray boost of the switched content, the fresh texels'
  boost) measured as an *added* burst on the first settle frame and is left
  opt-in.

With both, the stop burst is gone at AE-off (the first settle frames go
16.5, 10.5, 8.5 ... 4.3 RMS against the settled look, no second-frame peak)
where the exposure-on baseline spiked 14.0 on its second. (A single stop,
and a different core mask from the table below: the twins below show the
second-frame peak varies by 2x with the frame the stop lands on.)

**The stop frame was never announced (fixed the same day).** The first
version compared each texel's class every frame, gated on `fxq_behind` --
which is already 0 on the stop frame, since nothing moves then. So the
reactive mask never fired at the stop, and it fired on every texel entering
or leaving a body's coverage in motion, where nothing had switched. Against
the switch-frame-only version, 6 twins each, 4 m/s, AE off
(`tmp/2026-10-19-handover/q2`, `stopflash.py` with `DARK=80`, `flick2.py`
with `THR=80`):

| | settle RMS s00 / s01 / s02 | sum s00-s11 | core churn in motion |
|---|---|---|---|
| every frame | 12.7 / 22.4 / 17.5 | 139 | 5.96 |
| switch frame only | 12.8 / 15.0 / 12.5 | **111** | 5.96 |

### A resting body stays in the movers' layer (2026-10-21)

**Why any handover flashes.** The settle after a stop (AE off) went: the stop
frame dark (49-56 against a converged 63-65), then 65-91, then down over ~15
frames. That decay is the denoiser's own bias: at 1 ray MetalFX's steady
state sits ~20% below the true level (the exposure sweep above), and a
denoiser restarting on the body shows the true level first and sinks back.
No announce can remove it -- only not showing the restart.

**What runs now: learn underneath, then cross-fade.**

- `dynfade.go` keeps a *rest* per dynamic primitive, independent of
  `RT_DYN_SKIP`: 1 while it moves, falling to 0 over `dynRestFrames` (45,
  `RT_DYN_REST`; 0 is the old immediate handover) after it stops.
  `Scene.dyn_state` holds 1 + rest per `prims[]` entry (0 static); the
  moving bodies' denoiser runs while anything moves *or rests*.
- `trace_main` writes the primary hit's state per pixel (`Scene.dyn_px`, the
  tail of the motion buffer).
- `fxq_texel_mover` counts resting body pixels into the movers' layer (a
  moving one still wins `mpix`), so the movers' denoiser carries a body
  through its stop with zero motion -- no restart there.
- The static denoiser gets the surface *behind* a body only where its
  sample moves (`top`); at a resting body it gets the body, so it restarts on
  it at the stop, unseen. The handover is now per texel and exact: the stab
  history's `FXQ_PREV_BODY` bit says fx_* held a body's own surface, and the
  announce (bit 1) and the stab's refusal (bit 4) fire where it changes --
  a stop or a start, not a moving body's coverage passing over and not a
  rest running out. `Scene.fxq_mov_was` is gone.
- `fx_quarter_upsample` takes a resting body's pixels from the movers'
  denoiser while rest > `FXQ_REST_HI` (0.6, ~18 frames), then cross-fades
  to the static one by `FXQ_REST_LO` (0.15).

**Result** (6 twins each, 4 m/s, AE off, `tmp/2026-10-21-rest/q1`,
`agg.sh`; block core level and RMS against settled):

| | s00 | s04 | s08 | s12 | s16 | s20 | peak | sum s00-s59 |
|---|---|---|---|---|---|---|---|---|
| `RT_DYN_REST=0` level | 49.8 | **65.7** | 63.9 | 63.2 | 62.6 | 62.5 | 16.6 RMS at s01 | 211 |
| `RT_DYN_REST=45` level | 49.3 | 54.5 | 58.5 | 60.8 | 62.4 | 63.7 | 14.2 RMS at s00 | **190** |

The flash is gone: the level rises monotonically. Moving churn is unchanged
(5.93 against 5.97).

**What is left is the moving level.** s00 continues the moving frames'
level (the block's core ~10-25% below its settled look in motion), and the
rise after it is the movers' denoiser converging once the body holds still
-- the "moving path's own level deficit" below. It is continuous now, not a
jump; closing it needs the deficit itself fixed (more rays or a less noisy
input for the movers' texels, matched by the static denoiser's level, or the
bias removed for both).

**Cost:** the movers' denoiser (~1.2 ms) runs `dynRestFrames` longer after
each stop; with nothing dynamic, `dyn_state` is null and nothing changes.
Untested: a body starting to move from rest after its rest ran out still
restarts the movers' denoiser.

**Still open.**

- **The body's remaining churn in motion** (~2.2 levels on late pairs) and
  the *moving path's own level deficit*: the `fxm` denoiser's II for a body
  under continuous motion sits ~4x below its true level (its input redraws
  every frame at ~1.4 quarter-texels of seed march). The variance-side fix
  (more rays there, or a world-space irradiance cache, which gathers dozens
  of pixels per cell) is the same one that fixes the rest-scene deficit that
  remains after exposure-off at 1-2 rays (~25%).

### Window bars and a swimming sphere: a pre-filter and a wider clamp (2026-10-29)

**Views** (office-sunset index, gpuprof flags as the app's HUD prints them):
`lamp: -cam-x 64.9 -cam-y 210.2 -cam-z 103.2 -yaw-deg -915.8 -pitch-deg 20.86`
(the sphere lamp in front of the window bars) and `sphere: 83.7, 201.3, 99.11,
yaw -91.4, pitch 12.38`.

**What it was.** The bars near the lamp looked speckled, and only with the
lamp on. Not the lamp shade's albedo of 8 (capped for bounce rays anyway, now
`RT_BOUNCE_ALB_CAP`, 10.8 -> 10.2 RMS), not the light sampler, not thin
geometry (`RT_BOUNCE_THIN`, off: 10.3 -> 10.5 and +1 ms). `RT_BOUNCE_VIEW`
(1 input, 2 MetalFX, 3 stab, 4 upsampled, 5 same-surface map) showed it: the
bar segment nearest the lamp came out of *MetalFX* +17 display levels
brighter at 1 ray than at 16, though the 1-ray input is unbiased. MetalFX's
answer to a noisy input is not its mean.

**What runs now.**

- `fxq_prefilter` (`RT_FXQ_PRE`, 5x5 by default, 0 off, not under ReSTIR
  GI): the raw gather averaged over its own surface -- binomial weights,
  normal and depth agreement fading by `fxq_stab`'s limits -- before MetalFX.
  `bounce_quarter` stashes the raw gather in this frame's stab slot.
- `fxq_stab`'s still clamp at 7x7 (`RT_FXQ_STAB_CLAMP` 3, was 1). The calmer
  input narrowed the range the clamp holds history to, and at 3x3 history
  followed MetalFX's every flicker: the sphere swam twice as much as without
  the filter.

**Numbers** (against 16 rays, display levels; churn is the frame-to-frame
RMS of a still camera on the sphere):

| | bars RMS | strip | sphere churn | sphere vs 16 rays |
|---|---|---|---|---|
| before | 10.17 | +22.7 | 0.57 | 6.45 |
| pre-filter 5x5, clamp 3x3 | 2.74 | +3.9 | 1.29 | 3.80 |
| **pre-filter 5x5, clamp 7x7** | 3.18 | | **0.38** | **2.72** |

Cost within timing noise at both views (13.2-13.3 ms sphere, 14.0 ms lamp).
4 rays everywhere, for comparison, took the bars to 4.6 for ~5 ms.

**The sphere's swim is all bounce, and the stab's memory sets it.** With the
bounce off its interior does not change frame to frame (0.00); the AA mode
barely matters. Through the chain the change is 19.4 (input) -> 1.45
(MetalFX) -> 0.65 (stab) -> 0.42 (upsampled). `RT_FXQ_STAB` is now 32 frames
(was 16):

| sphere, still camera | churn | vs 16 rays |
|---|---|---|
| stab 16 | 0.71 | 3.63 |
| **stab 32** | **0.29** | **2.95** |
| stab 64 | 0.30 | 2.99 |
| stab 16, `RT_FXQ_GRAD=0` | 0.43 | 3.25 |

64 gains nothing: something else caps the history, and `fxq_grad`'s change
detector is the suspect -- with it off the swim drops too, so on this view
it fires on one-ray noise. Not turned off: it is what keeps a lighting change
from lagging. Unmeasured: how much slower a change the detector misses now
fades in.

**A running mean in front of MetalFX (`RT_FXQ_PACC`, 8 frames).** Averaging
after MetalFX barely thins its blotches -- they are correlated over many
frames. What MetalFX is *given* decides them: the sphere's blotch-scale drift
(7x7 blur, per-pixel std over 32 still frames) is 0.48 at 1 ray, 0.08 at 4
and 0.01 at 16. So `fxq_prefilter` now also keeps each texel's filtered
gather as a running mean over up to 8 frames still and 2 once the texel moves
(`fxq_pacc_step`: fxq_stab's reprojection and same-surface tests against
last frame's geometry, cut by `fxq_grad`, restarted where `bounce_quarter`
marks the texel reactive) and hands MetalFX that.

| sphere, still | drift (twins) | vs 16 rays | moving penalty |
|---|---|---|---|
| no running mean | 0.40 / 0.62 | 3.33 | +0.17 |
| **8 frames** | 0.20 / 0.20 / 0.22 | 3.02 | +0.09 |
| 16 frames | 0.18 / 0.25 | 2.75 | **+1.38** (lag) |

Bars unchanged (3.3-3.4); cost within timing noise. Trap hit measuring it: a
running mean that does not step while switched off is stale history when
switched on (one -ab-env block read 2.19 and 6.51); the filter now clears it.

**Only on curved surfaces that stand still.** Walking into the front office
(`floor: 44.7, 201.3, 14.1, yaw -372.3, pitch -18.39`, `-cam-vel
0.010,0,-0.046`) the floor came out 2.4x blotchier with it (1.64 against
0.74, blotch-scale RMS against a 16-ray walk): a floor moving a fraction of a
texel a frame kept ~6 frames, resampled at a shifted position every frame on
top of MetalFX's own history. Two gates now: from `FXQ_PACC_MOVE_PX` (0.1
quarter texels a frame) it passes the frame through, and it accumulates only
where the normal turns towards the same-surface neighbours
(`FXQ_PACC_BEND_LO`..`HI`, 1 - cos 0.0003..0.0015; a sphere 30 texels across
turns ~0.002, a plane 0) -- spheres, capsules, poles, not floors and walls.

| separate processes, 4 samples each | sphere drift | floor still | floor walking |
|---|---|---|---|
| `RT_FXQ_PACC=0` | 0.65 | 0.62 | 0.74 |
| gated running mean (default) | **0.16** | 0.62 | 0.74 |

Measure these in separate processes with the setting fixed at startup:
switched inside one, MetalFX's long history carries the previous variant's
regime into the next block.

### Optimization pass (2026-10-29)

Office-sunset, app settings (MetalFX AA, quarter bounce, 1 ray), the lamp,
sphere and floor views above; interleaved rounds, rounds disturbed by
another GPU load (20-40 ms spikes for every variant) left out. Frames are not
bit-identical between gpuprof processes (MetalFX: 0.85 RMS run to run), so
"unchanged" means within that.

| change | lamp | sphere | floor | image |
|---|---|---|---|---|
| reflection blur: one tap per pixel below 16 px (was 33 rounded onto a few) | -0.1 | **-0.5** | 0 | unchanged |
| soft-shadow gathers: one tap per pixel below 30 px (was 61) | -0.2 | **-0.3** | -0.07 | unchanged |
| upsample reads tap geometry from `sf_geo` (`shadow_pack` moved ahead of `bounce_resolve`) | | within noise | | unchanged |
| running mean: gate first, skip history reads on flat or moving texels | | within noise | | unchanged |

Priced, not taken: the guard band (`RT_FXQ_GUARD` 16, +0.6 ms; 8 brought back
the edge seams measured above) and `trace_main`'s remaining levers
(docs/megakernel-optimization.md: they cost pixels).

### Clean-up and optimization pass (2026-10-15)

**Removed:**

- **MetalFX AA's tonemapped-input path** (`RT_TAA_LDR`), with its scaler,
  textures and blits. Linear input is the only path now.
- **Knobs measured to do nothing:**
  - `RT_TAA_REACT`: motion-driven reactivity.
  - `RT_TAA_DYN_OBJ`: reactivity on the moving object.
- **Diagnostics and A/B knobs:** `RT_MFX_DEBUG`, `RT_TAA_PHASES` (32 is fixed
  now) and gpuprof's `AA=mfx-<cfg>`.
- **The paired replay's knobs.** Gain, radius and reactivity are constants
  now; reach and stride are gone.

**Faster.** The atrium entrance standing still went from 20.27 to 17.87 ms
(-12%). A chair moving in the front office went from 14.36 to 14.06 ms. Both
are image-neutral against a twin-baseline noise floor.

| change | still | moving |
|---|---|---|
| `fi_gbuffer` takes `trace_main`'s hit distance (`motion_ws.w`) instead of tracing again | -0.81 ms | -0.27 ms |
| The paired replay runs only on a frame where something moved (`fxq_pair_live`) | -1.70 ms | 0 |
| The end-of-frame copy of prims and instances only when they were written | 0 | 0 |

The copy skip is kept anyway: it saves a 7 MB copy each still frame.

**Tried and not kept: jitter-aware shadow reuse.** Under MetalFX AA, shadow
reuse fails on two cases:

- **Reprojected records.** It accepts one only within 1.5 pixel widths, which
  a jittered hit on a floor seen edge-on exceeds: 24.5% "no history" at the
  entrance.
- **First hits in reflections.** These want the exact same point, which the
  jitter never repeats.

Footprint-scaled matching cut a third of the shadow rays (231k -> 144k) and no
time at all: 18.43 against 18.35 ms still, 13.99 against 14.06 moving. The
lanes that still trace at shadow edges hold their SIMD groups.

### Shimmer under the jitter (2026-10-15)

Three reports, all standing still:

- the blurry reflection of the ceiling light grid in the atrium floor;
- the blinds behind the north glass, seen from across the room;
- the contact shadow where the glass wall meets the floor.

All three flickered frame to frame under MetalFX AA and not under own AA.

**Measured with** `tmp/2026-10-13-mfxaa/flicker.py` over 24 still frames, at
the reported poses. Scores are the mean frame-to-frame change, with the count
of pixels flashing by more than 25% in brackets.

| pose | shipped | lobe seed pinned | **+ hysteresis 0.3 (default)** | centre shading | centre + hysteresis | own AA |
|---|---|---|---|---|---|---|
| refl (45.8, 201.3, 48.1, yaw -180.7, pitch 8.94) | 0.79% (4716) | 0.49% (2512) | **0.17% (1520)** | 0.26% (980) | 0.06% (387) | 0.08% (527) |
| glass (43.3, 201.3, 10.1, -183.6, -6.53) | 0.12% (445) | 0.12% (438) | **0.04% (207)** | 0.10% (359) | 0.01% (99) | 0.07% (327) |
| blinds (31.2, 201.5, 11.6, -46.1, 3.95) | 0.28% (2317) | 0.28% (2310) | **0.09% (670)** | 0.25% (2234) | 0.01% (177) | 0.02% (449) |

**Cause.** The jitter, and nothing downstream of it: with the jitter at zero,
all three fall to AA-off levels. Each frame shades one ray, at a different
place inside the pixel. That one ray decides whether a distant slat is hit,
and which way a glossy lobe goes. MetalFX keeps a change of a whole slat or a
whole highlight as new content instead of averaging it.

**What runs now:** the pinned seed (`Scene.taa_stable`, `RT_TAA_STABLE`,
default 1) and the hysteresis. Centre shading (`RT_TAA_STABLE=2`) is built
and kept as an option, but is off.

**Why centre shading is off.** It makes flat surfaces the steadiest of all,
but a curved mirror -- a metal ball -- then reflects through one fixed ray per
pixel. The reflected image has no sub-pixel variation left for MetalFX to
antialias, and it converges jagged (found in the app, 2026-10-16).

**The parts:**

- **The glossy lobe's seed is pinned** (`lobe_seed`, level 1). `jitter_dir`
  bends a mirror ray by a function of the world hit point, finer than a
  distant pixel. Seeded from the jittered hit, each frame landed on a new
  phase of it. It is now seeded from where the pixel centre's ray meets the
  hit's tangent plane.
- **Centre shading** (level 2, off by default). `trace_main` traces the jittered ray and the
  centre's. Where both meet the same surface (`taa_same_surface`: same
  primitive and instance, distances within `TAA_SAME_T` = 3%), it shades the
  centre's. The colour then cannot depend on the phase. Only pixels an edge
  crosses keep the jittered sample, so MetalFX still has coverage to
  antialias from.
  - `ray_color` takes the hit it is handed (`primary_pre`) instead of tracing
    it a third time.
  - `motion_ws.w` records which ray was shaded: below -1 means the centre's,
    at distance `-w - 1`. `primary_ray` / `primary_jit` read it.
    `bounce_quarter` and `fi_gbuffer` rebuild the hit point and the motion
    vector along that ray. Rebuilt along the other, a grazing floor's point
    lands centimetres off the surface: the first build flashed the whole floor
    (7.6%, 46k pixels).
- **Quantization hysteresis** (`taa_hysteresis`, `Scene.taa_hold`,
  `RT_TAA_HYST`, default 0.3 steps).
  - Why: MetalFX's result still moves a little with the phase where its input
    does not, and the 15-bit quantization turned that into whole-level flips: a
    speckle across dark walls. With raw output (`-quant 3`), centre shading
    alone already took the blinds from 2316 flashing pixels to 11.
  - How: `taa_post` keeps each pixel's last dithered colour until the new one
    is 0.3 of a step away. The gate is per pixel and by value, so a moving
    object or a lamp passes at once. The moving-chair test scored the same
    with and without it, and showed no stuck pixels.
  - Band: 0.6 removed slightly more flicker but held pixels up to a level off
    and mottled the Bayer pattern on flat floors. At 0.3 the held frame is 0.6
    levels from the converged mean on average, and the dither still reads as
    dither.

**Cost of centre shading.** Interleaved, three rounds, both orders (the
default costs nothing measurable):

| pose | still | strafing |
|---|---|---|
| blinds | ±0 | +0.5 ms |
| refl | +0.2 ms | +1.2 ms |
| entrance | +0.3 ms | +1.3 ms |

Before the hit reuse, centre shading cost +2 to +3 ms.

**Centre shading in motion.** Strafing, at all four poses and in both orders:

- **Moving frames** are as sharp as before, within 1%.
- **Settled frames** are 2-4% sharper, because the reflections are no longer
  jitter-smeared.
- **"Sharpness kept"** reads 2-4 points lower, only because its reference is
  that sharper settled frame.

**Tried and not kept:**

- **A reversible tonemap around MetalFX** (`c / (1 + max c)`), for HDR
  outliers at the lights: no effect at any pose.
- **A different jitter sign per axis.** The shipped `--` is right; the other
  three were 2-7× worse.
- **No jitter, with own AA's in-frame edge pass in front of MetalFX.** Flat,
  0.02-0.04%. But without the jitter MetalFX adds no edge antialiasing: the
  frame is own AA's, stair-steps and cost included (+2.5 to +7 ms).
- **Telling MetalFX no jitter while keeping it** (true for centre-shaded
  pixels). The blinds dropped to 0.08%, but MetalFX then clamped the edge
  samples away, and edges stair-stepped like own AA's.
- **A hold on still pixels after MetalFX**, averaging over the full jitter
  cycle. Pixels that qualified and pixels that did not showed two different
  pictures, with a blocky boundary around moving objects. The hysteresis gate
  replaced it.

**Still open:** thin distant geometry (railings, balcony edges) shimmers
where the edge itself crosses the pixel. That is coverage, and one jittered
sample a frame cannot make it stable.

## Frame interpolation

Built 2026-09-28. Key **3** in the app (it used to toggle AO, which now stays
on); `gpuprof -fi` dumps the interpolated frames as `<dump>-fi.rgba` /
`<dump>-NN-fi.rgba`. Pure backend only, since it needs the rest of MetalFX.

- **Auto by default.** It turns itself on when the smoothed GPU time per
  traced frame goes above 16.7 ms (below 60 fps) and off below 14.5 ms
  (`fiOnMS` / `fiOffMS` in `internal/app/app.go`, set 2026-10-03). While FI is
  on, every other `Draw` presents the held frame instead of tracing, so the GPU
  idles for that vsync and the traced rate is capped at 30. The cost of the
  low threshold: a ~50 fps scene becomes 30 real plus 30 interpolated frames,
  a steady 60 on screen but slower to respond, and the HUD's traced-fps number
  halves. Until 2026-10-03 it was 28/24 ms for that reason, and a first
  16/13.5 ms setting had been judged worse to play at 18 ms. The gap keeps a
  frame rate that hovers at the threshold from flipping it every few frames. The HUD
  shows `FI[3]:auto` or `auto(on)`. The Metal backends now report GPU time
  (command-buffer timestamps), which also fills in the HUD's GPU readout.
- **Pacing:** a `Draw` that traces presents the frame halfway between the last
  two real ones and holds the real one for the next `Draw`. That makes two
  presented frames per traced one, and costs half a traced frame of latency.
  With pipelining, a 25 ms frame traces at 30 fps and presents at an even 60.
  A frame much slower than 33 ms alternates one-vsync and two-vsync intervals.
- **What it interpolates:** the finished RGBA8 frame, after tonemap and dither,
  so it works under every MetalFX mode and AA setting. At the end of the
  command buffer, the output buffer is blitted into one of two colour
  textures, and the interpolator runs against last frame's copy. The result
  is blitted to a shared buffer that the host collects along with the frame.
- **Depth and motion:** `fi_gbuffer` traces the primary ray once more per pixel.
  Nothing else has depth for every pixel: `ShadowAux` records only diffuse
  hits, and the MetalFX G-buffer exists only in trace_main's FX variant.
  Glass and mirrors therefore move with their surface, not with what they
  reflect.

Office, walking forwards at 0.3 units per frame, 1 ray with quarter bounce.
Mean error against a render at the midpoint pose: the interpolated frame 3.32
levels (p99 31), the real frames either side 7.15 and 6.96 (p99 134 and 130).
What remains is thin outlines at silhouettes and colour fringing on the
vertical slats. Cost: +0.9 ms per traced frame (17.7 against 16.8,
interleaved).

## Optimization avenues only Metal offers

Recorded 2026-09-28, when the question was whether the pure backend is worth
keeping. Alone, its ~5% over the naga backend is not visible in play (63 vs
66 fps at the skyway, and under the default 60 fps cap, nothing at all), and
not worth a second shader codebase. These are what could make it worth it,
ordered by evidence.

"Only Metal" means only Metal *in this project*: the wgpu Go binding
(v0.17.1) was checked for the features each one needs.

### 1. Per-scene specialization via function constants -- measured, −10 to −13%

The WGSL backend already compiles out features a scene does not use
(`internal/webgpu/shaders/specialize.go`,
[shader-specialization.md](shader-specialization.md): terrain, water and
campfire −9%, unused primitive kinds −3%, "skyway views ~12% faster,
bit-identical"). **Both Metal backends ship with every `FEAT_*` compiled in**,
so they forgo that win. The naga backend cannot recover it -- its library is
precompiled. The pure backend can, with function constants set at pipeline
creation, the mechanism `FX_MODE` already uses.

Sized by setting `FEAT_TERRAIN`, `FEAT_WATER` and `FEAT_CAMPFIRE` false by hand
for office-sunset, which has none of them. Interleaved, three rounds, bounce 1,
bit-identical on both views:

| | naga + MetalRT | pure | pure, specialized |
|---|---|---|---|
| colonnade | 17.7 ms | 16.8 ms | **14.6 ms** (−18% vs naga) |
| skyway | 15.9 ms | 15.1 ms | **13.6 ms** (−14% vs naga) |

The primitive-kind flags were not included and are worth ~3% more on the WGSL
side. Doing it properly: `FEAT_*` as function constants, set from the same
scene analysis `specialize.go` performs, pipelines cached per feature set and
rebuilt when a reload changes it. The WGSL lesson carries over: gate at call
sites, never inside the callee (+84% there, from register allocation).

### 2. SIMD-group intrinsics -- untried

`simd_ballot`, `simd_shuffle`, `simd_prefix_exclusive_sum` (all compile; see
[metal-transition.md](metal-transition.md)). The binding exposes no subgroup
feature, so WGSL cannot reach them here. The target with evidence behind it:
an AA tap costs ~4x a primary ray, and ~3.5x of that is lanes in one SIMD group
doing unequal work ([aa-tap-tuning.md](aa-tap-tuning.md)). Also: filter passes
exchanging neighbour taps through shuffles instead of memory.

### 3. Per-kernel occupancy control -- untried, minutes to test

`[[max_total_threads_per_threadgroup(N)]]` lets the compiler be told to fit N
threads, trading spills for occupancy per kernel. The megakernel is pinned at
384 threads by a register peak nobody has located
([metal-backend.md](metal-backend.md)); WGSL has no equivalent. Scratch, not
registers, is what has moved this renderer before, so this can go either way.

### 4. The Xcode GPU shader profiler -- tooling

Per-line cost and the compiler's register and spill figures per kernel, from a
programmatic GPU capture (`MTLCaptureManager`). Aimed directly at the peak in 3,
which ablation has not found. Nothing comparable exists for wgpu.

### 5. Concurrent dispatch with precise barriers -- untried, small

`run_chain` puts a full buffer barrier after every one of up to 16 kernels.
A concurrent compute encoder with barriers only where a pass reads another's
output would let independent passes overlap. Expect a few percent at most: the
passes are short, and most do depend on their predecessor.

### 6. Plain boxes as triangle geometry -- speculative

Every candidate a ray meets calls a custom bounding-box intersection function.
Boxes without holes could instead be 12 triangles, which Metal's intersector
tests natively without a function call, in hardware from M3 on. Unknown on M2,
and the shading would need the box face from the triangle index.

### Not Metal-only, for the record

- **Half precision.** Apple GPUs run `half` at twice the rate and it halves
  register use, which matters under a register-bound occupancy -- but the
  binding exposes `FeatureName_ShaderF16`, so the WGSL path could use `f16` too.
- **Threadgroup-memory tiling** of the filter passes (the 61-tap penumbra
  filter reads global memory per tap). WGSL has workgroup memory.
- **Wavefront / ray sorting.** Possible in both; see
  [bounce-kernel.md](bounce-kernel.md) for why it has not paid at this scale.

## How the port was made, and the bugs it found

A one-shot transliterator (`tmp/wgsl2msl.py`, not kept) produced the first cut,
matched to naga's lowering where WGSL and MSL disagree. After that the files were
edited by hand, and they are not regenerated.

**Program-scope state.** MSL has no mutable globals; WGSL has 30 buffer globals
and 19 `var<private>` ones. naga threads them through every signature, which is
why its output is unreadable. Here every function is a member of `struct Tracer`
(`tracer.metal` includes each module's functions inside its body), private
globals are members (`tracer_state.h`), and buffers are reached as `S.name`
through the scene argument buffer. Function bodies read almost exactly as the
WGSL did, and members call each other in any order.

Each module is two headers: `<module>_decl.h` for structs and constants at
namespace scope, which the scene argument buffer and member signatures need
declared first, and `<module>.h` for functions.

**Semantics matched to naga, not to MSL defaults:**

- WGSL float→int conversion saturates; a plain MSL cast of a negative float to
  `uint` is undefined. `to_u32` / `to_i32` in `scene.h` clamp at naga's bounds,
  including the one vector case, `bounce_seed`'s spatial hash.
- WGSL `round` is round-half-to-even: `rint`, not `round`.
- `vec3` followed by a scalar shares its 16-byte slot in WGSL; plain MSL
  `float3` is 16 bytes. Those fields are `packed_float3`, and every host-shared
  struct has a `static_assert` on its WGSL size (`Params` 544, `Prim` 160,
  `ShadowAux` 288).
- `x % n` with a runtime `n` is zero-safe (`umod`), as naga lowers it.
- Same compiler flags as `gen.sh`: `metal3.0`, default fast-math.

**Two bugs the first parity run caught, both of which compiled cleanly:**

- **`switch` fell through.** WGSL `case` blocks do not; C's do. The one switch
  picks the sky by `params.sky`, so every case fell into `default: clear_sky` and
  a sunset scene rendered a clear blue sky everywhere a ray reached one -- 44% of
  the colonnade, all of it seen through glass.
- **A parameter was rewritten into a buffer.** `bvh_nearest_subtree` takes
  `blockers: bool`; the rewrite of buffer names to `S.name` turned its test into
  `S.blockers`, a non-null pointer, always true.

## Known divergence carried over

`blocker_isect` keeps the **nearest** candidate blocker distance, as the naga
backend's does. The WGSL walk, with `SHADOW_WIDEST_BLOCKER = true`, keeps the
**farthest** and returns the first opaque hit in far-first order. So both Metal
backends already size penumbrae slightly differently from WGSL where occluders
overlap. Kept for parity; left alone by request until the soft-shadow work.

## The binding model

`struct Scene` (`msl/scene.h`) holds binding *b*'s GPU address at offset
`8*b`, then the two acceleration structures, then `aa_list_len` -- what
`arrayLength(&aa_list)` returned, since a pointer carries no length and that
bound is semantic. `mtl_pure_frame` rewrites it each frame (a rebuild replaces
the structures). Tracing kernels also take `struct RTTables` at index 1: an
intersection function table is valid only for the pipeline that made it.

`aa_resolve` went from 31 bindings to 2. Adding a buffer is now a field, not a
bind slot, which is what [metal-transition.md](metal-transition.md) milestone 2
asked for.

## Rebuilding

    sh internal/metal/genpure.sh      # after editing internal/metal/msl/
    go build -o tmp/gpuprof-g ./cmd/gpuprof

The library is embedded. As with the naga backend, an edit does nothing until
the script runs and the binary is rebuilt, and `pure.sha256` turns that into a
startup warning.
