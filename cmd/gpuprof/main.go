// Command gpuprof benchmarks the WebGPU renderer headlessly: per-frame phase
// breakdown (pack / upload / GPU / readback), optional GPU shader counters,
// and a feature ablation matrix.
//
// Usage:
//
//	go run ./cmd/gpuprof -scene scenes/outdoors-night-villa.toml
//	go run ./cmd/gpuprof -scene scenes/outdoors-night-villa.toml -profile
//	go run ./cmd/gpuprof -scene scenes/indoor-outdoor.toml -warmup 5 -frames 30
package main

import (
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"strings"
	"time"

	"raytracer/internal/camera"
	"raytracer/internal/door"
	"raytracer/internal/metal"
	"raytracer/internal/probe"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
	"raytracer/internal/webgpu"
)

// Defaults mirror the shipping app so a profile run measures the workload the
// player actually sees. main.go renders at 512x320, and app.go builds its
// render.View with MaxBounceDepth 4 and adaptiveAA on. Profiling against
// anything cheaper (the old 400x250 / depth-2 / AA-off defaults) understates
// glass-heavy scenes badly: bounce depth drives the ray tree exponentially, so
// depth 2 hid most of the cost this tool exists to find.
const (
	defaultRenderW     = 512
	defaultRenderH     = 320
	defaultBounceDepth = 4
)

