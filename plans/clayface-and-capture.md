# Claymation Face Capture — Implementation Plan

Nov 11, 2026 · @Arni

**Status (2026-11-15):** M0–M3 are done and M4 (face geometry) is in progress: the tracked face drives a data-driven SDF head live. Two checks wait on the performer: the ±3° head-angle check against a phone level (M3) and a live review of every channel (M4). Next: finish M4, then M5, the claymation layer. Where this plan and the code disagree, the milestone results below record what was built and why.

## Goal and scope

Build `clayface`, a standalone macOS binary written in Go, built on Ebiten and the existing renderer. It captures the user's face from the webcam and their voice from the microphone. It shows a raymarched SDF (Signed Distance Field) face, animated live, that looks like claymation, and it records everything for later playback and export.

**In scope**

- Live webcam and microphone capture on one shared clock.
- On-device face tracking that outputs 52 blendshape weights and the head pose (rotation and translation). The channel set is MediaPipe's, which is close to ARKit's but not the same (see Tracking).
- A "claymation layer" that turns smooth tracking into stop-motion animation. It holds poses on twos, snaps the mouth to replacement keyposes, and adds deliberate imperfection.
- A plasticine-style SDF head driven by those parameters, drawn by the existing renderer. The renderer already raymarches terrain, a heightfield, but has no general SDF surface. Adding one, modelled on the terrain path, is part of this work (see "Fitting the SDF face into this renderer").
- Recording sessions to disk: audio, tracking data and optionally raw video. Replaying a session and exporting it as a .mov file.

**Out of scope for v1**

- Windows and Linux. Metal and AVFoundation tie this to macOS on Apple Silicon.
- Full-body or hand tracking.
- Triangle-mesh export or a DCC (Digital Content Creation) tool plugin. The recorded parameter stream is the interface for that later.
- Training custom models. v1 uses Google's MediaPipe Face Landmarker models, converted to ONNX (Open Neural Network Exchange).

**Guiding principle for the agent:** tracking provides intent, and the renderer adds the handmade look. Don't chase tracking precision past what the claymation layer will hide anyway (section 6).

## Architecture

One process, five stages connected by channels that each keep only the newest value. A slow stage drops frames and never builds a backlog.

&#91;embedded content: clayface architecture · capture, tracking, clay layer, render, record\]

The pose stage also writes `tracks.bin` and the clay layer writes `clay.bin`. Replay feeds `tracks.bin` back into the clay layer in place of the live tracker, so you can restyle a take without performing it again.

**Threads**

- **Main thread:** owned by `ebiten.RunGame`.
- **Camera and audio callbacks:** AVFoundation's own queues. They only timestamp and hand off, and never block.
- **Tracker goroutine** (`cmd/clayface/tracking.go`): ROI warp, ONNX inference, pose fit, calibration and filtering, at camera rate. It polls the camera for a newer frame, so a slow frame skips camera frames rather than queueing them, and hands each `track.Sample` to the recorder.
- **Clay goroutine (M5, not built yet):** driven by a 12 Hz ticker. It reads the latest tracker state and publishes a `ClayFrame`. Until then `Draw` takes the newest tracked sample directly, unheld.
- **Ebiten `Update` / `Draw`:** `Update` handles input; `Draw` reads the latest `ClayFrame`, hands it to the renderer and draws the debug overlay.
- **Writer goroutines:** one per session file, fed through buffered channels.

## Tech stack and repo layout

Go owns the logic: tracking glue, the claymation layer, recording and configuration. Ebiten, which is already in use, owns the window, game loop, input and drawing, and the existing renderer draws the face. A thin Objective-C shim, called through cgo, covers only what Ebiten can't: AVFoundation camera and microphone capture, and video export. Keep the shim small and its C API (Application Programming Interface) narrow.

