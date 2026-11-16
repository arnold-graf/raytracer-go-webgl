# Going Metal-primary: what it buys, and in what order

**Status:** carried out. The pure-Metal backend, MetalFX on the bounce, frame
interpolation and MetalFX AA were all built (2026-09-29 to 2026-10-26), and
pure Metal is the default renderer; WebGPU is due to be removed. What was
built, and where the projections below were wrong, is in
[metal-pure.md](metal-pure.md). This plan is kept as written.

**Status when written:** plan. Nothing here is built.

**Audience:** me, next week, deciding what to start.

**One warning up front, because this document is mostly about an unmeasured
win.** Every number in "What this machine supports" is probed from the actual
device. Every number in "Today" is measured. **Every number about MetalFX is a
projection**, and this codebase has a recent example of a projected win that
measured beautifully on static frames and was unusable in motion
([diffuse-bounce.md](diffuse-bounce.md), the secondary gather). The milestones
below are ordered so the first one either produces a measured MetalFX number or
kills the plan.

---

## What this machine supports

Probed with `tmp/metalcaps.m`, not assumed:

| | |
|---|---|
| device | Apple M2 Max, macOS 26.6.2 |
| GPU family | Apple8, **not Apple9** |
| `supportsRaytracing` | yes |
| argument buffers | **Tier 2** |
| Metal 4 family | yes |
| MetalFX spatial / temporal | yes / yes |
| **MetalFX temporal *denoised* scaler** | **yes** |
| MetalFX frame interpolator | yes |
| function pointers, dynamic libraries | yes / yes |
| max threadgroup memory | 32 KB |
| unified memory | yes |

Two entries carry most of the plan.

**Apple8, not Apple9** means *no hardware ray-tracing intersection*. M3 and later
add it. The `MTLAccelerationStructure` code in `internal/metal` is already the
API that benefits, so the 1.27× measured today is the software-traversal figure
and newer hardware raises it for free. The WGSL path can never collect that.

**Argument buffers Tier 2** means the binding wall is self-imposed. See below.

## Today

Colonnade view, 512×320, interleaved:

| | |
|---|---|
| wgpu | 19.8, 19.9 ms |
| metal | 15.7 ms |

Consistent with [metal-backend.md](metal-backend.md)'s 1.27×. The Metal backend
is real, wired into the game, and passes parity at 0.00% on two of three scenes.

## Realistically, what it is worth

Two measured curves decide this, so it does not have to be guessed.

**What MetalFX costs** (`tmp/metalfxbench.m`, synthetic inputs, best of 200):

| | |
|---|---|
| 512×320 → 512×320 | 1.12 ms |
| 362×226 → 512×320 | 0.79 ms |
| 256×160 → 512×320 | 0.62 ms |
| 512×320 → 1024×640 | 1.38 ms |
| 1024×640 → 1024×640 | 3.18 ms |

It scales with **input** pixels, not output. Upscaling is nearly free; denoising
is what costs.

**How this renderer scales** (Metal, colonnade, `pack + accel + dispatch +
readback`):

| | | |
|---|---|---|
| 256×160 | 40,960 px | 6.8 ms |
| 362×226 | 81,812 px | 10.0 ms |
| 512×320 | 163,840 px | 15.9 ms |
| 724×452 | 327,248 px | 27.3 ms |
| 1024×640 | 655,360 px | 48.3 ms |

Pinning the intercept at resolutions small enough that tracing nearly vanishes:

| | | |
|---|---|---|
| 64×40 | 2,560 px | 2.4 ms |
| 128×80 | 10,240 px | 2.5 ms |
| 181×113 | 20,453 px | 3.0 ms |

So roughly **2.3 ms fixed** — pack, acceleration build, readback, dispatch
overhead — and **55–60 ms per megapixel** on top, mildly superlinear.

**That fixed cost is a floor, and upscaling runs into it fast.** At 256×160 the
frame is 4.4 ms of which 2.3 ms is fixed: only 2.1 ms is tracing. Halving the
internal resolution again would save about 1 ms. The 3.08× row below is already
near the bottom of what this lever can reach, and the way past it is cutting
fixed cost, not pixels.