func main() {
	scenePath := flag.String("scene", "scenes/manhattan_city_block.toml", "TOML scene to profile")
	width := flag.Int("w", defaultRenderW, "render width")
	height := flag.Int("h", defaultRenderH, "render height")
	yawDeg := flag.Float64("yaw-deg", 0, "override camera yaw in degrees")
	pitchDeg := flag.Float64("pitch-deg", 0, "override camera pitch in degrees")
	camX := flag.Float64("cam-x", 0, "override camera X (0 = scene default)")
	camY := flag.Float64("cam-y", 0, "override camera Y (0 = scene default)")
	camZ := flag.Float64("cam-z", 0, "override camera Z (0 = scene default)")
	useMetal := flag.Bool("metal", false, "render with internal/metal (Apple ray-tracing acceleration structures)")
	usePure := flag.Bool("puremetal", false, "render with the pure-Metal backend (hand-written MSL, bindless)")
	cpuMs := flag.Float64("cpu-ms", 0, "with -metal/-puremetal: simulated game-loop CPU time between frames, ms")
	pipelined := flag.Bool("pipelined", false, "with -metal/-puremetal: one frame in flight, as the game runs")
	metalFXQuarter := flag.Bool("metalfx-bounce-quarter", false, "with -puremetal: the bounce gathered at quarter resolution and denoised by MetalFX in place of its SVGF filters (the app's default)")
	warmup := flag.Int("warmup", 3, "frames to discard before measuring")
	frames := flag.Int("frames", 20, "measured frames per configuration")
	ablate := flag.Bool("ablate", true, "run the feature ablation matrix after the baseline")
	profile := flag.Bool("profile", false, "collect GPU shader workload counters (one profiled frame)")
	dump := flag.String("dump", "", "write the final RGBA frame buffer to this file (for A/B pixel diffs)")
	flag.IntVar(&primeFrames, "prime", 0, "with -metal/-puremetal and -cam-vel/-cam-yaw-vel: frames rendered standing still at the start of the path first, so the motion starts from converged history rather than a cold start")
	flag.IntVar(&holdFrames, "hold", 0, "with -metal/-puremetal and -cam-vel/-cam-yaw-vel: the last N timed frames stand still at the -cam pose, so -dump-seq shows how the picture settles after moving")
	flag.IntVar(&bounceOnAt, "bounce-on-at", 0, "with -metal/-puremetal: bounce off until this frame of the timed loop, then -bounce rays -- the app's key 8, which starts off")
	flag.IntVar(&stepShadow, "step-shadow", 0, "with -metal/-puremetal: toggle shadows at this frame of the timed loop -- a sudden lighting change, for measuring how fast temporal filters catch up")
	shadowFlag := flag.Bool("shadow", true, "cast shadow rays (key 2)")
	flag.Float64Var(&timeStep, "time-step", 0, "with -metal/-puremetal: advance the animation clock by this many seconds per frame (drifting clouds, flames), as the app does")
	flag.BoolVar(&fiDump, "fi", false, "with -puremetal: MetalFX frame interpolation on; -dump also writes <dump>-fi.rgba (halfway between the last two frames), and -dump-seq <dump>-NN-fi.rgba before each frame")
	flag.IntVar(&dumpSeq, "dump-seq", 0, "with -metal/-puremetal and -dump: also write the last N frames as <dump>-NN.rgba (frame-to-frame flicker is invisible in one frame)")
	camVel := flag.String("cam-vel", "", "camera translation per frame as x,y,z (world units); the -cam-* pose is the END of the path")
	camYawVel := flag.Float64("cam-yaw-vel", 0, "camera yaw per frame in degrees; the -yaw-deg pose is the END of the path")
	mountains := flag.Bool("mountains", false, "use mountain-view camera preset (yaw=0°, villa valley view)")
	aa := flag.Bool("aa", true, "enable adaptive anti-aliasing (two-pass), as the app does")
	quant := flag.Uint("quant", 1, "color mode: 0 = 8-bit dither, 1 = 15-bit, 2 = crush, 3 = raw, 4 = path-tracer grain")
	depth := flag.Uint("depth", defaultBounceDepth, "max mirror/glass bounce depth (app uses 4; 0 = shader default of 2)")
	clock := flag.Float64("time", 0, "animation clock in seconds (campfire sub-lights, flames, water ripples)")
	bounce := flag.Int("bounce", 0, "traced indirect rays per primary diffuse hit (0 = off, as key 8 off)")
	bounceAmb := flag.Float64("bounce-ambient", 0, "share of the ambient constant kept while -bounce is on")
	bounceTemporal := flag.Bool("bounce-temporal", true, "accumulate the indirect term across frames (reprojected)")
	bounceAtrous := flag.Int("bounce-atrous", 3, "edge-avoiding wavelet passes over the indirect term, 0..4")
	bounceBlue := flag.Bool("bounce-blue", true, "low-discrepancy bounce direction sampler instead of white noise")
	bounceHalf := flag.Bool("bounce-half", true, "gather the hemisphere on half the pixels per frame (inverting checkerboard)")
	bounceHalfTile := flag.Bool("bounce-half-tile", true, "half rate at 8x8 workgroup granularity instead of per pixel")
	bounceHistNearest := flag.Bool("bounce-hist-nearest", false, "nearest-tap history fetch instead of bilinear (A/B)")
	bounceMinify := flag.Bool("bounce-minify", false, "discount reprojected history by how badly the fetch undersampled it")
	bounceVelHist := flag.Bool("bounce-vel-history", true, "shorten the running mean while the camera moves")
	bounceCoherent := flag.Bool("bounce-coherent", true, "rotate the bounce sampler per tile (coherent rays) instead of per pixel")
	bounceSpread := flag.Float64("bounce-spread", 0.15, "fraction of the per-pixel rotation kept inside a coherent tile")
	bounceTile := flag.Float64("bounce-tile", 4, "coherent sampling tile edge in pixels (0 = shader default)")
	bounceNoDemod := flag.Bool("bounce-no-demod", false, "filter albedo-modulated radiance, as before demodulation (A/B)")
	bounceLS := flag.Bool("bounce-ls", true, "with -puremetal: one sampled shadow ray per bounce hit instead of the per-light roulette (key L in the app; RT_BOUNCE_LS=0 forces it off)")
	bounceGlass := flag.Bool("bounce-glass", false, "with -puremetal: the first diffuse surface behind clear glass gets the bounce, as if seen directly (RAYTRACER_BOUNCE_GLASS in the app)")
	bounceAdapt := flag.Bool("bounce-adapt", true, "extra bounce rays where the previous frustum had no history")
	bounceReuse := flag.Bool("bounce-reuse", false, "seed disoccluded pixels from a converged neighbour")
	bounceClamp := flag.Float64("bounce-clamp", render.DefaultBounceClamp, "neighbourhood clamp width in standard deviations (0 = off)")
	bounceShadowRR := flag.Float64("bounce-shadow-rr", render.DefaultBounceShadowRR, "display levels above which a bounce hit always traces a light's shadow ray (0 = trace every one)")
	doorsOpen := flag.Bool("doors-open", false, "open every [[door]] fully before rendering")
	flag.StringVar(&abEnv, "ab-env", "", "with -metal/-puremetal: NAME=v1,v2 -- time -frames frames per value of an environment switch the renderer reads per frame (e.g. RT_SHADOW_REUSE=0,1), interleaved for -ab-rounds rounds in one process")
	flag.IntVar(&abRounds, "ab-rounds", 5, "with -ab-env: rounds")
	flag.IntVar(&doorToggleAt, "door-toggle-at", 0, "with -metal/-puremetal: toggle every [[door]] at this frame of the timed loop and animate it as the app does (a shadow sweeping across a floor)")
	flag.Parse()

	renderW, renderH := *width, *height
	if renderW <= 0 || renderH <= 0 {
		log.Fatalf("invalid render size %dx%d", renderW, renderH)
	}

	sc, err := sceneio.Load(*scenePath)
	if err != nil {
		log.Fatal(err)
	}
	if doorToggleAt > 0 {
		doorScene, doorMgr = sc, door.NewManager()
		if err := doorMgr.Instantiate(sc); err != nil {
			log.Fatal(err)
		}
		if *doorsOpen {
			toggleDoors()
			for i := 0; i < 600; i++ {
				stepDoors()
			}
		}
	} else if *doorsOpen {
		if err := door.OpenAll(sc); err != nil {
			log.Fatal(err)
		}
	}
	cam := camera.New()
	camLabel := "default camera"
	if sc.Start.Set {
		cam.Pos, cam.Yaw, cam.Pitch = sc.Start.Pos, sc.Start.Yaw, sc.Start.Pitch
		camLabel = fmt.Sprintf("scene camera (yaw=%.0f° pitch=%.1f°)", sc.Start.Yaw*180/math.Pi, sc.Start.Pitch*180/math.Pi)
	}
	if *mountains {
		cam.Yaw = 0
		cam.Pitch = 0.04
		camLabel = "mountain view preset (yaw=0° pitch=2.3°)"
	}
	if flagPassed("yaw-deg") {
		cam.Yaw = *yawDeg * math.Pi / 180
	}
	if flagPassed("pitch-deg") {
		cam.Pitch = *pitchDeg * math.Pi / 180
	}
	if flagPassed("cam-x") || flagPassed("cam-y") || flagPassed("cam-z") {
		if flagPassed("cam-x") {
			cam.Pos.X = *camX
		}
		if flagPassed("cam-y") {
			cam.Pos.Y = *camY
		}
		if flagPassed("cam-z") {
			cam.Pos.Z = *camZ
		}
		camLabel = fmt.Sprintf("pos=[%.1f,%.1f,%.1f] yaw=%.0f° pitch=%.1f°",
			cam.Pos.X, cam.Pos.Y, cam.Pos.Z, cam.Yaw*180/math.Pi, cam.Pitch*180/math.Pi)
	}
	if flagPassed("yaw-deg") || flagPassed("pitch-deg") {
		camLabel = fmt.Sprintf("yaw=%.0f° pitch=%.1f°", cam.Yaw*180/math.Pi, cam.Pitch*180/math.Pi)
	}

	r, err := webgpu.New(renderW, renderH)
	if err != nil {
		log.Fatalf("webgpu unavailable: %v", err)
	}
	defer r.Release()

	pb := probe.New(sc)
	aoData, aoOK := pb.BakeAO()
	giMin, giMax, giOK := pb.LitBounds()
	view := &render.View{
		Scene:             sc,
		Time:              *clock,
		Shadow:            *shadowFlag,
		Mirror:            true,
		AO:                true,
		AOData:            aoData,
		AOok:              aoOK,
		GIMin:             giMin,
		GIMax:             giMax,
		GIBoundsOK:        giOK,
		AdaptiveAA:        *aa,
		ColorQuant:        uint32(*quant),
		BounceRays:        *bounce,
		BounceAmbient:     *bounceAmb,
		BounceTemporal:    *bounceTemporal,
		BounceAtrous:      *bounceAtrous,
		BounceShadowRR:    *bounceShadowRR,
		BounceClamp:       *bounceClamp,
		BounceReuse:       *bounceReuse,
		BounceAdapt:       *bounceAdapt,
		BounceNoDemod:     *bounceNoDemod,
		BounceGlass:       *bounceGlass,
		BounceLightSample: *bounceLS,
		BounceCoherent:    *bounceCoherent,
		BounceTile:        *bounceTile,
		BounceSpread:      *bounceSpread,
		BounceMinify:      *bounceMinify,
		BounceVelHistory:  *bounceVelHist,
		BounceHistNearest: *bounceHistNearest,
		BounceBlueNoise:   *bounceBlue,
		BounceHalf:        *bounceHalf,
		BounceHalfTile:    *bounceHalfTile,
		MaxBounceDepth:    uint32(*depth),
	}

	buf := make([]byte, renderW*renderH*4)

	if *useMetal || *usePure {
		view.MetalFXBounceQuarter = *metalFXQuarter
		metalProfile = *profile
		runMetal(renderW, renderH, cam, view, buf, *dump, *warmup, *frames, *usePure,
			parseMotion(*camVel, *camYawVel), *pipelined, time.Duration(*cpuMs*float64(time.Millisecond)))
		return
	}

	fmt.Printf("GPU profile: %s  (%dx%d)  %s\n", *scenePath, renderW, renderH, camLabel)
	fmt.Printf("  bounce depth %d, adaptive AA %v%s\n\n", *depth, *aa, appConfigNote(renderW, renderH, *depth, *aa))
	printSceneContext(sc)

	motion := parseMotion(*camVel, *camYawVel)
	if !motion.still() {
		fmt.Printf("  camera motion: %+.3f,%+.3f,%+.3f per frame, yaw %+.2f deg/frame"+
			"  (arriving at the -cam pose on the last frame)\n\n",
			motion.vel.X, motion.vel.Y, motion.vel.Z, *camYawVel)
	}

	// Baseline at the configured camera.
	base := bench(r, buf, cam, view, *warmup, *frames, false, motion)
	printTiming("baseline", base)

	if *dump != "" {
		// With motion, bench's last frame is the one that arrived at the target
		// pose carrying whatever history the path left behind -- which is the
		// whole measurement. Re-rendering would give it a free still frame to
		// re-converge in and hide exactly what we came to see.
		if motion.still() {
			r.Render(buf, cam, view, 1)
		}
		if err := os.WriteFile(*dump, buf, 0o644); err != nil {
			log.Fatalf("dump frame: %v", err)
		}
		fmt.Printf("dumped frame to %s (%d bytes)\n", *dump, len(buf))
	}

	if *profile {
		fmt.Println()
		fmt.Println("Shader counters (single profiled frame, counters add ~5-15%% GPU overhead):")
		fmt.Println()
		r.SetProfiling(true)
		// Walk the same path the timing run did. A still frame appended after a
		// moving sequence reprojects perfectly and reports no disocclusion at
		// all, which is the opposite of what the counters are being asked.
		pstep, prestore := motion.rewind(cam, *warmup+1)
		for i := 0; i < *warmup; i++ {
			r.Render(buf, cam, view, 1)
			pstep()
		}
		r.Render(buf, cam, view, 1)
		prestore()
		r.SetProfiling(false)
		t := r.LastTiming()
		fmt.Print(webgpu.FormatGPUProfile(r.LastGPUProfile(), float64(t.GPU)/float64(time.Millisecond)))
	}

	if *ablate {
		fmt.Println()
		fmt.Println("Feature ablation (same camera, toggling one option at a time):")
		fmt.Println()
		fmt.Printf("%-22s  %6s  %6s  %6s  %6s  %6s  %6s\n",
			"config", "pack", "upload", "gpu", "read", "total", "fps")
		fmt.Println(strings.Repeat("-", 72))

		configs := []struct {
			name                   string
			mirror, shadow, aoFlag bool
		}{
			{"all on", true, true, true},
			{"mirror off", false, true, true},
			{"shadow off", true, false, true},
			{"AO off", true, true, false},
			{"all off", false, false, false},
		}
		for _, c := range configs {
			view.Mirror, view.Shadow, view.AO = c.mirror, c.shadow, c.aoFlag
			t := bench(r, buf, cam, view, *warmup, *frames, false, motion)
			fmt.Printf("%-22s  %5.1fms %5.1fms %5.1fms %5.1fms %5.1fms %6.0f\n",
				c.name,
				ms(t.Pack), ms(t.Upload), ms(t.GPU), ms(t.Readback), ms(t.Total),
				1000.0/ms(t.Total))
		}
	}

	// Restore defaults and print scene-size context from the last frame.
	view.Mirror, view.Shadow, view.AO = true, true, true
	r.Render(buf, cam, view, 1)
	last := r.LastTiming()
	fmt.Println()
	fmt.Printf("Scene on GPU: %d prims, %d blockers, %d BVH nodes, %d holes\n",
		last.Prims, last.Blockers, last.BVHNodes, last.Holes)
	fmt.Println()
	printNotes()
}