| Concern | Choice | Notes |
| --- | --- | --- |
| Language | Go 1.26 with cgo | `CGO_ENABLED=1`, macOS 14+, Apple Silicon |
| Window, loop, input | Ebiten (existing) | `ebiten.RunGame` owns the main thread. `Update` handles input and debug keys; `Draw` hands the latest `ClayFrame` to the renderer and draws the debug overlay. |
| Rendering | Existing renderer | The Renderer section lists techniques as suggestions only |
| Camera | AVFoundation shim: `AVCaptureSession` → `CVPixelBuffer` → Go `[]byte` | One copy per frame (about 3.7 MB at 720p). The preview is uploaded to an `ebiten.Image` with `WritePixels`. |
| Microphone | `AVAudioEngine` input tap, 48 kHz mono float32 |  |
| Inference | ONNX Runtime 1.31.0 via `github.com/yalue/onnxruntime_go` v1.38.0 | The binding's C headers pin the runtime version. CPU (Central Processing Unit) is the default: in M2 the CoreML execution provider ran Face Mesh about 3× slower (14 ms against 4.9 ms) at the same accuracy. `-provider coreml` keeps it selectable. |
| Linear algebra | `gonum.org/v1/gonum/mat` v0.17 | SVD (Singular Value Decomposition) for the head-pose fit |
| Video export | `AVAssetWriter` (H.264 or HEVC (High Efficiency Video Coding) plus AAC (Advanced Audio Coding)) | Through the shim. Frames come from the renderer's offscreen output. |
| Config | TOML (Tom's Obvious Minimal Language) files plus CLI (Command-Line Interface) flags | The face model is `assets/clayface/face.toml`; the stage is `scenes/clayface/stage.toml`. The claymation settings (`config/default.toml`) arrive with M5. |

**Repo layout**

```
cmd/clayface/          the live window: capture, tracking, calibration, recording (needs a display)
cmd/claytool/          headless commands: devices, synccheck, tracks, dump, frames, landmarkcheck, sweep (later replay, export)
internal/platform/     cgo shim: capture.m (camera + video.mov), audio.m (mic), reader.m (reads video.mov) + Go wrappers
internal/track/        roi + anchors + detector + mesh (M2), blendshapes, headpose, euro, calibration, pipeline (M3), ort (runtime)
internal/clay/         channel enum, ClayFrame, the face model (face.go), Sweep, Mirror; later hold-on-twos, keyposes, jitter, stepping
internal/clayapp/      ebiten.Game: Update, Draw, status overlay
internal/clayrender/   the stage scene, camera and view; face.toml hot reload
internal/session/      takes: recorder, audio.wav, tracks.bin, meta.json, the clap-test sync check
internal/metal/        the renderer's clay hit kind: clay.go (packing), msl/clay_decl.h + msl/clay.h (march, SDF, albedo)
assets/models/face/    ONNX models, face_geometry.json (canonical face + Procrustes basis), SHA256SUMS, LICENSE
assets/clayface/       face.toml: the face model (schema: schemas/clayface-face.schema.json)
scenes/clayface/       stage.toml: backdrop, lights, plinth, camera, [clay_face]
tools/clayface/        fetch_models.sh, check_conversion.py, face_geometry.py, mp_reference.py (Python, not needed at runtime)
third_party/onnxruntime-osx-arm64-1.31.0/   fetched by fetch_models.sh, gitignored
assets/keyposes.json   mouth keypose library (M5)
config/default.toml    claymation settings (M5)
```

`internal/app` and `internal/render` already exist in this repo for the main game, so the clayface packages take the `clay` prefix instead.

**Camera and microphone permission:** a bare binary needs an embedded Info.plist containing `NSCameraUsageDescription` and `NSMicrophoneUsageDescription`, or macOS silently denies access. `cmd/clayface/plist.go` embeds `cmd/clayface/Info.plist` through a cgo directive (`#cgo LDFLAGS: -Wl,-sectcreate,__TEXT,__info_plist,...`), so a plain `go build` or `go run` gets it; no `-ldflags` and no `.app` bundle.

**Headless commands:** Ebiten's package initialization needs a display, so any binary that imports Ebiten crashes at startup while the screen sleeps. Everything that works on recorded takes, or renders offline, lives in `cmd/claytool` instead, which never imports Ebiten.

## Capture and recording

Every sample is stamped with the host clock (`CMClockGetHostTimeClock`, converted to nanoseconds). Audio, tracking and rendering are aligned only through these timestamps, never through frame counts.

**Webcam**

- Request 1280×720 at 30 fps (frames per second) in the BGRA (Blue Green Red Alpha) format. Lock exposure and white balance after a 1 s settle, so lighting drift doesn't read as expression change.
- Copy each frame into a reused Go buffer and pass it on with its timestamp, through a channel with capacity 1 that drops the oldest frame. Tracking must always work on the newest frame, never a backlog.
- Mirroring: send unmirrored frames to the tracker. \*Left/\*Right blendshapes refer to the subject's face, and mirroring swaps them. The camera preview is mirrored, and so is the clay head on screen by default (`clay.Mirror`, see M4); `video.mov` and `tracks.bin` stay unmirrored.
- The FaceTime HD camera supports neither exposure nor white-balance locking; the lock is attempted and its outcome recorded in `meta.json`.

**Microphone**

- Use an `AVAudioEngine` input tap with 1024-frame buffers at 48 kHz mono float32. Each buffer carries its host-time stamp.
- Write to disk from a goroutine fed by a buffered channel (512 buffers, about 11 s); a full channel drops and counts the buffer rather than blocking. Never do I/O (Input/Output) on the audio callback thread. The tap converts the device's native format (44.1 kHz on the built-in microphone) to 48 kHz mono.
- Also compute a per-buffer RMS (Root Mean Square) level and expose it to the claymation layer, for the optional audio-assisted mouth in section 6.

**Session format**: one folder per take, `sessions/2026-11-11_1642_take03/`:

| File | Content | Written by |
| --- | --- | --- |
| `audio.wav` | 48 kHz mono 32-bit float, plus first-sample host time in `meta.json` | audio writer |
| `tracks.bin` | Per tracker frame: timestamp, face-presence score and a found flag, 52 raw weights, 52 calibrated and filtered weights, the fitted head pose 4×4 (metric camera space, unfiltered), and the filtered head pose relative to the calibrated neutral. 560 bytes per record, version 1 | tracker |
| `clay.bin` | Per held frame: timestamp, held-frame index, keypose ID, final weights, stepped head pose, boil seed | claymation layer |
| `video.mov` | Raw webcam frames (optional, `--record-video`) | `AVAssetWriter` |
| `meta.json` | Version, config snapshot, calibration, clock offsets, model hashes | session |

Use little-endian, fixed-size records with a versioned header for both `.bin` files. Also provide a `claytool dump` subcommand that prints them as JSONL (JSON Lines) for debugging. `claytool tracks <take>` writes `tracks.bin` offline from a take's `video.mov`.

Because `tracks.bin` stores raw tracking, you can re-run a recorded take through a changed claymation layer or renderer without performing again. This is the main reason to record tracks and clay output separately.

## Tracking

Tracking reproduces MediaPipe Face Landmarker's three-model pipeline in Go, plus the head-pose fit that MediaPipe computes outside the networks. Output per frame: 478 landmarks, 52 blendshape weights, a head pose and a presence score.

**Channel set:** MediaPipe's 52 outputs are not ARKit's 52. Index 0 is `_neutral`, and there is no `tongueOut`; the remaining 51 match ARKit by name, but not by index. One channel enum with an explicit name for each index lives in `internal/clay` (`channels.go`, so the renderer side needs no tracking dependency) and is used everywhere; `claytool landmarkcheck` checks it against MediaPipe's own category names. Nothing downstream (keyposes, `ClayFrame.Weights`, the mapping table) may assume ARKit's ordering. `_neutral` drives nothing, and `--sweep` skips it.

**Getting the models** (a one-time script, `tools/clayface/fetch_models.sh`, with the output committed to `assets/models/face/` with hashes; the same script unpacks ONNX Runtime into the gitignored `third_party/`)

1. Download `face_landmarker.task` from Google's MediaPipe model storage. It's a zip containing three TFLite (TensorFlow Lite) models: face detector, face mesh V2 and blendshapes.
2. Convert each one to ONNX with `tf2onnx`. Alternatively, use the published community ONNX conversions of Face Mesh V2, but verify them against the originals either way.
3. The 146-landmark subset the blendshape model takes is copied from `face_blendshapes_graph.cc` into `internal/track/blendshapes.go`. The canonical face and the Procrustes landmark weights come from the task bundle's `geometry_pipeline_metadata_landmarks.binarypb`, decoded by `tools/clayface/face_geometry.py` into `assets/models/face/face_geometry.json`; no `.obj` is needed.
4. The models are Apache 2.0 licensed. Keep the license file next to them.

**Per-frame pipeline**

1. **Detection** runs only when not tracking. BlazeFace short-range takes a 128×128 input (check the actual input shape of the bundled model). Decode anchors and keep the best face. Derive the ROI (Region of Interest) from its eye keypoints: a square, rotated so the eyes are level, scaled about 1.5×.
2. **ROI warp** runs on the CPU (Central Processing Unit) in Go. A bilinear affine warp maps the camera frame into a 256×256×3 float32 buffer in \[0, 1\], in the layout the model expects (NHWC: batch, height, width, channels). Reuse that buffer as the ONNX Runtime input tensor so there's no extra copy. If it shows up in profiles, move it to vImage (Apple's Accelerate framework) in the shim.
3. **Face mesh V2** produces 478 × (x, y, z) in crop pixels, plus a presence logit. If the presence score is below 0.5, drop back to detection. Otherwise map the landmarks back through the inverse ROI transform.
4. **Tracking ROI**: derive the next frame's ROI from these landmarks, as MediaPipe does. The detector then runs only on loss, which roughly halves inference time.
5. **Blendshapes**: take the 146-landmark subset (x, y in image pixels), shape it into 1×146×2, and get 52 weights in \[0, 1\], in MediaPipe's channel order (see Channel set).
6. **Head pose**: a similarity fit (Umeyama: rotation, translation and uniform scale, through an SVD) of about 40 stable landmarks to the canonical model. Use the forehead, nose bridge, cheekbones and outer eye corners. Exclude the lips, jaw, eyelids and brows. The fit gives rotation and translation. Depth (z) comes from the fitted scale and an assumed focal length (`-fov`, the vertical field of view, 63° by default as in MediaPipe). Treat z as approximate. The implementation follows MediaPipe's face geometry pipeline (two scale passes in a perspective frustum, then the weighted fit over MediaPipe's own 33-landmark Procrustes basis), so it can be checked against MediaPipe's facial transformation matrix.

