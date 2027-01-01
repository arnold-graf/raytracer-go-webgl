# The lifecycle of an NPC

**Audience:** engineers and designers who want to know how a character in
this engine is animated and simulated, step by step. No animation or physics
background is assumed; terms are defined where they first appear. The last
section maps each stage to the code.

**Scope:** the system as of 2026-10-16: humanoid NPCs that patrol or walk to
a goal, animated from authored clips and simulated as ragdolls in the game's
Jolt physics world. Parts of the planned system that do not exist yet are
marked in place:

> **[Not built]** Description of the planned feature and where it fits.

Everything unmarked is implemented. [The planned system](#the-planned-system)
lists the unbuilt parts together.

---

## Overview

An NPC is updated once per game tick (60 Hz, wall-clock time). Three
subsystems contribute:

- **Navigation** produces a heading and a speed.
- **Animation** turns heading and speed into a target pose: a position and
  orientation for each of the character's 16 joints.
- **Physics** simulates the character as 16 rigid bodies joined by
  constraints. Motors at the joints pull the bodies toward the target pose.
  Contacts with the world, the player and props push them away from it.

The rendered character is the physics result, not the target pose.

```mermaid
flowchart LR
    A[Navigator<br/>heading, speed] --> B[Driver<br/>position, phase]
    B --> C[Sample + blend<br/>two clips]
    C --> D[Target pose<br/>16 joints]
    D --> E[Pelvis: kinematic move<br/>joints: motor targets]
    E --> F[Jolt step]
    F --> G[Body transforms<br/>→ primitives]
```

## 1. Load time: skeleton and clips

**Source data.** The clips come from the Quaternius Universal Animation
Library, Standard tier (CC0), stored as one glTF binary,
`assets/anim/ual/UAL1_Standard.glb`. glTF stores a skeleton as a tree of
nodes, each with a local translation, rotation (quaternion) and scale
relative to its parent. A clip is a set of keyframe tracks, each driving one
property of one node. This file has a 65-bone skeleton and 43 clips. All of
its tracks are float keyframes with linear interpolation, at 30 keys per
second.

**Joint selection.** The rig file `data/rigs/humanoid.yaml` lists 16 joints,
each mapped to a source bone:

| Joint | Source bone | Parent |
|---|---|---|
| pelvis | `pelvis` | — (root) |
| spine | `spine_01` | pelvis |
| chest | `spine_03` | spine |
| head | `Head` | chest |
| upperarm_l/r | `upperarm_l/r` | chest |
| lowerarm_l/r | `lowerarm_l/r` | upperarm |
| hand_l/r | `hand_l/r` | lowerarm |
| thigh_l/r | `thigh_l/r` | pelvis |
| calf_l/r | `calf_l/r` | thigh |
| foot_l/r | `foot_l/r` | calf |

Unmapped bones (`spine_02`, `neck_01`, the clavicles, the fingers, the toe
`ball` bones) are dropped, and their motion is folded into the next mapped
joint below them.

**Collapse and resample.** For each clip the rig uses, the importer evaluates
the full source hierarchy at `t = k / 30 s` for `k = 0 … ⌈duration · 30⌉`.
At each time:

1. Every source node's local transform is the interpolation of its tracks:
   lerp for translation and scale, slerp for rotation. Nodes a clip doesn't
   animate keep their rest pose.
2. Model-space poses are composed from the root down:
   `M(node) = M(parent) · L(node)`. Scale is applied to child translations
   and dropped from rotations; the rig's scales are all 1.
3. The result is turned 180° about Y (`F`): glTF characters face +Z, the
   engine's face −Z.
4. For each joint `j` with parent joint `p`, the local pose is
   `local(j) = (F·M(p))⁻¹ · (F·M(j))`, and the root's local pose is
   `F·M(pelvis)`.

Because each local pose is computed from the two model-space poses, it
absorbs whatever the dropped bones between them did. Every mapped joint
therefore keeps its exact model-space position and rotation. The tracks are
loaded into a `JPH::SkeletalAnimation` per clip, on a `JPH::Skeleton` built
from the 16 joints.

**Reference pose.** Frame 0 of `A_TPose`, in model space, is the reference
pose. The ragdoll is built in it, and joint limits are measured from it.
The importer also derives two quantities per joint from it:

- **Bone axis:** the unit direction to the first child joint, in the joint's
  own frame. Leaf joints use local +Y, the source rig's bone convention.
- **Length:** the distance to the first child joint. Leaf joints take it from
  the YAML `length`.

**Caching.** Imported rigs are cached per process, keyed by path. A rig is
re-imported when the YAML's modification time changes.

## 2. Navigation

A scene places an NPC with `[[npc]]`: a rig, a spawn position, a speed, and
either a closed `patrol` of waypoints or a single `goal`.

**Path planning.** When the navigator has no path to the current waypoint,
it plans one, at most every 0.35 s:

- **Grid.** It builds a grid over the bounding box of start and target, plus
  a 2 m margin. Cells are 0.4 m, coarsened if the grid would exceed 128 cells.
- **Walkable cells.** For each cell centre it probes the static scene (NPC
  bodies excluded) for the ground height. A cell is walkable if a capsule of
  the rig's navigation height and radius fits there.
- **Search.** A\* runs over 8-connected cells. Straight steps cost 1 and
  diagonal steps √2, with a Euclidean heuristic. A step is allowed only if
  the height difference is at most `max_step_up` (0.5 m) up or 2 m down.
- **Simplification.** Collinear cells are dropped from the path.

Patrol legs are cached by waypoint index pair, so repeated legs cost nothing.

**Asynchronous planning.** Planning runs in a goroutine; the NPC keeps
steering straight at its waypoint until the path arrives. When it does, the
path is trimmed against the NPC's *current* position. The trim drops points
behind it relative to the target direction, and the first point if it is
within 0.35 m.

**Steering**, each tick:

- **Heading.** `desired = atan2(−dx, −dz)` toward the current path point.
  Heading 0 faces −Z. The heading turns toward `desired` at up to 120°/s.
- **Advancing.** A path point counts as reached within 0.35 m.
- **Arrival.** A waypoint counts as reached within the arrival radius:
  `max(target_radius, 0.65 · clearance_radius)`, raised to `0.3 · speed`
  for speeds above 1 m/s. The default target radius is 0.75 m. A waypoint passed while still within
  2.5 × the radius also counts.
- **Slowing.** Within 3 × the arrival radius of a waypoint, speed scales by
  `distance / (3 · radius)`, clamped to at least 0.35.

**Separation between NPCs.**

- **Pair distance.** The target distance for two NPCs is the sum of their
  clearance radii plus 0.25 m.
- **Steering.** Within 2.2 × that distance, each NPC's heading is blended up
  to 65% toward the direction away from its neighbours.
- **Slowing.** Within 1.15 × that distance, speed drops in proportion to the
  remaining gap, to no less than 25%.
- **Overlap.** NPCs still overlapping after the tick are pushed apart, each by
  half the overlap, in three relaxation passes.

## 3. The driver: travel and clip selection

`character.Driver` holds the NPC's ground position `p`, heading `h` and speed
`v`. Each tick (`dt = 1/60 s`):

**Travel.** `p += forward(h) · v · dt`, with `forward(h) = (−sin h, 0, −cos h)`.

**Ground following.** The ground height `g` under `p` is a downward probe of
the static scene. The root eases toward it:
`p.y += (g − p.y) · min(1, 12 · dt)`, a time constant of about 80 ms.

**Gait selection.** The rig lists gaits as clips with the speed each was
recorded at, sorted by speed:

| Gait | Clip | Recorded speed `vᵢ` | Duration `Tᵢ` | Stride `vᵢ·Tᵢ` |
|---|---|---|---|---|
| 0 | `Idle_Loop` | 0 | 2.50 s | — |
| 1 | `Walk_Loop` | 0.975 m/s | 1.33 s | 1.30 m |
| 2 | `Jog_Fwd_Loop` | 5.36 m/s | 0.93 s | 5.00 m |
| 3 | `Sprint_Loop` | 8.25 m/s | 0.67 s | 5.50 m |

The recorded speeds were measured from the pack's root-motion file
(`UAL1_Standard_RM.glb`) as loop distance divided by duration. The clips we
use are the in-place versions, where the pelvis has no net travel. For speed
`v`, the driver finds the gaits `a` and `b` with `vₐ ≤ v ≤ v_b` and the
weight `w = (v − vₐ)/(v_b − vₐ)`. Above the fastest gait, it plays that gait
alone.

**Phase.** All moving gaits share one normalized phase `φ ∈ [0, 1)`. Clip `i`
is sampled at `φ · Tᵢ`, so blended walk and jog are always at the same point
of the stride. The phase advances by distance travelled over stride length:

```
stride = lerp(stride_a, stride_b, w)    (stride_b alone when a is idle)
φ = (φ + dt · v / stride) mod 1
```

At any speed the clip therefore covers exactly the ground the root covers.
This is what keeps a planted foot stationary in world space. If the playback
rate were fixed, a planted foot would slide (**foot skating**). The idle clip
runs on its own clock, `t = time mod T₀`.

**Blending.** Both clips are sampled through `SkeletalAnimation::Sample`
into two `JPH::SkeletonPose`s and read back. Each joint's local pose is
blended with `w`: lerp for translation, slerp for rotation.

> **[Not built] Turn, start and stop clips.** Turning reuses the current gait
> while the root rotates, and starting or stopping is the idle/walk blend.
> The pack's paid tier has turn-in-place, start and stop clips; they would
> need an extra blend dimension (turn rate) or one-shot transitions (see
> the action layer below).

## 4. The target pose

The blended local poses form the target. World poses are composed from the
root:

```
root     = Pose(position = (p.x, p.y, p.z), rotation = yaw(h))
W(pelvis) = root · local(pelvis)
W(j)      = W(parent(j)) · local(j)
```

`local(pelvis)` is in model space: it carries the hip height (about 0.9 m)
and the clip's pelvis sway and bob.

For the ragdoll, the same data is loaded into a `JPH::SkeletonPose`. The root
joint holds the full world pose `W(pelvis)` with a zero root offset, so
Jolt's joint matrices are world matrices. The other joints hold their local
rotations, which become the motor targets.

> **[Not built] Foot IK.** The clips assume flat ground at `p.y`. On stairs
> and slopes the target should be corrected between blending and the
> motors. For each foot: raycast down to find the surface under it, move the
> foot target onto it, and solve the hip–knee–ankle chain analytically for
> the new knee angle (**two-bone IK**). Then lower the pelvis if the lower
> foot can't otherwise be reached. Today the only correction is physical: the
> floor collider pushes a foot that sinks into it, and the knee does not
> adjust.

## 5. The ragdoll

`RagdollSettings` are built once per rig, in the reference pose, and shared
by every NPC using that rig.

**Bodies.** There is one rigid body per joint, and its frame is the joint
frame; this is the `JPH::Ragdoll` convention, so joint matrices and body
transforms are interchangeable. Colliders are the joint's shapes, defined in
that frame:

| Shape kind | Collider | Placement |
|---|---|---|
| limb | capsule, radius `r`, total length `L` (cylinder part `L − 2r`) | centred on the bone, along the bone axis |
| box | box | axis-aligned with the model axes of the reference pose |
| sphere | sphere | offset given in the rig |

The colliders are wrapped in a `RotatedTranslatedShape` (one shape) or a
`StaticCompoundShape` (several). The pelvis is kinematic and the other 15
bodies are dynamic. Every body has friction 0.8, linear damping 0.05 and
angular damping 0.6.

**Masses.** The rig specifies masses (pelvis 10 kg, chest 12, thigh 8, …,
70 kg in total). `RagdollSettings::Stabilize` then redistributes them. It
walks the tree from the pelvis and clamps each child's mass to between 0.8
and 1.2 times its parent's, rescales so the total is unchanged, and raises
each parent's inertia to at least the sum of its children's. This is
standard practice to keep the constraint solver stable; large mass ratios
across a joint make it jitter or explode.

The simulated masses are therefore much flatter than the rig's:

| Joint | Rig | Simulated |
|---|---|---|
| pelvis | 10 kg | 6.2 kg |
| chest | 12 kg | 6.0 kg |
| thigh | 8 kg | 5.0 kg |
| calf | 4 kg | 4.0 kg |
| hand | 0.5 kg | 3.1 kg |

**Constraints.** Each non-root joint has a `SwingTwistConstraint` to its
parent, in world space at the reference pose, anchored at the joint
position. Its axes:

- **Twist axis:** `t = R_ref · bone_axis`, the bone direction.
- **Bend axis:** `b`, the rig's `bend_axis` (model space) with its component
  along `t` removed, then normalized.
- **Plane axis:** `b × t`. Jolt's normal axis is `t × plane`, which equals
  `b`, so the "plane half-cone" limits rotation about `b`.

The swing type is pyramid: two independent swing angles. The rig's limits map
as follows:

| Rig field | Jolt setting |
|---|---|
| `bend: [min, max]` | plane half-cone `(max − min)/2` |
| `side: s` | normal half-cone `s` |
| `twist: [min, max]` | twist min / max |

Jolt's swing limits are symmetric about the configuration where the parent's
and child's constraint axes coincide. To get an asymmetric bend range,
the parent's twist and plane axes are pre-rotated about `b` by the range's
centre, `(min + max)/2`. A knee with `bend: [-150, 8]` thus has its zero
at −71° and a half-cone of 79°.

The limits contain the range each joint reaches in the gait clips, with a
margin. `cmd/rig-inspect` measures that range by decomposing the joint's
rotation relative to the reference into swing and twist.

**Collision filtering.** `DisableParentChildCollisions` gives every body a
`GroupFilterTable` entry and disables collision for:

- each parent–child pair;
- any other pair less than 2 cm apart in the reference pose, such as thigh
  against thigh or upper arm against chest.

Each NPC instance gets a unique collision group ID. Bodies of different NPCs,
and everything else in the world, still collide with it.

**Instantiation.** When the NPC manager attaches to a physics world, each
NPC's ragdoll is created, teleported to the NPC's current target pose
(`Ragdoll::SetPose`), and added to the world.

## 6. Driving the ragdoll

Each tick, after the target pose is computed:

**Pelvis.** `BodyInterface::MoveKinematic` sets the pelvis body's linear and
angular velocity so that it reaches `W(pelvis)` at the end of the next step.
Kinematic bodies are not affected by forces, so contacts cannot displace the
pelvis. Navigation remains authoritative over where the NPC is.

**Joints.** `Ragdoll::DriveToPoseUsingMotors` switches every constraint's
swing and twist motors to position mode. It sets each motor's target to the
joint's local rotation (`SetTargetOrientationBS`). Jolt implements a position
motor as an implicit spring–damper on the constraint's angular error, solved
together with the contacts and limits. It is configured with:

- **Frequency `f` (Hz):** the spring's natural frequency.
- **Damping ratio `ζ`:** 1 is critical damping.
- **Torque limit** (optional): caps the motor torque in N·m. The rig sets
  400 N·m.

Because the spring is solved implicitly, it stays stable at any frequency
below roughly half the step rate (30 Hz at 60 Hz).

**Choosing the frequency.** A position motor has no velocity feed-forward:
its damping term opposes the limb's velocity even when the clip wants that
velocity. Tracking a moving target therefore always lags. For a sinusoid of
angular frequency `ω`, the lag is roughly `2ζω / (2πf)` radians of phase. On
the test rig (thighs swinging ±25° at 1 Hz) the measured errors were:

| `f` | worst joint error | mean joint error |
|---|---|---|
| 12 Hz | 17° | 4.5° |
| 20 Hz | 6° | 1.7° |
| 30 Hz | 6° | 1.5° |

`ζ` between 0.3 and 1 changed little. The rig uses `f = 25 Hz`, `ζ = 1`.

**Order within a tick.** The app steps Jolt inside the player update, which
runs before the NPC update. So the NPC update for tick `n`:

1. reads the body transforms produced by step `n` and writes them to the
   primitives;
2. computes target `n + 1`;
3. issues the kinematic move and motor targets for step `n + 1`.

The displayed body is one step (16.7 ms) behind the target it was driven
toward.

**Tracking accuracy.** On the test rig walking on a floor, joint positions
stay within 2 cm of the target on average. The worst case is about 15 cm, a
brief foot overshoot where the test clip reverses its swing direction
abruptly.

> **[Not built] Knockdown.** Detect a hit that the motors should not
> absorb, using either:
> - contact impulses above a threshold, from a Jolt contact listener; or
> - the tracking error, `max over joints of |body − target|`, exceeding a
>   threshold for more than a few steps.
>
> On knockdown, turn the motors off (`SetMotorsOff`; the binding exists),
> switch the pelvis to dynamic (`SetMotionType`), and suspend navigation.
> The ragdoll falls under gravity, held only by joint limits and friction.
>
> **[Not built] Recovery.** After the body comes to rest (bodies asleep or
> velocities below a threshold), do the following:
> - Make the pelvis kinematic again at its current transform.
> - Re-enable the motors with frequency ramped from near 0 back to 25 Hz.
> - Blend the target pose from the current body pose to a standing idle over
>   about 1 s. A get-up clip would be better; the free tier has none.
> - Set the driver's ground position to the pelvis's ground projection and
>   replan from there.
>
> **[Not built] Flinch.** For hits below the knockdown threshold, temporarily
> scale the motor frequency down (e.g. to 30% for 0.3 s) so the impact is
> visible. Optionally layer `Hit_Chest` / `Hit_Head` on the upper body (see
> the action layer).

## 7. Rendering

The renderer has no skinned meshes. Each joint's shapes are spawned as scene
primitives (box, cylinder, sphere) with local geometry centred on the shape
frame. Every tick, each primitive's transform is set to
`body transform · shape-local transform`.

An NPC with a `look` draws that instead: a person modelled in the rig's
reference pose, each part naming the joint it moves with
(`internal/character/look.go`). A part's transform is
`joint · reference joint⁻¹ · its place in the file`. The rig's shapes are then
colliders only. Eyes and lids are four more joints hanging on the head.
`internal/npc/gaze.go` decides what an NPC looks at (the player when near, in
view and not behind a wall; else here and there) and turns the head through
the driver, so the ragdoll's motors carry it. The eyes aim afterwards, from
where the simulated head really is.

Only transforms change, so the scene is marked with `TouchTransforms` rather
than `Touch`. The GPU backends then repack only the dynamic primitive ranges,
and refit the bounding volume hierarchy in place instead of rebuilding it
(see [lifecycle-of-a-ray.md](lifecycle-of-a-ray.md), section 2).

**Without a physics world** (offline tools, tests, or `jolt_physics = false`),
sections 5 and 6 are skipped and the primitives follow the target pose `W`
directly.

## 8. Scene reload

A reload rebuilds the Jolt world from the new scene. Ragdolls reference
bodies in that world, so teardown is ordered:

1. `setScene` destroys the old NPC manager, which removes its ragdolls from
   the old world while that world still exists.
2. The new NPCs are spawned, without ragdolls.
3. `bindPhysicsWorld` destroys the old world, builds the new one, and
   attaches a ragdoll to each NPC, posed at its current target.

## Numbers

Apple M-series, normal power mode, 2026-10-16, measured with
`go run ./cmd/npc-bench`:

| | |
|---|---|
| Source skeleton / ragdoll joints | 65 bones / 16 bodies |
| Clips in file / used | 43 / 5 (4 gaits + reference pose) |
| Clip samples per NPC per tick | 1 (one gait) or 2 (blending) |
| Motor frequency, damping | 25 Hz, ζ = 1 |
| NPC update, 10 NPCs | 0.13 ms per tick |
| Jolt step with 10 ragdolls (160 bodies) | 0.16 ms per tick |

Per NPC this is about 0.03 ms of CPU time per tick. The GPU cost of an NPC is
that of its 16 primitives.

Guards with a look (124 primitives each) strolling on Karlsplatz, 512x320 with
MetalFX AA and overlapped frames, 2027-01-01:

| people | frame | NPC update | Jolt |
|---|---|---|---|
| 0 | 12.1 ms | | 0.1 ms |
| 10 | 15.3 ms | 0.3 ms | 0.4 ms |
| 25 | 16.0 ms | 0.7 ms | 0.5 ms |
| 50 | 16.2 ms | 1.2 ms | 0.7 ms |

The first run took 200 ms with ten. What it took:

- Ground, wall and sight queries scanned the whole level. They go through a
  grid now (`internal/scene/static_index.go`).
- Shadow reuse merged the boxes the crowd swept in quadratic time (`svMerge`).
- Every moved box was a GPU copy of its own; neighbours are joined (`put` in
  `metal.m`).
- The bounce replay (`fxq_pairs`) runs only when something large moved, and the
  moving bodies' denoiser only while one of them is in view (`dynfade.go`).
- `thin_find` leaves moving bodies alone.

## The planned system

| Feature | Status | Description |
|---|---|---|
| Knockdown | next phase | Hit detection, motors off, dynamic pelvis (section 6). |
| Recovery | next phase | Motor ramp, pose blend to idle, replanning from the landing position (section 6). |
| Flinch | next phase | Temporary motor weakening, optional hit clip (section 6). |
| Foot IK | next phase | Ground raycasts, two-bone leg IK, pelvis lowering (section 4). |
| Action layer | proposed | A per-NPC clip stack above the gait blend. One-shot clips (`Interact`, `PickUp_Table`, `Punch_*`, `Hit_*`) blend in and out over a fixed time. State clips (`Sitting_*`, `Idle_Talking_Loop`) hold until released. Navigation pauses while an action owns the legs. |
| Upper-body masking | proposed | Per-joint blend weights, so an action can drive spine, chest, head and arms while the gait drives pelvis and legs. |
| Root-motion clips | proposed | For clips that travel (`Roll`, `Jump_*`), read the root track from `UAL1_Standard_RM.glb` and apply its per-tick delta to the driver position instead of navigation speed. |
| Turn / start / stop clips | proposed | Needs the paid tier; a turn-rate blend dimension or transition clips (section 3). |
| Look-at | done | Head and eyes (section 7); the chest does not turn along yet. |
| Distance LOD | proposed | Detach ragdolls of NPCs beyond some distance from the player and draw the target pose; reattach (`SetPose` + `ResetWarmStart`) when they come near. |
| Linux wrapper libraries | proposed | Rebuild `libjolt_wrapper.a` for Linux with the Docker build; only darwin/arm64 has the ragdoll functions today. |

Order: knockdown, recovery and flinch first, since they use only what the
ragdoll already supports. The action layer next, since hit clips need it.
Then foot IK.

## Where each stage lives

| Stage | Code |
|---|---|
| Clip file and license | `assets/anim/ual/` |
| Rig definition | `data/rigs/humanoid.yaml`; loader `internal/character/rig.go` |
| glTF parsing and node sampling | `internal/gltf` |
| Collapse, resample, reference pose | `internal/character/import.go`: `importClips` |
| Travel, phase, blending, target pose | `internal/character/driver.go`: `Update`, `blend`, `samplePose`, `targetPose` |
| Ragdoll settings, constraints, driving | `internal/character/ragdoll.go`: `ragdollSettings`, `swingTwist`, `NewRagdoll`, `Drive` |
| Primitives per joint | `internal/character/attach.go`: `SpawnAttachments`, `ApplyPose` |
| Per-tick order, attach/detach | `internal/npc/manager.go`: `Update`, `AttachPhysics`, `DetachPhysics` |
| Path planning and steering | `internal/npc/nav.go`: `Tick`, `FindPath`, `astar`, `steerToward` |
| Separation | `internal/npc/separation.go` |
| Reload order | `internal/app/app.go`: `setScene`, `bindPhysicsWorld` |
| Jolt bindings | `third_party/jolt-go/jolt/ragdoll.go`, `jolt/wrapper/ragdoll.cpp` |
| Joint range measurement | `cmd/rig-inspect` |
| Timing | `cmd/npc-bench` |

Related: [npc-animation.md](npc-animation.md) (rig authoring and tools),
[SCENES.README.md](../SCENES.README.md) (`[[npc]]` fields),
[lifecycle-of-a-ray.md](lifecycle-of-a-ray.md).
