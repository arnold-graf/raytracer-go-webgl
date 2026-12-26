// Package app wires the renderer to a window using Ebiten: it owns the game
// loop, translates keyboard/mouse input into camera motion, manages relative
// mouse capture (the analog of the browser's pointer lock), and draws the HUD.
package app

import (
	"fmt"
	"log"
	"math"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/ebitenutil"
	"github.com/hajimehoshi/ebiten/v2/inpututil"
	"golang.org/x/image/font"

	"raytracer/internal/audio"
	"raytracer/internal/camera"
	"raytracer/internal/document"
	"raytracer/internal/door"
	"raytracer/internal/frametrace"
	"raytracer/internal/interactlight"
	"raytracer/internal/joltphys"
	"raytracer/internal/npc"
	"raytracer/internal/probe"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/scenestate"
	"raytracer/internal/screen"
	"raytracer/internal/vec"
	"raytracer/internal/vpl"
)

// Game is the Ebiten game implementing the render loop and input handling.
type Game struct {
	rw, rh int

	ren render.Renderer
	cam *camera.Camera

	// sc is the active scene; pb answers acoustic ray queries against it (room
	// reverb and ambient-source occlusion). aoData/aoOK is the baked
	// ambient-occlusion volume handed to the renderer each frame.
	sc     *scene.Scene
	pb     *probe.Probe
	aoData probe.AOData
	aoOK   bool
	aoMu   sync.Mutex
	aoVer  uint64
	aoBake uint64

	// basePlayerCfg is the global player.toml tuning; scene [player.movement]
	// overrides are merged on top when the scene is (re)loaded.
	basePlayerCfg  camera.Config
	shadow         bool
	mirror         bool
	thinGlassGhost bool
	ao             bool
	aaMode         int // aaOwn, aaMetalFX or aaOff; key 7 cycles them
	// bounce turns on one traced bounce of indirect light off primary diffuse
	// hits (key 8, on by default). bounceRays and bounceAmbient come from the
	// environment; see docs/diffuse-bounce.md.
	bounce        bool
	bounceRays    int
	bounceAmbient float64
	// Reconstruction for the bounce. Both default on: one sample per pixel of a
	// hemisphere integral is not watchable raw, so the honest default for the
	// toggle is the filtered version. RAYTRACER_BOUNCE_DENOISE=0 turns both off
	// to show what is underneath.
	bounceTemporal bool
	bounceAtrous   int
	bounceShadowRR float64
	bounceClamp    float64
	bounceAdapt    bool
	bounceTile     float64
	bounceSpread   float64
	// RAYTRACER_METALFX (default 3), with -backend puremetal: the bounce
	// gathered at quarter resolution and denoised by MetalFX. =0: SVGF.
	metalFXBounceQuarter bool
	bounceBlue           bool
	bounceHalf           bool
	// RAYTRACER_BOUNCE_GLASS (default 1): the first diffuse surface behind
	// clear glass gets the bounce too (pure Metal backend only).
	bounceGlass bool
	// bounceLS: one sampled shadow ray per bounce hit (key L).
	bounceLS bool
	// colorQuant: 0 = 8-bit dither, 1 = 15-bit (default), 2 = crush (24 levels/ch),
	// 4 = path-tracer grain. Key 5 cycles quantCycle; 3 (raw RGB) is reserved for
	// portal capture and deliberately left out of the cycle.
	colorQuant uint32

	buf   []byte
	frame *ebiten.Image

	pixSize int
	locked  bool
	prevCX  int
	prevCY  int
	elapsed float64 // animation clock in seconds

	// padIDs is a reused scratch buffer for polling connected gamepads.
	padIDs []ebiten.GamepadID

	// hudHidden hides the dev overlay (fps/status/timings/help) when true; the
	// transient hot-reload toast still shows so scene edits are confirmed even
	// on a clean view. Toggled with the "0" key.
	hudHidden bool

	// Hot-reload: when a -scene/-player file was given on the command line, its
	// modification time is polled and the scene/config is rebuilt on change so
	// edits show up live. Empty paths disable watching (e.g. the embedded scene).
	// sceneDeps maps every file the scene depends on (the file itself plus all
	// "extends"/[[include]] targets) to the mod time last seen, so editing an
	// included sub-scene (e.g. building.toml) also triggers a reload.
	scenePath, playerPath string
	sceneDeps             map[string]time.Time
	playerMod             time.Time
	reloadPoll            int
	reloadMsg             string
	reloadMsgAt           time.Time

	// Audio + footsteps. snd is nil when no audio device is available, in which
	// case every audio call is a no-op. strideAccum sums horizontal distance
	// walked while grounded; a footstep fires each time it passes strideLen.
	snd         *audio.Engine
	prevPos     vec.V
	strideAccum float64
	wasGround   bool
	reverbPoll  int
	// Smoothed reverb parameters; updateReverb eases these toward their target
	// each poll so entering/leaving a room fades rather than snapping. wetL/wetR
	// are per-ear so reflections favor the side with nearby walls.
	reverbWetL float64
	reverbWetR float64
	reverbFb   float64
	reverbDamp float64

	// Interaction hint shown when near an interactable object.
	activeHint    string
	hintFont      font.Face
	hintCached    string
	hintCachedImg *ebiten.Image
	hintCachedW   int
	hintCachedH   int
	// Screen fade during portal transitions (0 = clear, 1 = black).
	fadeAlpha        float64
	fadeTarget       float64
	transitionActive bool
	portalPhase      portalPhase

	hudSmooth hudSmoother
	// frameStats: RAYTRACER_FRAME_LOG=1 logs where frame time goes (framestats.go).
	frameStats frameStats
	// prof is the per-pass GPU line (G) and frame-trace recording (T).
	prof profiling

	// hudPos is the throttled world-position string shown on the dev overlay.
	hudPos   string
	hudPosAt time.Time

	// fpsCap throttles how often a new frame is ray-traced (0 = uncapped). The
	// H key cycles uncapped -> 60 -> 30. Between traces the last frame is
	// re-presented, so the GPU idles instead of tracing back-to-back (cooler
	// laptop) without changing what any frame looks like. nextTrace is the
	// drift-free deadline for the next trace; traceFPS is the measured trace
	// rate shown on the HUD.
	fpsCap      int
	nextTrace   time.Time
	lastTraceAt time.Time
	traceFPS    float64

	// Frame interpolation (key 3; pure-Metal backend). fiAuto lets it switch
	// itself on when the traced rate drops below 60 (fiActive), judged by the
	// smoothed GPU time fiGPU. While active, a Draw that traces presents the
	// frame halfway between the last two, and holds the real one (fiHeld) for
	// the next Draw -- two presented frames per traced one.
	fiAuto      bool
	fiActive    bool
	fiSupported bool
	fiHeld      bool
	fiGPU       float64
	fiBuf       []byte

	npcs *npc.Manager

	doors *door.Manager

	documents *document.Manager

	screens *screen.Manager

	interactLights *interactlight.Manager
	state          *scenestate.Manager

	// npcDebug draws skeleton/foot overlay segments (key N).
	npcDebug bool
	// gbufView is the G-buffer channel drawn over the frame (key 6; see
	// gbufLabel), 0 for none.
	gbufView int

	spyglass Spyglass
	torch    Torch

	jolt *joltphys.World
	// held is the pickup the player is carrying (pickup.go), nil when the
	// hands are empty.
	held *heldItem
}