**Calibration** (`clayface calibrate`, or C in the live view; the status line asks for it while there is none)

- **Neutral:** 1.5 s of relaxed face. Store a per-channel baseline and subtract it.
- **Pacing:** each step waits until the performer is in the pose and presses Space, then records it (1.5 s neutral, 1 s per pose). A fixed timeline was too fast to perform. Losing the face while recording repeats that step; Backspace cancels.
- **Range:** guided extremes (smile, jaw open, brows up, frown, pucker, blink). Store a per-channel gain so each user reaches about 1.0. These poses exercise only some of the channels: `eyeLook*`, `mouthRoll*`, `mouthShrug*`, `mouthPress*`, `mouthDimple*` and others never reach an extreme. Store a gain only for channels whose range-pass peak clears a threshold (for example 0.3 above the neutral baseline), and keep gain 1.0 for the rest. Otherwise a channel that barely moved gets a huge gain and amplifies noise. Add guided poses later if particular channels need calibrating.
- Save the result in `~/.config/clayface/calibration.json` and in each session's `meta.json`.

**Smoothing at this stage:** apply a One Euro filter per weight channel and on the head pose (rotation smoothed as a quaternion). Keep the filtering light, because section 6 does the heavy stylisation.

- The plan's first values (min cutoff 1.0 Hz, beta 0.02) were a starting point for signals in pixels. On 0–1 weights the speed term barely acts, so they behave like a 1 Hz low-pass: in fast speech the head's mouth lagged and hardly opened. They passed 16–23% of a 4–6 Hz jaw movement, and on a recorded take they halved jawOpen's peaks with a 66 ms delay.
- As built (`track.DefaultEuro`, 2026-11-15), there are four groups. Mouth, jaw, cheekPuff and blinks use min cutoff 4 Hz, beta 2 and derivative cutoff 4 Hz. Brows, gaze, squints and sneers use 2 Hz, beta 1 and 2 Hz. Head rotation uses 1.5 Hz with beta 1; translation (cm) uses 1.5 Hz with beta 0.05.
- These pass 78–95% of a 2–6 Hz jaw movement and a full 150 ms blink, still damp tracker jitter, and add no measurable delay on the recorded take. Unit tests hold all three properties.

**Validation:** a Python reference script runs official MediaPipe on 200 recorded frames. The Go pipeline must match within a max absolute blendshape difference of 0.05, and a mean landmark error under 1.5 px (pixels) at 720p.

