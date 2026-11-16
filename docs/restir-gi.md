# ReSTIR GI for the quarter-resolution bounce

**Status:** opt-in, `RT_GI` (below); pure-Metal backend only
(`-backend puremetal`). Updated 2026-10-03: spatial reuse runs only where
confidence after temporal reuse is low (`RT_GI_SP_C`, default 4). That is now
measured, and it is the recommended spatial mode ([below](#confidence-gated-spatial-reuse-measured-2026-10-03)).

**Audience:** whoever works on the diffuse bounce next.

## Why

The default bounce gathers 1 cosine-sampled ray per quarter-resolution
texel (2 when this was written, until 2026-10-03) and hands the average to MetalFX. Small bright sources (the villa's
emissive window panel, sunlit patches seen through a doorway) are found by
one texel in many, and MetalFX's outlier rejection throws those samples away.
The light from small features goes missing, and what survives flickers.

ReSTIR GI [Ouyang et al. 2021] shares samples between texels and frames, so a
bright source one texel found becomes every nearby texel's candidate. It is
importance sampling, not a filter: the rare sample is made common instead of
being rejected. The techniques from *ReSTIR PT Enhanced* [Lin, Kettunen,
Wyman 2026] that apply to a single bounce are used where marked ★.

## The sample, and why reuse is cheap here

A sample is the bounce hit `x2`: position, normal, and `Lo`, the radiance
leaving it. Every bounce hit is diffuse, with specular off at bounce hits
(`bounce_ray`), or emissive, or sky. So `Lo` does not depend on which receiver
looks at it, and **reconnection is the only shift needed**: no random replay,
and no stored path.

- **Target:** `p̂(x2) = lum(Lo) · max(0, cos θ1) / π`, where θ1 is at the
  receiver `x1`. Irradiance stays demodulated (`bounce_resolve` puts albedo
  back).
- **Shift Jacobian** (solid angle, receiver a → b):
  `J = (cos φ_b / cos φ_a) · (d_a² / d_b²)`, where φ is at `x2` toward the
  receiver. A sky sample is a direction: J = 1.
- **Footprint criterion ★:** a base path is reconnectable only if
  `π d² / (cos θ1 cos φ) ≥ (c/100) · |x0 − x1|² / (cos θ0 · 4π)`, with c = 0.02.
  This replaces distance and roughness thresholds. For a diffuse or emissive
  `x2`, the inverse footprint test is skipped. A failed shift contributes
  nothing; we have no later vertex to postpone the reconnection to.
- **Visibility:** spatial shifts trace a visibility ray from the new receiver to
  `x2`. Temporal shifts don't: same surface, one frame apart.

## Passes (quarter resolution, margin included)

1. **`bounce_quarter`, initial RIS:** the existing `rays` candidates per texel,
   resampled to one reservoir `(x2, n2, Lo, W, c = 1, id)`. With cosine source
   pdf, the RIS weight is just `lum(Lo)`.
2. **`gi_temporal`:** reproject to last frame's final reservoir. Two-sample
   GRIS (canonical + temporal) with balance-heuristic MIS over confidence. The
   cap c_cap is 20, or lower where the duplication map says so ★. A measured
   lighting change (`fxq_grad`) scales the temporal confidence down, because a
   stored `Lo` goes stale when the light moves.
3. **`gi_pair` ★:** each texel's partner comes from K pairing textures
   (Gaussian, σ ≈ 8 quarter texels ≈ the usual 30 px radius), randomly
   flipped, transposed and offset each frame. One thread per pair computes
   both shifts (A's sample at B, B's sample at A), with visibility, for both
   texels. This halves the spatial cost.
4. **`gi_spatial`:** pairwise MIS over the canonical sample and its K partners.
   It writes the final reservoir for next frame and shades with
   **vector-valued weights ★** (colour noise), into MetalFX's colour input.
5. **`gi_dup` ★:** after the frame, for each texel, the share of its 9×9
   neighbourhood (17×17 at full resolution) holding the same sample `id`. Next
   frame's temporal pass sets `c_cap = lerp(20, 1, D^0.1)`.

MetalFX, `fxq_stab` and the per-surface upsample run on the result unchanged.

Not done: dual motion vectors for disocclusion, and unifying direct and
indirect light. Direct light is analytic here and already cheap.

## Stages

1. Initial RIS + temporal + shading (`RT_GI=1`).
2. Paired spatial reuse with visibility (`RT_GI=2`).
3. Duplication map and colour weights (`RT_GI=3`).

Each stage is checked against the current bounce for mean brightness (it
should match: unbiased apart from the temporal visibility skip), at the beam,
villa and front-office poses, in motion.

## Results (2026-10-02)

512×320, 120 still frames, linear luma, levels. The reference is SVGF with
8 rays: low noise, and no outlier rejection to lose energy. Errors are
compared after a 5×5 blur. Built with `tmp/qnoise.py`; scripts and dumps are
in `tmp/2026-10-02-restir/`.

| | villa mean | villa MAE / bias | office mean | office MAE / bias |
|---|---|---|---|---|
| reference (SVGF, 8 rays) | 7.95 | – | 54.00 | – |
| MetalFX alone (default) | 7.19 | 0.81 / −0.76 | 53.39 | 2.03 / −0.60 |
| `RT_GI=1` (initial + temporal) | 7.91 | 0.09 / −0.04 | 54.03 | 1.59 / +0.03 |
| `RT_GI=2` (+ paired spatial) | 7.91 | 0.08 / −0.04 | 54.02 | 1.88 / +0.03 |
| `RT_GI=3` (+ duplication map, colour weights) | 7.91 | 0.08 / −0.04 | 54.03 | 1.91 / +0.03 |

- **The energy MetalFX's outlier rejection discarded comes back:** 9% in the
  villa. Every stage matches the reference level. In the villa, the emissive
  window panel now lights the wall beside it in a smooth falloff instead of
  streaks.
- **Motion** (`tmp/fs_bench.py`, sprint / turn flicker, flat surfaces mean / p98):
  MetalFX alone 1.34/4.6, 2.01/5.5. `RT_GI=1` 1.63/4.8, 2.08/5.8. `RT_GI=3`
  1.41/4.7, 2.06/5.6. The duplication map takes back most of what temporal
  reuse added.
- **Cost**, 1024×640, interleaved, specialization off:

  | ms | off | `RT_GI=1` | `RT_GI=2` | `RT_GI=3` |
  |---|---|---|---|---|
  | office floor | 61.7 | 61.9 | 67.6 | 68.0 |
  | villa | 45.8 | 45.9 | 61.2 | 61.7 |

  Temporal reuse is close to free. Paired spatial reuse is not: about one
  visibility ray per texel per partner (3), and they are long and incoherent
  (+15 ms in the villa). In a still frame it adds nothing over temporal reuse.

**Next:** spatial reuse needs a cheaper form before it earns its place. Two
options: one partner instead of three, or MIS without visibility and one
visibility ray for the selected sample only.

### Cheaper spatial reuse (2026-10-02, partly measured)

- `RT_GI_K` (1–3 partners) and `RT_GI_VIS=0`: visibility only for the sample
  spatial reuse selects. That's biased dark where partners see light this
  texel doesn't, and colour weights are off in this mode. All of these cost
  about one ray per texel: +1.4–2.6 ms on the floor and +5 ms in the villa,
  against +6 / +15 ms for 3 partners with full visibility.
- `RT_GI_SP_C` (default 4): spatial reuse, and its rays, only for texels whose
  post-temporal confidence is below this. That means disocclusions, edges
  entering view, and correlated areas the duplication map flagged. A pair is
  shifted, and its visibility traced, when either texel is below the
  threshold. 0 runs it everywhere. Measured below. Still not measured: the
  bias of `RT_GI_VIS=0`.

### Confidence-gated spatial reuse, measured (2026-10-03)

The tables in this section were all measured in one batch, so compare them
with each other, not with the tables above. The office scene and the
villa have changed since 2026-10-02. Scripts and logs are in
`tmp/2026-10-03-spc/` (`sweep.sh`, `quality.sh`).

**Cost**, ms, 1024×640, specialization off, median of 3 interleaved rounds
(spread ≤ 0.5 ms, except one 1.5 ms):

| | GI off | `RT_GI=1` | `=3`, spatial everywhere (`SP_C=0`) | `=3`, gated at 4 | `=3`, gated at 8 |
|---|---|---|---|---|---|
| office floor, still | 61.9 | 62.5 | 68.8 | 63.0 | 63.2 |
| office floor, sprint | 63.4 | 63.8 | 69.8 | 64.6 | 66.4 |
| villa, still | 45.6 | 46.6 | 62.4 | 47.1 | 47.3 |
| villa, turning 4°/frame | 50.1 | 51.6 | 67.6 | 55.0 | 59.0 |

Gated at 4, a still frame costs what `RT_GI=1` does (+0.5 ms), and motion
pays only where texels lost their history: +0.8 ms sprinting, +3.4 ms turning
in the villa, against +6 and +16 ms ungated. Gating at 8 lets more texels in
and costs more in motion, with nothing to show for it below.

**Quality**, 512×320. Motion is `fs_bench.py`'s flat-surface flicker, mean /
p98. Still is `qnoise.py` at frame 120: frame-to-frame flicker and mean
brightness, with SVGF at 8 rays as the reference:

| | sprint | turn | office still flicker | office mean | villa mean |
|---|---|---|---|---|---|
| SVGF, 8 rays (reference) | – | – | 0.023 | 53.77 | 7.96 |
| GI off (MetalFX alone) | **1.33 / 4.5** | **2.01 / 5.5** | 0.030 | 53.18 | 7.23 |
| `RT_GI=1` | 1.63 / 4.8 | 2.08 / 5.8 | 0.031 | 53.90 | 7.93 |
| `=3`, spatial everywhere | 1.39 / 4.7 | 2.06 / 5.7 | **0.201** | 53.90 | 7.93 |
| `=3`, gated at 4 | 1.55 / **4.5** | 2.07 / 5.8 | 0.031 | 53.95 | 7.93 |

- **Ungated spatial reuse flickers in a still frame.** The office shimmers at
  0.20 frame to frame, against 0.031 for every other variant. It is
  reproducible: 0.213 on a re-run, and 0.159 with `RT_GI=2`, so it is not the
  duplication map. Partners are re-drawn every frame, and a converged texel
  that keeps resampling them keeps changing its answer. The 2026-10-02 table
  above had 0.044 for this configuration, measured before this week's scene
  and gradient changes. Gating removes it: a texel with history doesn't
  resample at all.
- **Brightness:** every GI variant keeps the restored energy. The office is
  within 0.2 of the reference and the villa within 0.03. Without GI, the
  villa is 9% dark.
- **Motion:** gated reuse recovers part of what temporal reuse costs: sprint
  1.63 → 1.55 mean, and the worst 2% back to MetalFX-alone's 4.5. Ungated
  reuse recovers more of the mean (1.39), at 4–5× the cost and the still
  shimmer. Turning is unchanged by any of them. No GI variant beats MetalFX
  alone on the mean in motion; what GI buys is the energy.

**Where it stands:** spatial reuse runs only where confidence is low, and
that is the configuration to use: `RT_GI=3` with the default `RT_GI_SP_C=4`.
It is `RT_GI=1`'s still-frame cost and image, plus a little less flicker in
motion, for +1–3.5 ms while moving. `RT_GI=1` remains the cheapest way to
get the energy back. Everything is still opt-in, and the default is unchanged.

**Next:** the motion flicker GI adds over MetalFX alone (sprint 1.33 →
1.55) is the remaining gap. The temporal pass is where it comes from
(`RT_GI=1` alone adds it). Candidates are a lower temporal cap while moving,
and reprojecting reservoirs through motion vectors that know about
disocclusion (the "dual motion vectors" listed as not done).