// New builds a game with the given internal render resolution rendering the
// provided scene through ren. basePlayerCfg is the global player-movement tuning
// (from player.toml); per-scene [player.movement] overrides are merged on top.
// scenePath/playerPath are the files those were loaded from (empty for the
// built-in defaults); when set, they are watched for changes and hot-reloaded.
func New(rw, rh int, sc *scene.Scene, basePlayerCfg camera.Config, scenePath, playerPath string, ren render.Renderer) *Game {
	// MetalFX quarter-resolution bounce is the default (2026-10-02): judged
	// by eye clearly ahead of SVGF on sparkle, ghosting and speed.
	// RAYTRACER_METALFX=0 brings SVGF back.
	fxMode := envInt("RAYTRACER_METALFX", 3, 0, 3)
	g := &Game{
		rw:                   rw,
		rh:                   rh,
		ren:                  ren,
		cam:                  camera.New(),
		basePlayerCfg:        basePlayerCfg,
		shadow:               true,
		mirror:               true,
		thinGlassGhost:       true,
		ao:                   true,
		aaMode:               aaModeFromEnv(isPureMetal(ren)),
		bounce:               true,
		bounceRays:           envInt("RAYTRACER_BOUNCE_RAYS", 1, 1, 16),
		bounceAmbient:        envFloat("RAYTRACER_BOUNCE_AMBIENT", 0, 0, 1),
		bounceTemporal:       envInt("RAYTRACER_BOUNCE_DENOISE", 1, 0, 1) != 0,
		bounceAtrous:         envInt("RAYTRACER_BOUNCE_ATROUS", 3, 0, 4),
		bounceShadowRR:       envFloat("RAYTRACER_BOUNCE_SHADOW_RR", render.DefaultBounceShadowRR, 0, 64),
		bounceClamp:          envFloat("RAYTRACER_BOUNCE_CLAMP", render.DefaultBounceClamp, 0, 16),
		bounceAdapt:          envInt("RAYTRACER_BOUNCE_ADAPT", 1, 0, 1) != 0,
		bounceTile:           envFloat("RAYTRACER_BOUNCE_TILE", 2, 1, 16),
		bounceSpread:         envFloat("RAYTRACER_BOUNCE_SPREAD", 0.15, 0, 1),
		metalFXBounceQuarter: fxMode != 0,
		bounceBlue:           envInt("RAYTRACER_BOUNCE_BLUE", 1, 0, 1) != 0,
		bounceHalf:           envInt("RAYTRACER_BOUNCE_HALF", 1, 0, 1) != 0,
		bounceGlass:          envInt("RAYTRACER_BOUNCE_GLASS", 1, 0, 1) != 0,
		bounceLS:             envInt("RAYTRACER_BOUNCE_LS", 1, 0, 1) != 0,
		colorQuant:           1,
		buf:                  make([]byte, rw*rh*4),
		frame:                ebiten.NewImage(rw, rh),
		pixSize:              1,
		fpsCap:               60, // default cap: cuts GPU power vs uncapped, still smooth
		frameStats:           newFrameStats(),
		prof:                 newProfiling(),
		fiAuto:               true,
		scenePath:            scenePath,
		playerPath:           playerPath,
	}
	g.setScene(sc) // builds the probe, bakes AO, binds the camera's world
	g.applyPlayerConfig()
	if sc.Start.Set {
		g.cam.Pos, g.cam.Yaw, g.cam.Pitch = sc.Start.Pos, sc.Start.Yaw, sc.Start.Pitch
		g.cam.Land()
	} else {
		g.cam.SnapToGround()
	}
	g.syncJoltPlayer()
	// Seed the watch timestamps so the first poll doesn't trigger a needless
	// reload of the files we just loaded.
	g.sceneDeps = seedSceneDeps(scenePath)
	g.playerMod, _ = fileModTime(playerPath)

	// Audio is best-effort: if no device can be opened (headless/CI), keep snd
	// nil and run silently rather than failing to launch.
	if snd, err := audio.NewEngine(); err == nil {
		g.snd = snd
	}
	g.prevPos = g.cam.Pos
	g.wasGround = g.cam.OnGround()
	g.reverbFb, g.reverbDamp = 0.75, 0.5
	g.setupAmbience()
	return g
}

// setScene binds sc as the active world: it builds the acoustic probe, starts
// an ambient-occlusion bake in the background (so the window can appear sooner),
// and points the camera's collision world at the new geometry. The camera pose
// is left untouched so a hot-reload keeps the player in place.
func (g *Game) setScene(sc *scene.Scene) {
	g.sc = sc
	if sync, ok := g.ren.(render.DocumentTexturesSyncer); ok {
		sync.SyncDocumentTextures()
	} else if inv, ok := g.ren.(render.DocumentTexturesInvalidator); ok {
		inv.InvalidateDocumentTextures()
	}
	g.pb = probe.New(sc)
	// Free the old NPCs' ragdolls while their Jolt world still exists.
	g.npcs.Destroy()
	g.npcs = npc.NewManager()
	_ = g.npcs.Instantiate(sc, npc.FootWorld(sc))
	g.doors = door.NewManager()
	if err := g.doors.Instantiate(sc); err != nil {
		fmt.Fprintf(os.Stderr, "doors: %v\n", err)
	}
	g.wireDoorSounds()
	g.documents = document.NewManager()
	if err := g.documents.Instantiate(sc); err != nil {
		fmt.Fprintf(os.Stderr, "documents: %v\n", err)
	}
	g.screens = screen.NewManager()
	if err := g.screens.Instantiate(sc); err != nil {
		fmt.Fprintf(os.Stderr, "screens: %v\n", err)
	}
	stateMgr, err := scenestate.NewManager(sc.Reactive)
	if err != nil {
		fmt.Fprintf(os.Stderr, "state: %v\n", err)
	}
	g.state = stateMgr
	if g.state != nil {
		if err := g.state.Instantiate(sc); err != nil {
			fmt.Fprintf(os.Stderr, "state instantiate: %v\n", err)
		}
	}
	g.syncStateDoors()
	g.interactLights = interactlight.NewManager()
	skipStateLight := func(i int) bool { return g.state != nil && g.state.IsStateLight(i) }
	g.interactLights.Instantiate(sc, skipStateLight)
	sc.SetDoorGhost(func(i int) bool {
		if g.jolt != nil {
			return false
		}
		if g.doors != nil && g.doors.GhostBox(i) {
			return true
		}
		if g.documents != nil && g.documents.GhostBox(i) {
			return true
		}
		return false
	})
	if err := g.spyglass.Init(); err != nil {
		fmt.Fprintf(os.Stderr, "spyglass: %v\n", err)
	}
	if err := g.torch.Init(); err != nil {
		fmt.Fprintf(os.Stderr, "torch: %v\n", err)
	}
	g.aoMu.Lock()
	g.aoOK = false
	g.aoData = probe.AOData{}
	g.aoVer++
	bakeGen := g.aoVer
	g.aoBake = bakeGen
	g.aoMu.Unlock()
	go g.bakeAO(bakeGen)
}