## Claymation layer

This layer, in `internal/clay`, matters most for the look. It turns the smooth 30 fps tracking stream into stop-motion poses. It's pure Go with no GPU code, deterministic given its inputs, and every setting below lives in `config/default.toml`.

**1. Hold on twos**

- A held-frame clock ticks at `clay.hold_fps` (default 12). On each tick, sample the latest filtered tracking state and freeze it. Everything downstream sees only held frames.
- `heldFrameIndex` is a monotonically increasing integer. It seeds all per-frame randomness, so replays are bit-identical.
- Optional `clay.hold_variable`: occasionally hold for three frames during slow motion (when the weight delta is under a threshold), as animators do.

**2. Replacement mouths (keypose snapping)**

- `assets/keyposes.json` defines 10 to 15 named mouth poses. Each one is a vector over the mouth-related channels (`jaw*`, `mouth*`, `cheekPuff`), plus the name of an SDF mouth insert. Starting set: rest, closed-M/B/P, small-open, wide-open, O, U/W, E, F/V, smile, wide smile, frown, sneer.
- On each held frame, pick the nearest keypose by weighted Euclidean distance over those channels.
- **Hysteresis:** switch away from the current pose only when the new distance is under 0.8× the current one, or after it has won for 2 held frames. This stops flicker between neighbouring poses.
- **Cut, don't blend:** the renderer receives a keypose ID and switches instantly.
- **Optional audio assist** (`clay.audio_mouth`): when the microphone RMS is under a silence threshold for more than 150 ms, bias toward rest or closed. When it spikes but the tracker shows the mouth closed, bias toward small-open. This hides tracker lag on plosives.

**3. Brows, eyes and cheeks**

- These stay continuous but are quantised to `clay.levels` steps (default 5) and held on twos.
- Blinks snap to three states (open, half, closed). Force at least one held frame of "closed" per detected blink, so fast blinks don't vanish between ticks.

**4. Deliberate imperfection**

- **Pose jitter:** add a per-channel offset of up to `clay.jitter` (default 0.03), from a hash of (channel, keypose ID, heldFrameIndex). A repeated pose never comes out identical.
- **Asymmetry:** a fixed per-session left/right bias of about 2%, stored in `meta.json`.

**5. Head pose stepping**

- Hold on the same clock as the face.
- **Dead zone:** ignore rotation changes under 0.8° and translation changes under 2 mm (millimetres).
- Quantise rotation to steps of `clay.head_step_deg` (default 1.5°) per axis, applied to the delta from the previous held pose so it never drifts.

**6. Boil seed and light flicker**

- `boilSeed = heldFrameIndex` goes to the renderer for surface noise.
- `exposure = 1 + hash(heldFrameIndex) × clay.flicker` (default ±1.5%) simulates frame-to-frame exposure variance in real stop-motion.

**Output structs.** `ClayFrame` (`clay.Frame` in code) is what the clay layer publishes; it keeps the 16-byte-aligned layout below. The GPU no longer reads it as is: the renderer evaluates the face model with the frame's weights and uploads the resulting parts (see M4). The timestamp stays on the CPU side.

```go
// CPU side: what the clay goroutine publishes and clay.bin records.
type HeldFrame struct {
    TimeNs int64
    GPU    ClayFrame
}

// GPU uniform: 288 bytes, no padding needed.
type ClayFrame struct {
    HeldFrameIndex uint32      // offset 0
    MouthKeypose   uint32      // 4
    BoilSeed       uint32      // 8
    Exposure       float32     // 12
    Weights        [52]float32 // 16  final, post-quantise, post-jitter
    Head           [16]float32 // 224 column-major 4x4, head space -> world
}
```

**Debug overlay** (`F1`): live graphs of raw against held weights for the mouth channels, the current keypose name with its distance to the runner-up, and head pose before and after stepping. Tuning happens here, so build it early.

## Renderer (suggestions)

**Note:** everything in this section is a suggestion, not a spec. The renderer is already a mature piece of software, and we decide case by case how to render each element. Treat this as a menu of techniques for the clay look. The only fixed interface is the `ClayFrame` struct from the claymation layer. No depth of field.

### Fitting the SDF face into this renderer

These points are constraints, not suggestions. They come from how the existing renderer works.

- **Model the face on the terrain march.** Terrain is already raymarched, outside the acceleration structure. Every ray first finds its nearest analytic hit with `rt_nearest`, then marches each terrain only up to that distance (`internal/metal/msl/bvh.h`). A terrain hit carries its own `hit.kind`, with its own normal and albedo paths in `trace.h`. Shadow rays run the same loop with an early-out (`terrain_shadow_skip`) and a coarser step (`internal/metal/msl/shade.h`). The face becomes a new hit kind in the same place: a ray-box test against the face's bounds, then a sphere trace of `sdFace` clipped to the nearest hit so far. Terrain is a heightfield, so the march loop itself is new, but the plumbing, the clipping and the separate shadow path have precedents to copy.
- **Head motion is a ray transform.** The head-space approach below ("transform each ray by the inverse head matrix") fits this directly: transform the ray into head space before the box test and the march, and the normal back afterwards. A new held frame only updates the matrix. There is no structure to rebuild.
- **Every ray pays for the march, not just camera rays.** Bounce, shadow and AO rays also intersect the face, as they do the terrain today. The box test keeps rays that miss the head cheap; the clip to the nearest hit keeps rays that hit something in front of it cheap. The original 6 ms budget for one sample assumed a standalone raymarcher. Inside this path tracer, SDF soft shadows, the 3-depth fake SSS and the 5-tap AO each add more marches per pixel. Measure the cost per ray type in M0, and prefer the renderer's own shadow and bounce machinery over SDF-specific tricks wherever it gives the look.
- **Tuning data must not be shader code.** Pipeline compiles in this renderer take minutes when the shader changes. As built (M4), even the structure is data: the shader marches a list of generic parts, and `face.toml` says which parts exist, how they combine and how the channels move them. The CPU evaluates it every frame and writes the parts into the scene's argument buffer.
- **Accumulation must fit the existing temporal passes.** The renderer already runs MetalFX and temporal reprojection (fog, for example). The "use the hold" accumulator below has to be designed with them: either it replaces their history while the face is held, or it feeds them. It can't be an independent accumulator alongside them.
- **A cheaper first step was possible** (a face from existing primitives, without smooth-min blending). M0 decided against it, because the SDF march measured cheap.

