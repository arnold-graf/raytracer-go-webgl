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
	Spheres        []Sphere
	Planes         []Plane
	Boxes          []Box
	Cylinders      []Cylinder
	Cones          []Cone
	Tori           []Torus
	Rings          []Ring
	Lenses         []Lens
	Terrains       []Terrain
	Waters         []WaterPool
	Lights         []Light
	VPLRegions     []VPLRegion
	Campfires      []Campfire
	Ambiences      []Ambience
	Interactables  []Interactable
	Points         []Point
	NPCSpawns      []NPCSpawn
	DoorSpecs      []DoorSpec
	DocumentSpecs  []DocumentSpec
	// Portals and Cells: live portals and the levels they join
	// (plans/portals.md, internal/scene/portal.go). Empty for a scene without
	// [[portal]].
	Portals []PortalFrame
	Cells   []Cell
	ScreenSpecs    []ScreenSpec
	DynamicBodies  []DynamicBody
	PhysicsGroups  []PhysicsGroup
	FilePhysics    PhysicsSpec // from object file [physics] at load (not simulated until merged)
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
// resolution and composited before tonemapping (msl/trace.h's fog_fill and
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

func surf(mat int, r, g, b, rough, ior float64) Surface {
	return Surface{Mat: mat, Albedo: vec.New(r, g, b), Rough: rough, IOR: ior}
}