func printSceneContext(s *scene.Scene) {
	if s == nil {
		return
	}
	if cat := s.Instancing(); cat != nil && len(cat.Placements) > 0 {
		fmt.Printf("Instancing: %d placements, %d templates", len(cat.Placements), len(cat.Templates))
		if s.HasInstancing() {
			fmt.Print(" (GPU TLAS/BLAS)")
		}
		fmt.Println()
	}
	if n := len(s.Terrains); n > 0 {
		fmt.Printf("Terrain: %d volume(s)\n", n)
	}
	fmt.Println()
}

// appConfigNote flags a run that no longer matches the shipping app, so numbers
// from a deliberately cheapened config are never mistaken for player-visible
// frame times.
func appConfigNote(w, h int, depth uint, aa bool) string {
	if w == defaultRenderW && h == defaultRenderH && depth == defaultBounceDepth && aa {
		return "  (matches the app)"
	}
	return fmt.Sprintf("  (app renders %dx%d at depth %d with AA on)",
		defaultRenderW, defaultRenderH, defaultBounceDepth)
}

// camMotion walks the camera between frames so temporal reprojection is
// actually exercised. A fixed camera is the one case that hides ghosting
// entirely, which is why every number measured before this existed was blind
// to it.
//
// The authored -cam-* pose is the *end* of the path rather than the start, so a
// still render at the same flags lands on the same pose and the two are
// directly comparable: what separates them is what the temporal filter dragged
// along behind it.
type camMotion struct {
	vel    vec.V
	yawVel float64 // radians per frame
}

