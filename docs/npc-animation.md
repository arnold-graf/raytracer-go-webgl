# NPC animation: clips, skeletons and ragdolls

NPCs are animated with authored clips and simulated as motorised ragdolls in
the game's Jolt world. A navigator decides where an NPC goes and how fast.
Clips decide what its body does on the way. Jolt turns that pose into rigid
bodies that collide with the world, the player and thrown props.

The renderer has no skinned meshes, so an NPC is drawn as chunky analytic
primitives (boxes, cylinders, spheres), one or more per ragdoll joint.

## Pipeline

```
assets/anim/ual/UAL1_Standard.glb ──LoadRig──▶ rig: 16-joint skeleton + clips (Jolt SkeletalAnimation)
                                                          │
Navigator ──heading, speed──▶ Driver ── speed blend (idle / walk / jog / sprint),
                                         shared phase, playback rate = speed / stride
                                                          │
                                       target pose per joint (local + world)
                                ┌─────────────────────────┴─────────────────────────┐
                        Jolt world present                                     no Jolt world
           pelvis: MoveKinematic to the target                          primitives follow the
           other joints: DriveToPoseUsingMotors                         target pose directly
           Jolt step ──▶ body transforms ──▶ primitives                 (preview, gpuprof, tests)
```

Code:

| Package | Role |
| --- | --- |
| `internal/gltf` | Minimal GLB reader: node hierarchy and animations (float keys, LINEAR/STEP). |
| `internal/character` | Rig YAML, clip import, `Driver` (locomotion + clip blending), `Ragdoll`, primitive spawning. |
| `internal/character/chartest` | Synthetic biped (GLB + YAML) for tests; tests never load authored rigs. |
| `internal/npc` | `Manager` (spawn, update, attach/detach physics), `Navigator` (patrol/goal pathfinding), crowd separation, debug lines and pose dumps. |
| `third_party/jolt-go/jolt/ragdoll.go` | Go bindings for `JPH::Skeleton`, `SkeletalAnimation`, `SkeletonPose`, `RagdollSettings`, `Ragdoll`. |

## Clip import

`character.LoadRig` reads the rig YAML, then the source GLB:

1. Each rig joint names a source bone (`bone:`). Bones between two mapped
   joints, such as `spine_02`, the neck and the clavicles, collapse into the
   child joint's local transform. Mapped joints therefore keep their exact
   model-space pose.
2. Every clip the rig uses is resampled at `source.sample_rate` (30 Hz). For
   each frame the full source hierarchy is evaluated, the result is turned to
   face -Z (glTF characters face +Z), and each joint gets
   `local = inverse(parent joint world) × joint world`.
3. The tracks become one `jolt.SkeletalAnimation` per clip on a
   `jolt.Skeleton` made of the rig's joints.

The reference pose is the first frame of `source.reference_clip` (the
T-pose). The ragdoll is built in that pose, and joint limits are measured
from it. Joint lengths and bone axes also come from the reference pose: a
joint's length is the distance to its first child joint, or the YAML
`length` for leaf joints.

Imported rigs are cached per process. They are re-imported when the YAML file
changes, so scene hot-reloads don't parse the GLB again.

## Locomotion

`Driver` owns the NPC's ground position, heading (degrees; 0 faces -Z, the
navigator's convention), and speed.

- **Blend space.** `gaits:` lists clips with the travel speed each was
  authored at, idle first (speed 0). The current speed picks the two
  neighbouring gaits and a weight between them. The two sampled poses are
  blended per joint (slerp for rotations, lerp for translations).
- **Phase.** All moving gaits share one normalized phase, so their footfalls
  line up while blending. The phase advances at `speed / stride`, where
  stride is `gait speed × clip duration` (the distance one loop covers). This
  keeps planted feet from sliding at speeds between the authored ones. The
  idle clip runs on its own clock.
- **Ground.** The root eases onto `GroundHeight` under the NPC at
  `groundFollowRate` (12/s), so steps read as a short rise.

The UAL clips are in place: their root motion was removed by the author. The
gait speeds in `humanoid.yaml` were measured from the root-motion variant of
the same file (`UAL1_Standard_RM.glb`, loop distance ÷ duration): walk
0.975 m/s, jog 5.36 m/s, sprint 8.25 m/s.

## Ragdoll

One `RagdollSettings` per rig type, built on first use:

- **Bodies.** One per joint. Body frame = joint frame (Jolt's ragdoll
  convention), and colliders are the joint's shapes in that frame:
  - limb → capsule
  - box → box
  - sphere → sphere
  - several shapes → a static compound

  The pelvis is kinematic and every other body is dynamic. Masses come from
  the YAML (`mass`, kg).
- **Constraints.** A SwingTwist (pyramid) constraint at each non-root joint,
  placed in the reference pose:
  - The twist axis runs along the bone.
  - `bend` limits rotation about `bend_axis`. The range can be asymmetric:
    the parent side of the constraint frame is rotated to the centre of the
    range, so a knee can bend 150° back but only 8° forward.
  - `side` is the symmetric swing about the remaining axis.
  - `twist` limits rotation about the bone.
- **Collisions.** Parts closer than 2 cm in the reference pose never collide
  (thigh against thigh, upper arm against chest). Each ragdoll gets its own
  collision group, so different NPCs do collide with each other.

Each tick, `npc.Manager.Update`:

