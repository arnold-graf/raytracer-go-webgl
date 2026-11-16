Here’s a simplified walkthrough of both systems, framed for someone who knows software but not game engines.

> **The renderer half (Part 1) describes the WGSL renderer** (`-backend webgpu`
> and the naga `metal` backend), which is due to be removed. For the renderer the
> game runs, pure Metal, read [lifecycle-of-a-ray.md](lifecycle-of-a-ray.md);
> [metal-pure.md](metal-pure.md) has the details. Part 2, audio, is
> renderer-independent and current.

---

## Part 1: The renderer (the WGSL renderer)

### Big picture

Each frame, a **compute shader** runs one thread per pixel. That thread shoots a ray from the camera through the pixel into the scene, walks a small **ray tree**, accumulates color, tonemaps, and writes RGBA8.

There is **no CPU ray tracing at runtime** anymore. The CPU only:

- loads the scene
- builds a BVH for geometry queries (audio + AO baking)
- uploads scene buffers to the GPU
- reads the pixel buffer back for Ebiten to display

Think of it as: **one primary ray per pixel, plus a bounded number of secondary rays for reflections/refractions**.

---

### Step-by-step: how a pixel gets its color

```mermaid
flowchart TD
    A[Pixel x,y] --> B[Build camera ray]
    B --> C[ray_color: walk ray stack]
    C --> D{Hit something?}
    D -->|No| E[Add sky color]
    D -->|Yes| F{Material type?}
    F -->|Emissive| G[Add surface color, stop]
    F -->|Mirror/Metal| H[Spawn 1 reflection ray]
    F -->|Glass| I[Spawn reflect + refract rays]
    F -->|Diffuse| J[shade_diffuse + maybe 1 reflection]
    H --> C
    I --> C
    J --> C
    E --> K[Tonemap]
    G --> K
    K --> L[Bayer dither → 8-bit RGBA]
```

**1. Build the camera ray**

From pixel `(x, y)`, compute a direction in world space from the camera basis (forward/right/up) and FOV. Origin = camera position.

**2. Trace with a work stack (`ray_color`)**

Instead of recursion, the shader uses a stack of up to **6 ray segments** (`MAX_SEGS`). Each segment carries:

- ray origin + direction
- **throughput weight** `tw` (how much this path contributes)
- **depth** (bounce count)

**3. On a hit, branch by material**

| Material | What happens |
|---|---|
| **Miss** | Add procedural **sky** (+ optional sun/moon disc) × throughput, done |
| **Emissive** (fire, lamps) | Add albedo × throughput, stop |
| **Mirror / metal** | Spawn **one reflected ray**, tinted by albedo × 0.96, continue |
| **Glass** | Spawn up to **two** rays: Fresnel-weighted reflection + refraction (see-through). Both can run in parallel on the stack |
| **Diffuse / checker / water floor** | Compute **direct lighting** (below). If the surface has a `refl` term and reflections are enabled, add the lit portion now and spawn one fuzzy reflection ray |

**4. Direct lighting (`shade_diffuse`) — this is where most pixels get their “lit” look**

For diffuse surfaces, color is **not** from more bounces. It’s analytic:

```
lit = albedo × ambient
    + sum over point lights (N·L × attenuation × shadow test × light color × albedo)
    + campfire sub-lights (same, with flicker)
lit *= baked_AO_sample   // if AO toggle on
```

- **Ambient** is two authored constants per scene (`ambient_sky`, `ambient_ground`), blended by the surface normal's Y — a baseline so nothing is pitch black. With the traced bounce on (below), the ambient share is taken back out.
- **Point lights** use inverse-square falloff + optional radius window.
- **Shadows** = one **shadow ray per light** toward the light. If anything blocks before the light, that light is skipped. Soft penumbrae are on by default (`RAYTRACER_SOFT_SHADOWS=0` gives hard shadows); see [soft-shadows.md](soft-shadows.md).
- **AO** = sample a **pre-baked 3D volume** (not live rays per pixel).

So a typical wall pixel is: ambient + campfire/light contribution − shadows − crevice darkening from AO.