func (m camMotion) still() bool { return m.vel == (vec.V{}) && m.yawVel == 0 }

func parseMotion(vel string, yawDegPerFrame float64) camMotion {
	m := camMotion{yawVel: yawDegPerFrame * math.Pi / 180}
	if vel != "" {
		if _, err := fmt.Sscanf(vel, "%f,%f,%f", &m.vel.X, &m.vel.Y, &m.vel.Z); err != nil {
			log.Fatalf("-cam-vel %q: want x,y,z", vel)
		}
	}
	return m
}

// rewind backs the camera up so that frame n-1 lands on the authored pose, and
// returns the per-frame step plus a restore for the caller (the ablation matrix
// runs bench repeatedly and must start each run from the same place).
func (m camMotion) rewind(cam *camera.Camera, n int) (step, restore func()) {
	pos, yaw := cam.Pos, cam.Yaw
	restore = func() { cam.Pos, cam.Yaw = pos, yaw }
	if m.still() || n <= 1 {
		return func() {}, restore
	}
	k := float64(n - 1)
	cam.Pos = pos.Sub(m.vel.Scale(k))
	cam.Yaw = yaw - m.yawVel*k
	return func() {
		cam.Pos = cam.Pos.Add(m.vel)
		cam.Yaw += m.yawVel
	}, restore
}