1. Advances navigation and the driver.
2. Copies the bodies from the last Jolt step onto the primitives.
3. Moves the pelvis kinematically to its new target over `dt` and calls
   `DriveToPoseUsingMotors` with the new local joint rotations.

The app steps Jolt inside `UpdatePlayer`, before the NPC update, so what is
drawn is one physics step behind the target. That's invisible at 60 Hz.

### Motor tuning

Position motors have no velocity feed-forward: their damping holds back a limb
that is supposed to be moving. With the test biped's 1 Hz leg swing:

| Motor frequency | Worst joint error | Mean joint error |
| --- | --- | --- |
| 12 Hz | 17° | 4.5° |
| 20 Hz | 6° | 1.7° |
| 30 Hz | 6° | 1.5° |

Damping (0.3–1) barely matters. The rig default is 25 Hz, critically damped,
which is below half the 60 Hz step rate. `max_torque` caps how hard a joint
resists an impact. It is set on the rig but has not been tuned against hits
yet.

### Cost

Ten humanoids walking (16 bodies each), Apple M-series, normal power mode:
NPC update 0.13 ms + Jolt step 0.16 ms per tick (`go run ./cmd/npc-bench`).

## App lifecycle

- `Game.setScene` destroys the old manager first, which frees its ragdolls
  while the old Jolt world still exists. It then spawns the new NPCs.
- `Game.bindPhysicsWorld` detaches ragdolls before destroying a Jolt world, and
  attaches them to the new one (`AttachPhysics(w.PhysicsSystem())`).
- With Jolt physics off in the player config there is no world, and NPCs draw
  their clip pose.

## Authoring a rig

`data/rigs/humanoid.yaml` is the reference. Everything per joint is authored
in **model axes of the reference pose**: x right, y up, -z forward. Shape
`center`s are relative to the joint. Shapes:

```yaml
shapes:
  - { kind: limb, radius: 0.075 }                                       # cylinder along the bone to the child joint
  - { kind: box, size: [0.10, 0.07, 0.24], center: [0, -0.065, -0.07] } # axis-aligned in the reference pose
  - { kind: sphere, radius: 0.12, center: [0, 0.12, -0.01] }
  - { kind: box, size: [...], visual_only: true }                       # drawn, no collider
```

Choose limits from data, not by eye. `go run ./cmd/rig-inspect [rig.yaml]
[extra clips…]` prints each joint's reference frame and the swing
(about model x/y/z) and twist each gait clip reaches. Limits must contain
those ranges, or the motors fight the limits and jitter.

To add a clip to the blend space, add it to `gaits:` with its authored speed.
Clips that aren't gaits (hit reactions, emotes) go under `clips:` so they are
imported too. The free UAL tier has 43 clips, including `Hit_Chest`,
`Hit_Head`, `Death01`, `Punch_*`, `Sitting_*` and `Interact`.

## Assets

`assets/anim/ual/UAL1_Standard.glb` is the Quaternius Universal Animation
Library, Standard (free) tier, CC0 (`assets/anim/ual/LICENSE.txt`). Download:
<https://quaternius.itch.io/universal-animation-library> → "No thanks, just
take me to the downloads". Mixamo was ruled out: it needs an Adobe login, only
exports FBX, and its license forbids redistributing the raw files.

## Jolt wrapper

`third_party/jolt-go` is a vendored fork of jolt-go. The ragdoll functions
live in `jolt/wrapper/ragdoll.{h,cpp}` and `jolt/ragdoll.go`.
`third_party/JoltPhysics` (v5.4.0) is the matching source checkout. After
changing the wrapper, rebuild only the wrapper library with
`third_party/jolt-go/scripts/build-wrapper-darwin.sh`; the prebuilt
`libJolt.a` already contains the skeleton and ragdoll classes. The Linux
wrapper libraries need `scripts/build-libs.sh` (Docker) before they include
these functions.

## Tools

- **Preview with physics.**
  `go run ./cmd/preview -scene scenes/preview/humanoid.toml -cam 0.2,1.2,2.6 -pitch -0.12 -views 1 -w 1024 -h 640 -npc-physics -npc-frames 200 -o tmp/x`
  renders the simulated ragdolls. Without `-npc-physics` it renders the clip
  pose. `-npc-frames` picks the moment, in 60 Hz ticks.
- **Pose dump.** `go run . -scene … -dump-npc-poses out.jsonl -dump-npc-frames N`
  writes each NPC's joint positions per frame as JSON lines, without physics.
- **In the app.** N toggles the skeleton overlay, which shows the drawn
  skeleton plus a travel arrow. P dumps the current poses to
  `npc_pose_<frame>.jsonl`.
- **Test scene.** `scenes/npc-test.toml` has a patrolling NPC, stairs, and an
  office chair to pick up and throw at it.

## Not done yet

- **Hit reactions.** Thrown props push limbs, which then spring back. The next
  pass: knock down when the tracking error spikes (motors off, pelvis
  dynamic), then a timed recovery that blends back to idle, plus impulses from
  projectiles. The bindings already have `SetMotorsOff`, `SetMotionType` and
  `AddImpulse`.
- **Foot IK.** Clips assume flat ground, so feet float or clip on stairs and
  slopes. The floor colliders push feet up a little, but there's no IK
  correction yet.
- **Turning.** Turning reuses the walk cycle with a rotating root; there are
  no turn-in-place clips.