// Default returns the scene used by the original renderer.
func Default() *Scene {
	return &Scene{
		Spheres: []Sphere{
			{Center: vec.New(0, 0.9, 0), Radius: 0.9, Surface: surf(MatMirror, 0.95, 0.95, 0.98, 0.0, 1.5)},
			{Center: vec.New(2.2, 0.5, 0.5), Radius: 0.5, Surface: surf(MatGlass, 0.88, 0.94, 1.0, 0.0, 1.5)},
			{Center: vec.New(-2.1, 0.45, -0.3), Radius: 0.45, Surface: surf(MatDiffuse, 0.9, 0.12, 0.1, 0.0, 1.5)},
			{Center: vec.New(-0.9, 0.35, 2.0), Radius: 0.35, Surface: surf(MatMetal, 1.0, 0.78, 0.2, 0.06, 1.5)},
			{Center: vec.New(1.6, 0.3, -2.0), Radius: 0.3, Surface: surf(MatDiffuse, 0.1, 0.25, 0.95, 0.0, 1.5)},
			{Center: vec.New(2.0, 0.22, 1.8), Radius: 0.22, Surface: surf(MatMirror, 0.9, 0.9, 0.9, 0.01, 1.5)},
			{Center: vec.New(1.0, 3.2, -1.0), Radius: 0.35, Surface: surf(MatEmit, 10, 8, 5, 0.0, 1.5)},
			{Center: vec.New(-1.5, 2.8, 1.5), Radius: 0.25, Surface: surf(MatEmit, 4, 6, 10, 0.0, 1.5)},
		},
		Planes: []Plane{
			{N: vec.New(0, 1, 0), D: 0, Surface: Surface{Mat: MatChecker, Albedo: vec.New(0.75, 0.7, 0.65), Albedo2: vec.New(0.15, 0.15, 0.18), Rough: 0.02, IOR: 1.5, Reflect: 0.25}},
			{N: vec.New(0, 0, 1), D: -5.5, Surface: surf(MatDiffuse, 0.5, 0.45, 0.75, 0, 1.5)},
			{N: vec.New(1, 0, 0), D: -4.5, Surface: surf(MatMirror, 0.85, 0.85, 0.90, 0.04, 1.5)},
			{N: vec.New(-1, 0, 0), D: -4.5, Surface: surf(MatDiffuse, 0.2, 0.65, 0.25, 0, 1.5)},
			{N: vec.New(0, -1, 0), D: -5.5, Surface: surf(MatDiffuse, 0.7, 0.7, 0.72, 0, 1.5)},
		},
		Boxes: []Box{
			{Min: vec.New(-4.2, 0, -1.5), Max: vec.New(-3.4, 3.5, -0.7), Surface: surf(MatDiffuse, 0.7, 0.6, 0.5, 0, 1.5)},
			{Min: vec.New(3.4, 0, -1.5), Max: vec.New(4.2, 3.5, -0.7), Surface: surf(MatDiffuse, 0.7, 0.6, 0.5, 0, 1.5)},
			{Min: vec.New(-0.5, 0, -0.5), Max: vec.New(0.5, 0.18, 0.5), Surface: surf(MatMetal, 0.8, 0.8, 0.85, 0.1, 1.5)},
			{Min: vec.New(-4.0, 0, -5.0), Max: vec.New(-1.5, 0.4, -3.5), Surface: surf(MatDiffuse, 0.55, 0.5, 0.65, 0, 1.5)},
			{Min: vec.New(-3.5, 0.4, -4.8), Max: vec.New(-2.0, 0.8, -3.7), Surface: surf(MatDiffuse, 0.6, 0.55, 0.7, 0, 1.5)},
			{Min: vec.New(-3.0, 0.8, -4.6), Max: vec.New(-2.5, 1.2, -3.9), Surface: surf(MatMetal, 0.9, 0.7, 0.2, 0.08, 1.5)},
			{Min: vec.New(2.8, 0, 0.2), Max: vec.New(4.3, 0.45, 2.0), Surface: surf(MatDiffuse, 0.6, 0.35, 0.25, 0, 1.5)},
			{Min: vec.New(-1.5, 0, 3.2), Max: vec.New(-0.5, 2.2, 3.6), Surface: surf(MatMirror, 0.92, 0.92, 0.96, 0.0, 1.5)},
			{Min: vec.New(-2.2, 0, -0.3), Max: vec.New(-1.6, 2.5, 0.3), Surface: surf(MatDiffuse, 0.65, 0.62, 0.7, 0, 1.5)},
			{Min: vec.New(1.6, 0, -0.3), Max: vec.New(2.2, 2.5, 0.3), Surface: surf(MatDiffuse, 0.65, 0.62, 0.7, 0, 1.5)},
			{Min: vec.New(-2.2, 2.3, -0.35), Max: vec.New(2.2, 2.9, 0.35), Surface: surf(MatDiffuse, 0.65, 0.62, 0.7, 0, 1.5)},
		},
		Cylinders: []Cylinder{
			{CX: -3.5, CZ: -3.5, Radius: 0.28, YMin: 0, YMax: 4, Surface: surf(MatDiffuse, 0.72, 0.68, 0.75, 0, 1.5)},
			{CX: 3.5, CZ: -3.5, Radius: 0.28, YMin: 0, YMax: 4, Surface: surf(MatDiffuse, 0.72, 0.68, 0.75, 0, 1.5)},
			{CX: -3.5, CZ: 3.5, Radius: 0.28, YMin: 0, YMax: 4, Surface: surf(MatMetal, 0.8, 0.82, 0.85, 0.05, 1.5)},
			{CX: 3.5, CZ: 3.5, Radius: 0.28, YMin: 0, YMax: 4, Surface: surf(MatMetal, 0.8, 0.82, 0.85, 0.05, 1.5)},
			{CX: 0, CZ: -3.8, Radius: 0.18, YMin: 0, YMax: 3.5, Surface: surf(MatMirror, 0.9, 0.88, 0.92, 0.02, 1.5)},
		},
		Cones: []Cone{
			{CX: -3.5, CZ: -3.5, YBase: 4, YTip: 4.9, RBase: 0.45, Capped: true, Surface: surf(MatDiffuse, 0.72, 0.68, 0.75, 0, 1.5)},
			{CX: 3.5, CZ: -3.5, YBase: 4, YTip: 4.9, RBase: 0.45, Capped: true, Surface: surf(MatDiffuse, 0.72, 0.68, 0.75, 0, 1.5)},
			{CX: -3.5, CZ: 3.5, YBase: 4, YTip: 4.9, RBase: 0.45, Capped: true, Surface: surf(MatMetal, 0.8, 0.82, 0.85, 0.05, 1.5)},
			{CX: 3.5, CZ: 3.5, YBase: 4, YTip: 4.9, RBase: 0.45, Capped: true, Surface: surf(MatMetal, 0.8, 0.82, 0.85, 0.05, 1.5)},
			{CX: -2.75, CZ: -4.25, YBase: 1.2, YTip: 2.4, RBase: 0.6, Capped: true, Surface: surf(MatDiffuse, 0.9, 0.2, 0.15, 0, 1.5)},
		},
		Tori: []Torus{
			{Center: vec.New(0, 1.5, -3.0), R: 0.8, Rm: 0.22, Surface: surf(MatMetal, 1.0, 0.6, 0.1, 0.05, 1.5)},
			{Center: vec.New(3.2, 0.5, -2.5), R: 0.45, Rm: 0.12, Surface: surf(MatMirror, 0.9, 0.9, 0.95, 0.01, 1.5)},
		},
		Lights: []Light{
			{Pos: vec.New(1.0, 3.2, -1.0), Color: vec.New(8, 6, 4), Radius: 0.35},
			{Pos: vec.New(-1.5, 2.8, 1.5), Color: vec.New(3, 4, 8), Radius: 0.25},
			{Pos: vec.New(0, 4, 2), Color: vec.New(2, 2, 2), Radius: 0.5},
		},
	}
}
