# Going Metal-primary: what it buys, and in what order

**Status:** plan. Nothing here is built.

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

Close to linear: about **5 ms fixed** and **66 ms per megapixel**.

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
approximating — real area lights, stochastic reflections, glass that integrates
— at roughly the frame time it has now. Both halves are real; the speed half is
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

A production denoiser built for 1-spp path tracing inverts that trade. Apple's
own framing for MetalFX Denoising is the live viewport at one sample per pixel.
With it, the move is to **delete filters and sample instead**: area lights
sampled with a real ray rather than `SHADOW_SOFTEN_TAPS = 61`, stochastic
reflections rather than a roughness-driven blur, the diffuse bounce at its
natural rate. That raises a quality ceiling. Tuning constants only moves cost
around.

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

### 3. Stop round-tripping the frame through the CPU

`Renderer.Render(buf []byte, …)` writes RGBA8 into a Go slice, and
`app.go:1024` hands it to `ebiten.Image.WritePixels`. The Metal path also blocks
on `waitUntilCompleted` every frame — listed as open under *Pipelining* in
[metal-backend.md](metal-backend.md).

MetalFX consumes and produces GPU textures. Reading back, then uploading again
through ebiten, wastes the output and forces quantisation to RGBA8 before the
frame leaves the GPU — where MetalFX wants linear HDR.

This is the item with a real cost attached, because ebiten supplies window,
input, audio and HUD. Options, in preference order:

- **(a) Keep ebiten, move MetalFX before the readback.** Trace → G-buffer →
  MetalFX → tonemap/quantise → readback → `WritePixels`. Captures all of win 1,
  keeps the round trip, readback grows with output resolution. **Do this
  first**: it is the cheap path to a measured number.
- **(b) Present through `CAMetalLayer`, keep ebiten for input/audio/HUD**, with
  the HUD composited as MetalFX's `uiTexture` (the frame interpolator has an
  explicit UI input) or drawn over the layer. Removes the round trip and the
  stall.
- **(c) Drop ebiten.** Only if (b) proves unworkable. It is a lot of
  non-rendering functionality to re-own.

Frame interpolation is deliberately last. It needs a stable pipeline and it
raises latency; it is a finishing move, not a foundation.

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

**0 — Prove MetalFX on this frame. One week, throwaway.**
Hard-code a `MTLFXTemporalDenoisedScaler` behind the existing Metal backend with
whatever G-buffer channels are cheapest to fake. Render the bounce at 1 ray with
*every* hand-rolled bounce filter off, and compare against today's filtered
output **in motion**, via `gpuprof -cam-vel`, not static dumps.
*Gate:* better than the SVGF chain in motion, at a frame cost worth paying. If
not, stop — wins 2 and 3 do not justify the work on their own.

**1 — The G-buffer, properly.**
Real motion vectors with jitter subtracted, real normals, roughness, split
albedo, specular hit distance. Surface replacement for glass and mirrors.
*Gate:* glass integrates without a special case; ghosting under backward motion
beats the 0.789 recorded in [diffuse-bounce.md](diffuse-bounce.md).

**2 — Bindless.**
One root argument buffer plus a residency set. Mechanical, and independently
valuable.
*Gate:* `aa_resolve` under five bindings; the guard band becomes buildable.

**3 — Delete filters, sample instead.**
Area-light sampling replacing the penumbra filter. Stochastic reflections
replacing the lobe blur. Adaptive AA retires into MetalFX's temporal AA. This is
where the quality ceiling actually moves, and it is only safe once 0 and 1 have
held up.
*Gate:* shadow and reflection quality up; `ShadowAux` materially smaller.

**4 — Presentation.**
Option (a) at first, then (b) if the readback and the `waitUntilCompleted` stall
show up in a profile.

**5 — Frame interpolation.** Last, or never.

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