func (g *Game) bakeAO(gen uint64) {
	data, ok := g.pb.BakeAO()
	g.aoMu.Lock()
	defer g.aoMu.Unlock()
	if gen != g.aoBake {
		return
	}
	g.aoData = data
	g.aoOK = ok
	g.aoVer++
}

// view assembles the per-frame render state from the current scene, clock and
// feature toggles.
func (g *Game) view() *render.View {
	g.aoMu.Lock()
	aoData, aoOK, aoVer := g.aoData, g.aoOK, g.aoVer
	g.aoMu.Unlock()
	return &render.View{
		Scene:          g.sc,
		Time:           g.elapsed,
		Shadow:         g.shadow,
		Mirror:         g.mirror,
		ThinGlassGhost: g.thinGlassGhost,
		AO:             g.ao,
		AOData:         aoData,
		AOok:           aoOK,
		AOVersion:      aoVer,
		ColorQuant:     g.colorQuant,
		AdaptiveAA:     g.aaMode == aaOwn,
		MetalFXAA:      g.aaMode == aaMetalFX,
		GBufferView:    g.gbufView,
		BounceRays:     boolInt(g.bounce, g.bounceRays),
		BounceAmbient:  g.bounceAmbient,
		BounceTemporal: g.bounceTemporal,
		BounceAtrous:   boolInt(g.bounceTemporal, g.bounceAtrous),
		BounceShadowRR: g.bounceShadowRR,
		BounceClamp:    g.bounceClamp,
		// Shortens the running mean while the camera moves: -10% on the
		// low-frequency error walking forwards, nothing backwards, free.
		BounceVelHistory: true,
		BounceAdapt:      g.bounceAdapt,
		// Rays coherent within a 4x4 tile: -37% of the bounce for noise that
		// only shows before the temporal filter has averaged a tile out.
		BounceCoherent:       g.bounceTile != 1,
		BounceTile:           g.bounceTile,
		BounceSpread:         g.bounceSpread,
		MetalFXBounceQuarter: g.metalFXBounceQuarter,
		BounceBlueNoise:      g.bounceBlue,
		BounceHalf:           g.bounceHalf,
		BounceGlass:          g.bounceGlass,
		BounceLightSample:    g.bounceLS,
		// Workgroup granularity always: the per-pixel checkerboard halves the
		// ray count and saves 13%, because traced and skipped pixels share a
		// SIMD group. Per workgroup it saves 37% for the same rays.
		BounceHalfTile: true,
		MaxBounceDepth: 4,
	}
}

// Footstep tuning. strideLen is the horizontal distance between steps; the
// pitch of each step is jittered within ±pitchJitter for a natural cadence.
const (
	strideLen   = 1.15
	pitchJitter = 0.12
)

// updateFootsteps accumulates walked distance and fires a footstep sound each
// stride, picking the sound from the surface underfoot and jittering pitch and
// gain per step. It also plays a single, slightly heavier step on landing.
func (g *Game) updateFootsteps() {
	if g.snd == nil {
		return
	}
	pos := g.cam.Pos
	onGround := g.cam.OnGround()

	// Landing thud: airborne → grounded transition.
	if onGround && !g.wasGround {
		g.playStep(pos, 0.4, -0.15)
		g.strideAccum = 0
	} else if onGround {
		var step bool
		g.strideAccum, step = advanceStride(g.strideAccum, math.Hypot(pos.X-g.prevPos.X, pos.Z-g.prevPos.Z))
		if step {
			g.playStep(pos, 0.0, 0)
		}
	}

	g.prevPos = pos
	g.wasGround = onGround
}

// advanceStride adds one tick's horizontal movement to the walked distance and
// reports whether a step falls due. Nobody walks a whole stride in one tick:
// a move that long is a teleport (a portal, the exit button), not walking.
// Counted, the kilometres to a portal's far side were owed as thousands of
// steps, played one per tick.
func advanceStride(accum, moved float64) (float64, bool) {
	if moved >= strideLen {
		return accum, false
	}
	accum += moved
	if accum < strideLen {
		return accum, false
	}
	return accum - strideLen, true
}

// playStep synthesizes one footstep for the surface under pos. extraGain and
// pitchBias let callers tweak emphasis (e.g. a landing step is louder/lower).
func (g *Game) playStep(pos vec.V, extraGain, pitchBias float64) {
	headY := pos.Y
	mat := surfaceToAudio(g.sc.StepMaterialAt(pos.X, pos.Z, headY))
	pitch := 1 + pitchBias + (rand.Float64()*2-1)*pitchJitter
	gain := 0.1 + extraGain + (rand.Float64()*2-1)*0.05
	g.snd.Footstep(mat, gain, pitch)
}

// surfaceToAudio maps the scene's step material to the audio engine's surface.
func surfaceToAudio(m scene.StepMaterial) audio.Surface {
	switch m {
	case scene.StepHard:
		return audio.Hard
	case scene.StepWood:
		return audio.Wood
	case scene.StepSnow:
		return audio.Snow
	default:
		return audio.Grass
	}
}

