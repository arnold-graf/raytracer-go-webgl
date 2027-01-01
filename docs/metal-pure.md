# The pure-Metal backend

**Status:** built, at parity with the naga Metal backend, **~5% faster** on an
identical image, pipelined in the game. **The game's default since
2026-10-03, and the only renderer since 2026-12-27.** It needs a Mac whose GPU
supports Metal ray tracing.

**The WGSL backends were removed on 2026-12-27**: WebGPU, and the naga Metal
backend that ran the same WGSL. Comparisons below against "naga" or "WGSL" are
history, and so are the `-backend`, `-metal` and `-ablate` flags in old command
lines (`gpuprof -puremetal` is still accepted and does nothing). The code last
existed in commit `b5a11f7a`, together with `cmd/pathtrace`, `tools/metal-rt`,
`tools/spills`, `tools/occupancy` and the documents about them:
`metal-backend.md`, `metal-transition.md`, `path-tracer.md`,
`bvh-traversal.md` and `shader-specialization.md`. `internal/webgpu`'s scene
packer lives on as `internal/scenepack`.

MetalFX on the whole frame **failed its gate** (below) and has been removed.
MetalFX on the diffuse bounce alone, gathered at quarter resolution, is this
backend's bounce denoiser (`RAYTRACER_METALFX=3`, the default; `=0` is SVGF).
MetalFX temporal AA, as a separate pass, is the app's AA since 2026-10-26
([MetalFX AA](#metalfx-aa-2026-101314)).
The clay face is hit kind 3, an SDF head sphere-traced beside the acceleration
structure, compiled in only for scenes with a `[clay_face]` table (`msl/clay.h`).

**Removed experiments.** Everything below still describes what was tried and
measured, but the code is gone. `git show <commit>:<path>` brings back any file.

| Experiment | Flags | Why it went | Section |
|---|---|---|---|
| Our own accumulator in front of MetalFX (`fx_quarter_history`) | – | MetalFX filtered less when handed a quieter input, and history fed into it ghosted. Last in `3957c2f2` | [Hot spots, swim…](#quarter-resolution-bounce-hot-spots-swim-and-our-own-accumulator) |
| Noise-driven ray target | `RT_FXQ_NOISE` | No frame budget: the night villa ran nearly every sample at 4× rays (+14 ms). Last in `3957c2f2` | [Rays where the bounce is noisy](#quarter-resolution-rays-where-the-bounce-is-noisy) |
| Two running means split by frequency (`fxq_blend`, `fxq_split`) | `RT_FXQ_BAND` | Replaced by MetalFX alone with decorrelated samples, then `fxq_stab`. Last in `3957c2f2` | [Two running means](#quarter-resolution-two-running-means-split-by-frequency) |
| Half-resolution shadow visibility | `RT_HALF_SHADOWS` | The hard-shadow guard that fixed the AA flicker erased the frame-time gain; removed 2026-12-26 | [Half-resolution shadow visibility](#half-resolution-shadow-visibility-removed-2026-12-26) |

The rest went on 2026-10-02 and last existed in commit `b09388ca`:

| Experiment | Flags | Why it went | Section |
|---|---|---|---|
| MetalFX on the whole frame (denoiser + TAA, trace_main's `FX_MODE` variant) | `RAYTRACER_METALFX=1`, `-metalfx`, `RT_FX_BYPASS`, `RT_FX_EXPOSURE` | Failed its gate: 3× worse fidelity than SVGF, and a second trace_main compile at every startup and specialization | [MetalFX denoising](#metalfx-denoising-built-measured-failed-its-gate) |
| MetalFX temporal AA alone | `RAYTRACER_AA_TEMPORAL`, `-taa` | Needed the same `FX_MODE` compile; never adopted | [Spatial and temporal AA](#spatial-and-temporal-aa-separately) |
| MetalFX on the full-resolution bounce | `RAYTRACER_METALFX=2`, `-metalfx-bounce` | Superseded by the quarter-resolution mode | [Bounce only](#bounce-only-the-scope-was-not-the-problem) |
| World-space irradiance cache | `RT_FXQ_CACHE`, `RT_FXQ_DETAIL`, `RT_FXQ_SEED`, `RT_FXQ_LIFE`, `RT_FXQ_STATS`, `RT_FXQ_DUMP` | Looked worse in the app; opt-in from 2026-10-01 until its removal | [World-space cache](#a-world-space-irradiance-cache-after-solari-bevy-017) |
| SVGF temporal gradients, guard band, quarter gather | `RT_SVGF_GRAD`, `RT_SVGF_GUARD`, `RT_SVGF_QUARTER`, `RT_SVGF_Q_LEN` | SVGF still sparkled, ghosted and ran slower than MetalFX in the app | [SVGF takes over…](#svgf-takes-over-the-quarter-paths-strengths-2026-10-02-removed) |

What stays in pure Metal: plain SVGF (`RAYTRACER_METALFX=0`, at parity with
WGSL), the quarter-resolution MetalFX bounce with `fxq_pairs`, `fxq_grad` and
`fxq_stab`, ReSTIR GI on that bounce (opt-in, `RT_GI`;
[restir-gi.md](restir-gi.md)), MetalFX AA, volumetric fog, and frame
interpolation.

## The frame today (updated 2026-12-26)

The sections below are a lab notebook in date order, and several describe
designs that were later removed. This is what runs now, per frame, in the
app's startup state: bounce on at 1 ray (key 8; on at startup since
2026-10-03), MetalFX AA (key 7; since 2026-10-26). Pass order is `chain`
in `pure.go`. To time or dump this state with gpuprof, pass
`-bounce 1 -bounce-tile 2 -bounce-glass -metalfx-bounce-quarter -mfxaa`.

| Pass | What it does | Settings (defaults) |
|---|---|---|
| `trace_main` | Full resolution: primary hit, direct light, reflections, the `ShadowAux` record. No gather in this mode. Primary rays are jittered for MetalFX AA. | |
| `shadow_rays` | Traces the shadow rays `trace_main` listed, densely packed. | `RT_SQ_CAP=0` traces them in `trace_main` instead |
| `shadow_apply` | Adds the answered lights to the pixel, the held-out reflection and refraction, and the `ShadowAux` record. | |
| `sv_edges` | Marks shadow edges in this frame's reusable shadow answers. | `RT_SHADOW_REUSE=0` turns reuse off |
| `refl_fill`, `refl_blur_h/v` | Fills in the reflections non-lead pixels skipped, then blurs rough reflections in screen space, one tap per pixel below 16 px. | |
| `fxq_pairs` | Replays every quarter texel's sample from last frame, on a frame where a shadow caster at least 1.2 m long moved (a door, not a person's arm); the ratio drives the denoiser's reactive mask and rescales `fxq_stab`. | `RT_FXQ_PAIR=0` turns it off, `RT_FXQ_PAIR_MIN` sets the length |
| `fxq_grad` | Replays one kept sample per 4×4 tile from last frame; the difference is pure lighting change. | `RT_FXQ_GRAD=0` turns it off |
| `bounce_quarter` | One sample per 2×2 block (always the top-left pixel), cosine rays, spread 1. Builds the low-resolution G-buffer. Also traces stand-ins for emissive or glass holes, and a guard band off-screen. Behind glass or through a portal it gathers at the true hit `trace_main` recorded (`thru_recorded`). Each bounce hit traces one shadow ray, for a light picked by its contribution (`light_sample.h`, since 2026-10-06). | `RAYTRACER_BOUNCE_RAYS` (1), `RT_FXQ_GUARD` (16), `RT_FXQ_RES` (4), `RT_FXQ_SPREAD` (1), `RAYTRACER_BOUNCE_GLASS` (1), light sampling: key L / `RAYTRACER_BOUNCE_LS` (1), `RT_BOUNCE_LS=0` forces off |
| `gi_temporal`, `gi_pair`, `gi_spatial`, `gi_dup` | ReSTIR GI on the quarter samples. Off unless `RT_GI` is set. | see [restir-gi.md](restir-gi.md) |
| MetalFX | Temporal denoiser at quarter resolution, 1:1 (no upscale). | |
| `fxq_stab` | Running mean of MetalFX's answer per texel; the gradient cuts its history. | `RT_FXQ_STAB` (16), `RT_FXQ_STAB_MOVE` (8), `RT_FXQ_STAB_CLAMP` (1) |
| `fog_fill`, `fog_blur_h/v`, `fog_march` | Only with a level with `[fog]` in view: a volume of the light in the air, then its sum along each ray at quarter resolution, composited by `write_pixel`. | `RT_FOG`, see [Volumetric fog](#volumetric-fog-rebuilt-2026-12-27) |
| `thin_find`, `thin_fix` | Under MetalFX AA: find pixels whose surface keeps changing with the jitter and give each its fixed mix of surfaces. | `RT_THIN`, see [Detail finer than a pixel](#detail-finer-than-a-pixel-2026-12-31) |
| `shadow_pack` | Packs the soft-shadow filter's neighbour reads. | |
| `bounce_resolve` | Upsamples 2×, only from samples on the same surface (`fx_quarter_upsample`), remodulates albedo, adds to the frame. Bounce hits shade with albedo at most 1. | `RT_BOUNCE_ALB_CAP=0` lifts the cap |
| `shadow_radius_h/v`, `shadow_soften_h/v` | Contact-hardening soft shadows, one tap per pixel below 30 px. | `RAYTRACER_SOFT_SHADOWS=0` gives hard shadows |
| `fi_gbuffer` | Depth and motion (jitter-free, including object motion) for MetalFX AA and frame interpolation. | |
| MetalFX AA, `taa_post` | Temporal scaler to 2×, then `taa_post` box-filters back down and does grain, tonemap, dither and quantization. | key 7; `RAYTRACER_AA=own` or `off` starts on adaptive AA (`aa_classify`, `aa_resolve`) or none |
| Frame interpolator | Interpolated frames, on automatically when the GPU takes more than 16.7 ms per frame. | key 3 |

**Audience:** whoever edits shaders next, and whoever decides when to flip the
default.

---

## What it is

The same megakernel and filter chain as `metal-backend.md` (removed),
with the shader written in MSL instead of generated from WGSL:

| | naga backend (`-metal`) | pure backend (`-puremetal`) |
|---|---|---|
| shader source | `shaders/modules/*.wesl` | `internal/metal/msl/*.{h,metal}` |
| build | link.sh → naga → mslpatch → mslbind | `internal/metal/genpure.sh`: `xcrun metal`, nothing else |
| buffers | 30 bind slots per kernel, at the 31 limit | one argument buffer, `struct Scene` |
| traversal | Apple's intersector, spliced in | Apple's intersector, written in place |
| packer, buffers | shared | shared |
| acceleration structures | one per template under a top level | one tree, no top level (since 2026-12-26) |

Everything outside the shader is the same code: `webgpu.Packer`, `mtl_alloc`
and `mtl_write`, the acceleration-structure build and refit in `metal.m`. The
backend is a second mode of `internal/metal`, not a second package, so the refit
lessons in `metal-backend.md` (removed) apply unchanged.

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

`SetPipelined(true)`: `Render` submits this frame and returns the previous one,
so the GPU renders while the game updates and draws. Enabled in `main.go`; off
for tests, `gpuprof` and preview, which want same-frame results.

**Queue first, then wait (2027-01-01).** `Render` packs, encodes and commits
frame N while the GPU may still be on frame N-1, and only then waits for N-1 and
returns it. Until then it waited first, so the GPU sat idle while the CPU woke
up, packed, encoded and committed: about 3 ms a frame in a recording of the
game, which turned 16 ms of GPU work into 52 fps. Sound, physics and NPCs were
not the cause: they run while the GPU is busy.

Frame N-1 may still be reading the shared buffers, so the CPU must not write
them in place. Each frame therefore has its own staging buffer: `mtl_write`,
`mtl_zero`, moved acceleration-structure data and the scene constants go there,
and blits at the start of the frame's own command buffers copy them into place
in GPU order. The finished picture, pass timestamps and interpolation readback
are per frame too. A full acceleration-structure rebuild still waits for the
GPU first (`mtl_settle`).

`RT_QUEUE=0` restores waiting first, for A/B. `TestQueuedFramesMatchWaitingOnes`
checks that both give identical frames through moves, refits, a rebuild and a
scene change. With 2 ms of simulated game work per frame:

| | wait first | queue first |
|---|---|---|
| Karlsgasse 4 cafe | 11.7 ms | 10.9 ms |
| walking on Karlsplatz | 8.6 ms | 7.8 ms |

The table below predates this and compares pipelining with none.

`gpuprof -pipelined -cpu-ms N` stands in for the game loop with a sleep:

| CPU between frames | synchronous | pipelined |
|---|---|---|
| 5 ms | 21.5 ms | **15.1 ms** |
| 10 ms | 26.9 ms | **15.1 ms** |

The saving is min(CPU time, GPU time) per frame. What the game actually spends
on the CPU per frame has not been measured, so the in-game number is not known.
A drained pipelined frame is bit-identical to a synchronous one.

### Moving bodies get their own acceleration structure (2026-10-06, replaced 2026-12-26)

**The separate structure is gone**: bodies are leaves of the one tree the whole
scene is in, refit in place without the CPU waiting. See
[One tree, two light grids](#one-tree-two-light-grids-2026-12-26). The packer
half below (partial uploads, no CPU BVH refit) still holds.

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

`metal-transition.md` (removed) milestone 0: replace the bounce's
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
`shader-specialization.md` (removed), done at pipeline creation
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

### Bounce rays see albedo at most 1 (2026-10-27)

Lamp shades are made to glow with albedo above 1 (`lamp_albedo = [8,8,7]` on
art-deco-sphere-lamp, and most glowing lamps and monitors). A bounce ray that
hit one reflected 8x the shade's own light back into the gather: a tiny,
extreme source one ray in thousands finds, speckling thin geometry metres
away (the window bars behind that lamp, 10.8 -> 10.2 RMS against 16 rays).
Its light is already its `[[light]]`'s. `bounce_ray_hit` now shades with
`min(albedo, 1)`; what the camera sees is unchanged. `RT_BOUNCE_ALB_CAP=0`
turns it off. No measurable cost.

### macOS 27 made the specialized pipeline slower than the full one (2026-12-26)

The office's skyway fell to ~32 fps the day macOS 27.3.1 went on. Same
binary, same scene, app settings, looking out of the skyway (`45.5, 201.5, 35,
yaw 90`):

| features compiled in | skyway | sphere |
|---|---|---|
| everything (`RT_FEAT_MASK=0xfff`) | 19.6 ms | 11.7 ms |
| clay out (`0x7ff`) | 19.5 | 11.6 |
| terrain and water out (`0xffc`) | 21.7 | 12.3 |
| all three out (`0x7fc`, what the office gets) | **33.0** | **16.0** |

Ray counts were the same; `trace_main` alone went from 17 to 26 ms. A fresh
compile was as slow as the cached one. The November build with everything
compiled in ran as fast on macOS 27 as it had on 26, so the cause is what the
new compiler does with the *stripped* megakernel. (Not directly shown: no
specialized timing from macOS 26 exists for this pose.)

**Cause: inlining.** Marking `blocker_bvh_any_hit` noinline alone took the
skyway from 32.5 to 20.9 ms. Marking `add_point_light_raw`, one level up,
brought 33 ms back: a traversal two calls deep is the slow shape.

**Kept**, all in one library (`NOINLINE` in types.h says where it may go):

- `rt_nearest`, `blocker_bvh_any_hit`, `shade_diffuse` and `shade_specular` are
  real calls, so the choice no longer depends on the feature set.
- **The gather behind glass moved out of `trace_main`.** One pixel in four
  behind a pane ran a whole bounce inside the megakernel while its SIMD group
  waited. `ray_color` now records the hit and `bounce_quarter` traces the same
  ray with the same seed. `FEAT_GATHER` compiles the inline gather out.
- **One `nearest_hit` in `ray_color`'s loop** instead of three; a ray bent by
  heat shimmer goes round the loop again, as a portal's does.
- **Portals:** the primary ray's hops are one packed `uint`, undone by
  `portal_near` at the one site that needs it, not a 3x3 matrix and an offset
  live across the loop. `FEAT_PORTAL` compiles them out without `[[portal]]`.

| view | before | after |
|---|---|---|
| skyway along / out / back | 29.7 / 32.0 / 32.2 ms | **17.0 / 17.3 / 17.2** |
| office atrium | 22.7 | **16.0** |
| lamp / sphere | 16.3 / 16.0 | **12.4 / 11.2** |
| villa hall | 18.3 | **16.9** |
| portal gate room / square / flat | 10.4 / 12.5 / 13.3 | **9.4 / 12.1 / 13.4** |

**Image.** Every office and villa view, still and moving, and with adaptive AA
or SVGF, differs from the old build by less than the old build differs from
itself. Two portal faults are fixed, so portal views do change: the far side's
bounce was gathered at a point rebuilt on the near side, and bounce rays in any
level but the first saw the first level's sky and ambient. Karlsplatz inside
the New York scene was 6.6 levels darker than loaded on its own; now 0.2.

**Portal cost now:** 0.3 ms in a portal scene with no portal in view (`flat`,
`FEAT_PORTAL` on against off).

**Tried, no gain:** `surface_at` as a call; `RT_SPECIALIZE_PRIMS`.

**Tools:** `RT_FEAT_MASK=0x..` forces a feature set and `RT_SPECIALIZE_WAIT=1`
makes gpuprof wait for the specialized pipelines. Without the wait, a cold run
times the generic ones, which hid this at first. **After an OS update, time
the specialized and the full pipeline against each other.**

### Changed lights were sent every frame (2026-12-27)

`lightsDirty`, `gridDirty` and `campfiresDirty` were only cleared by a full
rebuild, so once any lamp had changed, the lights and the index table (over a
megabyte) were uploaded again every frame. `packParams` now clears them once the
frame has them, and the table goes only when the grid in it is new.
`TestLightChangesAreSentOnce` checks it. The CPU time saved was not measured.

Same day, tried and dropped: skipping lights that are provably behind a wall;
see [light-culling.md](light-culling.md).

### Shadow rays in a pass of their own (2026-12-27)

Pixels run 32 in lockstep, so a few of them needing a shadow ray cost nearly
what all of them would. `trace_main` now lists the rays it needs (`q_push`,
`ShadowRay` in `scene.h`), `shadow_rays` traces the list with every lane busy,
and `shadow_apply` walks each pixel's list and puts the light where it belongs.

- **Weight:** a listed light carries its full weight in the pixel (throughput,
  AO, what a glossy surface keeps), so AO and the glossy test are worked out
  before the light loop.
- **Own hit:** its lights go in raw, with the hit's accumulators in
  `ShadowRayOwn`: the penumbra record is finished in `shadow_apply` from the
  same sums.
- **Reuse:** a listed ray reserves its `sv_slot`; `shadow_rays` fills it, so
  both passes run before `sv_edges`.
- **The gate that skips invisible shadows** does not know a listed light's
  answer yet and takes it as dark. It can trace too much, never too little.
- **Room:** 3 rays a pixel on average (`SQ_RAYS_PER_PX`; 45 MB at 512x320).
  What does not fit is traced in place, so a full list costs time, not light.
- **Bounce hits** (the light sampler) still trace in place.

New shading code that calls `add_point_light` from `trace_main` must set `q_w`
and `q_chan` first, or its listed lights get the previous segment's weight.

| ms | before | after |
|---|---|---|
| boardroom | 20.35 | 17.73 |
| out of the skyway | 15.61 | 14.84 |
| along the skyway | 15.38 | 14.65 |
| atrium | 14.61 | 13.92 |
| sphere | 10.43 | 10.40 |

Medians of the old and new builds, interleaved. With the pass switched on and
off in one build: standing lamp 12.1 -> 10.9, villa hall 17.2 -> 16.5, New York
flat 13.8 -> 13.1, Karlsplatz 11.9 -> 11.5.

Pictures match a render with the pass off as closely as two such renders match
each other: office, villa, flat, through the gate, walking, a sliding chair,
and without MetalFX. When comparing in Karlsplatz, alternate the order: the
scene keeps brightening for a while, which reads as a bias.

**The same for reflections: tried 2026-12-27, not kept.** `trace_main` followed
only the pixel's own surface and listed every other segment for a packed pass
(pictures matched). Slower in every office view tried, whether each listed
segment was followed to its end or every step was listed anew, in four rounds:

| GPU ms | `trace_main` alone | list, to the end | list, four rounds |
|---|---|---|---|
| boardroom | 15.8-16.1 | 16.7 | 16.2 |
| out of the skyway | 13.0-13.2 | 15.4 | 15.2 |
| atrium | 12.2-12.3 | 12.8 | 13.2 |

(From `-passes` runs, one per build.) Refilling the lanes gained nothing, so
idle lanes are not what reflections cost: it is the number of segments, 5.0 a
pixel looking out of the skyway against 1.8-1.9 in the other two. Dropping
faint ones does not help much either: `SEG_MIN_CONTRIB` at 0.015 instead of
0.001 saves about 0.3-0.6 ms in the skyway and nothing clear elsewhere.

### The boardroom: shadows seen in faint reflections (2026-12-26)

Office boardroom, `36.0, 210.2, 93.8`, yaw 53.1, pitch 9.28: 21.7 ms, against
14 for the skyway. `trace_main` is 12.3 ms of it, and switching parts off says
where that goes:

| off | `trace_main` |
|---|---|
| nothing | 12.3 ms |
| reflections and glass | 5.8 |
| all shadow rays | 6.7 |
| all lighting | 5.2 |
| flames and heat shimmer | 12.2 |

The panelling reflects 1%, the beams 5%, the table 3%: every such pixel traces
and lights a second hit. Kept, all in `shade.h`:

- **Shadow reuse works in reflections again.** It asked for bit-equal
  positions, which MetalFX AA's jitter (default since 2026-10-26) rules out: 28k
  lights reused, 240k traced. A reflected point's mirror image is as still as
  the point, so `sv_begin` now reprojects the image (`sv_image`) and accepts it
  by the same test as a primary hit. `sv_edges` marks both records.
- **The visible-shadow gate knows what is under a reflection**
  (`gate_under`). It judged a 1% sheen against black instead of the lit wood it
  lies on.
- **Reuse looks next door.** At a silhouette the jitter alternates between two
  surfaces; the record is in the neighbouring pixel. And surfaces are matched by
  the unbumped normal (`surf_geo_n`): cobbles missed their history twice as
  often as they should while walking.

Shadow rays 673k -> 446k. Medians of three (walking: 0.04 units a frame on x
and z):

| | still | walking |
|---|---|---|
| boardroom | 21.7 -> 20.8 ms | 21.9 -> 20.6 |
| atrium | 15.4 -> 14.7 | 15.1 -> 14.6 |
| skyway, sphere, flat, Karlsplatz | within noise | skyway, sphere: within noise |

A third fewer rays bought only 4%: pixels run 32 in lockstep, and scattered
rays cost nearly what a full set does. Walking frames differ from a render
without reuse as little as the old reuse's did.

**Tried and not kept:** noting the lights that want a ray and tracing them back
to back after the loop (no gain); tracing reflections up to 6% in alternating
8x8 tiles with last frame's in between (-0.2 ms here, up to +0.9 in the
skyway). `RT_SHADOW_REUSE_N=0` gains 0.3 ms, so the refresh stays. What was left
was the lockstep itself; see the next section.

### One tree, two light grids (2026-12-26)

A hunt for more mistakes like the unrotated boxes below: work that comes from
how the scene is *stored*, not from what the picture needs. Three were found.

**1. Every ray walked several trees.** The office had a static tree, 207
placements (nearly all of 3 leaves: ceiling lamps, window mullions) that each
meant entering another tree with a transformed ray, a tree of 165 loose objects
whose box was the size of the building, and a top level above them all. Now
there is one tree each for geometry and blockers, and no top level:

- `AccelPack.FlattenInstances` moves each placement's leaves into the static
  tree, bounded where they stand. Primitives stay in template space, so shading
  is unchanged; the leaf's second word names the placement and the intersection
  function carries the ray there.
- `AccelPack.MergeDynamic` does the same for moving bodies. A frame where one
  moved rewrites its boxes (`mtl_accel_move`) and refits
  (`mtl_accel_update`), without waiting for the GPU. A refit keeps the tree's
  shape, so a fresh build replaces it every 90 frames while things move.
- The rotated frame (`GroupRotations`) is applied to the ray by the shader.

With no top level, neither the intersectors, the tables nor the intersection
functions may carry the `instancing` tag. A mismatch is silent: every ray
misses.

**2. Every shaded point tested 89 far-away lights.** The light grid covers the
dense part of a scene; lights outside it were "wide", tested everywhere. One
grid cannot cover both (see [light-culling.md](light-culling.md)), so there
are two: the near grid as before, and a coarse far one over the wide lights,
which is what a point outside the near grid falls back to. Near cells
list the far lights that reach them, so a point still reads one list
(`light_span`), of about 5 far lights in the office instead of 89.
`TestLightGridPairMatchesLoneGrid` checks that both give every point the same
lights in the same order.

**3. Smaller:** the packer rebuilt a 1.3 MB index table every frame and sent it
only on scene changes. A lens was bounded by the spheres it is ground from, not
by its glass (only the spyglass has any, so this shows in no timing).

Together, 512x320, app settings, both builds interleaved, medians of three:

| view | before | after | |
|---|---|---|---|
| office, out of the skyway | 17.3 ms | 13.6 ms | -21% |
| office, along the skyway | 17.0 | 13.9 | -18% |
| office atrium | 16.1 | 14.9 | -8% |
| office, sphere | 11.1 | 10.3 | -8% |
| office, standing lamp | 12.3 | 11.9 | -4% |
| night villa, entrance hall | 17.0 | 16.5 | -3% |
| New York flat | 13.2 | 13.2 | 0 |
| Karlsplatz | 11.9 | 11.5 | -4% |
| office with a chair sliding | 15.1 | 14.4 | -4% |

The grids alone gave the skyway's outward view 14% and other views at most 4%;
the single tree gave most of the rest. Accel work on the CPU with a body
moving: 0.22 -> 0.11 ms.

The picture is the same: the light grids change no pixel by more than 4 levels.
The single tree meets blockers in another order, and a shadow ray keeps the
first opaque blocker it meets, so 0.05% of the skyway's pixels, on faint
penumbra rims, moved by more than 16 levels.

**What the main pass pays for.** Each part removed, or every such ray traced
twice, in a scratch copy of the shader:

| | skyway | atrium | sphere |
|---|---|---|---|
| whole frame | 13.6 ms | 14.8 ms | 10.3 ms |
| all scene rays, once more | +4.6 | +4.3 | +2.9 |
| all shadow rays, once more | +3.1 | +3.8 | +1.6 |
| all textures and bumps removed | -0.7 | -1.0 | -0.7 |

Rays are over half the frame, so a cheaper texture or light loop has little
left to give. These add up the passes that trace, not `trace_main` alone.

**Tried and not kept:**

- **The whole test in the leaf.** A 96-byte record per leaf (shape plus one
  transform composed of frame, placement and rotation) replaced three loads
  from three buffers. Office -0.4 to -2.3%, sphere 0, villa hall +1.0%,
  Karlsplatz +2.7%, moving chair 2-3% slower because a refit must then copy
  the records as well. Not worth a second copy of every shape. It agrees with
  the triangle experiment: on the M2 the call is not the cost, the walk is.
- **`PreferFastIntersection`, and building without refit support:** no change.

### Half-resolution shadow visibility (removed 2026-12-26)

**Tried and removed.** Primary-hit shadow rays were traced on a 2×2 lead grid:
the top-left pixel of each block traced its rays and recorded the unshadowed
direct light, while the other three skipped and a `shadow_half` pass filled
their blocked fraction and penumbra width from the leads on the same surface.
The pass read candidates from `shadow_pack`'s compact `sf_geo` / `sf_pen` /
`sf_frac` buffers, weighted them by normal and plane agreement, removed the
borrowed fraction from `hdr_pixels`, and let the existing soft-shadow filter
run on the result. Blocks that were not one surface last frame (thin geometry,
silhouettes) traced all four pixels. Shadow visibility reuse was extended to
search and mark edges on the lead grid.

**Flicker and quality.** The first version left hard/contact shadows at half
resolution. With adaptive AA it flickered badly, and a deterministic boardroom
comparison (bounce off, adaptive AA off, raw colour) moved 0.37% of pixels by
≥16 levels (mean max-channel 0.64, max 139). The cause was a period-2 flip: a
non-lead pixel beside a hard shadow skipped, borrowed the shadowed lead's small
penumbra, then traced full-res next frame (its own radius was zero), then
skipped again. Deciding from the pixel's previous fraction or radius, or using
a hard candidate gate, made the same oscillation. The fix kept any block with
a small positive penumbra on its 3×3 lead grid at full resolution, tapered the
candidate weights instead of gating them, and used only the leads' stable
radius for the decision. After that, adaptive AA still-frame change matched the
baseline (mean 0.0094 vs 0.0093, max 14 vs 41), MetalFX AA was close (0.135 vs
0.119, max 33 vs 27), and the deterministic image difference fell to 0.083% of
pixels ≥16 levels (mean 0.33, max 92).

**Cost.** Boardroom, app settings, 512×320, specialization off, three
interleaved `-ab-env` rounds: 21.85 → 21.80 ms (noise) after the fix, shadow
rays 453k → 337k. `-passes` on separate processes: `trace_main` 13.46 → 13.44
ms, command buffer 20.63 → 20.67 ms, `shadow_half` 0.07 ms. Night-villa
entrance hall: 17.14 → 17.29 ms, shadow rays 422k → 240k. The earlier larger
win (boardroom `trace_main` 13.94 → 13.12 ms, command buffer 21.36 → 20.24 ms,
453k → 280k rays) came from half-resolution hard/contact shadows — the part
that flickered. Once the shadows that caused the visible error are traced at
full resolution, the saved rays are cheap soft ones and the frame is flat in
these views. Removed rather than kept behind a flag: it adds a pass, a Scene
field and a shadow-record contract for no reliable frame-time win. A re-try
would need a temporally stable way to classify soft shadows without reading
previous-frame results, or a view where the saved soft-shadow rays dominate.

### Optimization pass: the night villa's entrance hall (2026-11-09)

`outdoors-night-villa`, app settings, `46.4, 5.6, -6.4, yaw -44.3, pitch
7.62`: 23.0 ms. Priced in one process (`gpuprof -ab-env SHADOW=1,0`,
`MIRROR=1,0`, `BOUNCE=1,0`, new for this): shadows ~10 ms, the bounce ~8 ms,
mirror and glass ~6 ms. Diagnostic scene copies put the two fires at 3.5 ms:
the lake campfire 56 m away 1.1 ms, the salon hearth, one sub-light, 2.4 ms.
Almost every hall pixel, and every bounce hit, sends it a shadow ray that the
salon's walls stop.

**Kept: campfire sub-lights join the bounce sampler.** A bounce hit traced
the light sampler's one shadow ray for the light grid, then a roulette ray per
campfire sub-light. `ls_resolve` now runs after the campfire loop, so one ray
covers both. 23.57 -> 22.51 ms (3 interleaved rounds, every round below every
baseline), and 18.85 -> 17.86 ms walking and turning. Per pass (`-passes`, the committed build against the
baseline): `fxq_grad+bounce_quarter` 5.24 -> 3.83 ms, the command buffer
22.99 -> 21.15 ms. The estimator stays
unbiased. The 32-frame mean is unchanged to the eye. Per 32-px block it moves
-2.9% to +5.3% against a twin's -1.1% to +2.7%, about one display level near
the hearth's doorway. Moving against settled it is no worse: RMS 0.00530
against the twins' 0.00565 and 0.00557.

**Measured, not kept:**

| | effect |
|---|---|
| static BLASes built for fast intersection instead of refit (only the dynamic slot is refit) | 24.08 vs 24.18 ms: none |
| a distant campfire's sub-lights sharing one shadow ray | 23.62 vs 23.57 ms: none |
| `RT_SHADOW_REUSE_N` 8 -> 16 | -0.35 ms. Left at 8: it doubles how long a change the invalidation misses stays wrong |
| opaque bounding boxes for blockers | no effect: an opaque bounding box still calls its intersection function |

**Counts.** `-profile` now prints intersection-function calls (`isect
calls`, in the counters the software BVH used for node visits and leaf tests).
Shadow rays average about 3 calls, nearest-hit rays about 5.6. Terrain is 59k
steps a frame here, negligible. At ~20 ns a shadow ray with only ~3 boxes
tested, the cost is in the call and traversal path itself (the M2 has no ray
tracing hardware), not in a traversal that visits too much. That is what
"plain boxes as triangle geometry" below would test; it lost (see there).

**Kept: the static structure is built in its cheapest frame.** The villa is
included with `rotate_y = -45` and flattened into world space. Apple's builder
bounds every leaf with a world-axis-aligned box, so a thin wall turned 45
degrees gets a box across a room's diagonal: 1,854 of the villa's 1,964
blocker boxes, about twice their own surface area. Built unrotated, with the
camera at the same pose, the same room traced in 10.2 ms instead of 13.8.

`AccelPack.GroupRotations` (accelpack.go) now picks the frame the static
structure is built in:

- **Candidates.** The world frame, and each rotation class whose own members
  save at least 5,000 m2 of leaf surface area in it (`RotGroupMinSavedSA`).
  Rotations equal up to quarter turns form one class.
- **One structure, the cheapest frame.** Every static leaf is bounded in the
  candidate with the least total leaf surface area. For the villa scene that
  is the house's frame: walls and quarter-turned furniture exact, tilted roof
  slopes much tighter, the garden's world-aligned boxes looser. A
  pure-rotation instance places the structure.
- **Same answers.** A frame is a pure rotation, so t is the same in it. The
  intersection functions turn the ray back (`accel_world`) and test it in the
  world. (Until 2026-12-26 an instance placed the structure and leaves were
  tagged `ACCEL_WORLD_RAY`; the shader now turns the ray itself, `accel_dir`.)

What did not work, on the way there (entrance hall):

| static structure | GPU |
|---|---|
| world-aligned, as before | 22.52 ms |
| plus one structure per exact rotation: 12 overlapping | -0.5 ms against its own baseline |
| plus one per rotation class (house, second building) | 20.61 ms |
| the same, with tilted pieces moved into the house's frame | 19.86 ms |
| split by surface area: the garden earned the world frame back | 19.88 ms |
| **one structure in the house's frame** | **17.86 ms** |

Measured with the static structure emptied (a wrong image), the second
structure cost ~1.4 ms even holding only the grounds. That is the cost of
every ray in the house entering a second bottom-level structure, and it
outweighs the empty box it saves. Two rotated estates far apart would deserve
a structure each; no scene here has that.

Office-sunset's furniture orientations each save under 3,000 m2, so none is a
candidate and its structures are exactly the ungrouped ones. An earlier
version that grouped them made its frames 1.4-1.9 ms slower.

Per pass against the morning's baseline: `trace_main` 14.20 -> 10.59 ms and
the command buffer 22.99 -> 16.88 ms, all three changes together. The unrotated
villa traced 10.2 ms.

The calls fell too, from 1.62M to 0.59M nearest-hit and from 2.32M to 0.67M
shadow, but that is not what pays: boxes-as-triangles cut calls as far for no
gain. What changed is the empty space the traversal walks.

**Image.** Blocked shadow rays are unchanged (482,016 against 482,008). A
32-frame mean differs on 0.40% of pixels by more than 4 levels, against 0.00%
for a twin. That difference sits on the rim of the hall's lamp filaments, an
emitter sphere and a glass sphere with the same centre and radius, and on one
door jamb. The tie between coincident surfaces now resolves the other way. At
3x the two frames look the same. Office-sunset with a chair sliding through
(`-move-body`): 14.17 -> 14.13 ms, and the dynamic structure still refits.
`RT_ACCEL_ROT=0` turns it off; a number sets the threshold.

### Optimization pass (2026-10-29)

Office-sunset, app settings (MetalFX AA, quarter bounce, 1 ray), views
`lamp: 64.9, 210.2, 103.2, yaw -915.8, pitch 20.86`, `sphere: 83.7, 201.3,
99.11, yaw -91.4, pitch 12.38`, `floor: 44.7, 201.3, 14.1, yaw -372.3, pitch
-18.39`; interleaved rounds, rounds disturbed by another GPU load left out.
Frames are not bit-identical between gpuprof processes (MetalFX: 0.85 RMS run
to run), so "unchanged" means within that.

| change | lamp | sphere | floor | image |
|---|---|---|---|---|
| reflection blur: one tap per pixel below 16 px (was 33 rounded onto a few) | -0.1 | **-0.5** | 0 | unchanged |
| soft-shadow gathers: one tap per pixel below 30 px (was 61) | -0.2 | **-0.3** | -0.07 | unchanged |
| `shadow_pack` ahead of `bounce_resolve` | | within noise | | unchanged |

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

### Blurry reflections and the hysteresis's smears (2026-11-17)

Two reports, both with MetalFX AA and 15-bit dither:

- **Blurry reflections flickered most**, and the hysteresis only damped it.
- **In dark scenes the dither's bands stayed fixed on the screen** while the
  camera panned, like smears, until brighter content covered them.
  `RT_TAA_HYST=0` removed them.

**Smears: cause.** `taa_hold` is kept per screen pixel and gated by value
alone. On a slow pan over a shallow dark gradient each pixel's value creeps
by less than 0.3 of a step per frame, so the held level stays put on screen.
The lag in pixels is the threshold over the gradient's slope: tens of pixels
on a dark wall. Bright content is steep and crosses the gate at once.

**Smears: fix.** The hold applies only below `TAA_HYST_MOTION_PX` (0.05 px a
frame) of motion; a moving pixel passes and refreshes it. Still frames are
unchanged, which is where the speckle the hysteresis exists for showed.
Slow yaw pan (0.03°/frame), share of pixels the hysteresis changes against
`RT_TAA_HYST=0`:

| scene | before | after |
|---|---|---|
| clayface stage | 29.8% | 0.00% |
| outdoors-night-villa | 18.4% | 1.8%, scattered, no bands (probably the animated water and fire varying between runs; not confirmed) |

**Reflections: cause.** With the reflection filter on, a blurry lobe is one
mirror ray per pixel that `refl_blur_h/v` widens afterwards. The ray started
at the *jittered* hit and reflected the jittered direction; pinning
`lobe_seed` fixed only its roughness offset. The reflected light grid is
finer than a pixel, so every phase sampled it somewhere new, and a blur of a
few such samples still swung frame to frame.

**Reflections: fix.** `lobe_from_centre` (`Scene.taa_stable` bit 4, default
on: `RT_TAA_STABLE=5`; `1` is the old behaviour). A primary lobe held out for
the blur, with a radius estimate of at least `TAA_LOBE_CENTRE_MIN_PX` (1 px),
reflects the pixel centre's ray from where it meets the hit's tangent plane.
Sharper lobes keep the jittered ray, so a polished ball still antialiases:
the failure that keeps full centre shading off. Still frames, 24 each,
`flicker.py`:

| pose | old, hyst 0.3 | **new, hyst 0.3** | old, no hyst | new, no hyst | full centre shading (2 / 6), no hyst |
|---|---|---|---|---|---|
| refl | 0.15% (1601) | **0.12% (1230)** | 0.44% (2331) | 0.35% (1533) | 0.31% (1543) |
| glass | 0.03% (254) | 0.03% (259) | 0.14% (584) | 0.14% (588) | |
| blinds | 0.14% (940) | 0.14% (948) | 0.33% (2791) | 0.33% (2779) | |

Glass and blinds have no blurred primary lobe, so they don't move. On the
reflection pose the per-pixel flicker map shows the floor's reflection of
the ceiling lights, the brightest flicker before, gone entirely. What is left
there is the thin distant geometry above, the same with full centre shading
(`tmp/2026-11-17-refl-flicker/flickmap.png`).

**Normal-mapped floors.** The first version did nothing on the villa's
parquet (outdoors-night-villa, 42.8, 10.0, -13.6, yaw 235, pitch -74.48;
`reflect_blur` 0.3): the lobe still reflected off the jittered hit's normal,
and `prim_texture_bump_normal` bends that below a pixel, at the plank
grooves. `lobe_ray` now re-evaluates `surface_at` at the centre point for
the normal too. Cost +0.3 ms at that pose (20.55 → 20.82, five interleaved
rounds, inside the noise). Flicker at that pose:

| | old | **new** | full centre shading |
|---|---|---|---|
| hyst 0.3 | 0.72% (9688) | **0.21% (3058)** | |
| no hyst | 0.96% (11878) | 0.37% (4971) | 0.15% (2691) |

The converged image moves by 0.24 codes on average (full centre shading:
0.32). The lobe's centre normal is evaluated only on normal-mapped prims and
terrain (`centre_normal`); the blur's record (`lobe_n`, `lobe_d`) holds the
normal and centre depth the lobe was traced with.

**Still open: glow dropouts.** What is left is a few soft glows below the
pendant lamps (`floormap2.png`, `zoom.png`). They don't shimmer; they drop
out whole for a frame. The worst pixel reads 57 in most frames and 32 in about
one in four, mostly at phases with both jitter components positive. Full
centre shading (`RT_TAA_STABLE=2`) holds it at 57. Ruled out, each by
measurement (no-hysteresis score stays 0.36–0.42% against 0.15%):

- the highlight drawn with the centre's normal (the parquet sets no
  `specular`, so it has none);
- the lobe's blur record from the centre (`lobe_n`, `lobe_d`);
- diffuse lighting with the centre's normal;
- the centre's albedo;
- `-bounce 0`;
- `RT_SHADOW_REUSE=0` and `RT_SHADOW_REUSE_SECONDARY=0`.

Also tried: what level 2 changes beyond shading. A centre-traced lobe's pixel
was marked centre-shaded in `motion_ws.w` (at the tangent-plane distance), so
`fi_gbuffer` handed MetalFX the centre's depth and motion. Much worse: 0.37%
→ 1.17% with no hysteresis. A pixel shaded at the jittered hit must keep the
jittered hit's depth.

**Frosted glass (`transmit_blur`).** Same cause on the transmitted lobe. The
office's glass-block wall (`objects/glass-block-wall.toml`, `two_pane`, so the
thin-glass path) refracted the jittered ray, and the thin path seeded its
roughness from `exit_hp`, the jittered exit point (`lobe_seed` never covered
it). `refr_from_centre` is `lobe_from_centre` for the transmitted lobe: the
refracted ray enters where the pixel centre's ray meets the pane, on both the
thin and thick paths. Pose (38.5, 201.8, 65.9, yaw -169.8, pitch 1.03):

| | old | **new** | full centre shading |
|---|---|---|---|
| hyst 0.3 | 0.35% (2702) | **0.05% (494)** | 0.02% (317) |
| no hyst | 0.55% (3186) | 0.19% (868) | 0.13% (565) |

No cost (30.04 → 29.90 ms, five interleaved rounds). The converged image moves
by 1.07 codes on average, nearly all of it on a one-pixel line along the block
edges (`glassdiff.png`). There, the centre's point on the pane's plane falls
past the block's edge, so the view through starts just outside it. The other
poses (refl, glass, blinds, villa floor) are unchanged.

### Flames in haze (2027-01-01)

`write_pixel` lays the haze over a whole pixel, as far as its surface. A flame
has no surface, so one held up against the sky was dimmed by all the air behind
it and all but vanished. `ray_color` now keeps the flames the camera ray meets
before its first surface out of the pixel's colour (`fire_own`), dims them by
the air in front of them (`fog_clear`), and `trace_main` stores them in
`Scene.fire`; `write_pixel` and `thin_fix` add them over the haze. Flames behind
a pane stay in the colour, dimmed up to the flame instead of to what is behind.
Without haze nothing is stored. `TestHazeBehindAFlameDoesNotHideIt` checks it.

## Detail finer than a pixel (2026-12-31)

A lit far window with 8 cm glazing bars, 0.3 px wide, jumped by up to 80 of 255
levels between frames. One jittered ray per pixel shows all bar or all pane, and
MetalFX takes the jumps for new content; hysteresis hides about 2 levels.
`msl/thin.h`, on by default (`RT_THIN=0` turns it off):

- Moving bodies never score (`thin_mover`): their edges cross pixels by
  themselves, and the rays went to every walking person's outline.
- `thin_find` keeps a reprojected score per pixel: how much its luma changes in
  frames where the surface its ray met (`thin_id`) changed too. Over
  `RT_THIN_THR` (20 levels) it is listed, up to `RT_THIN_CAP` pixels a frame.
- `thin_fix` sends 8 rays in a pattern that ignores the jitter, only to see which
  surfaces they meet. Colours come from the pixel or its 3x3 neighbours.
- **A surface no ray met this frame** keeps the colour it last had in that 8x8
  tile (`thin_mem`). The jitter shifts all pixels alike, so whole bars are missed
  at once; left out, the window was 12% too bright and its bars faded. Shading
  them instead put the whole shader into the pass: 4.1 ms rather than 2.5.
- **Haze goes on each surface before mixing.** On the mix, the sky got the wall's
  thin haze and roofs had bright rims.

Mean change per frame in the window: 3.5 to 0.1 still, 4.3 to 0.4 walking. Cost
0.8-1.4 ms a frame (Karlsplatz, villa mountain, office skyway). 16 rays cost
1.2 ms more for slightly evener bars. Listing fewer pixels hardly made it
cheaper, so part of the cost is fixed.

## Volumetric fog (rebuilt 2026-12-27)

A homogeneous medium per level, authored in the scene:

```toml
[fog]
density = 0.04                # sigma_t, 1/m
albedo  = [1.0, 0.96, 0.90]   # sigma_s / sigma_t
anisotropy = 0.35             # Henyey-Greenstein g, positive forward
attenuate_lights = false      # default true: dim direct light and bounce rays too
lights = 1                    # default: light samples per froxel per frame, 1-4
```

It is opt-in: only a level with `[fog]` and a positive `density` has any.
`scenes/karlskirche/index.toml` is the level that uses it,
`scenes/test/fog-shafts.toml` the plain test case.

**Four passes** (`msl/fog.h`), run only when haze can be in view (`fogSeen` in
`internal/metal/fog.go`: the camera stands in some, or a haze box or a portal that
leads to some is ahead). From clear air, a pixel whose ray misses those
(`Scene.fog_gate`, `fog_ahead`) is skipped without tracing:

1. `fog_fill` keeps a volume of the light in the air in front of the camera:
   froxels 4 pixels wide, 48 slices that get thicker with distance, out to 1.5
   visibility distances (`t_vis = 3 / density`), 300 m at most. A sample is a
   random point in the froxel, a light drawn in proportion to what it adds there,
   and a random point *on* that light, with one shadow ray. It is averaged into
   what the same spot in the air held last frame, over up to `FOG_STAB` (16)
   samples. Every other slice is refreshed each frame.
2. `fog_blur_h`, `fog_blur_v` smooth it across the view (7 taps each way, weighed by
   the samples behind each froxel, same air only) into sets of their own; the
   history stays unblurred. Without this (until 2026-12-28) the noise left in a
   froxel was as big as the froxel and showed as blotches in the church's beams.
3. `fog_march` sums the smoothed volume along each quarter-resolution ray. `write_pixel`
   composites the result last, as `col * fog.w + fog.xyz`.

**Why it is a volume.** Until 2026-12-27 every ray was marched on its own. That
caused three visible faults:

| seen | cause | now |
| --- | --- | --- |
| Hazy level looks clear from outside, haze fades in after the door | only the camera's own level had haze, faded over 45 frames | `fog_path` follows the ray through portals; each stretch uses its own level's air |
| Beams like stacked flat sheets when standing still | visibility at 6 fixed depths, toward the lights' centres | jittered points, random points on the lights: beams are as soft as the light is large |
| Ghosting and blur when walking | history tied to the *surface* behind the haze | history belongs to a place in the air and is reprojected as such |

**Lights.** All lights that reach a point can be drawn, so there is no line where
one light takes over from another. Every drawn light is shadowed, so none leaks
through a wall. (An early version summed the undrawn lights unshadowed; in the
office's server room that tail was all the fog showed, 2026-11-05.)

**Portals.** A froxel beyond a portal holds the far level's air, at the place it
*appears* to be. When the camera itself goes through, `fogPrevEye` moves last
frame's camera over the same link, so the history survives the crossing.

**One hazy room.** `[[fog_box]]` (`scene.FogBox`) is haze in a box, which replaces the
level's own air inside it. `fog_stretch` cuts each stretch of a ray where it enters
and leaves a box, so to the rest of the code a box is one more medium in
`Scene.fog_air`. It also shows through one portal. The Gasthaus uses it.

**History** is thrown away only for a scene rebuild, an edit to a medium, or after
frames without haze. A moving body or changing light is followed within the
averaging time; resetting for those every frame means no filter at all, which is
what made the villa's haze swim before 2026-11-05.

Haze is brighter toward a light, so what a froxel should hold depends on where it is
seen from. Its samples therefore span at most `FOG_STAB_ANGLE` (0.07 rad) of viewing
angle while the camera moves, and at least `FOG_STAB_MOVE` (4) are kept. Without it, a
walk under a lamp in the Gasthaus was 3% darker than standing there, now under 1%.

**Haze out of sight** still runs the passes when its box is ahead behind a wall;
`fog_march` then stops at the depth the frame already has. `Scene.fog_dim` says once
a frame whether any level's air dims lights. While every light of every hit looked
that up, haze in some other house cost a clear room 1.2 ms in `trace_main` and the
bounce pass.

**`attenuate_lights`** also cuts lights and bounce rays at `t_vis`, past which the
medium has taken all but 5% (`fog_dims`, `fog_ray_limit`, `fog_atten`).

**Measured**, church, 512x320, app settings (`tmp/2026-12-27-fog/`):

| | old | new |
| --- | --- | --- |
| cost in the nave | +1.8 ms | +1.6 ms |
| cost looking up into the dome | +2.5 ms | +2.1 ms |
| error against a still frame, walking (2.10 with no fog) | 3.64 | **1.54** |
| same, turning (1.28 with no fog) | 1.39 | **1.05** |
| frame-to-frame change, standing still | 0.042 | 0.066 |

Three samples per froxel, all slices every frame, cost +4.7 and +6.4 ms and looked
the same. Levels without haze in view pay nothing.

**Haze under an open sky** (2026-12-31, the first level with both) showed two faults:

- *Bright lines round every roof.* `fog_lookup` blended the half-resolution haze across
  outlines, so a sky pixel took a wall's short, thin haze and kept its full brightness.
  Texels are now weighed by depth (`fog_depth`, `FOG_EDGE`). Mean error against
  `RT_FOG_RES=1`: 0.351 to 0.046 levels of 255.
- *Bands in the glow while walking, gone when turning.* `taa_hysteresis` holds a pixel's
  colour while it does not move, and the sky does not move when the camera walks, though
  the haze before it changes. `taa_post` now holds nothing while the camera covers
  `FOG_WALK` a frame through haze.

**Thin panes bent the view until 2026-12-31.** The refraction on leaving a `thin` pane had
a wrong sign, so a slanted ray came out turned towards the pane's normal instead of
parallel to how it went in, and what stood close behind a pane could vanish.
`TestThinGlassDoesNotBendTheView` holds it.

**Haze behind glass.** `trace_main` marks a pixel whose first hit is glass in the lowest
bit of `motion_ws.w` (`primary_glass`); `fog_march` then goes on to where
`Scene.fog_way` says the ray ended behind the pane
instead of stopping at that distance, as it did 2026-12-28 to 31. The haze behind a pane
must not dim the pane's own reflection, so for such pixels `fog_tex.w` covers only the air
before the pane, and `ray_color` dims what came through (`RAYSEG_AIR`, `fog_clear`).

**Known limits.** Only `[[light]]` lights light the haze, not campfires, the sky or
the moon disc. Haze is drawn along the camera's ray only, so reflections show
none. A shadow that moves through a beam leaves a soft trail while the average
catches up.

**Cost (2026-12-31):** on Karlsplatz the four passes went from 2.14 to 0.88 ms, with
the picture inside its own frame-to-frame noise.
- `trace_main` records where each camera ray went (`Scene.fog_way`: its end behind any
  panes, and its first two portals), so the haze passes no longer trace it again.
  Merely having a ray query compiled in made `fog_march` five times slower (0.52
  against 0.11 ms), for every texel; a second pass for only the few that need one cost
  as much again, waiting for its longest chain of panes.
- With the camera at rest a froxel reads its own history instead of eight; a hidden one
  always reads one, drawn by its weight. `fog_march` reads each slice once.
- The volume is `half4` (`FOG_TAG`, `FOG_HALF`).
- What is left of `fog_fill` (0.64 ms) is half shadow rays.

**Overrides:** key 9 (`View.NoFog`) or `RT_FOG=0` off, `RT_FOG=1` on in every level, `RT_FOG_DENSITY`,
`RT_FOG_TAU` (3), `RT_FOG_LIGHTS`, `RT_FOG_TRUNC=0` (as `attenuate_lights = false`),
`RT_FOG_TILE` (4), `RT_FOG_RES` (2).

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
`shader-specialization.md` (removed): terrain, water and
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
`metal-transition.md` (removed)). The binding exposes no subgroup
feature, so WGSL cannot reach them here. The target with evidence behind it:
an AA tap costs ~4x a primary ray, and ~3.5x of that is lanes in one SIMD group
doing unequal work ([aa-tap-tuning.md](aa-tap-tuning.md)). Also: filter passes
exchanging neighbour taps through shuffles instead of memory.

### 3. Per-kernel occupancy control -- untried, minutes to test

`[[max_total_threads_per_threadgroup(N)]]` lets the compiler be told to fit N
threads, trading spills for occupancy per kernel. The megakernel is pinned at
384 threads by a register peak nobody has located
(`metal-backend.md` (removed)); WGSL has no equivalent. Scratch, not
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

### 6. Plain boxes as triangle geometry -- measured on M2 (2026-11-09): slower

Every candidate a ray meets calls a custom bounding-box intersection function.
Boxes could instead be 12 triangles, which Metal's intersector tests without a
function call (in hardware from M3 on).

Built for shadow rays only, as an experiment (not merged):

- Every static, non-glass blocker box became triangles: 1964 on the night villa.
- A box with holes was first cut into the solid cells between its holes, which
  is exact.
- Metal keeps one geometry type per structure, so each blocker slot got a
  triangle structure of its own, reached through a twin instance in the
  blocker top level.

Entrance hall view, interleaved:

| | shadow isect calls | GPU |
|---|---|---|
| boxes (shipping) | 2.30M | 22.36 ms |
| boxes as triangles | 333k (-86%) | 22.70 ms |
| triangles only: every other blocker dropped (wrong image, a bound) | -- | 21.52 ms |

Blocked shadow rays matched to one in 480k, so the geometry was right. **On
the M2 the call is not the cost; traversal is.** Removing 86% of the calls
made the frame slower. Even the bound, which casts no shadow from 900
cylinders, spheres and cones rather than tessellating them, gains only 0.8 ms.
The holed walls were what drew the calls (58 boxes whose bounds span whole
rooms), not the plain boxes. Worth re-measuring on an M3 or later, where
triangles are tested in hardware.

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
bind slot, which is what `metal-transition.md` (removed) milestone 2
asked for.

## Rebuilding

    sh internal/metal/genpure.sh      # after editing internal/metal/msl/
    go build -o tmp/gpuprof-g ./cmd/gpuprof

The library is embedded. As with the naga backend, an edit does nothing until
the script runs and the binary is rebuilt, and `pure.sha256` turns that into a
startup warning.

## The profile counters are compiled out (2026-12-31)

The workload counters and the cost heatmap (`msl/profile.h`) sat behind a
runtime test. Never taken, it still kept their atomics in every tracing pass.
They are now behind `FEAT_PROFILE` (function constant 16), which
`syncFeatures` sets only while `SetProfiling` or `SetHeatmap` is on. The switch
waits for the pipelines, so the frame that counts really counts, and drops them
again afterwards.

512x320, app settings, three alternating runs:

| view | before | after |
|---|---|---|
| Karlsplatz, arriving | 15.0 ms | **14.1** |
| Karlsgasse 4, stairwell | 15.7 | **13.8** |
| Gasthaus | 12.6 | **11.5** |
| Karlskirche nave | 13.0 | **11.9** |
| office skyway | 16.6 | **15.9** |
| boardroom | 18.3 | **17.5** |
| villa | 13.3 | 13.4 |

Same picture (mean difference under 0.05 of 255) and the same counts from
`-profile`. An old note in `megakernel-optimization.md` has the villa *slower*
without counters; that was the WGSL renderer.

**Measured in the same experiment** (`trace_main` 6.9 ms arriving, 5.7 ms at the
stair):

- Not tracing reflected and refracted rays at all: 3.5 and 1.7 ms. The
  largest single part, for about a third more segments. Not shippable, a ceiling.
- Taking the switched-off ReSTIR code out of `bounce_quarter`, its second gather
  for moving bodies, or `dyn_probe_ray`: within 0.1 ms.
- Taking out the `RT_TAA_STABLE=2` pre-trace: 0.2 ms faster arriving, 0.15 slower at
  the stair. Left in.

## Arches

An arched box or hole is the box intersected with "below the springing line, or
inside both arcs". That region is convex, so a ray still crosses it in one span
and the box-with-holes code works on it unchanged. Two arcs cover every shape:
their centres coincide for a round arch and move apart for a pointed one.

- The shape rides in the spare components of `GPUHole`: `Min.w` is the rise
  (negative: runs along X), `Max.w` the arc centre's position. A box's own arch
  is the first record of its hole range, marked by a negative `Max.w`.
- `FEAT_ARCH` (function constant 15) compiles it all out of scenes without one.
- A torus's `arc` lives in its spare `GeoB` components.
- `internal/scene/arch.go` is the same geometry for the CPU; `arch_test.go`
  checks its spans and normals against brute force. Physics cuts arches into
  slices of at most 20 cm.

## Pictures from files

`image(path)` textures are slices of one 1024 x 1024 sRGB texture array, ids
`TEX_IMAGE_BASE`.. + 48. `internal/texture/image.go` hands out the ids, crops each
file to the aspect of the box face it hangs on (known only once the scene is
loaded) and paints the placeholder for a missing one; `imageFrame` in `floral.go`
uploads the array when that set changes. The shader stretches a slice over the
box face, so a picture has no scale of its own.

## Solid rings (2026-12-29)

`[[ring]]` with a `thickness` is a solid washer (`hit_washer`), for round
cornices and ledges: the Karlskirche's were 16 straight boxes a course. Two
things to know:

- **One box per ring was too slow.** A cornice's box is as big as the room under
  it, so every ray in the nave tested all six: looking up the dome went from 15.6
  to 17.2 ms. `AccelPack.SplitRings` bounds each static ring by 16 arcs instead,
  all naming the same primitive, and the view is back at 15.7 ms.
- **Rings cast no shadows in levels with moving bodies** until now:
  `packBlockersOmitDynamic` left them out. The Art Deco ring lamp's hoops
  therefore say `shadow = false`, which keeps the office as it was lit.
- **`arc` keeps part of one**, packed into `geo_b.zw` as the direction of its
  middle, 2 + cos(half the sweep) long. The dome's ribs are such arcs, on the
  same sphere as the shell; they were six straight bars each.
