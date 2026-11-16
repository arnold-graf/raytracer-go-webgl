# Agent notes

## Scene schema

When you add or change TOML tables or fields in `internal/sceneio/toml.go` (or
other scene loaders), **always update** the matching JSON Schema in
`schemas/scene.schema.json` (and `schemas/player.schema.json` for player
config). IDE diagnostics and `schemas/cmd/validate` depend on it — if the
schema lags the parser, authors see false squiggles or miss real errors.

## Visual verification

When creating or editing scene objects (`scenes/objects/*.toml`, included props,
furniture, etc.), **always verify the result visually** with the preview command
before considering the work done.

Agents receive **text descriptions** of preview PNGs, not raw pixels. Dark or
one-sided lighting produces useless descriptions ("gray box in shadow"). Use a
**dedicated bright preview scene** — never verify facade detail in night-map
scenes like `outdoors-night-villa.toml`.

### Preview scene setup

Copy `scenes/preview/_template.toml` for new objects. The template uses
`sky = "clear"`, moderate ambient, and **key + fill lights** so both sides of
the subject read clearly.

```bash
cp scenes/preview/_template.toml scenes/preview/my-object.toml
# edit the [[include]] path, then:
go run ./cmd/preview -scene scenes/preview/my-object.toml -zoom 1.5 -w 1024 -h 640 -o tmp/my-object
```

Preview auto-centers the subject and writes twelve orbit screenshots
(`<name>-00.png` … `<name>-11.png`).

### WebGPU

The WebGPU (WGSL) renderer is due to be removed; the game renders with pure
Metal (`internal/metal/msl`), and new rendering work goes there only. Until it
is gone, `cmd/preview` and `cmd/pathtrace` still render through WebGPU, so a
preview shows the WGSL renderer's image, not the game's.

While editing WGSL, don’t use reserved words for variable or function names. reserved :
NULL, Self , abstract, active, alignas, alignof, as, asm, asm_fragment, async, attribute, auto, await, become, cast, catch, class, co_await, co_return, co_yield, coherent, column_major, common, compile, compile_fragment, concept, const_cast, consteval, constexpr, constinit, crate, debugger, decltype, delete, demote, demote_to_helper, do, dynamic_cast, enum, explicit, export, extends, extern, external, fallthrough, filter, final, finally, friend, from, fxgroup, get, goto, groupshared, highp, impl, implements, import, inline, instanceof, interface, layout, lowp, macro, macro_rules, match, mediump, meta, mod, module, move, mut, mutable, namespace, new, nil, noexcept, noinline, nointerpolation, non_coherent, noncoherent, noperspective, null, nullptr, of, operator, package, packoffset, partition, pass, patch, pixelfragment, precise, precision, premerge, priv, protected, pub, public, readonly, ref, regardless, register, reinterpret_cast, require, resource, restrict, self, set, shared, sizeof, smooth, snorm, static, static_assert, static_cast, std, subroutine, super, target, template, this, thread_local, throw, trait, try, type, typedef, typeid, typename, typeof, union, unless, unorm, unsafe, unsized, use, using, varying, virtual, volatile, wgsl, where, with, writeonly, yield

### Scratch files and scripts

Use the local tmp folder inside this repo, not a root folder like /tmp or
/private/tmp. Always put scratch files inside a folder with a date prefix, e.g.
"./tmp/2026-09-18-vpl/scratch.png", unless you want to write and re-use small
scripts, in which case you should put them directly in ./tmp. We’re using zsh,
and it doesn't word-split unquoted variables, so keep that in mind when writing
shell scripts or commands. When you produce .rgba files to check images, also
produce a .png for me to view. There’s a rgba2png program in
cmd/rgba2png/main.go.

### Tests

Tests should never assert on properties of authored art (especially tomls). If
models are needed in a test, they should be created specifically for the
purpose. Tests should not fail because authored art changes.

### Performance Measurements

The machine’s performance can vary based on thermals. Always do interleaved
tests when comparing performance for a GPU code change. Make sure to run renders
in the app’s resolution when it makes sense (currently 512x320).

**Never recompile on a benchmark.** Every new shader library (any edit under
`internal/metal/msl`, or a constant changed for a reference build) costs a cold
pipeline compile of ~2.5 min in the first process that uses it, and every
gpuprof process pays the warm-up again. A benchmark or quality comparison is
therefore one gpuprof process per library, never one process per variant, view
or sample:

- Put variants behind a runtime env switch and use `gpuprof -ab-env NAME=v1,v2`.
- Put several camera poses in the same process with
  `-ab-views "name:x,y,z,yaw,pitch;..."`.
- Write frames for pixel/quality diffs with `-ab-dump DIR`. It writes
  `<view>-<value>.rgba` per variant and `<view>-aaoff.rgba`.
- Build a reference that needs a compile-time constant (e.g. `AA_TAPS = 31`)
  once, as its own binary, and render all its views in one process.

**Every single run reports its progress.** Each process, view and A/B block
prints a timestamped line when it starts and when it finishes, including the
cold-compile wait ("starting, cold compile expected"). When filtering gpuprof
output, use `grep --line-buffered` and `sed -l`; otherwise the pipe buffers
everything until exit and a working run looks hung. To stop a batch, kill the
driving shell loop as well as gpuprof; killing only gpuprof lets the loop start
the next run.

### Long-running commands

Any command that takes more than about a minute (A/B timing sweeps, benchmark
scripts, reference renders) must let us judge progress and validity early,
not only at the end:

- Print each result as soon as it lands (one line per run or round, flushed),
  never only a summary at the end. Run it in the background and tee to a log
  under the dated tmp folder, so it can be read while it runs.
- Make the first round a sanity check: confirm the first numbers parse, aren't
  empty or zero, and are in a plausible range before waiting for the rest.
  Abort early when a variant fails, a value is missing, or the numbers are
  obviously invalid (e.g. a flag that silently didn't apply).
- Say up front roughly how long the whole run will take, and how many rounds
  there are.

### Recommended commands

```bash
# Full orbit (12 angles) — best default
go run ./cmd/preview -scene scenes/preview/my-object.toml -zoom 1.5 -w 1024 -h 640 -o tmp/obj

# Named facade views (always pair -view with -views 1)
go run ./cmd/preview -scene scenes/preview/my-object.toml -view front -zoom 1.8 -w 1024 -h 640 -views 1 -o tmp/obj-front
go run ./cmd/preview -scene scenes/preview/my-object.toml -view side  -zoom 1.6 -w 1024 -h 640 -views 1 -o tmp/obj-side
go run ./cmd/preview -scene scenes/preview/my-object.toml -view low   -zoom 1.4 -w 1024 -h 640 -views 1 -o tmp/obj-low
```

`-view` accepts `front|back|left|right|side|top|low`. `-zoom` > 1 moves the
camera closer. `-elev` sets orbit ring elevation in degrees (default 25).
`-w 1024 -h 640` gives enough resolution for detail to survive image
description. Prefer auto-orbit over manual `-cam` unless you know the
coordinates.

Do not rely on geometry math or unit tests alone for object authoring — run
preview and inspect the renders (especially front, side, and top views).

## NPCs

NPC animation is clips (Quaternius CC0 GLB) on a Jolt skeleton, simulated as
a ragdoll with motors; see `docs/npc-animation.md`. When editing a rig YAML:

- Choose joint limits from `go run ./cmd/rig-inspect <rig>`, never by eye;
  limits narrower than a clip's range make the motors fight them.
- Verify visually with physics on:
  `go run ./cmd/preview -scene scenes/preview/humanoid.toml -cam 0.2,1.2,2.6 -pitch -0.12 -views 1 -w 1024 -h 640 -npc-physics -o tmp/<dated>/npc`.
- Tests use `internal/character/chartest` (a synthetic biped), never
  `data/rigs/*.yaml` or the GLB.
- After changing `third_party/jolt-go/jolt/wrapper/*`, rebuild with
  `third_party/jolt-go/scripts/build-wrapper-darwin.sh`.

## Clayface

`cmd/clayface` (live face capture driving the SDF head) is an Ebiten app and
needs a display even for `-dump` and `capturetest`. Headless work on recorded
takes goes in `cmd/claytool`. The plan and its milestone status are in
`plans/clayface-and-capture.md`. When the `[clay_face]` table or the face
model format changes, update `schemas/scene.schema.json` and
`schemas/clayface-face.schema.json`.

## When Terminal Tool Calls fail

When using the terminal tool in zed.dev, ALWAYS include the cd parameter with the working directory, on every call, even for commands that don't depend on directory.