// updateReverb probes the scene around the listener with a few rays and sets the
// reverb to match the enclosure: many nearby wall hits → a wet, longer tail
// (indoors); rays flying off into the open → dry (outdoors). Throttled since the
// acoustics change slowly relative to the frame rate.
func (g *Game) updateReverb() {
	if g.snd == nil {
		return
	}
	g.reverbPoll++
	if g.reverbPoll < 6 {
		return
	}
	g.reverbPoll = 0

	const maxProbe = 25.0
	// Ceiling proximity ramps the reverb in rather than gating it: at/under
	// ceilingNear it's fully "indoors", past ceilingFar it's fully "outdoors",
	// and it blends between. Combined with the temporal easing below, this turns
	// the old hard on/off at a doorway into a smooth fade.
	const ceilingNear, ceilingFar = 4.0, 11.0
	origin := g.cam.Pos

	upDist := g.pb.Distance(origin, vec.V{Y: 1}, maxProbe)
	ceilFac := clampf((ceilingFar-upDist)/(ceilingFar-ceilingNear), 0, 1)

	// Probe a horizontal fan and bucket each ray's wall hit into the left/right
	// ear by its direction relative to the player's "right" vector. A wall on one
	// side then raises the reverb in that ear only, so walking beside a wall with
	// open space on the other side is heard as one-sided reflections.
	_, right, _ := g.cam.Basis()
	dirs := []vec.V{
		{X: 1}, {X: -1}, {Z: 1}, {Z: -1},
		{X: 0.7, Z: 0.7}, {X: -0.7, Z: 0.7}, {X: 0.7, Z: -0.7}, {X: -0.7, Z: -0.7},
	}
	var hits int
	var sum, lAcc, lW, rAcc, rW float64
	for _, d := range dirs {
		hit := 0.0
		if dist := g.pb.Distance(origin, d, maxProbe); dist < maxProbe {
			hit = 1
			hits++
			sum += dist
		}
		// Pan weight: +1 fully to the right ear, -1 fully to the left.
		pan := d.Normalize().Dot(right)
		rWeight := clampf((pan+1)/2, 0, 1)
		lWeight := 1 - rWeight
		lAcc += hit * lWeight
		lW += lWeight
		rAcc += hit * rWeight
		rW += rWeight
	}
	leftEncl, rightEncl := 0.0, 0.0
	if lW > 0 {
		leftEncl = lAcc / lW
	}
	if rW > 0 {
		rightEncl = rAcc / rW
	}
	enclosure := float64(hits) / float64(len(dirs)) // overall, for tail character
	avg := maxProbe
	if hits > 0 {
		avg = sum / float64(hits)
	}

	const wetScale = 0.35
	targetWetL := leftEncl * wetScale * ceilFac
	targetWetR := rightEncl * wetScale * ceilFac
	targetFb := 0.72 + clampf(avg/maxProbe, 0, 1)*0.20
	targetDamp := 0.25 + (1-enclosure)*0.35

	// Ease toward the target so crossing a threshold fades over ~0.5 s rather
	// than popping (this poll runs roughly every 0.1 s).
	const k = 0.2
	g.reverbWetL += (targetWetL - g.reverbWetL) * k
	g.reverbWetR += (targetWetR - g.reverbWetR) * k
	g.reverbFb += (targetFb - g.reverbFb) * k
	g.reverbDamp += (targetDamp - g.reverbDamp) * k
	g.snd.SetReverb(g.reverbFb, g.reverbDamp, g.reverbWetL, g.reverbWetR)
}

// setupAmbience (re)builds looping spatial sounds from the scene's [[sound]]
// tables (e.g. crickets in trees). Called on startup and after a scene reload.
func (g *Game) setupAmbience() {
	if g.snd == nil {
		return
	}
	var emitters []audio.AmbientEmitter
	for _, a := range g.sc.Ambiences {
		emitters = append(emitters, audio.AmbientEmitter{
			Sound:  a.Sound,
			File:   a.File,
			Pos:    a.Pos,
			Gain:   a.Gain,
			Radius: a.Radius,
		})
	}
	g.snd.SetAmbients(emitters)
}

// updateAmbience refreshes distance attenuation, stereo pan, and wall occlusion
// for each ambient emitter from the listener pose. Occlusion rays run against
// the acoustic probe, which ignores terrain.
func (g *Game) updateAmbience() {
	if g.snd == nil {
		return
	}
	_, right, _ := g.cam.Basis()
	var cast audio.RayCast
	if g.pb != nil {
		cast = g.pb.Distance
	}
	g.snd.UpdateAmbients(g.cam.Pos, right, cast)
}