**Indirect light, optional.** Two features add light that bounced off other surfaces:
- **The traced diffuse bounce** (key 8, on at startup): primary diffuse hits cast a few random cosine-weighted rays, shade what they hit, and add it back, denoised over frames. This *is* Monte Carlo sampling, one bounce deep. See [diffuse-bounce.md](diffuse-bounce.md), and [metal-pure.md](metal-pure.md) for the quarter-resolution MetalFX version on the pure-Metal backend.
- **Virtual point lights**: photons shot from the emitters leave point lights where they land, so the first bounce reuses the direct-lighting loop. See [vpl.md](vpl.md).

**5. Tonemap + output**

HDR color → simple tonemap → 8-bit with **ordered Bayer dithering** to reduce banding.

**6. Adaptive AA (on by default on this renderer; pure Metal starts on MetalFX AA)**

After the center ray, a cheap pass scans neighbors for jagged silhouettes and
shadow edges. Pixels that need help get **one extra camera ray** through the same
`ray_color` path, blended 50/50 with the center sample. This is not a blur
filter over the finished image. See [adaptive-aa.md](adaptive-aa.md).

---

### How many bounces?

The cap is a runtime parameter, `max_bounce_depth`: reflections/refractions only spawn when `depth < max_bounce_depth` and the mirror toggle is on. The app runs with **4** (`internal/app/app.go`); the shader falls back to 2 when it is unset. The ray stack holds `MAX_SEGS` = 6 live segments, and a lobe that would overflow it is dropped.

In practice:

| Path type | Typical depth |
|---|---|
| Primary camera ray | 0 |
| One bounce (mirror, glass, semi-glossy wall) | 1 |
| Two bounces (mirror in mirror, glass then reflection, etc.) | 2 |
| Glass can **fork** (reflect + refract), so the tree grows quickly; the stack caps it at 6 live segments |

The reflection/refraction tree is **not** Monte Carlo path tracing: it’s a **deterministic, capped ray tree**, closer to a real-time ray tracer from the Quake-era / WebGL demo lineage than to offline path tracing. The optional diffuse bounce above is the sampled part beside it. A real path tracer exists as a separate reference binary, `cmd/pathtrace` ([path-tracer.md](path-tracer.md)).

**Separate from bounces:** shadow rays and AO are extra geometry queries, but they don’t extend the reflection tree.

---

### Where AO fits (visual, not audio)

On scene load, the CPU **`Probe.BakeAO()`** fills a 3D grid over the scene bounds:

- **32 fixed directions** per cell (Fibonacci sphere)
- each direction: ray cast → “how blocked is this hemisphere direction?”
- stored as a **6-face ambient cube** per cell (Valve-style)
- GPU trilinearly samples it and blends faces by surface normal

So AO is **ray-traced once at load time**, then **looked up** during shading. There is no in-game key for it.

---

## Part 2: The audio engine (“audio ray tracing”)

Important distinction: **audio does not synthesize sound by bouncing rays around a room in real time**. It uses **cheap geometry probes** to **drive parameters** of a conventional audio pipeline.

```mermaid
flowchart LR
    subgraph CPU each ~100ms
        R[Reverb probe: 9 horizontal rays + 1 up]
        O[Per-ambient: 1 occlusion ray]
    end
    subgraph Audio thread 44.1kHz
        F[Footsteps: synthesized one-shots]
        A[Ambients: looping crickets etc.]
        M[Mixer: sum + Freeverb reverb]
        S[Stereo out]
    end
    R --> M
    O --> A
    F --> M
    A --> M
    M --> S
```

### Architecture

1. **`Engine`** — owns Ebiten audio context + streaming **`Mixer`**
2. **`Mixer.Read()`** — called by the audio thread; sums all voices, runs reverb, outputs stereo float32 PCM
3. **`Probe`** — same BVH as AO, but for **“distance to nearest wall along this ray”** (terrain excluded on purpose)

---

### Three uses of ray casts

#### 1. Room reverb (`updateReverb`, ~10×/sec)