### Techniques

One option for head motion: render the head in head space and transform each ray by the inverse head matrix, rather than moving geometry. The noise and thumbprints then stay glued to the face.

**Use the hold for quality.** The scene changes only 12 times a second, but the display runs at 60 Hz or more. Each display tick between held frames renders one more jittered sample into the accumulator: sub-pixel AA (Anti-Aliasing) and a soft-shadow light sample. A new held frame resets the accumulator. At 60 Hz that's 5 samples per held frame for free. Expose `render.samples_per_tick` for slower machines. See "Accumulation must fit the existing temporal passes" above.

**Face model** (as built in M4: parts in `assets/clayface/face.toml`; the bullets below were the starting brief)

- **Base:** cranium ellipsoid, jaw (a rounded box that rotates around a hinge point driven by `jawOpen`, `jawLeft` and `jawRight`), cheek spheres (scaled by `cheekPuff` and `mouthSmile*`), nose (a capsule plus nostril bulbs, with `noseSneer*`), brow ridge (two capsules offset by `browInnerUp`, `browDown*` and `browOuterUp*`), ears.
- **Combine** with polynomial smooth-min, `smin(a, b, k)`. `render.clay_softness` sets k (default 0.04 head units). It is the main "squished together" control.
- **Mouth inserts:** one function per keypose (`mouthRest`, `mouthO`, and so on). Each is a lips SDF (Signed Distance Field) plus a smooth-subtracted cavity, chosen by `MouthKeypose` through a switch. Small continuous offsets from the weights may push the insert slightly so it stays alive, but the shape itself always cuts hard.
- **Eyes:** separate glossy bead spheres with a painted pupil decal that rotates with `eyeLook*`. Eyelids are spherical shells clipped by a plane whose angle comes from `eyeBlink*` and `eyeSquint*`.
- **Mapping:** keep a single table, from channel to primitive parameter, with gain and offset. It lives in `face.toml` and reaches the GPU as a buffer, never as compiled constants (see "Tuning data must not be shader code"). The artist can then retune it live, without touching code paths or waiting for a shader compile.

**Surface**

- **Displacement:** low-amplitude domain-warped fBm (fractional Brownian motion) at about 0.002 head units, plus 3 to 6 sparse thumbprint patches (ridged concentric noise inside soft discs). All of it is in object space and seeded by `BoilSeed`.
- **Boil:** when `BoilSeed` changes, offset the noise domain by a small hashed vector. Never re-roll it completely, or it flickers instead of crawling.
- **March:** step scale 0.7 (displacement breaks the distance bound), 128 max steps, hit epsilon 0.0005. Compute normals with the tetrahedron technique (4 taps).

**Material and light**

- **Plasticine BRDF (Bidirectional Reflectance Distribution Function):** wrapped Lambert diffuse (wrap 0.3) plus a broad GGX specular (roughness 0.65, specular 0.25). Eyes use roughness 0.1.
- **Fake SSS (Subsurface Scattering):** sample the SDF at 3 depths along −N. Thickness gives a warm tint in thin areas: ears, nose tip, lips.
- **AO (Ambient Occlusion):** 5 taps along N. Use soft shadows with the SDF penumbra method, k = 12.
- **Lights:** a small-set rig of warm key, cool fill and rim. Multiply everything by `Exposure` for flicker.
- **Camera:** pinhole, with no depth of field. Convey the miniature scale through lighting, surface detail and a soft backdrop (a curved cyclorama) instead.
- **Post:** ACES (Academy Color Encoding System) tonemap, subtle grain re-seeded per held frame, light vignette.

**Uniforms:** as built, the face is the `ClayFace` block (4480 bytes: the world-to-head transform, bounds, a 16-colour palette, up to 40 parts and the weights) at the end of the renderer's `Scene` argument buffer, written every frame by `internal/metal/clay.go`. The renderer reads the latest `ClayFrame` once per Ebiten `Draw` call. A changed face joins the moving-blocker boxes, so shadow reuse and static-frame AA don't trust stale results.

## Milestones

Work through these in order. Each milestone ends with something runnable, and the agent shouldn't start the next one until the acceptance criteria pass.

