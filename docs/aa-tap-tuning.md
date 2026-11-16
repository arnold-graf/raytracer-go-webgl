# Where adaptive AA's time goes, and the two samples it was blending wrong

**Status:** shipped. AA is **unchanged in cost** (+0.3% over 7 interleaved
rounds, inside the per-view spread) and measurably closer to ground truth: RMS
error against a 31-tap reference falls **16.3%** on office-sunset's four views
and **27%** on outdoors-night-villa, with errors beyond 8 display levels down
31% and 30%.
**Since 2026-10-26** this is the alternative AA (key 7, `RAYTRACER_AA=own`);
the app starts on MetalFX AA.
**Audience:** anyone who thinks AA is too expensive, or is about to reorder the
pass chain to fix it.

The investigation started from the belief that AA's cost was structural — the
tonemap written up to three times per pixel, the full-screen classify, the pass
boundary the indirect dispatch forces. **None of that is measurable.** All of
AA's cost is the extra rays, and the interesting result is that those rays cost
about four times what the same rays cost in `main`.

---

## The decomposition

Office-sunset, 512x320, bounce depth 4. The middle row was produced by setting
both classifier thresholds to 1e9, so `main` still writes its AA scratch and
`aa_classify` still runs over every pixel, but no task is ever appended:

| | yaw 0 | yaw 270 |
|---|---|---|
| AA off | 6.5 ms | 8.8 ms |
| + `main`'s scratch writes + `aa_classify` over the full screen | 6.5 | 9.0 |
| + `aa_resolve` | 8.9 | 12.6 |

So the classify pass and the redundant writes together are **0.0 to 0.2 ms**,
and adaptive AA is **2.4 to 3.8 ms — 27% to 30% of the frame** — every bit of it
the resolve dispatch.

That closes the pass-ordering question before any code is written. Making every
pass write HDR and tonemapping once at the end is a reasonable tidying of the
buffer contract, and it would let `supersample_edge` drop the correction it
carries for the penumbra filter, but **it cannot move the frame time**, because
the thing it removes costs nothing.

## Tap rays cost 4x what the same rays cost in `main`

New counters (`PROF_AA_TASKS`, `PROF_AA_GEOM`, `PROF_AA_SHADE`) report what the
classifier actually selects:

| yaw | flagged | silhouette | curvature | resolve cost | per tap |
|---|---|---|---|---|---|
| 0 | 4,201 (2.6%) | 1,499 | 2,708 | 2.4 ms | **571 ns** |
| 270 | 15,973 (9.7%) | 11,165 | 5,668 | 3.8 ms | **238 ns** |

Against `main`, which traces 163,840 rays in 6.5 / 8.8 ms — **40 to 54 ns** per
ray, each with its own bounces and shadow rays.

The obvious explanation is that edge pixels are harder pixels, and the counters
say that is a small part of it. Differencing a profiled frame against `-aa=false`
attributes to each tap 2.11 path segments and 6.09 shadow rays, against 1.74 and
4.80 for an average `main` pixel — **1.25x the work**. The other **~3.5x** is
not work. It is 64 unrelated points on the screen sharing a workgroup: their
rays diverge, and the workgroup runs at the pace of its deepest lane.

This is the effect [bounce-kernel.md](bounce-kernel.md) predicted when it warned
that compaction "costs the spatial coherence of neighbouring pixels' rays landing
in the same workgroup". There it was worth 4-8%. Here it is worth 350%, because
AA edges are far more scattered than a glossy surface is.

Note also that the per-tap cost is *worse* where there are fewer taps. That looks
like under-saturation — 4,201 tasks is 66 workgroups against ~30 GPU cores — and
it is tempting, because it would mean extra samples were nearly free. **They are
not.** Sweeping `AA_TAPS`:

| taps | yaw 0 | yaw 270 | ideal |
|---|---|---|---|
| 2 | 1.80x | 2.05x | 2.00x |
| 3 | 2.55x | 3.05x | 3.00x |
| 5 | 4.15x | 5.05x | 5.00x |
| 7 | 5.90x | 6.97x | 7.00x |

Linear at yaw 270 and only slightly sublinear at yaw 0. The pass is
throughput-bound. **Quality cannot come from more rays here** — 3 taps costs
11.6 ms of AA at yaw 270 against a whole-frame budget of 12.6.

## The two samples were weighted wrong

Which leaves getting more out of the one tap that is already paid for.

`aa_resolve` estimates the pixel's box average from two samples: the centre,
which `main` traced, and one tap aimed at the edge. It averaged them 50/50. But
**the pair is not symmetric about the pixel centre** — the centre sits at 0.5 and
the tap at 0.5 ± reach — so equal weights put the estimator's centroid at
`0.5 ± reach × weight`, biased toward whichever side the classifier aimed at.
And it aims at the *brighter* neighbour, so the bias has a direction.