func clampf(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// seedSceneDeps resolves every file scenePath depends on and records their
// current mod times. It falls back to watching just the top-level file if the
// dependency walk fails.
func seedSceneDeps(scenePath string) map[string]time.Time {
	if scenePath == "" {
		return nil
	}
	if _, deps, err := sceneio.LoadDeps(scenePath); err == nil && len(deps) > 0 {
		return depTimes(deps)
	}
	return depTimes([]string{scenePath})
}

// depTimes stats each path and returns a path→mod-time map (unreadable files
// are skipped).
func depTimes(paths []string) map[string]time.Time {
	m := make(map[string]time.Time, len(paths))
	for _, p := range paths {
		if mt, ok := fileModTime(p); ok {
			m[p] = mt
		}
	}
	return m
}

// Update advances input and camera state once per tick (60 Hz).
func (g *Game) Update() error {
	if g.frameStats.on {
		t0 := time.Now()
		defer func() { g.frameStats.update(time.Since(t0)) }()
	}
	defer frametrace.Span("update", "Update")()
	end := frametrace.Span("update", "reload check")
	g.checkReload()
	end()
	end = frametrace.Span("update", "input")
	// Read before handleCapture: the click that captures the mouse is not a throw.
	clicked := g.locked && inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonLeft)
	g.handleCapture()
	g.handleToggles()
	g.handleNPCDebugKeys()
	g.handleProfilingKeys()
	end()

	// Mouse look while captured (relative motion, like pointer lock).
	if g.locked {
		cx, cy := ebiten.CursorPosition()
		g.cam.Look(float64(cx-g.prevCX), float64(cy-g.prevCY))
		g.prevCX, g.prevCY = cx, cy
	}

	if !g.transitionActive {
		// Fixed-step dt matching the original (clamped to 0.1 of a 60 Hz frame).
		const dt = 0.1
		mv := camera.Move{}
		readingDoc := g.documents != nil && g.documents.Reading()
		viewingScreen := g.screens != nil && g.screens.Viewing()
		if !readingDoc && !viewingScreen {
			mv = camera.Move{
				Forward: ebiten.IsKeyPressed(ebiten.KeyW) || ebiten.IsKeyPressed(ebiten.KeyArrowUp),
				Back:    ebiten.IsKeyPressed(ebiten.KeyS) || ebiten.IsKeyPressed(ebiten.KeyArrowDown),
				Left:    ebiten.IsKeyPressed(ebiten.KeyA) || ebiten.IsKeyPressed(ebiten.KeyArrowLeft),
				Right:   ebiten.IsKeyPressed(ebiten.KeyD) || ebiten.IsKeyPressed(ebiten.KeyArrowRight),
				Jump:    ebiten.IsKeyPressed(ebiten.KeySpace),
				Sprint:  ebiten.IsKeyPressed(ebiten.KeyShiftLeft) || ebiten.IsKeyPressed(ebiten.KeyShiftRight),
				Crouch:  ebiten.IsKeyPressed(ebiten.KeyC),
			}
		}
		if !readingDoc && !viewingScreen {
			g.applyGamepad(&mv)
		} else if readingDoc || viewingScreen {
			g.applyGamepadLook()
		}
		end = frametrace.Span("update", "player")
		eyeBefore := g.cam.Pos
		if !readingDoc && !viewingScreen {
			if g.jolt != nil {
				g.jolt.UpdatePlayer(g.cam, mv, dt)
			} else {
				g.cam.Update(mv, dt)
			}
		}
		g.crossPortals(eyeBefore)
		g.updateHUDPos()
		end()

		end = frametrace.Span("update", "physics sync")
		if g.pb != nil {
			g.pb.Sync(g.sc)
		}
		end()

		// Footsteps, room reverb, and spatial ambients derive from the post-move state.
		end = frametrace.Span("update", "audio")
		g.updateReverb()
		g.updateAmbience()
		g.updateFootsteps()
		g.playImpacts()
		end()

		end = frametrace.Span("update", "interact")
		g.placeHeld()
		if !readingDoc && !viewingScreen {
			g.handleThrow(clicked)
		}
		g.handleInteract()
		end()

		if g.npcs != nil {
			end = frametrace.Span("update", "npcs")
			const npcDt = 1.0 / 60.0
			g.npcs.Update(g.sc, npc.FootWorld(g.sc), npcDt)
			end()
		}
		if g.doors != nil {
			end = frametrace.Span("update", "doors")
			feetY := g.cam.Pos.Y - g.cam.EyeHeight()
			headY := g.cam.Pos.Y + 0.15
			g.doors.Update(g.sc, g.cam.Pos, feetY, headY, 1.0/60.0)
			end()
		}
		if g.jolt != nil && g.doors != nil {
			end = frametrace.Span("update", "door physics")
			g.jolt.SyncKinematicDoors(g.sc, g.doors)
			end()
		}
		end = frametrace.Span("update", "documents, screens, lights, props")
		if g.documents != nil {
			g.documents.Update(g.sc, g.cam, 1.0/60.0)
		}
		if g.screens != nil {
			aspect := float64(g.rw) / float64(g.rh)
			g.screens.Update(g.sc, g.cam, aspect, 1.0/60.0)
		}
		if g.interactLights != nil {
			g.interactLights.Update(g.sc, 1.0/60.0)
		}
		g.spyglass.Update(g.sc, g.cam, 1.0/60.0)
		g.torch.Update(g.sc, g.cam, 1.0/60.0)
		end()
	}
	g.updateFade()
	g.updatePortalTransition()

	// Advance the animation clock (Update runs at a fixed 60 Hz). view() reads
	// it each frame, so there is nothing else to push.
	g.elapsed += 1.0 / 60.0

	return nil
}

// Gamepad tuning. Sticks need a deadzone to ignore resting drift; triggers rest
// at 0 so they only need a small one. padLookSpeed is the look delta (in the
// same "pixels" units the mouse uses) applied at full stick deflection.
const (
	padStickDeadzone   = 0.15
	padTriggerDeadzone = 0.06
	padLookSpeed       = 13.0
)

// activeGamepad returns the first connected gamepad exposing the SDL standard
// layout (so the stick/trigger/button mapping below is consistent across pads).
func (g *Game) activeGamepad() (ebiten.GamepadID, bool) {
	g.padIDs = ebiten.AppendGamepadIDs(g.padIDs[:0])
	for _, id := range g.padIDs {
		if ebiten.IsStandardGamepadLayoutAvailable(id) {
			return id, true
		}
	}
	return 0, false
}

// applyGamepad layers analog controller input onto mv: left stick walks, right
// stick looks (both analog), the left/right triggers crouch/run, the bottom
// face button (A/cross) jumps, and the left face button (X/square) uses.
func (g *Game) applyGamepad(mv *camera.Move) {
	id, ok := g.activeGamepad()
	if !ok {
		return
	}

	lx, ly := stickDeadzone(
		ebiten.StandardGamepadAxisValue(id, ebiten.StandardGamepadAxisLeftStickHorizontal),
		ebiten.StandardGamepadAxisValue(id, ebiten.StandardGamepadAxisLeftStickVertical),
	)
	g.applyGamepadLook()

	// Left stick walks: right strafes, up (negative axis) is forward.
	mv.MoveX += lx
	mv.MoveZ += -ly

	mv.CrouchAxis = triggerValue(ebiten.StandardGamepadButtonValue(id, ebiten.StandardGamepadButtonFrontBottomLeft))
	mv.SprintAxis = triggerValue(ebiten.StandardGamepadButtonValue(id, ebiten.StandardGamepadButtonFrontBottomRight))
	if ebiten.IsStandardGamepadButtonPressed(id, ebiten.StandardGamepadButtonRightBottom) {
		mv.Jump = true
	}
}

func (g *Game) applyGamepadLook() {
	id, ok := g.activeGamepad()
	if !ok {
		return
	}
	rx, ry := stickDeadzone(
		ebiten.StandardGamepadAxisValue(id, ebiten.StandardGamepadAxisRightStickHorizontal),
		ebiten.StandardGamepadAxisValue(id, ebiten.StandardGamepadAxisRightStickVertical),
	)
	g.cam.Look(expo(rx)*padLookSpeed, expo(ry)*padLookSpeed)
}

// stickDeadzone applies a radial deadzone and rescales the remaining range to
// 0..1 so motion begins smoothly just past the deadzone rather than jumping.
func stickDeadzone(x, y float64) (float64, float64) {
	m := math.Hypot(x, y)
	if m <= padStickDeadzone {
		return 0, 0
	}
	s := (m - padStickDeadzone) / (1 - padStickDeadzone)
	if s > 1 {
		s = 1
	}
	s /= m
	return x * s, y * s
}

// triggerValue clamps a trigger's small resting value to 0 and rescales the rest
// to 0..1.
func triggerValue(v float64) float64 {
	if v <= padTriggerDeadzone {
		return 0
	}
	return (v - padTriggerDeadzone) / (1 - padTriggerDeadzone)
}

// expo applies a square response curve (preserving sign) for finer aiming near
// the stick's center while keeping full speed at full deflection.
func expo(v float64) float64 { return v * math.Abs(v) }

