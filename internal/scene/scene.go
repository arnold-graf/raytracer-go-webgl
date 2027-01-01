// Package scene defines the renderable primitives and the default "DOS-geo"
// scene ported from the original realtime_raytracer_dos_geo.html.
package scene

import (
	"raytracer/internal/clay"
	"raytracer/internal/vec"
)

// CameraStart is an optional initial camera pose supplied by a scene file.
type CameraStart struct {
	Set   bool
	Pos   vec.V
	Yaw   float64
	Pitch float64
}

// Scene holds every primitive and light in the world.
type Scene struct {
	Spheres       []Sphere
	Planes        []Plane
	Boxes         []Box
	Cylinders     []Cylinder
	Cones         []Cone
	Tori          []Torus
	Rings         []Ring
	Lenses        []Lens
	Terrains      []Terrain
	Waters        []WaterPool
	Lights        []Light
	Campfires     []Campfire
	Ambiences     []Ambience
	Interactables []Interactable
	Points        []Point
	NPCSpawns     []NPCSpawn
	// JointParts: the parts of an NPC look, by the joint each hangs on.
	JointParts []JointPart
	DoorSpecs     []DoorSpec
	DocumentSpecs []DocumentSpec
	// Portals and Cells: live portals and the levels they join
	// (plans/portals.md, internal/scene/portal.go). Empty for a scene without
	// [[portal]].
	Portals       []PortalFrame
	Cells         []Cell
	ScreenSpecs   []ScreenSpec
	DynamicBodies []DynamicBody
	PhysicsGroups []PhysicsGroup
	FilePhysics   PhysicsSpec // from object file [physics] at load (not simulated until merged)
	// Deferred is set only while a file loads as an instanced template: the
	// includes kept out of its shared, static geometry because they carry
	// physics or an interactable (see DeferredInclude).
	Deferred       []DeferredInclude
	Reactive       *ReactiveSpec
	Start          CameraStart
	PlayerMovement PlayerMovement
	Env            Environment
	// Fog is the volumetric medium along camera rays (nil: no fog).
	Fog *Fog
	// FogBoxes are the rooms with haze of their own.
	FogBoxes []FogBox
	// ClayFace is clayface's SDF head (nil: none).
	ClayFace *ClayFace

	doorGhost DoorGhostBox

	// gen is bumped by Touch whenever the scene's geometry/materials change. It
	// is the invalidation signal renderers use to cache expensive per-scene work
	// (e.g. the renderer's packed/uploaded GPU buffers). A static scene
	// keeps gen constant, so that backend can skip per-frame packing entirely.
	gen uint64
	// xformGen bumps on TouchTransforms (pose-only edits). The renderer
	// can re-pack and partially upload dynamic primitive ranges + refit the BVH
	// without a full scene rebuild.
	xformGen uint64
	statics  *staticIndex // static_index.go

	// instancing holds TLAS/BLAS template + placement data when [[include]]
	// instance = true was used. Flat slices still hold materialized copies for
	// CPU paths after FinalizeInstancing.
	instancing *InstancingCatalog

	// boxInteract maps box index → interactables slice index for ray picking.
	boxInteract map[int]int
	// sphereInteract maps sphere index → interactables slice index for ray picking.
	sphereInteract map[int]int
	// lightInteract maps light index → interactables slice index for ray picking.
	lightInteract map[int]int
	// primInteract maps every other primitive (plane, cylinder, cone, torus,
	// ring, lens) → interactables slice index for ray picking.
	primInteract map[PrimRef]int

	// staticCounts records flat-slice lengths before instance materialization.
	staticCounts      PrimitiveCounts
	staticCountsValid bool
	flames            flameCache
}

// Generation returns a counter that changes whenever the scene's geometry or
// materials are mutated (see Touch). Renderers key cached, scene-derived data
// (packed GPU buffers, acceleration structures) off this value and rebuild only
// when it changes. Time-based animation that lives in the shader (water ripples,
// campfire flicker via params.time) does not bump it.
func (s *Scene) Generation() uint64 { return s.gen }

// Touch marks the scene's geometry as changed, invalidating any renderer caches
// keyed off Generation. Call it after moving primitives, swapping materials, or
// otherwise editing the world. The forthcoming animation system will call Touch
// each tick it relocates objects, which transparently forces the GPU backend to
// re-pack and re-upload; a future refinement can use the same signal to upload
// only the dirty primitives instead of the whole scene.
func (s *Scene) Touch() {
	s.gen++
	s.xformGen++
}

// PrepareTerrains bakes every height field's grid cache. Scene loaders call this
// once after merging includes so pads/features do not trigger a full rebuild
// per include.
func (s *Scene) PrepareTerrains() {
	s.resolveRelativePads()
	for i := range s.Terrains {
		s.Terrains[i].ensurePrepared()
	}
}

