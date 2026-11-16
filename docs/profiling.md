# Profiling the pure-Metal renderer

What each instrument answers, and how to run it. All of them work without
Xcode. Time at the app's resolution (512x320) unless the question is about
something else, and interleave A/B runs (`gpuprof -ab-env`): the machine's
speed drifts with temperature.

**Match the app first.** gpuprof does not start in the app's state. For what
the game renders at startup, pass `-puremetal -bounce 1 -bounce-tile 2
-bounce-glass -metalfx-bounce-quarter -mfxaa` (512x320 is gpuprof's default
size). Without `-puremetal` it renders on the WGSL renderer, which is due to be
removed. The `-passes` example below predates MetalFX AA as the default and
shows adaptive AA's `aa_resolve`.

| Question | Instrument |
|---|---|
| Is change A faster than B? | `gpuprof -ab-env NAME=a,b` (interleaved, one process) |
| Where does the GPU frame go? | `gpuprof -passes`, or **G** in the app |
| Which frame hitched, and on what? | **T** in the app, or `gpuprof -trace`: a timeline for ui.perfetto.dev |
| Which part of the image is expensive? | `gpuprof -heat` |
| How much work did the frame do? | `gpuprof -profile` (ray and shadow-reuse counters) |
| Does change A look better than B, still or moving? | `gpuprof -ab-env … -ab-views … -ab-dump` (below) |
| What does the primary hit's G-buffer hold? | **6** in the app (off, albedo, normal, depth, motion), or `gpuprof -gbuf 1..4` |
| Register pressure, scratch spills | `tools/occupancy`, `tools/spills` |

## Per-pass GPU time (`-passes`, G)

`metal.m` timestamps every kernel with a counter sample buffer. Apple GPUs
sample only at encoder boundaries, so while it is on every kernel runs in an
encoder of its own; that costs about 0.3 ms on a 17 ms frame (office-sunset,
M2 Max, measured 2026-10-09 in macOS Low Power Mode), so time totals with it
off. The passes' sum matches the command buffer's GPU time to within a few
microseconds; what is left over is MetalFX, which encodes its own passes, and
gaps between encoders.

    gpuprof -scene scenes/office-sunset/index.toml -puremetal -bounce 1 -ablate=false \
        -w 512 -h 320 -frames 40 -cam-x 59 -cam-y 202 -cam-z 96 -yaw-deg 155 -pitch-deg -6 -passes

    passes   mean over 40 frames        (2026-10-09, Low Power Mode: not comparable
                                        with numbers measured on other days)
      trace_main                           9.293 ms   56.5%
      ...
      aa_resolve                           3.508 ms   21.3%
      sum of passes                       16.450 ms
      command buffer GPU time             16.455 ms

In the app, **G** shows the five costliest passes on the HUD, averaged over
half a second.

## Frame trace (T, `-trace`)

`internal/frametrace` records spans on rows ("tracks"):

- `update`: the app's Update, by subsystem: input, player, physics sync,
  audio, interact, npcs, doors, door physics, documents and props.
- `draw`: Draw, Render and the upload to Ebiten.
- `render`: the Metal renderer's CPU phases: waiting for the GPU, readback,
  pack, upload, accel, submit.
- `gpu`: every GPU pass of every frame, placed on the same clock as the CPU
  rows, so CPU/GPU overlap and stalls are visible.
- counters: GPU ms, traced fps, and `camera` -- x, y, z, yaw and pitch in
  degrees per traced frame, the units gpuprof's `-cam-x/-cam-y/-cam-z` and
  `-yaw-deg/-pitch-deg` take, so an expensive frame's pose can be replayed.
- metadata: the scene file, renderer, resolution and start time, in the
  file's `otherData` and on a `recording` marker on the `info` row (select it
  in Perfetto to see them).

**T** starts and stops a recording; it is written to `tmp/traces/trace-<time>.json`.
`RAYTRACER_TRACE=10` records the first ten seconds after startup by itself.
`gpuprof -trace out.json` records the timed loop. Open the file at
ui.perfetto.dev. Recording is off by default and then costs one atomic load
per span; add spans with

    defer frametrace.Span("update", "my subsystem")()

## Image A/B in one process (`-ab-views`, `-ab-dump`)