// checkReload polls the watched scene/player files (a few times a second) and
// rebuilds on change. A failed parse (e.g. caught mid-save) keeps the current
// scene and is retried on the next poll, so the app never crashes on a bad edit.
func (g *Game) checkReload() {
	if g.scenePath == "" && g.playerPath == "" && g.torch.srcPath == "" {
		return
	}
	// Poll ~4x/second rather than every frame; os.Stat is cheap but not free.
	g.reloadPoll++
	if g.reloadPoll < 15 {
		return
	}
	g.reloadPoll = 0

	if g.scenePath != "" && g.sceneDirty() {
		g.reloadScene() // refreshes the dep timestamps on success
	}
	if g.playerPath != "" {
		if mt, ok := fileModTime(g.playerPath); ok && mt.After(g.playerMod) {
			if g.reloadPlayer() {
				g.playerMod = mt
			}
		}
	}
	if reloaded, err := g.torch.ReloadIfDirty(g.sc); err != nil {
		g.setReloadMsg("torch reload FAILED: " + err.Error())
	} else if reloaded {
		g.setReloadMsg("torch reloaded")
	}
}

// sceneDirty reports whether any watched scene dependency file changed since it
// was last loaded.
func (g *Game) sceneDirty() bool {
	for p, mt := range g.sceneDeps {
		if cur, ok := fileModTime(p); ok && cur.After(mt) {
			return true
		}
	}
	return false
}

// reloadScene reloads the scene (and all its included files) and rebinds it,
// preserving the current camera pose and feature toggles. Returns false (keeping
// the old scene) if any file fails to parse; the dependency timestamps are only
// refreshed on success, so a bad edit is retried next poll.
func (g *Game) reloadScene() bool {
	sc, deps, err := sceneio.LoadDeps(g.scenePath)
	if err != nil {
		g.setReloadMsg("scene reload FAILED: " + err.Error())
		return false
	}
	var doorSnap []door.AgentSnap
	if g.doors != nil && g.sc != nil {
		doorSnap = g.doors.Snapshot(g.sc)
	}
	g.setScene(sc) // rebuilds the probe, re-bakes AO; pose/toggles unchanged
	g.applyPlayerConfig()
	if len(doorSnap) > 0 {
		g.doors.Restore(sc, doorSnap)
	}
	g.sceneDeps = depTimes(deps)
	g.setupAmbience()
	g.setReloadMsg("scene reloaded")
	if frametrace.Active() {
		frametrace.Mark("info", "scene reloaded")
		g.traceMeta()
	}
	return true
}

// reloadPlayer reloads the player-movement config. Returns false on parse error.
func (g *Game) reloadPlayer() bool {
	cfg, err := sceneio.LoadPlayer(g.playerPath)
	if err != nil {
		g.setReloadMsg("player reload FAILED: " + err.Error())
		return false
	}
	g.basePlayerCfg = cfg
	g.applyPlayerConfig()
	g.setReloadMsg("player config reloaded")
	return true
}

func (g *Game) applyPlayerConfig() {
	if g.sc == nil {
		g.cam.SetConfig(g.basePlayerCfg)
		g.bindPhysicsWorld()
		return
	}
	g.cam.SetConfig(camera.MergeConfig(g.basePlayerCfg, g.sc.PlayerMovement))
	g.bindPhysicsWorld()
}

func (g *Game) bindPhysicsWorld() {
	g.held = nil
	g.npcs.DetachPhysics()
	if g.jolt != nil {
		g.jolt.Destroy()
		g.jolt = nil
	}
	if g.sc == nil {
		return
	}
	cfg := g.cam.Config()
	if !cfg.JoltPhysics {
		g.cam.SetWorld(g.sc)
		return
	}
	w, err := joltphys.NewWorldFromScene(g.sc, g.cam.Pos, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "jolt physics: %v (using CPU collision)\n", err)
		g.cam.SetWorld(g.sc)
		return
	}
	g.jolt = w
	g.cam.SetWorld(w)
	if err := g.npcs.AttachPhysics(w.PhysicsSystem()); err != nil {
		fmt.Fprintf(os.Stderr, "npc ragdolls: %v\n", err)
	}
}

func (g *Game) syncJoltPlayer() {
	if g.jolt != nil {
		g.jolt.SyncPlayer(g.cam.Pos)
	}
}

func (g *Game) setReloadMsg(msg string) {
	g.reloadMsg = msg
	g.reloadMsgAt = time.Now()
}

// fileModTime returns the modification time of path, or ok=false if path is
// empty or cannot be stat'd.
func fileModTime(path string) (time.Time, bool) {
	if path == "" {
		return time.Time{}, false
	}
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

func (g *Game) handleCapture() {
	if !g.locked && inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonLeft) {
		ebiten.SetCursorMode(ebiten.CursorModeCaptured)
		g.prevCX, g.prevCY = ebiten.CursorPosition()
		g.locked = true
	}
	if g.locked && inpututil.IsKeyJustPressed(ebiten.KeyEscape) {
		ebiten.SetCursorMode(ebiten.CursorModeVisible)
		g.locked = false
	}
}

func (g *Game) handleToggles() {
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit1) {
		g.mirror = !g.mirror
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit2) {
		g.shadow = !g.shadow
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit3) {
		g.fiAuto = !g.fiAuto
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit4) {
		g.cam.NoClip = !g.cam.NoClip
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit5) {
		g.colorQuant = nextQuant(g.colorQuant)
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit6) {
		g.gbufView = (g.gbufView + 1) % len(gbufLabels)
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit7) {
		g.aaMode = (g.aaMode + 1) % aaModes
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit8) {
		// One traced bounce of indirect light. It took this binding from the
		// thin-glass ghost, which now stays on: the ghost is a look, and this
		// is the question of whether the renderer can afford GI at all.
		g.bounce = !g.bounce
		log.Printf("bounce: %s (%d ray(s)/hit, ambient kept %.2f, temporal %v, a-trous %d, half %v, blue %v, shadow-rr %.0f)",
			map[bool]string{true: "on", false: "off"}[g.bounce], g.bounceRays, g.bounceAmbient,
			g.bounceTemporal, g.bounceAtrous, g.bounceHalf, g.bounceBlue, g.bounceShadowRR)
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyL) {
		// Bounce-hit light sampling: one shadow ray per bounce hit for a light
		// picked by its contribution, against the per-light roulette. For
		// judging the noise it adds against the time it saves.
		g.bounceLS = !g.bounceLS
		log.Printf("bounce light sampling: %s", onOff(g.bounceLS))
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit9) {
		// Virtual point lights on/off. The set is generated once and attached or
		// detached, so the two states are the same lights and differ only in
		// whether the scene is carrying them.
		on, n := vpl.Toggle(g.sc)
		if n == 0 {
			log.Printf("vpl: nothing to toggle (no bounce found in this scene)")
		} else {
			log.Printf("vpl: %d virtual lights %s", n, map[bool]string{true: "on", false: "off"}[on])
		}
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyDigit0) {
		g.hudHidden = !g.hudHidden
		if g.hudHidden {
			g.hudSmooth.reset()
		}
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyQ) {
		g.spyglass.Toggle()
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyF) {
		g.torch.Toggle()
	}
	g.handleInspect()
	if inpututil.IsKeyJustPressed(ebiten.KeyH) {
		switch g.fpsCap {
		case 0:
			g.fpsCap = 60
		case 60:
			g.fpsCap = 30
		default:
			g.fpsCap = 0
		}
		g.nextTrace = time.Now() // re-arm the schedule so the change takes effect now
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyMinus) || inpututil.IsKeyJustPressed(ebiten.KeyLeftBracket) {
		if g.pixSize < 8 {
			g.pixSize++
		}
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyEqual) || inpututil.IsKeyJustPressed(ebiten.KeyRightBracket) {
		if g.pixSize > 1 {
			g.pixSize--
		}
	}
}