// Sky variants. The zero value (SkyClear) reproduces the original clear-day
// gradient + sun used by every existing scene.
const (
	SkyClear      = iota // clear blue day with a bright sun
	SkyCloudy            // overcast daytime with fluffy clouds
	SkyNightStars        // clear night with a starfield
	SkyNightStorm        // dramatic moonlit storm clouds
	SkySunset            // warm sunset with dark, rim-lit clouds
)

// skyNames maps TOML sky identifiers to their constants.
var skyNames = map[string]int{
	"clear":       SkyClear,
	"cloudy":      SkyCloudy,
	"night_stars": SkyNightStars,
	"night_storm": SkyNightStorm,
	"sunset":      SkySunset,
}

// SkyID resolves a sky name to its constant, reporting whether it was known.
func SkyID(name string) (int, bool) {
	id, ok := skyNames[name]
	return id, ok
}

// Environment holds optional global lighting used mainly by outdoor scenes. All
// fields are zero by default, in which case the renderer keeps its original
// behaviour (a flat 0.04 ambient and no directional sun).
type Environment struct {
	// Sky selects the procedural sky variant (see Sky* constants).
	Sky int
	// AmbientSky/AmbientGround give a hemispheric ambient: surfaces facing up
	// receive AmbientSky, those facing down receive AmbientGround. Enabled when
	// AmbientSky is non-zero.
	AmbientSky    vec.V
	AmbientGround vec.V
	// SunDir is the (normalized) direction the sunlight travels. SunColor is its
	// radiance with no distance falloff. Enabled when SunColor is non-zero.
	SunDir   vec.V
	SunColor vec.V
	// Sun is the visible celestial body (sun/moon disc) drawn in the sky. It is
	// positioned opposite SunDir (the body sits where the light comes from), so
	// SunDir must be set for it to appear.
	Sun CelestialBody
}

// CelestialBody is a sun or moon rendered as a disc in the sky. It is purely
// cosmetic (it does not light the scene) and is drawn on a ray miss, so geometry
// occludes it and it appears in reflections like the rest of the sky.
type CelestialBody struct {
	// Color is the disc's radiance (linear rgb; values > 1 read as bright/HDR).
	Color vec.V
	// Size is the body's angular diameter in degrees (the moon/sun is ~0.5°).
	Size float64
	// Glow scales the soft halo around the disc (1 = default, 0 = no halo).
	Glow float64
}

// Visible reports whether a celestial body was configured (a color and a
// non-zero size). The renderer also requires Environment.SunDir to place it.
func (b CelestialBody) Visible() bool { return b.Color != (vec.V{}) && b.Size > 0 }

// HasAmbient reports whether a hemispheric ambient was configured.
func (e Environment) HasAmbient() bool { return e.AmbientSky != (vec.V{}) }

// HasSun reports whether a directional sun was configured.
func (e Environment) HasSun() bool { return e.SunColor != (vec.V{}) }

// Fog is a homogeneous participating medium along camera rays: single
// scattering with a Henyey-Greenstein phase function, rendered at quarter
// resolution and composited before tonemapping (msl/fog.h's fog_fill and
// fog_march).
//
// Density is the extinction sigma_t per world unit; Albedo the
// single-scattering albedo (the medium's colour); Anisotropy the
// Henyey-Greenstein g, positive for forward scattering (beams read when
// looking toward the light). With AttenuateLights (the default) direct light
// and bounce rays are attenuated by the medium too, which is what makes the
// march's and the secondary rays' visibility-distance cut exact: past
// ~3 / Density everything is under 5% of its unfogged value.
//
// A foggy scene dims with distance as it should: a light 200 m away through
// a medium of density 0.0035 arrives at about half. Set AttenuateLights =
// false to keep the authored lighting and take only the camera-path fog.
type Fog struct {
	Density         float64
	Albedo          vec.V
	Anisotropy      float64
	AttenuateLights bool
	// Lights is how many light samples each spot in the air takes a frame, one
	// shadow ray each, 1 to 4; 0 is the default, 1. All lights count either way.
	Lights int
}

// ClayFace is the claymation head clayface draws (scene [clay_face];
// msl/clay.h): an SDF marched in its own head space, placed in the world by
// Pos, Scale and Yaw and posed by Frame, which the owner rewrites every held
// frame. The renderer reads Frame every frame and needs no Touch.
type ClayFace struct {
	// Pos is the world position of the head origin.
	Pos vec.V
	// Scale is world units per head unit.
	Scale float64
	// Yaw turns the head about +Y (radians), under Frame's own head pose. 0
	// faces the head's front (-Z in head space) towards -Z.
	Yaw float64
	// Albedo, Specular and Shininess are M0's plain clay material.
	Albedo    vec.V
	Specular  float64
	Shininess float64
	// Softness is the smooth-min blend radius in head units: how squished
	// together the parts look.
	Softness float64
	// FacePath is the face model's file (face.toml), resolved against the
	// scene file; Model is it loaded. The renderer evaluates Model with
	// Frame's weights every frame; nil draws no face.
	FacePath string
	Model    *clay.Face
	// Frame is the current held pose.
	Frame clay.Frame
}