1. **M0 — Skeleton and SDF primitive.** `clayface` opens an Ebiten window. The renderer gains an SDF hit kind, modelled on the terrain march (a box test, then a sphere trace in head space, clipped to the nearest analytic hit), and draws a placeholder of two smin-blended spheres, driven by a dummy `ClayFrame` that animates over time. Decide here whether M5 starts on the SDF face or on existing primitives (see "Fitting the SDF face into this renderer").
   - *Accept:* the dummy `ClayFrame` visibly drives the placeholder, with bounce and shadows on. The frame cost of the SDF primitive is measured separately for camera, shadow and bounce rays, and recorded in the plan.
   - *Result (2026-11-15):* the face is hit kind 3 (`msl/clay.h`), behind function constant `FEAT_CLAY`, so scenes without `[clay_face]` compile it out. `default.toml` and `outdoors.toml` render bit-identical to before. Cost on `scenes/clayface/stage.toml` at the app's 512×320, MetalFX AA, specialization off, 5 interleaved rounds of 30 frames (`gpuprof -ab-env RT_CLAY=0,1,noshadow`):

     | | face off | face on | on, casting no shadows |
     | --- | --- | --- | --- |
     | bounce on | 6.51 ms | 6.58 ms | 6.56 ms |
     | bounce off | 4.12 ms | 4.09 ms | 4.14 ms |

     All differences are inside the round-to-round noise (about ±0.15 ms), so the placeholder costs under 0.1 ms and can't be split by ray type yet. Repeat this in M5, when the face has real geometry. Decision: M5 starts on the SDF face directly, since the march costs too little to justify the primitive-based detour.
2. **M1 — Capture and record.** Camera preview (mirrored, as an `ebiten.Image`) and microphone capture on the host clock. `--record` writes `audio.wav`, `video.mov` and `meta.json`.
   - *Accept:* in a 60 s clap test, audio and video align within 1 frame (33 ms). The permission prompts appear for a bare binary.
   - *Result (2026-11-15):* passed. `internal/platform` captures 1280×720 BGRA and the default microphone on the host clock; each take is `sessions/<date>_<hhmm>_<name>/` (gitignored). `clayface capturetest` checks the prompts and devices without a window; `claytool synccheck <take>` finds the claps in `audio.wav` and writes contact sheets of the video frames around each one, which the performer judges. `clayface -record -record-video`, or R in the live view, records a take.
