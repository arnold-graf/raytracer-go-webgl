# Scene language v3: readability, authoring, verification

Lessons from building the enlarged historicist villa (2026-10-07): about
1,900 lines of hand-placed geometry, nine new parameterized components, and
the extraction of building.toml's showcase room. Every proposal here can be
applied to the existing `scenes/` by an automatic migration; none needs a
human to re-author a file.

Status:

| # | Proposal | Status |
|---|----------|--------|
| 1 | Vector placement and size fields | **done** (2026-10-07) |
| 2 | Shared surface definitions | open |
| 3 | Structured loops and conditions (`[[group]]`) | open, deferred |
| 4 | Iterate over lists, explicit mirroring | open |
| 5 | Remove the expression traps | **done** (2026-10-07) |
| 6 | Declared props with docs and validation | open |
| 7 | One include origin convention; facing instead of degrees | open |
| 8 | Openings as one concept | open |
| V1–V5 | Verification tools | open |

---

## 1. Vector placement and size fields — done

`pos = [x, y, z]`, `center = [x, y, z]`, `anchor = [ax, ay, az]` and
`size = [w, h, d]` replace the scalar triples on `[[box]]`, `[[box.hole]]`,
`[[cylinder]]`, `[[cone]]`, `[[document]]` and `[[screen]]`. `anchor` gives
the fraction of the extent that `pos` marks on each axis (0 = minimum corner,
0.5 = middle), which is how tables that mixed `center_x` with `pos_y` were
migrated. The scalar fields still parse (tests and hand edits), but the
migration removed them from `scenes/`. See SCENES.README.md.

## 5. Expression traps — done

Fixed in `internal/sceneparam`:

- A comment after a quoted expression (`half = 'width / 2'  # note`) no
  longer turns the value into a string.
- Apostrophes in comments, and in double-quoted strings, no longer start an
  expression.
- Include `props = { … }` now evaluate function calls and comparisons
  (`count = 'floor(n / 2)'`). Text that does not evaluate (a runtime action
  like `on_use = 'toggle(x)'`, or prose) is still passed through unchanged.

---

## 2. Shared surface definitions

**Problem.** Every walnut primitive repeats `albedo`, `material`, `texture`,
`specular`, `shininess`; that is about half of `villa-wardrobe.toml`, and a
colour change is a find-and-replace.

**Proposal.** Named surfaces, defined once per file (and inheritable through
`props` like any other value):

```toml
[surface.walnut]
material = "diffuse"
albedo = 'wood_albedo'
texture = "wood"
specular = 0.3
shininess = 60

[[box]]
surface = "walnut"
pos = [0, 0.14, 0]
size = ['width', 'body_h', 'depth']
shininess = 80      # per-primitive fields still override
```

**Migration.** Per file, group primitives by their exact set of surface
fields; hoist every group used three or more times into `[surface.<name>]`
(name from the texture/material plus a counter, renamed by hand later if
wanted); replace the fields with `surface = "<name>"`.

## 3. Structured loops and conditions

**Problem.** `# for` / `# if` are comments: invisible to TOML tooling and the
schema, no `else`, and a block's extent is only visible by reading for the
matching `# endfor`.

**Proposal.** `for` / `if` / `let` as keys on any table, and an inline
`[[group]]` that is both a scope and a coordinate frame (`at`, `rotate_y`,
`transform_origin`, like `[[include]]` without a file):

```toml
[[group]]
if = 'cutaway < 2'

  [[group.group]]
  for = 'side in [-1, 1]'
  at = ['side * 10.275', 5.7, 0]

    [[group.group.box]]
    center = [0, 2.225, 0.5]
    size = [0.45, 4.45, 12.1]

      [[group.group.box.hole]]
      for = 'z in [-3.0, 4.6]'
      center = [0, 2.0, 'z']
      size = [0.55, 2.4, 1.2]

[[box]] # single repeated primitive: no group needed
for = 'i in range(20)'
pos = ['-10.42 + i * 0.28', 10.425, 6.6]
size = [0.14, 0.175, 0.3]
```

**Status.** Deferred (2026-10-07): the user preferred to keep the comment
directives for now. Open question if revived: header depth
(`[[group.group.box.hole]]`) gets wordy past two levels.

**Migration.** Each directive block becomes a transform-less `[[group]]`; a
block holding one table gets `for`/`if` on the table itself. Children's
headers gain the `group.` prefix (`[include.props]` →
`[group.include.props]`). Comment directives become an error afterwards.

## 4. Iterate over lists, mirror explicitly