Tuned against a 31-tap Hammersley reference, measured over only the pixels AA
actually touches, RMS across all four office views:

| reach \ weight | 0.30 | 0.35 | 0.40 | 0.45 | 0.50 |
|---|---|---|---|---|---|
| 0.25 | 7.90 | 7.72 | 7.77 | 8.05 | **8.51** |
| 0.30 | 7.42 | 7.37 | 7.61 | 8.09 | 8.77 |
| 0.35 | **7.13** | 7.26 | 7.70 | 8.40 | 9.29 |
| 0.40 | 7.26 | 7.58 | 8.20 | 9.07 | 10.09 |

Bold: what shipped before (0.25 / 0.50) and what ships now (0.35 / 0.30).

The good cells lie along `reach × weight ≈ 0.10 to 0.12`, which is exactly the
centroid displacement above — the sweep is finding the bias and cancelling it.
Within that constraint a *larger* reach is better, because a tap further out is
likelier to actually land on the other surface and so carries more information,
until it starts leaving the pixel: 0.40 is already worse than 0.35.

It is not merely a weaker correction. Every error statistic improves, on both
scenes and in the worst local window as well as globally:

| | office 4 views, RMS | >8 levels | villa RMS | villa >8 |
|---|---|---|---|---|
| 0.25 / 0.50 | 8.51 | 7,626 | 13.66 | 4,765 |
| **0.35 / 0.30** | **7.13** | **5,284** | **9.99** | **3,327** |

Two things worth keeping about the method. The metric is restricted to pixels the
reference actually changed, because 90% of the frame is identical in every arm
and would otherwise dilute the comparison into noise. And it was swept on four
views and confirmed on a second scene: the villa gains almost twice as much as
the office, so a single-view tune would have understated it badly.

**A magnified crop is still worth looking at, and will mislead you if it is all
you look at.** On the office chandelier the new build reads as dimmer and the
parapet band as brighter, which looks like a regression. Measured against the
reference over that same 64x64 window, it is not: RMS 16.89 -> 15.87, errors
beyond 8 levels 542 -> 468, and the bias against the reference halves from -1.61
to -0.83. The old build was the one further from the truth; it was just further
in the direction that reads as contrast.

## Shipped alongside: tile-aggregated compaction

`aa_classify` used to do one global `atomicAdd` per edge pixel, so a tile's
tasks were scattered through the list by whatever order workgroups happened to
run in. It now counts its edge pixels in workgroup memory, claims one contiguous
block with a single atomic, and fills it — so a tile's tasks come out adjacent,
and `aa_resolve` draws each workgroup from a few neighbouring tiles instead of
64 unrelated points.

Byte-identical, and **-1.0%** interleaved. Worth having, but note how small it is
against the 3.5x above: contiguous *blocks* are not contiguous *pixels*, and the
divergence that costs the 3.5x is between rays a few tiles apart, not within one.

Closing that gap properly means sorting tasks by expected cost, which is the
wavefront argument [bounce-kernel.md](bounce-kernel.md) closed for this renderer
at this scene scale — and AA at 4k-16k tasks is far below even the queue sizes
that failed there.

## Four code optimizations tried, all null or negative

Measured 2026-09-22 on the Metal backend, office-sunset atrium at 512x320, where
AA is 4.5 ms of a 15.8 ms frame. The constraint was **no quality change**, so the
classifier thresholds were off the table and only code-level changes counted.
Every one of these was bit-identical or near enough; none of them was faster.

| change | result |
|---|---|
| tap traces with `GLOSS_NEVER` instead of `GLOSS_ALWAYS` | 15.8 -> 16.0 ms, 0 pixels differ by >=8 |
| `ray_color` and `supersample_edge` forced `noinline` | 15.8 -> **17.4 ms**, bit-identical |
| `AA_RESOLVE_WG` 64 -> 32 | 16.0 ms, bit-identical |
| `AA_RESOLVE_WG` 64 -> 128 / 256 | 15.7 / 15.5 ms, bit-identical -- **noise** |

**The tap's glossy lobe is free and worthless.** `supersample_edge` traces it
with `GLOSS_ALWAYS` and then discards it whenever `aa_tap_same_lobe` is true,
which looked like obvious waste. It is not waste, because it costs nothing: not
tracing it saves no time and changes no pixels. Worth recording so nobody else
follows that scent. (`lobe_n` and `lobe_d` are assigned *before* `lobe_skip` is
tested, so the same-lobe test stays valid either way -- which is what made the
idea look viable.)