func bench(r *webgpu.Renderer, buf []byte, cam *camera.Camera, view *render.View, warmup, n int, profile bool, motion camMotion) webgpu.FrameTiming {
	r.SetProfiling(profile)
	step, restore := motion.rewind(cam, warmup+n)
	defer restore()
	for i := 0; i < warmup; i++ {
		r.Render(buf, cam, view, 1)
		step()
	}
	var acc webgpu.FrameTiming
	for i := 0; i < n; i++ {
		r.Render(buf, cam, view, 1)
		if i < n-1 {
			step()
		}
		t := r.LastTiming()
		acc.Pack += t.Pack
		acc.Upload += t.Upload
		acc.GPU += t.GPU
		acc.Readback += t.Readback
		acc.Total += t.Total
		acc.Prims = t.Prims
		acc.Blockers = t.Blockers
		acc.BVHNodes = t.BVHNodes
		acc.Holes = t.Holes
	}
	r.SetProfiling(false)
	d := float64(n)
	return webgpu.FrameTiming{
		Pack:     time.Duration(float64(acc.Pack) / d),
		Upload:   time.Duration(float64(acc.Upload) / d),
		GPU:      time.Duration(float64(acc.GPU) / d),
		Readback: time.Duration(float64(acc.Readback) / d),
		Total:    time.Duration(float64(acc.Total) / d),
		Prims:    acc.Prims,
		Blockers: acc.Blockers,
		BVHNodes: acc.BVHNodes,
		Holes:    acc.Holes,
	}
}