From the player’s head position:

- **1 ray up** → ceiling distance → blend indoor vs outdoor
- **8 horizontal rays** (cardinal + diagonals) → did we hit a wall within 25 m?

From that:

- **Enclosure** = fraction of rays that hit → longer/shorter reverb tail
- **Per-ear wetness** = wall hits weighted by direction relative to player’s “right” vector → walking along a wall sounds louder in that ear
- **Feedback / damping** = average hit distance → “room size” and brightness of tail

These feed a **Freeverb-style algorithmic reverb** (comb + allpass delay lines). The rays don’t produce impulse responses — they just **knob-turn** `feedback`, `damp`, `wetL`, `wetR`.

Values are **eased over time** so doorways fade instead of popping.

#### 2. Occlusion for ambient sounds (`pathProbe`, `internal/audio/occlusion.go`)

For each `[[sound]]` emitter (crickets, a campfire crackle) within its radius:

- Ray from **listener → emitter**. If it's clear, the sound plays unchanged.
- Otherwise, look for a **one-bounce detour**: a point in open space that both
  ends can see. A few random directions are tried per frame from each end, and
  the best detour so far is kept, so the search spreads over frames (~20 rays
  per blocked emitter per frame).
- The detour's **extra length** over the direct path sets the loudness
  (halved at +2 m) and the high frequencies (halved at +1 m). Sound bends
  round a staircase with little loss, but comes through a distant doorway
  quiet and dull.
- With no path at all it drops to a quiet, heavily low-passed thump (10 %),
  never silence.
- A detoured sound is **panned toward the detour point**, so it seems to
  come from the gap it passes through.
- Loudness and brightness are **smoothed** over ~0.4 s; brightness drives a
  per-voice one-pole low-pass (500 Hz – 16 kHz).

#### 3. Footsteps — no ray tracing

Footsteps are **procedurally synthesized** buffers (grass/wood/stone/snow), triggered by walked distance. The only scene query is **`StepMaterialAt`** underfoot (which surface material), not acoustic rays.

---

### What you actually hear each audio frame

```
dry_L = dry_R = sum(one-shot footsteps)
amb_L, amb_R = sum(spatial looping ambients, low-passed, panned + occluded)
rev_L, rev_R = Freeverb(dry)   // reverb only on footsteps, not ambients

out_L = dry + wetL × rev_L + amb_L
out_R = dry + wetR × rev_R + amb_R
```

Footsteps stay **centered**; reverb tail is **stereo-panned** from the wall probes; ambients are **fully spatial** and bypass reverb.

---

## Side-by-side cheat sheet

| | **Visual renderer** | **Audio “ray tracing”** |
|---|---|---|
| **Where** | GPU compute shader, every pixel, every frame | CPU `Probe`, ~10 Hz for reverb, every frame for ambients |
| **Rays per query** | 1 primary + up to ~7 secondaries; +1 shadow ray per light at each diffuse hit | 9–10 for reverb; 1 per ambient source |
| **Bounces** | Up to **4** reflection/refraction bounces in the app (`max_bounce_depth`), plus an optional sampled diffuse bounce | **Single** intersection: nearest wall distance |
| **Output** | Pixel RGB | Reverb knobs, occlusion gain, pan |
| **Precomputed** | AO volume (32 dirs × grid cells) | None (reverb params are live) |
| **Terrain** | Full intersection + normal | **Ignored** for acoustic probes (ground ≠ wall) |

---

## Mental model

**Rendering:** “For each pixel, shoot a ray, shade the first diffuse hit with lights + shadows + baked AO, optionally follow a few reflection/refraction bounces, add sky on miss.”

**Audio:** “Occasionally ask the scene geometry ‘how enclosed am I?’ and ‘is there a wall between me and that cricket?’ — then dial a classic reverb and volume knobs accordingly.”

It’s ray tracing used as a **geometry oracle**, not as a wave simulator. No path-traced impulse responses, no material-dependent absorption per bounce — just enough spatial awareness to make indoors feel indoors and outdoor sounds feel muffled through walls.