**Sharing one segment loop is worse, not better.** `tools/spills` reports the
loop three times -- in `ray_color`, inlined into `supersample_edge`, and reached
from `aa_resolve` -- at 82% of all spill cost, and
[megakernel-optimization.md](megakernel-optimization.md) called collapsing those
copies the most valuable untried idea here. Forcing it costs **10%**. Spill
*cost* is a static, frequency-weighted estimate; three compiled copies are three
copies of code, not three copies of per-thread scratch, and the compiler's
inlining decision is already better than the structural fix. A static instrument
said "three times" and the word invited a runtime conclusion it does not
support.

**The workgroup sweep is a noise lesson, again.** A single pass showed 256 at
15.5 ms against 64 at 15.8 and looked like a free 2%. Interleaved, three rounds
each, both land on a median of 15.9. `types.wesl` already records an earlier
non-interleaved sweep that appeared to show 67% and was entirely machine noise;
this is the same shape, smaller.

What this leaves is the 3.5x divergence above, and closing it still means sorting
tasks by expected cost -- the wavefront argument
[bounce-kernel.md](bounce-kernel.md) closed at this scene scale. AA looks close
to a local optimum for its current structure.

## 2026-10-12: the cubicle house, and five ways to cut AA that did not

The office's cubicle house, seen from the atrium entrance (house-local
camera -4.4, 1.3, -39.4, yaw -175, pitch 14; world 45.6, 201.3, 50.6), is an
AA worst case: **29.8% of pixels are tasks** (32,462 silhouette, 13,811
shading), and `aa_resolve` takes **7.3 ms of a 21.7 ms frame** (pure Metal,
480x300, measured with `gpuprof -passes` in Low Power Mode). Only 41% of those
taps change their pixel at all at 15-bit colour depth.

What a tap spends, by switching parts of it off (wrong images, timing only):

| tap variant | frame |
|---|---|
| full | 22.12 ms |
| no shadow rays | 18.84 |
| stops at its primary hit (no reflection or refraction) | **17.04** |
| both | 15.81 |
| glossy lobe skipped (`GLOSS_NEVER`) | 22.31 (free, as above) |

Two thirds of AA is the taps' mirror and glass chains -- marble floors that
all reflect a little, glass walls and meeting rooms. Then five attempts to cut
it, each interleaved in one process:

| attempt | pixels | frame |
|---|---|---|
| bucket tasks by predicted cost (4 regions of `aa_list`) | same | **+1.3 ms** |
| skip shading for silhouette taps whose primary hit is the centre's surface | 953 px >=16 levels | +-0 |
| split: `aa_resolve` stops taps at their first secondary segment, a second dispatch traces those densely | same | **+2.0 ms** |
| visibility-only silhouette taps, centre or neighbour surface stands in | keeps 69-90% of AA's gain vs 31-tap reference | -1.3 ms |
| the same, neighbour matches only | keeps 93-96% | +-0 |