// shouldTrace reports whether this Draw should ray-trace a new frame, honoring
// the H-key FPS cap. It uses a fixed-step deadline (advanced by the cap
// interval, not reset to now) so the average trace rate stays exact without
// drift, and records the measured trace rate for the HUD.
func (g *Game) shouldTrace() bool {
	now := time.Now()
	if g.fpsCap <= 0 {
		g.recordTrace(now)
		return true
	}
	if g.nextTrace.IsZero() || !now.Before(g.nextTrace) {
		interval := time.Second / time.Duration(g.fpsCap)
		g.nextTrace = g.nextTrace.Add(interval)
		if g.nextTrace.Before(now) {
			// Fell behind (e.g. a slow frame or a just-changed cap); re-anchor.
			g.nextTrace = now.Add(interval)
		}
		g.recordTrace(now)
		return true
	}
	return false
}

// recordTrace updates the smoothed trace-rate estimate from the gap between
// successive traced frames.
func (g *Game) recordTrace(now time.Time) {
	if !g.lastTraceAt.IsZero() {
		if dt := now.Sub(g.lastTraceAt).Seconds(); dt > 0 {
			g.traceFPS = 1 / dt
		}
	}
	g.lastTraceAt = now
}

// Draw renders the scene into the framebuffer and blits it with the HUD.
func (g *Game) Draw(screen *ebiten.Image) {
	drawStart := time.Now()
	defer frametrace.Span("draw", "Draw")()
	traced := false
	var renderDur, uploadDur time.Duration
	if wl, ok := g.ren.(render.LiveWorkloadController); ok {
		wl.SetLiveWorkload(!g.hudHidden)
	}
	// Trace a new frame only when uncapped or the cap's deadline has arrived;
	// otherwise re-present the last traced frame so the GPU rests between traces.
	if g.fiHeld {
		// The real frame behind the interpolated one the last Draw presented.
		g.frame.WritePixels(g.buf)
		g.fiHeld = false
	} else if g.shouldTrace() {
		traced = true
		fi := g.updateFrameInterp()
		t0 := time.Now()
		g.ren.Render(g.buf, g.cam, g.view(), g.pixSize)
		t1 := time.Now()
		if fi != nil && g.fiActive && fi.InterpolatedFrame(g.fiBuf) {
			g.frame.WritePixels(g.fiBuf)
			g.fiHeld = true
		} else {
			g.frame.WritePixels(g.buf)
		}
		renderDur, uploadDur = t1.Sub(t0), time.Since(t1)
		frametrace.Add("draw", "Render", t0, renderDur)
		frametrace.Add("draw", "WritePixels", t1, uploadDur)
		frametrace.Counter("traced fps", g.traceFPS)
		g.traceCamera()
	}
	screen.DrawImage(g.frame, nil)

	// "0" hides the dev overlay for a clean view; the reload toast below still
	// shows so hot-reloads are confirmed while iterating on a scene.
	y := 4
	if !g.hudHidden {
		var gpuMS float64
		if prof, ok := g.ren.(render.PhaseTimingsProvider); ok {
			gpuMS = prof.LastPhaseTimings().GPU
		}
		smoothGPU, smoothFPS := g.hudSmooth.sample(gpuMS, g.traceFPS)
		hud := fmt.Sprintf("%s | %s",
			g.frameBudgetLine(smoothGPU, smoothFPS), g.statusLine())
		ebitenutil.DebugPrintAt(screen, hud, 4, y)
		y += 14
		if g.hudPos != "" {
			ebitenutil.DebugPrintAt(screen, g.hudPos, 4, y)
			y += 14
		}

		if wl, ok := g.ren.(render.GPUWorkloadProvider); ok {
			if w := wl.LastGPUWorkload(); w.Ready {
				line1, line2 := g.workloadHUD(w)
				ebitenutil.DebugPrintAt(screen, line1, 4, y)
				y += 14
				ebitenutil.DebugPrintAt(screen, line2, 4, y)
				y += 14
			}
		}
		ebitenutil.DebugPrintAt(screen, g.helpLine(), 4, g.rh-14)
		g.drawPassHUD(screen)
	}

	g.drawInteractHint(screen)
	g.drawNPCDebug(screen)
	g.drawFade(screen)

	// Briefly surface the result of a hot-reload (kept even when the HUD is off).
	if g.reloadMsg != "" && time.Since(g.reloadMsgAt) < 3*time.Second {
		ebitenutil.DebugPrintAt(screen, g.reloadMsg, 4, y)
	}

	if g.frameStats.on {
		var ph render.PhaseTimings
		if prof, ok := g.ren.(render.PhaseTimingsProvider); ok {
			ph = prof.LastPhaseTimings()
		}
		g.frameStats.draw(drawStart, time.Since(drawStart), traced, renderDur, uploadDur, ph)
	}
}

// Frame interpolation switches on above fiOnMS of GPU time per traced frame
// and off below fiOffMS. While it is on, every other Draw presents a held
// frame instead of tracing, so the traced rate is at most half the display's
// -- 30 at 60 Hz. It switches on as soon as tracing falls below 60 fps, so a
// dipping frame rate presents a steady 60; the cost is that a ~50 fps scene
// becomes 30 real and 30 interpolated frames, slower to respond to input.
// (An earlier 28 ms threshold only engaged below about 35 fps.) The gap keeps
// a rate hovering at the threshold from flipping every few frames.
const (
	fiOnMS  = 28.0
	fiOffMS = 24.0
)