`-ab-env NAME=v1,v2` times variants of a runtime switch, interleaved. The
same run can also render each variant at several cameras and write its frames
for comparison. One process per shader library: a new library costs a cold
pipeline compile of about 3 minutes (see AGENTS.md).

    gpuprof -scene … -puremetal -bounce 1 -bounce-tile 2 -bounce-glass -metalfx-bounce-quarter \
      -w 512 -h 320 -quant 3 -warmup 300 -frames 30 -ab-rounds 1 \
      -ab-views "entrance:45.6,201.3,50.6,-175,14;ground:59,202,96,155,-6" \
      -ab-env RT_SOME_SWITCH=0,1 -ab-dump tmp/out

**Switches.**

- **`-ab-views name:x,y,z,yaw,pitch;…`** runs the whole A/B at each pose in
  turn. Yaw 0 looks along -z, yaw -90 along +x (`camera.Basis`).
- **`-ab-env AA=own,mfx,off`** switches the view's anti-aliasing per block
  rather than an environment variable.
- **`-ab-dump DIR`** writes `<view>-<value>.rgba` per variant from round 1,
  plus `<view>-aaoff.rgba`.
- **`-ab-dump-mean N`** averages N still frames rendered after the block
  (default 32). Per-frame noise flips whole 15-bit steps on a third of the
  pixels, which buries a sub-pixel change.
  - With 0 it writes the block's own last frame instead, still moving under
    `-cam-vel`, `-cam-yaw-vel` or `-move-body`.
  - **`-ab-dump-settle N`** then holds that pose N frames and writes
    `<view>-<value>-settled.rgba`. A moving frame is judged against the same
    pose converged.
- **`-move-body @x,y,z:vx,vy,vz[:ox,oy,oz]`** slides the dynamic body nearest
  the point.
  - It runs on its own clock, 1/60 s a frame, restarted with every block.
  - The optional offset parks it in front of a chosen backdrop.
  - It holds still through the warm-up.
- **`-quant 3`** gives raw colour, so the dither stays out of the comparison.
- **`-mfxaa`** turns on MetalFX AA.

**Scoring.** The scripts take the dump directory:

- `tmp/2026-10-13-mfxaa/soft.py`: sharpness kept and RMS of each moving frame
  against its settled one.
- `tmp/2026-10-14-objmv/region.py`: the same over a rectangle.
- `tmp/aa-quality.py`: AA error against a many-tap reference.

**Traps that produced false results** (2026-10-13/14):

- **Block order.** Without a long warm-up the first block is dumped while
  temporal state is still converging and looks worse.
  - **300 frames** of warm-up for anything with the bounce.
  - **Both orders**: `=0,1` and `=1,0`. A difference that swaps with the
    order is not real.
- **A twin variant gives the noise floor.** `=0,00` runs the same setting
  twice.
- **The animation clock does not run** unless `-time-step` is set. Pinning
  "time" per block pins nothing by default.
- **Look at the frames.** The moving object was out of view twice; the error
  numbers alone did not say so.
- **The macOS GPU watchdog** kills command buffers of a quarter second or more
  ("Impacting Interactivity") while the display is in use. A 31-tap AA
  reference and 120 ms test frames both hit it.

## Cost heatmap (`-heat`)

The pure backend traverses with Apple's intersector, so there is no BVH step
count to read (`-profile`'s BVH steps are always 0 there). The cost signal is
ray casts: every call through `rt_nearest` (hits) and `blocker_bvh_any_hit`
(shadows) counts toward its pixel, in two layers -- the main pass, which
includes reflections, refractions, the bounce gather and all their shadow
rays, and the adaptive-AA re-trace of edge pixels.

    gpuprof ... -heat tmp/heat     # writes tmp/heat.png and tmp/heat-overlay.png

It prints mean, p50, p95, p99 and max rays per pixel, each layer's share and
how much of it is shadow rays, and scales the image to the p99 (white). The
overlay mixes the heat over the frame in grey, to place the hot spots.
Casts are not time: a ray through a dense instance costs more than one through
open space. Read the heatmap for *where*, and `-passes` for *how much*.

Profile flag bits (`params.profile_enabled`, msl/profile_decl.h): bit 0 the
counters, bit 1 the heatmap; heat-only frames do not pay for the counters'
atomics.