**And adaptive AA is a quarter of the frame**, which is the part that is easy to
miss. Interleaved, Metal, `-aa` on against off:

| | with AA | without | AA costs |
|---|---|---|---|
| 512×320 | 15.7 ms | 11.7 ms | **4.0 ms (25%)** |
| 1024×640 | 48.4 ms | 39.7 ms | 8.7 ms (18%) |

That matters because **MetalFX temporal *is* an antialiaser** — Apple's own
framing is "temporal antialiasing and upscaling" — so adopting it deletes
adaptive AA rather than running alongside it. The two do the same job by
opposite means: adaptive AA *supersamples*, paying for extra shading samples
within the frame, while TAA gets its samples from sub-pixel jitter and history,
amortised across frames.

Put together, at today's 512×320 output, against today's 15.7 ms:

| internal res | trace, no AA | MetalFX | total | vs 15.7 ms |
|---|---|---|---|---|
| 512×320, no upscale at all | 11.7 | 1.12 | 12.8 | **1.23×** |
| 362×226, 2× upscale | 6.65 | 0.79 | 7.4 | **2.12×** |
| 256×160, 4× upscale | 4.45 | 0.62 | 5.1 | **3.08×** |

And at a higher output, which is the strongest case:

| | |
|---|---|
| 512×320 → 1024×640 via MetalFX | 17.3 ms |
| native 1024×640 | 48.3 ms |
| | **4× the pixels for +9% frame time** |

So, honestly:

- **The gains are not all upscaling.** About half of the 1:1 case is deleting
  adaptive AA, which is 25% of the frame on its own. Even with **no upscaling**,
  MetalFX is 1.23× *and* replaces the bounce denoiser *and* antialiases.
- **Upscaling is the larger half beyond that**, worth roughly another 1.7× at
  2× area. 3.08× exists but means a 256×160 internal buffer, a real quality cost
  on an already-low 512×320.
- **Deleting the à-trous chain saves nothing directly**, and is not where these
  numbers come from: [diffuse-bounce.md](diffuse-bounce.md) measured that chain
  making the frame *5 ms faster*, precisely because it stopped adaptive AA
  firing on noise. Those filters are cheap or net-negative. Note what that
  implies — **AA cost is coupled to noise**, so the 4.0 ms above is a property
  of this scene's noise level, not a constant.
- **Win 2, bindless, is worth 0%.** It is a capability unlock. Nothing gets
  faster because a pointer replaced a bind slot.
- **Win 3, pipelining, is worth a few ms of game-loop wall clock** and 0 ms of
  GPU time. It will not show in `gpuprof` at all, by construction.
- **Hardware RT is worth 0% on this machine.** M3 and later only.
- **The 1.26× Metal win is already banked** — `-backend auto` already prefers
  Metal. Do not count it twice.
- **Frame interpolation doubles a frame counter, not responsiveness**, and adds
  latency. Judge it by feel, never by fps.

The summary a decision needs: **1.2× with no visual compromise at all, ~2× if a
2× upscale holds up.** On top of that, MetalFX lets the renderer stop
approximating where approximating is what hurts — glossy roughness above 0.16,
glass that integrates — at roughly the frame time it has now. Both halves are real; the speed half is
the one that can be banked without an argument about how it looks.

**The aesthetic risk is TAA, and it is not small.** Temporal AA softens, and
this renderer is deliberately low-resolution with quantised colour and dither.
Two documents of tuning sit behind the current edge look
([adaptive-aa.md](adaptive-aa.md), [aa-tap-tuning.md](aa-tap-tuning.md)).
Swapping supersampled AA for temporal AA trades sharpness for stability, and at
512×320 that trade is very visible. Milestone 0 should render the 1:1 case
first, precisely because it isolates that question from upscaling.

Caveat on the MetalFX figures: synthetic textures, measured in isolation with
`GPUStartTime`/`GPUEndTime`. Real cost in a full frame will be somewhat higher
from cache pressure. Milestone 0 replaces these with in-frame numbers.

## MPS: a dead end, and worth saying so once