// updateFrameInterp decides whether the frame about to be traced is
// interpolated, and tells the renderer. Nil when the renderer cannot.
func (g *Game) updateFrameInterp() render.FrameInterpolator {
	fi, ok := g.ren.(render.FrameInterpolator)
	if !ok {
		return nil
	}
	if prof, ok := g.ren.(render.PhaseTimingsProvider); ok {
		if ms := prof.LastPhaseTimings().GPU; ms > 0 {
			if g.fiGPU == 0 {
				g.fiGPU = ms
			}
			g.fiGPU += (ms - g.fiGPU) * 0.1
		}
	}
	switch {
	case !g.fiAuto:
		g.fiActive = false
	case g.fiGPU > fiOnMS:
		g.fiActive = true
	case g.fiGPU < fiOffMS:
		g.fiActive = false
	}
	g.fiSupported = fi.SetFrameInterpolation(g.fiActive)
	if !g.fiSupported {
		g.fiActive = false
		return nil
	}
	if len(g.fiBuf) != len(g.buf) {
		g.fiBuf = make([]byte, len(g.buf))
	}
	return fi
}

func (g *Game) frameBudgetLine(gpuMS, fps float64) string {
	return render.FormatFrameBudget(gpuMS, fps, g.fpsCap)
}

func (g *Game) workloadHUD(w render.GPUWorkload) (string, string) {
	return render.FormatWorkloadHUD(w)
}

// backendName reports the active renderer's backend label for the HUD.
func (g *Game) backendName() string {
	if b, ok := g.ren.(render.BackendNamer); ok {
		return b.BackendName()
	}
	return "gpu"
}

func (g *Game) statusLine() string {
	if g.locked {
		return fmt.Sprintf("AA[7]:%s mirror[1]:%s shadow[2]:%s FI[3]:%s noclip[4]:%s color[5]:%s gbuf[6]:%s npc[N]:%s bounce[8]:%s ls[L]:%s vpl[9]:%s px[-/+]:%d fps[H]:%s  HUD[0]  ESC release",
			aaLabel(g.aaMode), onOff(g.mirror), onOff(g.shadow), fiLabel(g.fiAuto, g.fiActive, g.fiSupported), onOff(g.cam.NoClip), quantLabel(g.colorQuant), gbufLabels[g.gbufView], onOff(g.npcDebug), bounceLabel(g.bounce, g.bounceRays, g.bounceTemporal), onOff(g.bounceLS), onOff(vpl.Active(g.sc)), g.pixSize, capLabel(g.fpsCap))
	}
	return "click to capture mouse"
}

func (g *Game) helpLine() string {
	return "WASD/arrows move   mouse look   Space jump   Shift sprint   C crouch   E/X use   F torch   Q spyglass   I inspect (log include tree)   6 G-buffer   N NPC debug   P pose dump+report   G GPU passes   T record trace   pad: sticks move/look, triggers crouch/run, A jump, X use"
}

// The anti-aliasing key 7 cycles through: the adaptive edge supersampling,
// MetalFX's temporal scaler at 1:1 (pure Metal only; elsewhere it renders
// without AA), and none.
const (
	aaOwn = iota
	aaMetalFX
	aaOff
	aaModes
)

// aaModeFromEnv: the startup AA. MetalFX on the pure-Metal backend (the
// default since 2026-10-26), the adaptive AA elsewhere, where MetalFX AA
// would render without any. RAYTRACER_AA=own, mfx or off picks one;
// RAYTRACER_AA_SPATIAL=0 starts with AA off, as before.
func aaModeFromEnv(pure bool) int {
	switch os.Getenv("RAYTRACER_AA") {
	case "mfx":
		return aaMetalFX
	case "own":
		return aaOwn
	case "off":
		return aaOff
	}
	if envInt("RAYTRACER_AA_SPATIAL", 1, 0, 1) == 0 {
		return aaOff
	}
	if pure {
		return aaMetalFX
	}
	return aaOwn
}

// isPureMetal reports whether ren is the pure-Metal backend, the only one
// with MetalFX AA.
func isPureMetal(ren render.Renderer) bool {
	b, ok := ren.(render.BackendNamer)
	return ok && b.BackendName() == "puremetal"
}

func aaLabel(m int) string {
	switch m {
	case aaOwn:
		return "own"
	case aaMetalFX:
		return "mfx"
	}
	return "off"
}

// gbufLabels names the G-buffer views key 6 cycles through, in
// View.GBufferView's order (pure Metal only).
var gbufLabels = []string{"off", "albedo", "normal", "depth", "motion"}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// bounceLabel shows the ray count alongside the state, because the count is the
// whole cost of the feature and it is set from the environment rather than here.
func bounceLabel(on bool, rays int, denoised bool) string {
	if !on {
		return "off"
	}
	if denoised {
		return fmt.Sprintf("%dr+dn", rays)
	}
	return fmt.Sprintf("%dr", rays)
}

func boolInt(on bool, v int) int {
	if !on {
		return 0
	}
	return v
}

// fiLabel: off, or auto with whether it is interpolating right now.
func fiLabel(auto, active, supported bool) string {
	switch {
	case !supported:
		return "n/a"
	case !auto:
		return "off"
	case active:
		return "auto(on)"
	}
	return "auto"
}

// envInt reads an integer knob, clamped to [lo, hi]. An unset or unparseable
// value takes the default silently; a value out of range is clamped and said
// so, because a silently clamped ray budget would misreport every measurement
// taken with it.
func envInt(name string, def, lo, hi int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		log.Printf("%s=%q: not an integer; using %d", name, raw, def)
		return def
	}
	if v < lo || v > hi {
		c := min(max(v, lo), hi)
		log.Printf("%s=%d out of range [%d, %d]; using %d", name, v, lo, hi, c)
		return c
	}
	return v
}

func envFloat(name string, def, lo, hi float64) float64 {
	raw := os.Getenv(name)
	if raw == "" {
		return def
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		log.Printf("%s=%q: not a number; using %g", name, raw, def)
		return def
	}
	if v < lo || v > hi {
		c := math.Min(math.Max(v, lo), hi)
		log.Printf("%s=%g out of range [%g, %g]; using %g", name, v, lo, hi, c)
		return c
	}
	return v
}

// quantCycle is the order key 5 steps through. 3 (raw RGB) is omitted: it is
// portal capture's internal mode, not a look.
var quantCycle = [...]uint32{0, 1, 2, 4}

func nextQuant(q uint32) uint32 {
	for i, v := range quantCycle {
		if v == q {
			return quantCycle[(i+1)%len(quantCycle)]
		}
	}
	return quantCycle[0]
}

func quantLabel(q uint32) string {
	switch q {
	case 0:
		return "8bit"
	case 1:
		return "15bit"
	case 2:
		return "crush"
	case 4:
		return "grain"
	default:
		return "?"
	}
}

func capLabel(cap int) string {
	if cap <= 0 {
		return "off"
	}
	return fmt.Sprintf("%d", cap)
}

// Layout fixes the logical screen to the internal render resolution; Ebiten
// scales it to the window for us.
func (g *Game) Layout(outsideWidth, outsideHeight int) (int, int) {
	return g.rw, g.rh
}