3. **M2 — Landmarks.** Model fetch script, CPU ROI warp, detector and face mesh with tracking-ROI reuse. The debug overlay draws the 478 points on the preview.
   - *Accept:* stable lock at 30 fps, re-acquisition under 200 ms after the face leaves and returns, and the landmark check against the Python reference passes.
   - *Result (2026-11-15):* passed; the performer confirmed the live lock. `internal/track` reproduces detection, the rotated ROI, Face Mesh V2 and the tracking ROI. (The landmark error below was measured before M3's two fixes, which brought it to 0.033 px.) The tf2onnx conversions match their TFLite originals to a relative 1e-4 or better, and `fetch_models.sh` re-checks this on every run. `claytool landmarkcheck <take>` compares against `tools/clayface/mp_reference.py` (official MediaPipe) on the first 200 frames of the M1 clap take:

     | | mean error | per-frame p95 | worst frame | faces found |
     | --- | --- | --- | --- | --- |
     | image mode (detect every frame; gates M2) | 0.52 px | 0.78 px | 0.91 px | 200/200, both |
     | video mode (tracking; for information) | 0.84 px | 1.77 px | 4.5 px | 200/200, both |

     Video mode differs more during fast motion: the two trackers carry different ROI histories, and MediaPipe filters its video-mode output. On the CPU, the mesh including the warp takes 3.6–4.9 ms per frame and the detector 1.1–1.4 ms, which runs only while searching. Re-acquisition, simulated by greying out 15 frames: the face is lost on the first grey frame and found again on the first real one, 4.4 ms after it returns. The live view draws the 478 points on the preview (P enlarges it) and shows the tracker rate and timings. The live 30 fps lock is checked by hand.
4. **M3 — Blendshapes, head pose and calibration.** 52 weights, Umeyama head pose, One Euro filtering, the `calibrate` subcommand and `tracks.bin` recording from the MediaPipe source.
   - *Accept:* the blendshape reference check passes (max difference 0.05). Head yaw and pitch read within ±3° when compared against a phone level app at ±30°.
   - *Result (2026-11-15):* the blendshape model runs on the 146-landmark subset in image pixels. The head pose uses the canonical face and Procrustes basis decoded from the task bundle (`face_geometry.json`). The calibration steps through the poses on Space presses (C in the live view, or `clayface calibrate`) saved to `~/.config/clayface/calibration.json` and into each take's `meta.json` together with the model hashes. One Euro filters run on the calibrated weights and on the head pose (quaternion). The live view drives the placeholder head with the tracked weights and head rotation, unheld until M4.

     `claytool landmarkcheck` against official MediaPipe on the first 200 frames of the clap take, image mode:

     | | result | bar |
     | --- | --- | --- |
     | landmarks, mean | 0.033 px (worst frame 0.10 px) | 1.5 px |
     | blendshapes, max abs difference | 0.008 (mouthPucker), mean 0.0003 | 0.05 |
     | blendshape model alone, on MediaPipe's landmarks | 0.00001 | |
     | head pose against MediaPipe's matrix | 0.06° mean, 0.18° max; 0.05 cm | |
     | channel names against MediaPipe's categories | all 52 match by index | |

     Two fixes got there. The reference now reads the frames as AVFoundation decodes them (`claytool frames`), because OpenCV's YUV conversion differs by a few levels. The detector's letterbox is centred at w/2, not (w−1)/2: MediaPipe keeps coordinates continuous and samples them as pixel indices. Before both fixes, landmarks were 0.52 px off and mouthPucker 0.15. Video mode differs more (0.8 px, mouthPucker up to 0.36 in fast motion) because MediaPipe One-Euro-filters its landmarks in video mode, where clayface filters weights instead; it is reported, not gated. CPU time per frame: mesh 5–10 ms, blendshapes 1.3–2.3 ms, pose 0.05–0.1 ms (the higher figures were measured with the display asleep). Still open: the ±3° yaw and pitch check against a phone level, which needs the performer.

     The headless commands moved to `cmd/claytool`, because Ebiten's package initialization needs a display: `clayface` cannot start at all while the screen sleeps.
5. **M4 — Face geometry.** (Swapped with the claymation layer on 2026-11-15, to see the tracked face animate before stylising it.) Every face part driven by the weights through the mapping table in `face.toml`, eyes and eyelids, and head motion. The mouth is driven continuously by the weights; replacement mouths are a claymation effect and come with M5. The rendering approach for each part is decided case by case (see the Renderer section). Flat shading, grey apart from what is needed to read the face (eye whites, pupils, the mouth's inside).
   - *Accept:* every channel except `_neutral` visibly moves the intended part (checked with a `--sweep` mode that animates each channel 0 → 1 in turn). Editing `face.toml` updates the running face without a shader recompile.
   - *Design:* the shader evaluates a list of generic parts (ellipsoid, round cone, rounded box, eyelid shell, eyeball), each combined by smooth union or smooth carve, with a material. Which parts exist, how they are placed and how they combine is data in `face.toml`, together with bones (head, jaw), named points (lip corners and the like) and the channel mapping. The CPU applies the mapping each frame and uploads the transformed parts, so neither sculpting nor retuning ever recompiles the shader. This goes further than "only the structure of `sdFace` is shader code" above, because a compile costs minutes. The model is `assets/clayface/face.toml` (schema `schemas/clayface-face.schema.json`), referenced from the stage's `[clay_face] face`, and clayface reloads it when the file changes. `clayface -sweep` animates each channel live; `claytool sweep <dir>` renders every channel at 1 headless, with a contact sheet and a moved-pixel count per channel.
   - *Result so far (2026-11-15):* the first face has 30 parts (cranium, mid-face, jaw, chin, muzzle, cheeks, nose, nostrils, brows, ears, carved sockets and mouth, four lip cones, teeth, four eyelid shells, two eyes) and maps all 51 channels. `claytool sweep` finds every channel moving the face; a sweep takes 9 s, with no compile. Live checks (`clayface -sweep`, and the tracked face) are the performer's. The live view mirrors the tracked face by default (`clay.Mirror`: Left and Right channels swap, yaw and roll change sign), so the head moves like the performer's mirror image; `-mirror=false` shows it as the camera sees them. `tracks.bin` always stores the unmirrored face. Cost on the stage at 512×320, interleaved in one gpuprof process, specialization off (`gpuprof -ab-env RT_CLAY=0,1,noshadow`), with the camera now framing the head:

     | | face off | face on | on, casting no shadows |
     | --- | --- | --- | --- |
     | bounce on | 6.55 ms | 12.14 ms | 9.62 ms |
     | bounce off | 4.20 ms | 7.87 ms | 6.24 ms |

     The face costs about 5.6 ms with bounce on, 2.5 ms of it in its shadow rays. That is affordable at 512×320, but it is the first place to look if the live view needs the time: shadow rays could take a coarser step or skip parts that cannot shadow (the eyes, teeth and the mouth's carve).
6. **M5 — Claymation layer.** Hold on twos, keypose snapping with hysteresis, replacement mouths (every keypose renders), quantised brows and eyes, jitter, head stepping, boil seed and flicker. `clay.bin` recording and the F1 graphs.
   - *Accept:* unit tests pass (see Testing). Reading a sentence aloud produces no keypose flicker faster than 2 held frames. Every keypose renders.
7. **M6 — Clay look.** Surface detail, boil, plasticine material and lighting, chosen from the Renderer section's suggestions. No depth of field.
   - *Accept:* side-by-side review against reference stills of real plasticine.
8. **M7 — Replay and export.** `replay <session>` re-runs `tracks.bin` through the current clay layer and renderer. `claytool export <session> out.mov` renders offline at full quality and muxes in `audio.wav`.
   - *Accept:* replay is bit-identical across two runs, and the exported .mov plays in sync in QuickTime.

**CLI summary**

```
clayface                      live view (default; needs a display)
clayface -record [-record-video] [-name take03]
clayface calibrate            live view, starting with the guided calibration
clayface capturetest          record a 3 s take without a window and report it
clayface -sweep               animate every channel in turn
clayface -dump <dir>          render the dummy animation offline to PNGs
claytool devices              list the cameras
claytool synccheck <session>  the clap test
claytool tracks  <session>    track a take's video.mov into tracks.bin
claytool dump    <session>    print tracks (later clay) as JSONL
claytool frames | landmarkcheck <session>   the MediaPipe reference check
claytool sweep <dir>          render every channel at 1 against the rest pose
claytool replay  <session>    re-render a take with current settings (M7)
claytool export  <session> out.mov [-samples 32] [-size 1920x1080] (M7)
flags (clayface): -camera <id>  -provider cpu|coreml  -fov <deg>  -mirror=false  -no-track  -no-capture  -scene <stage.toml>
```

Keys in the live view: R records, C calibrates (Space records each pose, Backspace cancels), P resizes the preview, Esc quits. The microphone is the system's default input. Go's `flag` package takes `-flag` or `--flag`.

`replay` renders into a window in the plan's sense; whether it lives in `clayface` or renders offline in `claytool` is decided in M7. `capturetest` stays in `clayface` because it shares the live capture code; it needs no window but does import Ebiten.

## Risks, performance and testing

**Latency budget**: target under 80 ms (milliseconds) from glass to glass, on Apple Silicon at the live render resolution.

| Stage | Budget |
| --- | --- |
| Camera exposure + delivery | 33 ms |
| ROI warp + face mesh + blendshapes | 8 ms |
| Head pose + filters + clay layer | 1 ms |
| Wait for next held tick (average) | 0–42 ms, by design |
| Render one sample, including the face's share of shadow and bounce rays | 12 ms measured in M4 (6.6 ms without the face), at 512×320 with bounce on |

The hold wait is part of the look, not a latency bug. If the live view feels laggy, set `clay.hold_fps` at 15 for monitoring only. Replay and export re-run the take at 12 anyway. Keep audio monitoring off, because hearing your own voice early exaggerates the lag.

**Risks**

| Risk | Mitigation |
| --- | --- |
| MediaPipe pipeline in Go takes far longer than planned, blocking everything after it | The Python reference script (Tracking, Validation) can also write `tracks.bin` from recorded webcam video using official MediaPipe, so M4 can start on real tracking data if M2–M3 slip |
| TFLite → ONNX conversion changes outputs | Reference check against official MediaPipe (Tracking section) runs in CI (Continuous Integration) on recorded frames |
| Channel order mismatch between MediaPipe, ARKit and the renderer | One channel enum with explicit names, used everywhere; `--sweep` checks each channel by name |
| SDF march multiplies across bounce, shadow and AO rays | Measure per ray type in M0; tight bounding box; use the renderer's own shadow and bounce rays before adding SDF-specific ones |
| Shader compile time makes face tuning slow | All tunable numbers in `face.toml`, passed as buffers; only the structure of `sdFace` is compiled |
| CoreML execution provider unsupported or slower for some ops | Benchmark both providers at startup in `--debug`; keep CPU as the default if CoreML loses |
| cgo, Cocoa and Ebiten main-thread rules cause crashes | `ebiten.RunGame` owns the main thread. The AVFoundation shim runs only on its own dispatch queues. Go never holds Objective-C objects except as opaque handles. |
| Keypose snapping looks robotic | Tune hysteresis and jitter in the F1 overlay; add poses rather than blending |
| SDF face looks generic | Keep all proportions and the mapping table in `face.toml`, so an artist can sculpt by numbers; consider a later "SDF baked from sculpt" path (3D (three-dimensional) texture) |
| Raymarch too slow on base M1 | Render at 0.75 scale and upscale with MetalFX; accumulation hides the rest. M4 measured +5.6 ms for the face, 2.5 ms of it shadow rays: cheaper shadow marches come first |
| A display-less run (screen asleep, CI) cannot start an Ebiten binary | Headless work lives in `cmd/claytool`, which never imports Ebiten |
| MediaPipe's Left/Right might mean the image's sides, not the performer's | `face.toml` assumes the performer's (ARKit's meaning); a wink in the live view checks it, and swapping the Left/Right map entries fixes it |

**Testing**

- **Unit (Go):** the Umeyama fit recovers a known rotation within 0.1° and a known scale within 0.1%. One Euro filter step response. Hold clock tick count over 10 s = 120 ± 1. Keypose hysteresis does not flip on an input oscillating between two poses at 15 Hz. Jitter is deterministic for the same `heldFrameIndex`. Struct layout of `ClayFrame` matches the renderer's uniform struct (generate the renderer-side definition from Go to guarantee it).
  - Built so far: `internal/track` (warp, ROI roll, anchors, box decoding, weighted NMS, Umeyama, the pose solver on a projected synthetic face, One Euro, quaternions, calibration with key presses and channel remapping, the pipeline after a loss, and a model smoke test that skips when ONNX Runtime has not been fetched); `internal/session` (WAV, tracks.bin round trip, the clap detector); `internal/clay` (frame layout, channel names, the face model on a test face made for the purpose, the sweep, `Mirror`, `HeadFromCamera`). Layout drift between Go and the shader is caught by `static_assert`s in `msl/` and a panic in `packClay`. Hold clock, hysteresis and jitter tests come with M5. Tests never assert on the authored `face.toml`.
- **Golden images:** `clayface export` of a committed 3 s test session at 8 samples, compared per pixel with a tolerance, for each renderer change. A stochastic path tracer at 8 samples only passes this if every random number derives from `heldFrameIndex`, the sample index and the pixel, so fix the seeds in export mode. Compare in linear radiance (dump linear frames, or invert the ACES tonemap and gamma), not in tonemapped PNGs (Portable Network Graphics): tonemapping compresses highlights and hides differences there.
- **Replay determinism:** two replays of the same session produce byte-identical `clay.bin`.
- **Manual review:** a fixed 30 s script (phonemes, blinks, head turns, smile/frown) recorded once and re-rendered after every look change.

## Addendum: alternatives investigated

### iPhone face tracking (Live Link Face)

**Idea:** a second tracker source next to the webcam. An iPhone with Face ID has a TrueDepth camera, and ARKit face tracking on it outputs 52 blendshape weights and a head pose. Epic's free Live Link Face app streams these over UDP. A `internal/track/livelink` source would receive the stream and write it to `tracks.bin` in the same format as the MediaPipe tracker.

**What it would have offered:**

- An early start: real tracking data from M1 on, so the claymation layer and face work (M4–M6) wouldn't have to wait for the MediaPipe pipeline (M2–M3).
- A second reference: recording one performance through both trackers at once gives a comparison for the MediaPipe pipeline, including head pose.
- A fallback if the TFLite → ONNX conversion can't be made to match MediaPipe.

**Costs:**

- It needs an iPhone with Face ID, set up on the same network, for every session that uses it.
- The UDP packet format is not officially documented and would have to be checked against a real capture.
- The phone has its own clock, so packets would be stamped with the host clock on arrival and the offset recorded in `meta.json`.
- The channel sets differ: ARKit has `tongueOut` and no `_neutral`, so it would need its own mapping onto the channel enum.
- It is one more component to build and maintain.

**Decision (2026-11-15):** not pursued. clayface uses the webcam only. If M2–M3 slip, the Python reference script can provide `tracks.bin` from recorded webcam video instead (see Risks).