The question was whether MPS buys anything. Checked against the SDK headers on
this machine rather than from memory:

- **`MPSRayIntersector` is deprecated** — `"Use Metal ray tracing API instead"`,
  macOS 14. That replacement is what `internal/metal` already uses. There is
  nothing to adopt here; we are past it.
- **`MPSSVGFDenoiser` exists and is not what we want.** It is SVGF — the same
  algorithm already hand-written in `trace.wesl`, shipping inside the deprecated
  `MPSRayIntersector.framework`, and superseded by MetalFX denoising. Swapping
  our SVGF for Apple's SVGF is lateral motion.
- **MPSGraph / MPSNDArray** are ML plumbing. The Metal 4 ML command encoder is
  the modern route, and the *inline* route (TensorOps, online-trained networks
  in shaders) needs the neural accelerator in **M5 / A19 Pro**. Not this
  machine.

**Plan around MetalFX and Metal 4. Do not plan around MPS.**

## The three real wins, ranked

### 1. MetalFX Denoising changes what is worth computing

This is the headline, and it is not "we get a better denoiser."

The architecture of this renderer is *one sample plus a clever screen-space
filter, per effect*. The penumbra filter widens one shadow sample into a
gradient. The lobe blur widens one reflection sample by roughness. The bounce
runs SVGF-shaped temporal plus à-trous. Adaptive AA supersamples where
luminance curves. Each of those exists because we cannot afford to *sample* the
thing properly, and each has a ceiling written into its own doc — most bluntly
in [metal-backend.md](metal-backend.md): *"a filter can only widen what one
sample knows, while real sampling resolves overlapping occluders the filter has
to approximate."*

A production denoiser built for 1-spp path tracing inverts that trade for
*some* of them. Apple's own framing for MetalFX Denoising is the live viewport
at one sample per pixel. Where the filter exists because one sample of a wide
lobe is unusable, sampling and denoising instead raises the ceiling: the glossy
lobes, and the diffuse bounce at its natural rate.