**Problem.** Left/right pairs and irregular positions are encoded as
arithmetic: `(i * 2 - 1)`, `i - floor(i / 2) * 2`,
`-8.2 + i * 2.9 + (i > 0 ? 1.8 : 0) + (i > 3 ? 1.8 : 0)`.

**Proposal.**

- `# for x in [-7.6, -2.9, 0, 2.9, 7.6]` (lists as loop domains, also lists
  of vectors).
- Helpers `sign(i)`, `mod(a, b)`, list indexing `[a, b, c][i]`.
- `mirror = "x"` on an include (and on groups, if 3 lands): emits the
  include and its mirror image across the parent's x = 0 plane.

**Migration.** Pattern-match the common idioms (`(i * 2 - 1)` over
`range(2)` → `for s in [-1, 1]`; `i - floor(i / 2) * 2` → `mod(i, 2)`);
leave anything unrecognised as a range loop.

## 6. Declared props with docs and validation

**Problem.** Each object documents its props twice (header comment and
`[props]`), and an include prop the object does not declare is silently
ignored — the villa passes `radius`, `lights` and `albedo` to
`campfire.toml` without any way to know whether they do anything.

**Proposal.**

```toml
[props.width]
default = 1.8
doc = "frame outside, X"
min = 0.5
```

The short form `width = 1.8` stays valid. Unknown include props become a load
error; `doc` generates the header comment / a props reference.

**Migration.** Parse the existing "Props:" header block, attach each line's
text as `doc` (and the parenthesised default), convert `[props]`.

## 7. One include origin; facing instead of degrees

**Problems.**

- Includes default to the bounds *centre* as their anchor
  (`migrated-center-at`). The centre moves when a prop changes — a longer lamp
  stem moves its own mount point — so placing lamps needed bounds arithmetic.
- `rotate_y` signs were easy to get wrong: is 90 the turn that makes a -Z
  front face -X or +X?

**Proposal.**

- `transform_origin = [0, 0, 0]` is the only default.
- Objects declare `front = "-z"` (already the convention in their comments);
  includes may say `facing = "+x"` instead of `rotate_y`.

**Migration.** `cmd/migrate-transform-origin` already computes the centre;
bake it into explicit coordinates. Convert `rotate_y` multiples of 90 to
`facing` where the object declares `front`.

## 8. Openings as one concept

**Problem.** Every villa window is a hole, a glass pane at the wall's
mid-plane, and a trim include, each with its own copy of the coordinates.

**Proposal.**

```toml
[[box.hole]]
pos = [-3.5, 1.6, -6.05]
size = [1.2, 3.2, 0.55]
fill = { material = "glass", thickness = 0.06, albedo = 'glass_albedo', transmit = 0.82, thin = true }
trim = { file = "classical-window.toml", props = { hood = 1, mullions = 1 } }
```

**Migration.** Match each glass box that lies inside a hole of a wall box in
the same file and fold it into `fill`; trims only when the include's anchor
matches the hole's bottom centre on the wall face.

---

## Verification tools

Ordered by how much time they would have saved on the villa.

### V1. `cmd/scenecheck` (official)

Promote `tmp/scenecheck`: load a scene, print primitive counts, `-dump`
sorted world bounds of every primitive and light. `-dump` + `diff` proved the
showcase extraction and the vector migration lossless; every migration in
this plan needs the same net. Add:

- `-tree`: primitive count per include, nested (one book row turned out to be
  168 boxes);
- `-diff a.toml b.toml`: bounds and material diff in one step.

### V2. Section and orthographic preview

`cmd/preview` options:

- `-cut-y 7` clip plane, so objects don't need an authored `cutaway` prop
  just for verification;
- `-ortho top|front|side` for measurable plans and elevations;
- `-look-at x,y,z` instead of yaw/pitch (the yaw sign cost two blind
  renders);
- a built-in contact sheet for orbits (no PIL on this machine).

### V3. Geometry linter

Flags: holes that do not pierce their box; glass not inside any hole;
coplanar faces with different materials (z-fighting); furniture
intersecting walls; primitives with nothing under them (floating).

### V4. Walkability check

From the spawn point: doorway widths against the player radius, step
heights above the player's step limit, headroom along stair flights, and
reachability of every enclosed room. On the villa it would have checked the
1.9 m landing headroom and the 0.4 m balcony step that were left as "try it
in the app".

### V5. Pick queries on renders

Render an ID buffer next to the colour: "which include owns pixel (x, y)",
and a per-include visible-pixel report. Agents read renders as text
descriptions; a wall filling the frame or an ambiguous chair is much easier
to diagnose with the owner list.
