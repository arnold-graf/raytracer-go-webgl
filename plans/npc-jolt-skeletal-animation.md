# NPC animation on Jolt skeletons, clips and motorised ragdolls

Status: phases 1–4 done (branch `npc-jolt-ragdoll`); reactions and foot IK next. Supersedes the procedural
gait of `npc_system_phase_1.md` and the Go-native physics of
`npc-active-ragdoll.md`. The spider rig and its procedural locomotor are
being removed.

## Decisions

| Question | Choice |
| --- | --- |
| Animation source | Quaternius Universal Animation Library, Standard (free, CC0, GLB). Mixamo is out: it needs an Adobe login and its license forbids redistributing the raw files. |
| Animation runtime | `JPH::Skeleton` + `JPH::SkeletalAnimation` + `JPH::SkeletonPose`. |
| Physics | One `JPH::Ragdoll` per NPC in the game's Jolt world. Pelvis kinematic (moved by navigation), all other joints dynamic, held to the clip pose by SwingTwist position motors (`DriveToPoseUsingMotors`). |
| Spider | Removed. |
| Foot IK | Not in v1. Clips play in place, with playback rate matched to travel speed. Feet may float or clip on stairs until a later IK pass. |
| Rendering | Unchanged: chunky analytic primitives per ragdoll joint. They follow the ragdoll bodies, or the sampled pose when there is no Jolt world (preview, gpuprof, tests, `-dump`). |

## Pipeline

```
GLB (UAL) ──import──▶ ragdoll-skeleton clips (collapsed, resampled, in place)
                                │
Navigator ─▶ speed, heading     ▼
     │            clip mixer: idle / walk / run, phase-synced, rate = speed / clip speed
     │                          │  SkeletalAnimation::Sample ×2, blend in Go
     ▼                          ▼
 nav root ──▶ SkeletonPose (root offset = nav position, root rotation = heading × clip pelvis)
                                │
            ┌───────────────────┴───────────────────┐
     Jolt world present                       no Jolt world
 MoveKinematic(pelvis) + DriveToPoseUsingMotors    joint matrices
 world.Step  ─▶ body transforms                     │
            └───────────────────┬───────────────────┘
                                ▼
               primitive Xforms ─▶ scene.TouchTransforms
```

### Import (Go, at rig load)

1. Parse GLB: nodes, skin, animations (LINEAR/STEP; float or normalized rotations).
2. The rig YAML lists ragdoll joints, each mapped to a source bone. Bones in
   between (e.g. `spine_02`) collapse into the chain. For each clip, resample at
   30 Hz: evaluate the full source hierarchy, take the model-space transform of
   each mapped bone (scale stripped), then
   `local = inverse(parent ragdoll joint world) × joint world`.
3. Root motion: measure horizontal pelvis travel per loop (gives the clip's
   natural speed), then strip it so clips play in place. Vertical bob stays.
4. Feed each joint's track to a `JPH::SkeletalAnimation`.

### Ragdoll build (once per rig type)

- Reference pose is the first frame of `A_TPose`. The idle clip's first
  frame was tried first: it is a relaxed, staggered stance (one foot 27 cm
  behind and turned out), which made every limit lopsided.
- Limits are authored per joint as `bend` (asymmetric, about a model-space
  `bend_axis`), `side` and `twist`. Asymmetric bend ranges come from rotating
  the parent side of the SwingTwist frame by the range centre. Ranges cover
  the gait clips with margin; `go run ./cmd/rig-inspect` prints what each
  clip reaches per joint.
- Body frame = joint frame (Jolt's convention). Shapes are capsules, boxes or
  spheres from the YAML, offset along the bone with a rotated-translated shape.
- Constraints: SwingTwist (pyramid) at each joint. The twist axis follows the
  bone and the limits come from the YAML. Motor frequency, damping and torque
  cap are per joint.
- `DisableParentChildCollisions` with the reference pose, so overlapping
  neighbours (thigh/thigh, upper arm/torso) don't fight.

### Runtime

- Order per tick: read the bodies from the previous Jolt step and write them to
  the primitives, then sample the next pose, then `MoveKinematic` the pelvis
  and `DriveToPoseUsingMotors`.
- Jolt runs on wall-clock time (`physicsTick`). The NPC update already uses a
  wall-clock `dt`.
- Scene reload rebuilds the Jolt world, so the NPC manager re-attaches its
  ragdolls whenever the world changes.

## Tuning results

- Motors at 12 Hz lag a 1 Hz leg swing by up to 17° (position motors have no
  velocity feed-forward, so damping holds a moving limb back). At 25–30 Hz,
  damping 1, the mean joint error is about 0.5–1.5°. Default is 25 Hz, kept
  below half the 60 Hz step rate.
- Cost (M-series, normal power): 10 humanoids walking, 16 bodies each, take
  0.13 ms of NPC update plus 0.16 ms of Jolt step per tick
  (`go run ./cmd/npc-bench`).

## Tools

- `go run ./cmd/preview -scene scenes/preview/humanoid.toml -cam 0.2,1.2,2.6 -pitch -0.12 -views 1 -npc-physics -npc-frames 200 -o tmp/x`
  renders the simulated ragdolls (omit `-npc-physics` for the clip pose).
- `go run . -scene … -dump-npc-poses out.jsonl` writes the joint positions per
  frame. In the app, N toggles the skeleton overlay and P dumps the current
  poses.

## Phases

1. **Bindings** (done): skeleton, animation, pose, ragdoll settings and
   instance, motors, kinematic root, impulses, rotated-translated shape.
   darwin `libjolt_wrapper.a` rebuilt with `third_party/jolt-go/scripts/build-wrapper-darwin.sh`. The
   linux libs need the docker build before they include the new functions.
2. **Import + clips** (done): `internal/gltf`, collapse and resample in
   `internal/character/import.go`, new `data/rigs/humanoid.yaml`.
3. **Driver** (done): speed blend space (idle, walk, jog, sprint) with a
   shared phase and playback rate matched to stride. The procedural gait, the
   spider, `cmd/npc-pose-report` and the gait report are gone; the `pose`
   field of `[[npc]]` was removed (clips replace named poses).
4. **Ragdoll in the world** (done): `character.Ragdoll`; `npc.Manager`
   attaches in `bindPhysicsWorld` and frees ragdolls before a world or scene
   is replaced. Without a Jolt world the clip pose is drawn directly.
5. **Reactions** (next pass): knockout when the tracking error spikes (motors
   off, root dynamic), timed recovery blending back to idle, impulses from
   thrown props.
6. **Foot IK** (next pass): ground-height correction on top of the clips.

## Asset

`assets/anim/ual/` holds the UAL Standard GLB and its CC0 license text.
Download it from https://quaternius.itch.io/universal-animation-library
(choose "No thanks, just take me to the downloads"; `Universal Animation
Library[Standard].zip`).