**Shadows are the exception, and the exception is well measured. See
[Shadows stay filtered](#shadows-stay-filtered) below** -- the penumbra filter
beat sampled area lights on cost *and* on looks, and a denoiser only answers one
of the two objections.

**The input fit is unreasonably good.** What the descriptor wants, against what
`ShadowAux` already holds:

| MetalFX input | we already have |
|---|---|
| `colorTexture` (HDR) | `hdr_pixels` |
| `depthTexture` | `ShadowAux.depth` |
| `motionTexture` | reprojection math in `bounce_temporal` |
| `diffuseAlbedoTexture` | `bounce_alb` — **we already demodulate** |
| `normalTexture` | `ShadowAux.normal` |
| `roughnessTexture` | per-surface `rough` / `reflect_blur` |
| `specularHitDistanceTexture` (opt) | `ShadowAux.lobe_depth` |
| `denoiseStrengthMaskTexture` (opt) | `bounce_hist_len` is the natural driver |
| `transparencyOverlayTexture` (opt) | the thin-glass ghost |
| `specularAlbedoTexture` | the one genuinely new output |

The albedo demodulation work is *already* the thing MetalFX assumes. Apple's
stated best practice is "keep inputs noise-free, especially diffuse albedo",
which is the bug fixed in [diffuse-bounce.md](diffuse-bounce.md) when
`bounce_alb_out` was being written at every depth.

**And it names our open glass problem as a known technique.** Apple's guidance
is *"store what the viewer sees — primary surface replacement for mirrors and
glass"*: for a reflective or refractive pixel, write the **reflected** surface's
albedo, normal and depth into the G-buffer, not the glass's own. That is fix
*(b)* in [diffuse-bounce.md](diffuse-bounce.md) — store the world position of
the first real diffuse vertex instead of assuming `cam_pos + dir * depth` —
arrived at from the other direction. Build the G-buffer for MetalFX and glass
integration stops being a special case.

Upscaling is the *second* benefit, not the first, and it needs care: this
renderer has a deliberate retro look (quantised colour depth, dither, 512×320).
MetalFX goes **before** tonemap and quantisation, on linear HDR. The retro pass
stays last and stays at output resolution.

### 2. Tier 2 argument buffers retire the binding wall

`aa_resolve` takes 30 buffers plus `rt_handle` at index 30 — exactly the 31
limit, no headroom. That constraint is quoted across the docs as the reason the
guard band cannot be built, why ambient zones were removed, and why every new
per-pixel term has to be squeezed into `ShadowAux` (320 bytes, 336 MB).

It is not a hardware limit. It is the limit on *directly bound* buffers. This
device is Tier 2, and **Metal 4 argument tables still cap buffer binds at 31**
(checked in `MTL4ArgumentTable.h`) — which confirms the answer is not "use Metal
4", it is **one root argument buffer of device pointers**. Binding count goes to
two or three; everything else is a pointer dereference. Metal 4's
`setAddress:atIndex:` taking a raw `MTLGPUAddress` shows this is the intended
idiom, with `MTLResidencySet` making the pointed-to resources resident.

The second-order effect is larger than the first. Much of `ShadowAux`'s 320
bytes exists to feed hand-rolled filters that win 1 deletes. Those two changes
compound: fewer filters to feed, and no longer forced to pack what remains into
one struct to dodge a binding limit.

### 3. Recover CPU/GPU overlap, and keep the round trip

`Renderer.Render(buf []byte, …)` writes RGBA8 into a Go slice, and
`app.go:1024` hands it to `ebiten.Image.WritePixels`. The Metal path also blocks
on `waitUntilCompleted` every frame — listed as open under *Pipelining* in
[metal-backend.md](metal-backend.md).

MetalFX consumes and produces GPU textures, so the instinct is to stop reading
back. On inspection that instinct is wrong here: MetalFX runs *before* tonemap
and quantisation either way, so the round trip costs only the copy — about
0.1 ms — and the frame was always going to leave as RGBA8 for the retro pass.
What actually costs something is the stall, and the stall is separable from the
copy.

Ebiten supplies window, input, audio and HUD. **Decided: keep ebiten.** That
rules out (c) below, and checking (b) against the actual dependency rules it out
too, which leaves a single path — a good outcome, since it is also the cheapest.

- **(a) Keep ebiten, move MetalFX before the readback. This is the plan.**
  Trace → G-buffer → MetalFX → tonemap/quantise → readback → `WritePixels`.
  Captures **all** of win 1: MetalFX runs on the GPU, and the frame is only
  quantised to RGBA8 on the way out, which the retro pass was going to do
  anyway. Readback is sized by *output* resolution, so upscaling does not grow
  it.
- **(b) Present through `CAMetalLayer`, keeping ebiten for input/audio/HUD.**
  **Not available.** Ebiten's Metal driver lives in
  `internal/graphicsdriver/metal`, and Go's import rules put everything under
  `internal/` out of reach. v2.9.9 exposes no `MTLDevice`, no `CAMetalLayer` and
  no native texture handle anywhere in its public API. Reaching the layer means
  forking ebiten or grabbing the `NSWindow` behind its back and fighting its
  presentation. Neither is worth it.
- **(c) Drop ebiten. Rejected.** Window, input, audio and HUD is a great deal of
  working non-rendering functionality to re-own for a readback that costs
  ~0.1 ms.

**The stall is separable from the readback, and that is what makes (a)
sufficient.** The concern with (a) was never the copy, it was
`waitUntilCompleted` blocking CPU/GPU overlap. That does not need
`CAMetalLayer`: submit frame N without waiting and read back frame N−1. The
precedent is already in this repo — `internal/webgpu`'s `SetPipelined` is
described as *"one-frame-deep CPU/GPU pipelining"*, is enabled in `main.go`, and
is deliberately off for single-shot callers. The Metal path can adopt the same
pattern behind the same method. It costs one frame of latency, which the WGSL
path already pays.

Frame interpolation is deliberately last. It needs a stable pipeline and it
raises latency; it is a finishing move, not a foundation.

## Materials: what survives, and what improves

The worry worth answering directly is whether adopting a denoiser costs the
glass look. It does not. Two of the three effects are untouched, and the third
is the one this whole plan most helps.

**Fresnel — untouched.** It is Schlick plus total internal reflection evaluated
inline at the glass hit in `ray_color`:

```wgsl
var r0 = (1.0 - ior) / (1.0 + ior);
r0 = r0 * r0;
let fres = r0 + (1.0 - r0) * pow(1.0 - cosi, 5.0);
let reflectance = fres + (1.0 - fres) * (1.0 - transmit);
```

That is shading at trace time, not a screen-space filter. MetalFX has no opinion
about it. The same goes for `ior`, TIR, the thin-versus-thick fork and the
separate reflection and transmission throughputs.

**The thin-glass ghost — untouched, and it gains a proper home.** The second-pane
offset (`thin_glass_ghost_slide`, `shade_ghost`) is deterministic: a traced
segment, not a Monte Carlo estimate, so it is noise-free by construction. That
makes it an exact fit for `transparencyOverlayTexture`, which Apple documents
for precisely this — noise-free layers composited *after* denoising. The ghost
then cannot be smeared by the denoiser, and does not have to pretend to be a
surface in the G-buffer.

**`reflect_blur` / `transmit_blur` — this is the part that improves, and
[lobe-blur.md](lobe-blur.md) already says why.** That doc states the constraint
the screen-space blur exists to dodge:

> The screen-space blur buys something no number of traced samples per pixel
> could pay for at this frame budget: a genuinely wide, smooth lobe. One
> jittered ray per pixel gives one sample of that lobe, which is why a wide
> `rough` reads as a dashed hash rather than a blur.

**A 1-spp wide lobe resolved into a smooth one is the exact job of a specular
denoiser.** MetalFX takes `roughnessTexture` and `specularHitDistanceTexture` —
lobe width and hit distance are how a specular denoiser sizes its kernel, and
`ShadowAux.lobe_depth` already holds the second.

The prize is named in that doc too, and it is bigger than the effect itself:

> every scene in `scenes/` uses `rough` between 0.005 and 0.16, with most at
> 0.01: above that the feature looked broken, so nobody used it.

The usable roughness range of the whole art direction is currently set by a
sampling defect. And the defect is not even variance — `jitter_dir` perturbs by
`sin(p.x * 73.1 + p.y * 17.3)`, a world-space sinusoid with a ~7px screen
period, so neighbouring pixels sample the lobe *correlated* and it breaks into
dashes. **The fix for that is already written in this repo**: the R2 plus
interleaved-gradient-noise sampler built for the bounce, including the
correlation bug found and fixed there (+0.29 down to +0.0001). Point it at the
glossy lobe, then let the denoiser resolve it.

So the order is: decorrelate the lobe sampler, then denoise, and stochastic
roughness becomes usable across its whole range instead of below 0.16.

### Do not delete the screen-space blur

Two reasons, and the second is the one that will actually bite.

It is **art direction, not an approximation to be retired**. `reflect_blur` is
documented as a deliberate look — soft reflection on polished stone, frosted
glass — explicitly *not* a replacement for `rough`. It costs +1.0% on a scene
that uses it and is byte-identical on one that does not. Stochastic-and-denoised
gives *physical* frosting, where spread grows with distance behind the pane;
screen-space gives *stylised* frosting that is stable and controllable. Those
are different tools.

And **rough transmission is the hardest case for any denoiser**. Surface
replacement resolves smooth glass: there is one surface behind it, so write
that. Through a *frosted* pane there is no single surface seen through —
it is a blurred integral over many — and the G-buffer has one slot. Expect
`reflect_blur` to move to stochastic cleanly and `transmit_blur` to stay
screen-space, possibly permanently. `denoiseStrengthMaskTexture` is how the two
coexist: dial denoising down where the screen-space path still owns the pixel.

## Shadows: port as-is, revisit deliberately

**Decision: straight port of the current soft shadows to Metal. Stochastic area
shadows stay on the list as a future experiment, not a rejected idea.**

An earlier draft of this plan said area-light sampling should replace the
penumbra filter, on general "sample instead of filter" grounds. That was too
glib -- [soft-shadows.md](soft-shadows.md) measured the comparison and the
filter won:

| | villa | office |
|---|---|---|
| sampled penumbra, up to 4 extra rays per light | +3.7% | **+58%** |
| screen-space filter, 0 extra rays | +0.9% | +1.8% |

Two objections were recorded. **`n` samples give only `n+1` visibility levels**,
so a wide penumbra steps and the dither hatches it. And **jittered shadow rays
cost about 3.5× a coherent one** -- 3 ns/ray against ~10.7 ns/ray -- because
neighbouring pixels aiming at one light trace nearly parallel rays that hit the
same blocker immediately, while jittered ones diverge and those that slip past
the occluder traverse the whole BVH.

### Why that measurement is conditional, not permanent

A denoiser answers objection 1 outright: temporal accumulation dissolves the
banding. Objection 2 is divergence, and **divergence is exactly what this
transition changes**, for three separate reasons.

**The hardware sorts rays, from M3 on.** Apple's own description of the
Apple9 intersector is that it executes rays independently and is therefore free
to group intersection function calls *from separate SIMD groups* through a
reorder stage, forming coherent groups and "reducing or even completely
eliminating execution divergence overhead". That is the mechanism the 3.5×
depends on, removed in hardware. This machine is Apple8 and gets none of it, so
the penalty is a **property of M2**, not of the technique.

**The primitives to do it by hand exist and are verified.** Probed by
compilation (`tmp/serprobe.metal`): `simd_ballot`, `simd_prefix_exclusive_sum`,
`simd_shuffle`, `simd_vote` and threadgroup memory all compile at
`-std=metal3.2`, which is everything a compaction pass or a shared traversal
stack needs, and Metal 4 adds GPU-driven `dispatchThreadsWithIndirectBuffer`.
One negative worth recording: **MSL has no shader-execution-reordering
intrinsic** -- `metal::raytracing::reorder_thread` does not exist, and nothing
named reorder, coherency or sort appears in the raytracing namespace. So on
Apple8 the regrouping is hand-built compute, which is the "weeks of queue code"
[bounce-kernel.md](bounce-kernel.md) priced, not a one-line call.

**This renderer's own tripwire names this exact case.** `bounce-kernel.md`'s
*"conditions that would change the answer"* lists, second, *"more rays per pixel
-- multiple samples, deeper paths, **multi-tap soft shadows**"*, and third,
*"much heavier per-hit shading (many more lights per cluster, **area lights**)"*,
noting that this is the one case where the memory-versus-registers trade
genuinely reverses. The wavefront verdict and the jittered-shadow verdict rest
on the same measurement, and the doc already flagged what would flip them.

### And the filter is not unambiguously better

The +58% comparison is real, but "the filter is the better-looking one" holds
against *four jittered samples*, not against a converged estimate. A
screen-space filter has structural limits a sampled one does not, and
[soft-shadows.md](soft-shadows.md) is candid about them across whole sections:
*a fully occluded light can still kill another light's penumbra*, *light leaking
through geometry*, *the bright halo around a light pool*, *width is compressed,
never clipped*, plus a standing *Limitations* section. It cannot know about an
occluder that is off screen. Overlapping penumbrae from several occluders are
approximated by construction -- widest wins.

So the quality question is genuinely open. What is not open is that the port
should not wait on it.

### The cheap test, which already exists

Before any queue code: `bounce-kernel.md` specifies re-running the glossy split
at 1920×1080 (`gpuprof -w 1920 -h 1080`, patch in `tmp/perf/`). It won 13% at
yaw 0 and roughly nothing at yaw 270 at 512×320. **If that win grows with
resolution, the economics have shifted** and compaction is worth prototyping; if
it stays flat, the question is closed for any resolution this ships at. Its own
estimate: *"fifteen minutes against weeks."*

Add one more cheap measurement while there: re-run the jittered-shadow A/B on
the Metal backend. The 3.5× was measured on the WGSL path, and a ray now costs
roughly half what it did.

## The target architecture

```
  CPU: webgpu.Packer (unchanged — it packs bytes, no device)
    |
    v
  MTL4CommandBuffer
    |
    +-- build / refit acceleration structures        (exists)
    |
    +-- megakernel: trace  ---------------------->  HDR colour
    |     one root argument buffer                  + G-buffer:
    |     of device pointers                          depth, motion,
    |     (binding wall gone)                         normal, roughness,
    |                                                 diffuse & specular albedo,
    |     glass/mirror pixels write the                specular hit distance
    |     REFLECTED surface into the G-buffer          [+ transparency overlay]
    |
    +-- MTLFXTemporalDenoisedScaler.encodeToCommandBuffer:
    |     denoise + temporally accumulate + upscale
    |
    +-- post: tonemap, retro quantise + dither      (last, at output res)
    |
    +-- [later] MTLFXFrameInterpolator
    |
    v
  present
```

Four contracts hold this together.

**The G-buffer contract.** The megakernel's job changes from "produce a filtered
frame" to "produce a noisy frame plus honest auxiliary data". Every buffer is
per-pixel and noise-free by construction except colour.

**The surface-replacement rule.** For a specular or refractive primary hit,
G-buffer channels describe the surface the viewer *sees through* it. One rule,
and it subsumes the glass work.

**Dejittered motion vectors.** MetalFX needs camera jitter for temporal
reconstruction, and motion with the jitter delta subtracted:

```
motion = ndcPrevious - ndcCurrent - (jitterPrevious - jitterCurrent)
```

Static geometry is analytic from the two camera matrices. Dynamic bodies need
last frame's transform, which the refit path already tracks via
`TransformsChanged`.

**Bindless scene descriptor.** One struct of `device T*` pointers, one residency
set, replacing 30 bind slots.

## What "pure" should mean

The honest answer is **Metal-primary, not Metal-only.**

Adopting MetalFX forks the two backends for real. Once the megakernel emits a
G-buffer and the hand-rolled filters are deleted, the WGSL path either grows its
own denoiser or renders a different image — and at that point the byte-compare
parity harness stops meaning anything. That harness has repeatedly found real
bugs (the blocker-index numbering trap, the zeroed Perlin table). Deleting the
thing that finds bugs to save maintenance on a path nobody ships is a bad trade.

So: **Metal owns the shipping frame. WGSL survives as a reference renderer** —
no MetalFX, no upscaling, slow, correct — kept for traversal and shading parity
and for the browser if that ever matters. That is close to today's arrangement
with the default flipped, which is also the cheapest thing to maintain.

`internal/webgpu.Packer` stays shared regardless. It touches no device and both
paths need it.

The open question it leaves — and it should be answered deliberately rather than
by drift — is whether WGSL stays the **source** of shading via naga, or whether
MSL becomes the source and WGSL is generated or frozen. Today WGSL is the source
and it has held up well. A G-buffer megakernel with bindless argument buffers is
further from what naga emits naturally, so this will come under pressure. **Do
not decide it up front.** Milestone 2 will make it obvious.

## Sequence

Each milestone ends in a measurement, and the measurement is allowed to stop the
plan.

**Where it stands (2026-09-27).** The pure-Metal backend exists
([metal-pure.md](metal-pure.md)): a straight port at parity with the naga
backend and 5% faster. On it, milestone 2 is done, 4 is done, and **milestone 0
failed its gate**, which by this plan's own rule stops 1 and 3 as written.
Numbers in metal-pure.md.

**0 — Prove MetalFX on this frame. One week, throwaway.**
Hard-code a `MTLFXTemporalDenoisedScaler` behind the existing Metal backend with
whatever G-buffer channels are cheapest to fake. Render the bounce at 1 ray with
*every* hand-rolled bounce filter off, and compare against today's filtered
output **in motion**, via `gpuprof -cam-vel`, not static dumps.
*Gate:* better than the SVGF chain in motion, at a frame cost worth paying. If
not, stop — wins 2 and 3 do not justify the work on their own.
**Failed.** Against a pipeline-neutral ground truth: today 0.90 still / 1.01
moving, MetalFX 3.09 / 3.21 at 4 rays and equal cost. It wins outright on
ghosting and loses 3× on fidelity: its outlier rejection removes 4% of the
light at 2 rays, and it treats the whole frame where only the bounce is noisy.
Kept behind `-metalfx` / `RAYTRACER_METALFX=1` for judging the TAA look by eye
until 2026-10-02, then removed (docs/metal-pure.md lists what went).
(Wins 2 and 3 did turn out to be worth doing on their own -- they came with the
port, see below.)

**1 — The G-buffer, properly.**
Real motion vectors with jitter subtracted, real normals, roughness, split
albedo, specular hit distance. Surface replacement for glass and mirrors.
*Gate:* glass integrates without a special case; ghosting under backward motion
beats the 0.789 recorded in [diffuse-bounce.md](diffuse-bounce.md).
**Mostly built during 0**, because 0 could not be judged without it: motion
vectors from MetalFX's own previous camera, split albedo, surface replacement
down the transmission chain, and glass reflections through the transparency
overlay. Not built: per-object motion for dynamic bodies, specular hit distance.

**2 — Bindless.**
One root argument buffer plus a residency set. Mechanical, and independently
valuable.
*Gate:* `aa_resolve` under five bindings; the guard band becomes buildable.
**Done**, as part of the port: one `constant Scene&` argument buffer of GPU
addresses, and `aa_resolve` went from 31 bindings to 2. No residency set yet --
`useResource` per encoder, as before.

**3 — Sample where sampling wins.**
Stochastic glossy lobes replacing `jitter_dir`'s correlated hash, with the
screen-space blur kept alongside. Adaptive AA retires into MetalFX's temporal
AA. **Soft shadows port unchanged**; stochastic shadows are milestone 6, gated
on the fifteen-minute test above. Only safe once 0 and 1 have held up.
*Gate:* usable `rough` above 0.16; `ShadowAux` smaller by whatever the bounce
filters were holding.

**4 — Presentation.**
Option (a), which is now the only option. Separately, port `SetPipelined`'s
one-frame-deep scheme to the Metal path if the `waitUntilCompleted` stall shows
up in a game-loop profile — note it will not show in `gpuprof`, which is
single-shot and deliberately unpipelined.
**Pipelining done**, for both Metal backends, on in the game. With 5 ms of
simulated game work per frame, 21.5 → 15.1 ms; the saving is min(CPU, GPU) per
frame, and the game's real CPU time per frame is unmeasured.

**5 — Frame interpolation.** Last, or never.

**Not in the original list: function constants.** Shader specialization at
pipeline creation, from one source -- Metal's native form of the `FEAT_*`
compile-out. Needed the moment an optional mode touched `ray_color`; see
metal-pure.md.

**6 — Stochastic shadows, if the tripwire trips.** Only after the glossy-split
test at 1920×1080 shows the wavefront economics moving, and after the jittered
A/B is re-measured on Metal. On Apple9 hardware, re-measure before assuming
anything in this document about divergence still applies.

## What will bite

- **Upscaling versus the retro look.** MetalFX must land before tonemap and
  dither. Getting this order wrong makes MetalFX reconstruct dithered,
  quantised, tonemapped pixels, which is exactly what it is not for.
- **Jitter interacting with existing sampling.** The R2 / IGN sequences and the
  coherent-tile rotation were tuned against an unjittered camera. Camera jitter
  is another sequence in the same frame, and correlation between them is the
  same class of bug as the +0.29 IGN correlation already recorded.
- **History invalidation.** Teleports, scene reloads and camera cuts must set
  `shouldResetHistory`. The existing bounce filter has the same requirement and
  the same failure mode when it is missed.
- **Deleting filters is irreversible in practice.** Each has tuning behind it.
  Keep them behind flags through milestone 3.
- **No hardware RT on this machine.** Do not attribute an M3-and-later win to
  this work when measuring here.
- **Metal 4 is not the point.** `MTL4CommandBuffer` and argument tables are
  tidier, and argument tables do *not* raise the 31-buffer limit. Adopt Metal 4
  where it eases bindless and compilation; do not treat the migration as a goal.