They are one result. **A SIMD group costs what its most expensive lane costs.**
Removing work from some lanes saves nothing while one lane in the group still
traces a glass chain; regrouping that breaks up neighbouring pixels costs
coherence (the buckets); and the expensive taps cost the same packed together
(the split's second dispatch alone took 6.9 ms of the 7.3). The only saving
came from dropping the taps that matter for quality.

What did ship: **AA tap reuse while nothing changes** (`RT_AA_REUSE`, on by
default). A static frame rebuilds each tap from last frame's record instead
of tracing it: 7.3 -> 4.4 ms standing still, nothing in motion.

So within one ray per tap, AA's cost is the cost of its expensive taps. What
is left: fewer tasks (prefiltering procedural textures by footprint would stop
texture detail from being flagged as shading edges), or amortizing samples
across frames (a jittered, reprojected TAA, with the ghosting and filter
problems that brings).

## 2026-10-13: borrowing instead of tracing, and why glass breaks it

Two more ways to make a tap cheaper by reusing what other passes already have,
plus the texture prefilter left open above. All were measured in one gpuprof
process per shader build, at three cubicle-house views (`-ab-views`):

- entrance: 45.6, 201.3, 50.6, yaw -175, pitch 14;
- ground: 59, 202, 96, yaw 155, pitch -6;
- servers: 51, 206.4, 79.5, yaw 0, pitch -10.

**Texture prefilter by footprint.** Primary hits box-filtered procedural
textures over one pixel's footprint: four rotated-grid texture evaluations in
the tangent plane, stretched by 1/cos at grazing angles. Frames got
**+1.1-1.3 ms slower**, and shading tasks fell by only 2-4%. Texture aliasing
is not what flags most shading edges here.

**Borrowing.** The candidates:

- *Borrow the secondary.* A tap stops at its primary hit. It takes the
  radiance below depth 0, which trace_main parked per pixel, from the centre
  or the aimed-at neighbour, whichever shares its primary hit.
- *Borrow shadows.* The tap's primary lights read this frame's shadow-reuse
  answers (`sv_slot`) of the centre or neighbour whose surface it lies on.
- *Gates* that trace the tap in full where the edge might lie in the
  secondary image.

Results. Frame times are means of 3 interleaved rounds against base. The base
frame is 24.0-24.8 ms at the entrance, 17.2-17.6 ground and 23.6-24.3 servers.

Quality is the share of AA's gain kept, over pixels where AA moves the image a
full 15-bit step in two identical base renders, judged against the second of
them. The many-tap reference could not run: the macOS GPU watchdog now kills
its frames ("Impacting Interactivity"). A repeat render scores 86-90%, and
that is the noise floor.

| variant | entrance | ground | servers | AA gain kept | px >=16 levels off |
|---|---|---|---|---|---|
| base, repeated (floor) | | | | 86 / 89 / 90% | 172 / 27-36 / 73-94 |
| borrow the secondary, always | **-5.1 ms** | -1.9 | -3.3 | 61 / 73 / 70% | 1960 / 465 / 1171 |
| borrow shadows | +-0 | +-0 | +-0 | | |
| both | -5.1 | -1.5 | -3.1 | | |
| gate: trace where the dominant secondary hits differ | -0.4 | +-0 | -0.5 | 78 / 78 / 83% | 485 / 329 / 355 |
| gate: chain fingerprint (heaviest hit at each depth); silhouettes always borrow | -2.2 | -0.6 | -1.7 | 65 / 76 / 75% | 1469 / 352 / 743 |

**Glass is where it breaks.** Error maps put nearly all of the borrowed
secondary's loss on things seen through glass:

- the glass meeting rooms on L2;
- the glass partitions on the ground floor;
- the racks behind glass in the server room;
- the glass balustrades.

There the centre and the tap hit the same pane, so the tap takes the centre's
transmitted image. But the edge AA exists to smooth is in that image, behind
the glass. A glass room is two panes deep: centre and neighbour both send
their dominant ray into the same far pane, so a one-bounce fingerprint calls
them equal. The edge lies behind the second pane.

Every gate that protects quality hits the same limit as the 2026-10-12
attempts. Taps sent back to a full trace hold their whole SIMD group, so the
speed goes. The first gate also kept losing quality while tracing nearly
everything, so part of the error is in something the fingerprint does not
capture. That was not tracked down.

Borrowing shadows removes only ~10k of 167k shadow rays at the entrance. A
tap's own primary-hit shadow rays are a small part of what it costs; its
secondary chain is the rest.

**Measuring this.** Per-frame noise flips whole 15-bit steps (8 levels) on
40-48k pixels between any two frames, which buries a sub-pixel AA change. The
comparisons above became readable only through three measures:

- `-ab-dump` writes 32-frame means;
- every block starts from the same animation time;
- a duplicate base variant (`0,00`) gives the noise floor.

## What is left

- **Glass-aware AA.** The expensive taps and the borrowing failures are the
  same pixels: edges seen through glass or in a mirror. Anything that makes
  taps cheaper has to treat that image as its own layer, with its own edges.
- **The classifier, not the resolver.** Cost is now proportional to task count
  and nothing else, so the lever is flagging fewer pixels. Curvature alone
  selects 1.7-3.5% of the frame; whether all of those pixels are visibly
  improved by a tap has never been checked against a reference, and now can be.
- **Coverage from the data already in hand.** The neighbour luminances and
  primary-hit fingerprints describe the edge running through the pixel. An
  analytic coverage estimate would give a per-pixel blend weight instead of the
  single tuned constant above, at no extra rays. The constant is the zeroth-order
  version of exactly that.
- **Pass ordering** remains a defensible tidy-up — one tonemap per pixel, AA
  writing HDR, `supersample_edge` losing its correction — on code-health grounds
  only. It is worth 0.0 to 0.2 ms and it disturbs a soft-shadow interaction that
  took a long time to get right, so it should be done for its own reasons or not
  at all.

## Related

- [adaptive-aa.md](adaptive-aa.md) — what the three passes do.
- [megakernel-optimization.md](megakernel-optimization.md) — the classify/resolve
  split, and the rejected cheaper tap rays (still rejected; this changes the
  tap's *placement and weight*, not its shading).
- [bounce-kernel.md](bounce-kernel.md) — density, sparsity, and why moving rays
  into their own dispatch costs coherence.
- [soft-shadows.md](soft-shadows.md) — the correction `supersample_edge` carries.
