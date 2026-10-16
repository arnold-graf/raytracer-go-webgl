# Plan: Levels and Abilities (Immersive-Sim Direction)

## Status: PROPOSED

## Goal

Turn the scenes into game levels in the spirit of Dishonored: missions that run
roughly from area to area, but are open in how you get through each one. There
are many routes, areas mean something new on a return visit (new abilities,
items or knowledge), and the architecture is real: something stands behind
every door and window, even where you cannot reach it yet. The play is a mix of
stealth, exploration-adventure and walking sim.

This plan covers three things: how to design such levels, which tools to build
for designing them, and which abilities and mechanics would make the game its
own. The aesthetic stays as it is: mid-to-late-80s CGI demonstrations, ray
traced in real time.

## Where the engine stands

As far as a search could find (2026-10-16), no shipping game engine renders its
world mainly by ray tracing analytic primitives (spheres, boxes, cylinders,
tori, CSG) with Whitted-style mirrors, glass and shadows. The neighbours use
other techniques:

- Research and demos: interactive CSG ray tracing
  ([CSG Ray Tracing Revisited](https://www.scitepress.org/papers/2017/61364/61364.pdf),
  [interval-arithmetic CSG](https://www.sci.utah.edu/~knolla/dagstuhlHijazi.pdf),
  [Proceduray](https://arxiv.org/pdf/2012.10357)) and a browser path tracer for
  quadrics ([three.js PathTracing](https://github.com/study-game-engines/three.js-pathtracing)).
  None of them is a game engine.
- Dreams and Claybook build scenes from CSG or fields, but render through
  distance fields and point splatting
  ([Dreams at SIGGRAPH 2015](https://wccftech.com/rendering-techniques-quantum-break-horizon-dreams-showcased-siggraph-2015/amp/)):
  ray-marched fields, not exact intersections, and nothing like the 1986 look.
- Real-time ray-tracing engines for games, such as Bikker's
  ([2007](https://jbikker.github.io/literature/Real-time%20Ray%20Tracing%20through%20the%20Eyes%20of%20a%20Game%20Developer%20-%202007.pdf)),
  and today's hardware RT are triangle-based.
- The look is recreated offline, for example
  [Blender shaders after POV-Ray and Bryce](https://blenderartists.org/t/80s-and-90s-ray-tracer-shaders/1621971).

A negative cannot be proven, and the demoscene and Shadertoy have plenty of
one-off real-time Whitted scenes. A complete game engine on that model looks
genuinely uncommon, though. Exact primitives also make some tools unusually
cheap here (see the darkness map and the window check below), and they suggest
mechanics built on optics that a triangle engine would have to fake.

## Level design method

### Structure before art

Write every mission down first:

- **Goal and landmark.** One thing visible from most of the level that the
  player is heading for (the crown room, the lift tower). People find their way
  by landmarks, not maps.
- **Three to five approaches**, each with its own flavour:
  - ground: social or stealth;
  - high: ledges, the atrium grid, deck edges;
  - hidden: vents, service corridors, cable trays;
  - clever or forceful: a key, a code from a note, a door you break.
- **Loops, not branches.** Routes cross, so a player spotted on one slips onto
  another. A dead end is wasted space; a loop is worth replaying.
- **Gates, by kind:**
  - soft: a guard, a light, a patrol; passed with skill;
  - hard: a lock; needs an item, ability or code;
  - knowledge: open all along, but meaningful only once you have read the
    note. These make a return visit feel like a revelation.

### Metrics, then greybox

Fix the player's numbers before building anything: eye height, crouch height,
jump and mantle height, the sight line under a desk, walk time per corridor.
Every object honours them; a desk is climbable or it is not, never "almost".
Block levels out in plain boxes first. `[[include]]` objects are already a good
kit for that.

### Real architecture, in layers

Not everything behind a window has to be reachable:

1. **Reachable now.**
2. **Reachable later.** The room seen through glass on visit one is the room
   walked into on visit two.
3. **Never reachable, but consistent.** Lit offices across the court, a
   stairwell through a door's window.

Tool 5 below checks layer 3 automatically.

### Return visits through state

`[state]` is the primitive: one area, two or three explicit states rather than
a second level. Examples: day or night, power on or off, alarm or calm, flooded
or dry. Keep a grid of which state opens which route. An area whose routes do
not change across any state is a candidate to cut.

### The genre mix

- **Stealth** needs readable rules: light level, sound, sight lines, patrol
  rhythm. Teach each rule once safely, once with danger, then combine it with
  something else.
- **Exploration** needs rewards for curiosity other than loot: notes,
  overheard lines, a view of somewhere you will go later.
- **Walking-sim pacing** needs quiet. Some areas are deliberately
  threat-free, and the architecture carries the story there.

## Tools

In order of payoff:

1. **Level graph and checker.** A TOML per level listing zones and the links
   between them, each link with a kind (door, vent, window, ledge) and a
   requirement (item, ability, state, knowledge). A Go command answers:
   - with these abilities and items, what can I reach?
   - which zones can only be reached one way?
   - which gates are never used?

   It publishes the graph as a page for an at-a-glance view. This is the most
   useful single tool for non-linear design.
2. **Reachability flood from the real geometry.** Drive the Jolt character
   controller from the spawn point over a grid with the player metrics, and
   record every reachable cell. Compared with tool 1 it shows unreachable
   rooms, accidental shortcuts, and places you can get into but not out of.
   Rerun it per ability set.
3. **Darkness map.** Sample the light level on a floor grid at crouch and eye
   height, from the actual lights, and render it as a heatmap over a plan.
   Stealth design depends on this; most engines can only approximate it.
4. **Plan views.** Top-down orthographic renders per floor, sliced at a given
   height, with zones, patrol paths and spawns drawn on. `cmd/preview` is most
   of the way there.
5. **"Behind the window" check.** Cast rays from reachable cells (tool 2)
   through openings and glass, and report rays that hit empty space, the back
   of a box, or geometry with no material. This turns "the architecture is
   real" into a lint.
6. **State contact sheet.** The same views rendered under each state
   combination, so a return visit can be seen before it is played. Built like
   `gpuprof -ab-env` and the multi-view renders.
7. **Designer helpers in the game:** noclip, teleport to a named zone, set any
   `[state]` key from a console, hot reload of one object file. Iteration speed
   matters more than any tool above.
8. **Perception overlay.** In the game and in plan views: each NPC's focal
   and peripheral cones clipped by the real geometry, its suspicion and state,
   and sound rings for each noise with the path distance it travelled.
9. **Exposure heatmap.** Simulate the patrols over their full cycle and
   record, per floor cell, how often an NPC could see a player standing or
   crouched there, using the darkness map (tool 3) for light. The result shows
   safe paths, blind spots and over-guarded rooms at a glance. Combined with
   the level graph (tool 1), it answers whether a stealth route through the
   level exists at all.

## NPCs: perception, behaviour, readability

Stealth stands or falls on the NPCs. The player must be able to predict what a
guard will notice and how it will react, and must be able to read both from the
guard's body and the room, not from a HUD. The levels and abilities above only
work if the NPCs follow rules the player can learn.

What exists (`internal/npc`, `plans/npc_system_phase_1.md`): a YAML rig,
procedural locomotion on uneven ground, waypoint patrols and goals with A*
over the static geometry. Phase 4 (a behaviour interface and FSM) is planned
but not built, and there is no perception yet. This section is the design
Phase 4 should implement.

### Perception

Every sense is a few rays or a distance test per NPC per tick, cheap against
the CPU BVH.

- **Sight, from real light.** Visibility of the player is measured, not
  guessed: shadow rays from a few points on the player's body (head, chest,
  feet) to the lights that reach them give the actual illumination there. No
  stealth game can usually afford this exactly; here it is the renderer's own
  shadow query. Then:
  - a focal cone (narrow, long) and a peripheral cone (wide, short); in the
    periphery only movement registers;
  - distance, the player's posture (crouched or standing) and speed scale
    detection;
  - occlusion is the real geometry. Glass does not block sight; it may haze it
    at range.
- **Hearing.** Footsteps by surface (marble, carpet, metal grating) and speed,
  thrown objects landing, doors, breaking glass. Sound loudness falls off with
  path distance through open doors, not straight-line distance through walls.
  The nav grid or the zone graph gives the path.
- **Noticing change.** A guard who walks a route knows what it looks like: a
  door left open, a lamp off, a vase missing from its shelf, a body. `[state]`
  and the physics bodies already know what changed. Each NPC keeps a short
  "expected state" for the things on its route and investigates differences.
  This is the most immersive-sim of the senses, and almost free here.

### Behaviour

A small FSM with clear, visible transitions. Suspicion rises and decays
continuously; the states are bands of it:

1. **Unaware:** routine (patrol, work, chat).
2. **Curious:** stops, turns the head, looks toward the stimulus.
3. **Investigating:** walks to the last known point, looks around, returns
   if nothing.
4. **Searching:** alert to the area; checks hiding spots near the last
   sighting; tells others.
5. **Hunting or combat:** knows where the player is.
6. **Returning:** back to routine, but warier for a while (cones a bit
   wider, routes a bit varied). The level remembers that something happened.

Rules that keep it fair:

- **Grace time.** Being seen is not being caught. The time from first sight
  to full alert is long enough to react, and shorter at close range.
- **No omniscience.** An NPC knows only what it perceived or was told. If it
  saw you go into a room, it searches that room, not your current one.
- **Consistency.** The same light, distance and posture always give the same
  result. Learnable rules beat randomness.

### Readability

Show perception in the world, in keeping with the look:

- **Guards carry light.** A torch, a lantern or a helmet lamp whose cone
  roughly is the focal sight cone. The player reads where a guard looks from
  the light on the walls, and the light is a real light in the renderer, so it
  also lights the player when it finds them. Light theft and glass sight then
  interact with guards naturally.
- **Body language for each state.** The head turns before the body does; a
  curious guard stops walking; an investigating one draws a weapon or raises a
  lamp; a searching one moves faster and checks corners.
- **Barks.** Short spoken lines per transition ("Who left this open?",
  "Must've been the wind."). Overheard lines between guards are also the
  knowledge gates: a code, a route, a schedule.
- **A minimal indicator.** At most a small 80s-style glyph above the head
  while suspicion rises, and an option to turn it off.

### Non-hostile NPCs (walking-sim side)

Office workers, cleaners and the night porter keep routines (schedules by
time and state) rather than patrols. They can raise an alarm without being
guards, and they are the main source of overheard knowledge. A level can be
safe for most of its length and become tense when the porter starts his round.

### How the abilities touch the NPCs

- Glass sight shows NPCs through walls, and with them their light cones.
- Light theft blinds a guard's area, or takes the guard's own lamp.
- Swap and throwing lure: guards investigate the landing, not the thrower.
- Echo replays patrols, so routes and timings can be learned.
- The dollhouse shows the guards as tiny figures in the model.
- Noticing change cuts both ways: every ability that moves or switches
  things leaves traces a guard may find.

## Abilities and mechanics

Dishonored's powers work because each one changes how you read a level: blink
turns every ledge into a route, possession turns every rat into a key, dark
vision turns walls into information. The bar is therefore not "is it cool" but
"does it make the player look at the same room differently".

No hacking: no phone that opens doors, no minigames on a terminal. Everything
here is physical, optical or spatial, and most of it comes from what a ray
tracer does anyway.

### Throwing (exists)

The base of combat and distraction. It becomes much more with:

- **Swap.** Trade places with the last thrown object. Throwing becomes
  movement: a bottle tossed onto a ledge is a blink with a visible, physical
  arc. Guards hear the landing, so a swap can also be a lure.
- **Recall.** Pull the thrown object back to the hand. With swap, this is a
  two-step tool: throw it through a window, recall it, take whatever it hit.
- **Weight matters.** A vase distracts, a chair stuns, a lamp breaks the light
  (see light theft). This ties combat to the props the levels are already full
  of.

### Optics: the signature set

These follow from the renderer and the era's look. Mirrors, glass and light
were what 80s ray-tracing demos were about.

- **Mirror walk.** Step into a mirror and come out where the reflected ray
  lands. A chain of mirrors (or a polished floor) is a route; breaking a mirror
  closes one. Exact reflections are free in this renderer, and same-session
  portals (`plans/portals.md`) carry most of the machinery. Level design
  impact: every reflective surface is a potential door, so mirror placement is
  part of the route design and can be a hard gate.
- **Light theft.** Take a light into the hand: the lamp goes dark and you
  carry a glowing orb, then set it down or throw it elsewhere. One ability for
  stealth (make shadows) and for puzzles (light a dark room, power a
  photocell, blind a guard). Interactive lights, `[state]` lamps and pickups
  already exist.
- **Glass sight (keep: decided 2026-10-16).** For a few seconds everything
  within a radius turns to faint glass: walls, floors and furniture go transmissive, so guards, routes
  and hidden rooms show through. This is Dishonored's dark vision done the 1986
  way: a material change, not an outline shader.
- **Spyglass and burning glass (spyglass exists).** Zoom to read a note across
  the court (knowledge gates at a distance). Focused, the same lens lights
  paper, melts wax seals and starts a distraction fire.

### Space and scale

- **The dollhouse.** The 1:30 model of the house in the level 0 lobby is
  linked to the real building. Open a door in the model and it opens in the
  building; move a model chair and the real one moves; peek into the model
  and see where the guards are, as tiny figures. Shrink into the model to walk
  routes at 1:30 that change things at full size. This is the most original
  idea here and it gives every return visit a reason: the model knows things
  the building does not show. `[state]` scoped across two includes is the
  natural implementation.
- **Shadow step.** A short blink, but only into darkness. Tied to the
  darkness map (tool 3), so level lighting is level navigation. A cheaper
  alternative to mirror walk if that proves hard.

### Time and memory (walking-sim side)

- **Echo.** Stand in a room and replay what happened there, with figures as
  ghosts walking the last minutes or the night before: a patrol route, who
  took the file, where the key went. The story is told through the spaces, with
  no fighting, and it reveals routes (a ghost walks through a door you did not
  know was there).
- **Polaroid.** Photograph a room and the photo keeps its state. Later,
  placing the photo restores the room as it was: the light on, the door shut,
  the guard at the desk. A `[state]` snapshot with a physical object that
  fits the era. It allows puzzles that undo the player's own mess.

### Possession, Dishonored's other half

Not animals but objects: inhabit a small thing and look out from it. Roll a
marble through a vent, ride a thrown bottle, sit inside a lamp and watch the
room. It suits the props-heavy levels and the throwing physics, and it is
mostly a camera and a physics body that already exist.

### Choosing

Pick a small set that forms a theme rather than all of them. A coherent
starter set:

- **Movement:** swap (from throwing), with mirror walk as the late-game
  upgrade.
- **Stealth:** light theft.
- **Information:** glass sight, plus the spyglass for knowledge gates.
- **Signature:** the dollhouse, as the story mechanic of the house level.

For each candidate, ask: does it make some existing room read differently? Can
a guard react to it (hear, see, find)? Does it create a route, a gate or a
piece of knowledge? An ability that only fights is the weakest.

## First steps

1. Pick one small mission inside office-sunset, for example "get into the
   crown room at night", with three approaches and two states (power on and
   off).
2. Write its level graph first, then build tools 1 and 2 against it while
   greyboxing the routes.
3. Give that mission two guards and one porter, and build the NPC layer in
   this order: sight from real light, the suspicion bands with body language,
   hearing, then noticing change. Build the perception overlay (tool 8) with
   the first sense, not after.
4. Prototype swap (it reuses throwing and the physics body) and light theft
   (it reuses interactive lights and pickups) in that mission; both are small.
5. Prototype the dollhouse link on the existing model: one door and one lamp
   mirrored between the model and the building.
6. Then decide between mirror walk (after portals) and shadow step (after the
   darkness map) for the movement upgrade.