func printTiming(label string, t webgpu.FrameTiming) {
	fmt.Printf("%s\n", label)
	fmt.Printf("  pack     %5.1f ms  (CPU: scene pack + BVH build)\n", ms(t.Pack))
	fmt.Printf("  upload   %5.1f ms  (CPU: WriteBuffer every frame)\n", ms(t.Upload))
	fmt.Printf("  gpu      %5.1f ms  (compute dispatch, wall until idle)\n", ms(t.GPU))
	fmt.Printf("  readback %5.1f ms  (map + copy output buffer)\n", ms(t.Readback))
	fmt.Printf("  total    %5.1f ms  (~%.0f fps)\n", ms(t.Total), 1000.0/ms(t.Total))
	fmt.Printf("  scene: %d prims, %d blockers, %d BVH nodes, %d holes\n",
		t.Prims, t.Blockers, t.BVHNodes, t.Holes)
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func flagPassed(name string) bool {
	found := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func printNotes() {
	fmt.Fprintln(os.Stderr, "Notes:")
	fmt.Fprintln(os.Stderr, "  • GPU time is wall-clock until the device is idle (Poll), so it includes")
	fmt.Fprintln(os.Stderr, "    the compute pass but not overlapped presentation.")
	fmt.Fprintln(os.Stderr, "  • Pack+Upload are near-zero for static scenes: the scene cache packs and")
	fmt.Fprintln(os.Stderr, "    uploads geometry once and re-sends only when the scene changes.")
	fmt.Fprintln(os.Stderr, "  • Use -profile for shader workload counters; -mountains for the slow villa view.")
	fmt.Fprintln(os.Stderr, "  • In-game HUD [0]: gpu ms budget + live workload counters (paths/shadows/terrain/bounces).")
}

// runMetal renders the same view through internal/metal. It exists so the two
// backends can be compared on one command line: same scene, same camera, same
// packer, and only the traversal differs.
// dumpSeq is -dump-seq: how many trailing frames runMetal writes one by one.
var dumpSeq int

// fiDump is -fi: frame interpolation on, and its frames dumped too.
var fiDump bool

// timeStep is -time-step: seconds the animation clock advances per frame.
var timeStep float64

// stepShadow is -step-shadow: the timed frame at which shadows are toggled.
var stepShadow int

// primeFrames is -prime: still frames at the path's start before the warm-up.
var primeFrames int

// holdFrames is -hold: timed frames at the end with the camera standing still.
var holdFrames int

// bounceOnAt is -bounce-on-at: the timed frame at which the bounce comes on.
var bounceOnAt int

// abEnv and abRounds are -ab-env and -ab-rounds: an in-process A/B over an
// environment switch the renderer reads every frame.
var (
	abEnv    string
	abRounds int
)

// abSettle frames run before each timed block, unmeasured, so a variant that
// keeps history across frames starts the block with it.
const abSettle = 5

// runAB times -frames frames per variant of abEnv, alternating which goes
// first each round, and reports each block's shadow rays from one extra
// profiled frame, all in this process: a new process recompiles every
// pipeline (most of a minute), which is what made one process per sample
// unaffordable. Each block walks the same camera path to the same pose.
func runAB(mr *metal.Renderer, buf []byte, cam *camera.Camera, view *render.View, frames int, motion camMotion, pipelined bool) {
	name, list, ok := strings.Cut(abEnv, "=")
	vals := strings.Split(list, ",")
	if !ok || name == "" || len(vals) < 2 {
		log.Fatalf("-ab-env %q: want NAME=v1,v2[,...]", abEnv)
	}
	sums := make([]time.Duration, len(vals))
	for r := 0; r < abRounds; r++ {
		for k := range vals {
			vi := (k + r) % len(vals)
			os.Setenv(name, vals[vi])
			step, restore := motion.rewind(cam, abSettle+frames)
			for i := 0; i < abSettle; i++ {
				mr.Render(buf, cam, view, 1)
				view.Time += timeStep
				step()
			}
			mr.SetPipelined(pipelined)
			t0 := time.Now()
			for i := 0; i < frames; i++ {
				mr.Render(buf, cam, view, 1)
				view.Time += timeStep
				if i < frames-1 {
					step()
				}
			}
			mr.SetPipelined(false)
			d := time.Since(t0) / time.Duration(frames)
			// One untimed, profiled frame at the block's last pose: its shadow
			// ray count shows each round that the switch actually took effect.
			mr.SetProfiling(true)
			mr.Render(buf, cam, view, 1)
			mr.SetProfiling(false)
			rays := mr.LastGPUProfile().ShadowRays
			restore()
			sums[vi] += d
			fmt.Printf("ab %d %s=%-6s %5.2f ms  (%d shadow rays)\n", r+1, name, vals[vi], float64(d.Microseconds())/1000, rays)
		}
	}
	for i, v := range vals {
		fmt.Printf("ab mean %s=%-6s %5.2f ms over %d rounds\n", name, v,
			float64((sums[i] / time.Duration(abRounds)).Microseconds())/1000, abRounds)
	}
}

// metalProfile is -profile on the Metal path: the last timed frame is
// profiled and its shadow rays reported.
var metalProfile bool

// doorToggleAt is -door-toggle-at: the timed frame at which every door is
// toggled. doorMgr animates them from then on, one 60 Hz step per frame.
var (
	doorToggleAt int
	doorMgr      *door.Manager
	doorScene    *scene.Scene
)

// doorFar is where the doors are told the player stands: as door.OpenAll does,
// far below, so both-way doors pick a side and none waits on the player.
var doorFar = vec.New(0, -1e6, 0)

func toggleDoors() {
	for _, ds := range doorScene.DoorSpecs {
		doorMgr.Toggle(doorScene, ds.ID, doorFar)
	}
}

func stepDoors() {
	if doorMgr != nil {
		doorMgr.Update(doorScene, doorFar, doorFar.Y, doorFar.Y, 1.0/60.0)
	}
}

func runMetal(renderW, renderH int, cam *camera.Camera, view *render.View, buf []byte, dump string, warmup, frames int, pure bool, motion camMotion, pipelined bool, cpu time.Duration) {
	newR, label := metal.New, "metal"
	if pure {
		newR, label = metal.NewPure, "puremetal"
	}
	mr, err := newR(renderW, renderH)
	if err != nil {
		log.Fatalf("metal unavailable: %v", err)
	}
	defer mr.Release()
	if fiDump && !mr.SetFrameInterpolation(true) {
		log.Fatalf("-fi: frame interpolation unavailable (needs -puremetal and MetalFX)")
	}
	fiBuf := make([]byte, len(buf))
	writeFI := func(name string) {
		if !fiDump {
			return
		}
		if !mr.InterpolatedFrame(fiBuf) {
			log.Printf("-fi: no interpolated frame for %s", name)
			return
		}
		if err := os.WriteFile(name, fiBuf, 0o644); err != nil {
			log.Fatalf("-fi: %v", err)
		}
	}

	// Same walk as bench: with -cam-vel the camera moves every frame and
	// arrives at the -cam pose on the last one, which is the frame dumped.
	hold := min(max(holdFrames, 0), frames-1)
	step, restore := motion.rewind(cam, warmup+frames-hold)
	defer restore()
	bounceRays := view.BounceRays
	if bounceOnAt > 0 {
		view.BounceRays = 0
	}
	for i := 0; i < primeFrames; i++ {
		mr.Render(buf, cam, view, 1)
		view.Time += timeStep
	}
	for i := 0; i < warmup; i++ {
		mr.Render(buf, cam, view, 1)
		view.Time += timeStep
		step()
	}
	if abEnv != "" {
		restore()
		runAB(mr, buf, cam, view, frames, motion, pipelined)
		return
	}
	mr.SetPipelined(pipelined)
	best := time.Duration(0)
	// The CPU side of each Render (renderer.go's phases): what a frame spends
	// packing and syncing acceleration structures while the GPU waits.
	var phSum render.PhaseTimings
	loopStart := time.Now()
	for i := 0; i < frames; i++ {
		if stepShadow > 0 && i == stepShadow {
			view.Shadow = !view.Shadow
		}
		if bounceOnAt > 0 && i == bounceOnAt {
			view.BounceRays = bounceRays
		}
		if doorMgr != nil {
			if i == doorToggleAt {
				toggleDoors()
			}
			stepDoors()
		}
		last := i == frames-1
		if metalProfile && last {
			mr.SetProfiling(true)
		}
		t0 := time.Now()
		mr.Render(buf, cam, view, 1)
		view.Time += timeStep
		d := time.Since(t0)
		ph := mr.LastPhaseTimings()
		phSum.Pack += ph.Pack
		phSum.Upload += ph.Upload
		phSum.Accel += ph.Accel
		phSum.Submit += ph.Submit
		if metalProfile && last {
			mr.SetProfiling(false)
		}
		if best == 0 || d < best {
			best = d
		}
		if cpu > 0 {
			// Stands in for the game's update and draw. Sleeping is enough:
			// the question is only whether the GPU works through it.
			time.Sleep(cpu)
		}
		// Pipelined, buf holds the previous frame: the sequence is one frame
		// late, which is what the app shows too.
		if dump != "" && dumpSeq > 0 && i >= frames-dumpSeq {
			name := fmt.Sprintf("%s-%02d.rgba", strings.TrimSuffix(dump, ".rgba"), i-(frames-dumpSeq))
			if err := os.WriteFile(name, buf, 0o644); err != nil {
				log.Fatalf("dump-seq: %v", err)
			}
			writeFI(strings.TrimSuffix(name, ".rgba") + "-fi.rgba")
		}
		if i < frames-1-hold {
			step()
		}
	}
	perFrame := time.Since(loopStart) / time.Duration(frames)
	// A pipelined Render returns the previous frame; drain so the dump is
	// this pose's.
	mr.SetPipelined(false)
	if pipelined {
		mr.Render(buf, cam, view, 1)
	}
	if err := mr.Err(); err != nil {
		log.Fatalf("metal render: %v", err)
	}
	if metalProfile {
		// The last timed frame was profiled. Its counters' atomics slow it,
		// and with it the loop average: time with -profile off.
		p := mr.LastGPUProfile()
		px := float64(max(p.Pixels, 1))
		fmt.Printf("shadow   %d rays (%.2f per pixel), %d blocked, last frame\n",
			p.ShadowRays, float64(p.ShadowRays)/px, p.ShadowBlock)
		fmt.Printf("  by source  primary %d  aa %d  refl/refr %d (first hit %d, rest %d)  specular %d  bounce %d  campfire %d\n",
			p.ShrPrimary, p.ShrAA, p.ShrSegment+p.ShrSegFirst, p.ShrSegFirst, p.ShrSegment, p.ShrSpecular, p.ShrBounce, p.ShrCampfire)
		if lights := p.SvReused + p.SvRefresh + p.SvNoHist + p.SvDyn + p.SvEdge + p.SvNoSlot; lights > 0 {
			pct := func(n uint32) float64 { return 100 * float64(n) / float64(lights) }
			fmt.Printf("  reuse      %d primary lights: reused %.1f%%  traced for refresh %.1f%%  no history %.1f%%  moving blocker %.1f%%  edge %.1f%%  no slot %.1f%%\n",
				lights, pct(p.SvReused), pct(p.SvRefresh), pct(p.SvNoHist), pct(p.SvDyn), pct(p.SvEdge), pct(p.SvNoSlot))
		}
		if p.Sv2Reused > 0 {
			fmt.Printf("  reuse 2nd  %d secondary-hit lights reused, %d traced\n", p.Sv2Reused, p.ShrSegFirst)
		}
	}
	fmt.Printf("%-9s%5.1f ms  (pack + accel + dispatch + readback, best of %d)\n",
		label, float64(best.Microseconds())/1000.0, frames)
	nf := float64(frames)
	fmt.Printf("cpu      pack %.2f  write %.2f  accel %.2f  submit %.2f ms per frame (mean)\n",
		phSum.Pack/nf, phSum.Upload/nf, phSum.Accel/nf, phSum.Submit/nf)
	if cpu > 0 || pipelined {
		fmt.Printf("loop     %5.1f ms per frame with %.1f ms of CPU work between frames, pipelined=%v\n",
			float64(perFrame.Microseconds())/1000.0, float64(cpu.Microseconds())/1000.0, pipelined)
	}
	if dump != "" {
		if err := os.WriteFile(dump, buf, 0o644); err != nil {
			log.Fatalf("dump: %v", err)
		}
		fmt.Printf("wrote %s\n", dump)
		writeFI(strings.TrimSuffix(dump, ".rgba") + "-fi.rgba")
	}
}
