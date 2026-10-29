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
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"

	"raytracer/internal/camera"
	"raytracer/internal/door"
	"raytracer/internal/frametrace"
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
	moveSpec := flag.String("move-body", "", "with -puremetal: slide the first dynamic body whose name contains NAME at a fixed velocity, NAME:vx,vy,vz in units a second, driven by the animation clock (A/B blocks repeat the same motion)")
	gbuf := flag.Int("gbuf", 0, "with -puremetal: draw a G-buffer channel instead of the frame (the app's key 6): 1 albedo, 2 normal, 3 depth, 4 motion")
	mfxAA := flag.Bool("mfxaa", false, "with -puremetal: MetalFX temporal AA at 1:1 instead of the adaptive AA (the app's key 7 'mfx')")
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
	flag.StringVar(&abViews, "ab-views", "", "with -ab-env: run the A/B at each of these camera poses in turn, in this one process: name:x,y,z,yaw,pitch;name:... (degrees)")
	flag.IntVar(&abDumpMean, "ab-dump-mean", 32, "with -ab-dump: frames averaged into each dump, rendered standing still after the block (1: one such frame; 0: the block's own last frame, still moving with -cam-vel/-cam-yaw-vel)")
	flag.IntVar(&abSettle2, "ab-dump-settle", 0, "with -ab-dump-mean 0: after each moving dump, hold still this many frames and also write <view>-<value>-settled.rgba")
	flag.StringVar(&abDump, "ab-dump", "", "with -ab-env: write each view's frame per variant from round 1 to DIR/<view>-<value>.rgba, and one with adaptive AA off (first value) to DIR/<view>-aaoff.rgba")
	flag.IntVar(&abDumpSeq, "ab-dump-seq", 0, "with -ab-dump: also write each of the last N frames of round 1's moving blocks as DIR/<view>-<value>-NN.rgba")
	flag.IntVar(&abDumpSettleSeq, "ab-dump-settleseq", 0, "with -ab-dump-settle: also write each of the first N frames of the settle as DIR/<view>-<value>-sNN.rgba (the transient after a body stops)")
	flag.IntVar(&stabDumpFrames, "stab-dump-frames", 0, "with -ab-dump: also write the raw stab-history buffer (both parity sets) of the first N frames of every dumped sequence (-ab-dump-seq, -ab-dump-settleseq) and of each -settled frame as DIR/<view>-<tag>-stab.bin next to its .rgba, for inspecting the stabiliser directly")
	cpuProfile := flag.String("cpuprofile", "", "write a Go CPU profile of the whole run to this file (go tool pprof)")
	flag.StringVar(&doorOnly, "door-only", "", "with -door-toggle-at: toggle only the doors whose id contains this (e.g. cupboard), as a player opens one")
	flag.IntVar(&doorToggleAt, "door-toggle-at", 0, "with -metal/-puremetal: toggle every [[door]] at this frame of the timed loop and animate it as the app does (a shadow sweeping across a floor)")
	flag.StringVar(&heatPath, "heat", "", "with -puremetal: count each pixel's ray casts on the last timed frame and write a cost heatmap to <heat>.png and <heat>-overlay.png (a path prefix)")
	flag.StringVar(&tracePath, "trace", "", "with -metal/-puremetal: record the timed loop as a frame trace (CPU phases and every GPU pass; implies -passes) and write it to this .json for ui.perfetto.dev")
	flag.BoolVar(&passTiming, "passes", false, "with -metal/-puremetal: time every GPU pass with timestamp counters and print the mean per pass (each pass then runs in its own encoder, which costs a little: time totals without it)")
	flag.Parse()
	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		if err != nil {
			log.Fatal(err)
		}
		// 2 kHz rather than the default 100 Hz: a door swing is under a
		// second, and the default catches only a handful of its frames.
		runtime.SetCPUProfileRate(2000)
		if err := pprof.StartCPUProfile(f); err != nil {
			log.Fatal(err)
		}
		defer pprof.StopCPUProfile()
	}

	renderW, renderH := *width, *height
	if renderW <= 0 || renderH <= 0 {
		log.Fatalf("invalid render size %dx%d", renderW, renderH)
	}

	traceScene = *scenePath
	sc, err := sceneio.Load(*scenePath)
	if err != nil {
		log.Fatal(err)
	}
	if *moveSpec != "" {
		setupMove(sc, *moveSpec, 0)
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
		AdaptiveAA:        *aa && !*mfxAA,
		MetalFXAA:         *mfxAA,
		GBufferView:       *gbuf,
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
	abViews  string
	abDump   string
	abT0     float64
	// abSettle2 is -ab-dump-settle: still frames after a moving dump before
	// the settled one.
	abSettle2 int
)

// abView is one -ab-views pose.
type abView struct {
	name                      string
	x, y, z, yawDeg, pitchDeg float64
}

func parseABViews(spec string) []abView {
	var out []abView
	for _, item := range strings.Split(spec, ";") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, nums, ok := strings.Cut(item, ":")
		f := strings.Split(nums, ",")
		if !ok || len(f) != 5 {
			log.Fatalf("-ab-views %q: want name:x,y,z,yaw,pitch", item)
		}
		var v [5]float64
		for i := range f {
			n, err := strconv.ParseFloat(strings.TrimSpace(f[i]), 64)
			if err != nil {
				log.Fatalf("-ab-views %q: %v", item, err)
			}
			v[i] = n
		}
		out = append(out, abView{name, v[0], v[1], v[2], v[3], v[4]})
	}
	return out
}

// abSettle frames run before each timed block, unmeasured, so a variant that
// keeps history across frames starts the block with it.
const abSettle = 5

// runAB times -frames frames per variant of abEnv, alternating which goes
// first each round, and reports each block's shadow rays from one extra
// profiled frame, all in this process: a new process recompiles every
// pipeline (most of a minute), which is what made one process per sample
// unaffordable. Each block walks the same camera path to the same pose.
func runAB(mr *metal.Renderer, buf []byte, cam *camera.Camera, view *render.View, frames, warmup int, motion camMotion, pipelined bool) {
	name, list, ok := strings.Cut(abEnv, "=")
	vals := strings.Split(list, ",")
	if !ok || name == "" || len(vals) < 2 {
		log.Fatalf("-ab-env %q: want NAME=v1,v2[,...]", abEnv)
	}
	if abDump != "" {
		if err := os.MkdirAll(abDump, 0o755); err != nil {
			log.Fatal(err)
		}
	}
	// Every view and block starts from the same animation time, so a block's
	// frames, and its -ab-dump frame, match across variants and across
	// processes (e.g. a reference build run with the same -frames).
	abT0 = view.Time
	views := parseABViews(abViews)
	if len(views) == 0 {
		runABView(mr, buf, cam, view, frames, motion, pipelined, "", name, vals)
		return
	}
	for i, v := range views {
		cam.Pos.X, cam.Pos.Y, cam.Pos.Z = v.x, v.y, v.z
		cam.Yaw, cam.Pitch = v.yawDeg*math.Pi/180, v.pitchDeg*math.Pi/180
		fmt.Printf("view %d/%d %s\n", i+1, len(views), v.name)
		abSet(view, name, vals[0])
		view.Time = abT0
		moveClock = 0
		// A -move-body body waits at its start for the warm-up: left moving,
		// it would jump back to the start at the first block, a lighting
		// change only that block sees.
		moveHold = 0
		for k := 0; k < warmup; k++ {
			renderAt(mr, buf, cam, view)
			view.Time += timeStep
		}
		moveHold = -1
		runABView(mr, buf, cam, view, frames, motion, pipelined, v.name, name, vals)
	}
}

// abDumpMean frames are averaged into each -ab-dump frame, untimed, after the
// block: per-frame noise flips whole 15-bit steps (8 levels) on a third of
// the pixels between any two frames, which buries a sub-pixel AA change.
var abDumpMean = 32

// abDumpSeq is -ab-dump-seq: with -ab-dump, also write each of the last N
// frames of a variant's moving block as <view>-<value>-NN.rgba, in the round
// 0 blocks (frame-to-frame flicker is invisible in one frame).
var abDumpSeq int

// abDumpSettleSeq is -ab-dump-settleseq: with -ab-dump-settle, also write the
// first N frames of each settle as <view>-<value>-sNN.rgba.
var abDumpSettleSeq int

// stabDumpFrames is -stab-dump-frames: raw stab-history dumps per dumped run.
var stabDumpFrames int

// abWriteMean renders abDumpMean more frames at the block's pose and writes
// their mean.
func abWriteMean(mr *metal.Renderer, buf []byte, cam *camera.Camera, view *render.View, viewName, tag string) {
	n := max(abDumpMean, 1)
	sum := make([]uint32, len(buf))
	for i := 0; i < n; i++ {
		renderAt(mr, buf, cam, view)
		view.Time += timeStep
		for k, b := range buf {
			sum[k] += uint32(b)
		}
	}
	for k := range buf {
		buf[k] = byte((sum[k] + uint32(n)/2) / uint32(n))
	}
	abWrite(buf, viewName, tag)
}

// moveBody is -move-body: one dynamic body slid at a fixed velocity, driven
// by the animation clock so every A/B block sees the same motion. moveHold
// freezes it (the settled reference is taken with the body where it was).
var (
	moveScene *scene.Scene
	moveBase  []moveSlot
	moveVel   vec.V
	moveT0    float64
	moveHold  = -1.0
	// moveClock is the body's own clock: 1/60 s a rendered frame, whatever
	// -time-step says (the animation clock does not run by default), reset
	// wherever a block restarts the animation clock.
	moveClock float64
)

const moveFrame = 1.0 / 60

type moveSlot struct {
	xf   **scene.Transform
	base *scene.Transform
}

// setupMove resolves -move-body name:vx,vy,vz (units a second) to the first
// dynamic body whose name contains name.
func setupMove(sc *scene.Scene, spec string, t0 float64) {
	name, v, ok := strings.Cut(spec, ":")
	// An optional third part moves the body to a start offset first:
	// name:vx,vy,vz:ox,oy,oz (put it in front of a chosen backdrop).
	v, offs, _ := strings.Cut(v, ":")
	f := strings.Split(v, ",")
	if !ok || len(f) != 3 {
		log.Fatalf("-move-body %q: want name:vx,vy,vz[:ox,oy,oz]", spec)
	}
	var off vec.V
	if offs != "" {
		o := strings.Split(offs, ",")
		if len(o) != 3 {
			log.Fatalf("-move-body %q: want name:vx,vy,vz[:ox,oy,oz]", spec)
		}
		var p [3]float64
		for i := range o {
			p[i], _ = strconv.ParseFloat(strings.TrimSpace(o[i]), 64)
		}
		off = vec.V{X: p[0], Y: p[1], Z: p[2]}
	}
	var vel [3]float64
	for i := range f {
		x, err := strconv.ParseFloat(strings.TrimSpace(f[i]), 64)
		if err != nil {
			log.Fatalf("-move-body %q: %v", spec, err)
		}
		vel[i] = x
	}
	// @x,y,z picks the body nearest that point: names repeat across includes.
	pick := -1
	if at, ok := strings.CutPrefix(name, "@"); ok {
		c := strings.Split(at, ",")
		if len(c) != 3 {
			log.Fatalf("-move-body %q: want @x,y,z:vx,vy,vz", spec)
		}
		var p [3]float64
		for i := range c {
			p[i], _ = strconv.ParseFloat(strings.TrimSpace(c[i]), 64)
		}
		best := math.Inf(1)
		for i, db := range sc.DynamicBodies {
			if db.Boxes[1] <= db.Boxes[0] {
				continue
			}
			bx := sc.Boxes[db.Boxes[0]]
			ctr := bx.Min.Add(bx.Max).Scale(0.5)
			if bx.Xform != nil {
				ctr = bx.Xform.ToWorld(ctr)
			}
			if d := ctr.Sub(vec.V{X: p[0], Y: p[1], Z: p[2]}).Len(); d < best {
				best, pick = d, i
			}
		}
	}
	for bi, db := range sc.DynamicBodies {
		if pick >= 0 && bi != pick || pick < 0 && !strings.Contains(db.Name, name) {
			continue
		}
		add := func(xf **scene.Transform) {
			moveBase = append(moveBase, moveSlot{xf, scene.Translation(off).Compose(*xf)})
		}
		for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
			add(&sc.Boxes[i].Xform)
		}
		for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
			add(&sc.Spheres[i].Xform)
		}
		for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
			add(&sc.Cylinders[i].Xform)
		}
		at := vec.V{}
		if db.Boxes[1] > db.Boxes[0] {
			bx := sc.Boxes[db.Boxes[0]]
			at = bx.Min.Add(bx.Max).Scale(0.5)
			if bx.Xform != nil {
				at = bx.Xform.ToWorld(at)
			}
		}
		fmt.Printf("move-body: %q, %d primitives, near %.2f,%.2f,%.2f, %.2f,%.2f,%.2f per second\n", db.Name, len(moveBase), at.X, at.Y, at.Z, vel[0], vel[1], vel[2])
		moveScene, moveVel, moveT0 = sc, vec.V{X: vel[0], Y: vel[1], Z: vel[2]}, t0
		return
	}
	fmt.Printf("-move-body: no dynamic body named like %q; the dynamic bodies are:\n", name)
	for _, db := range sc.DynamicBodies {
		at := "?"
		if db.Boxes[1] > db.Boxes[0] {
			bx := sc.Boxes[db.Boxes[0]]
			c := bx.Min.Add(bx.Max).Scale(0.5)
			if bx.Xform != nil {
				c = bx.Xform.ToWorld(c)
			}
			at = fmt.Sprintf("%.1f,%.1f,%.1f", c.X, c.Y, c.Z)
		}
		fmt.Printf("  %s at %s\n", db.Name, at)
	}
	os.Exit(1)
}

// renderAt renders a frame with -move-body's body where the clock puts it.
func renderAt(mr *metal.Renderer, buf []byte, cam *camera.Camera, view *render.View) {
	if moveScene != nil {
		t := moveClock
		if moveHold >= 0 {
			t = moveHold
		}
		d := moveVel.Scale(t - moveT0)
		for _, m := range moveBase {
			*m.xf = scene.Translation(d).Compose(m.base)
		}
		moveScene.TouchTransforms()
	}
	mr.Render(buf, cam, view, 1)
	moveClock += moveFrame
}

// abSet applies one A/B value: an environment switch, or with NAME AA the
// view's anti-aliasing (own, mfx or off), which is a View field rather than
// something the renderer reads from the environment.
func abSet(view *render.View, name, val string) {
	if name != "AA" {
		os.Setenv(name, val)
		return
	}
	switch val {
	case "own", "mfx", "off":
	default:
		log.Fatalf("-ab-env AA=%s: want own, mfx or off", val)
	}
	view.AdaptiveAA = val == "own"
	view.MetalFXAA = val == "mfx"
}

// stabDumpMaybe writes the stab history's raw buffer after a render, for
// -stab-dump-frames: both parity sets, texel-major. i is the frame's index in
// its dumped sequence; only the first stabDumpFrames of each are written.
// Only frames from a synchronous Render call have a settled state; all the
// dumped ones are.
func stabDumpMaybe(mr *metal.Renderer, dir, viewName, tag string, i int) {
	if i >= stabDumpFrames || mr == nil {
		return
	}
	raw := mr.DebugStab()
	if raw == nil {
		return
	}
	p := filepath.Join(dir, fmt.Sprintf("%s-%s-stab.bin", viewName, tag))
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		log.Fatalf("-stab-dump-frames: %v", err)
	}
}

// abWrite writes the frame in buf to DIR/<view>-<tag>.rgba for -ab-dump.
func abWrite(buf []byte, viewName, tag string) {
	if viewName == "" {
		viewName = "view"
	}
	p := filepath.Join(abDump, viewName+"-"+tag+".rgba")
	if err := os.WriteFile(p, buf, 0o644); err != nil {
		log.Fatalf("-ab-dump: %v", err)
	}
	fmt.Printf("  dumped %s\n", p)
}

func runABView(mr *metal.Renderer, buf []byte, cam *camera.Camera, view *render.View, frames int, motion camMotion, pipelined bool, viewName, name string, vals []string) {
	sums := make([]time.Duration, len(vals))
	if abDump != "" {
		// AA off at the first value: the mask the AA quality metric needs.
		abSet(view, name, vals[0])
		own, mfx := view.AdaptiveAA, view.MetalFXAA
		view.AdaptiveAA = false
		view.MetalFXAA = false
		view.Time = abT0
		moveClock = 0
		for i := 0; i < abSettle+frames; i++ {
			renderAt(mr, buf, cam, view)
			view.Time += timeStep
		}
		abWriteMean(mr, buf, cam, view, viewName, "aaoff")
		view.AdaptiveAA, view.MetalFXAA = own, mfx
	}
	for r := 0; r < abRounds; r++ {
		for k := range vals {
			vi := (k + r) % len(vals)
			abSet(view, name, vals[vi])
			step, restore := motion.rewind(cam, abSettle+frames)
			view.Time = abT0
			moveClock = 0
			for i := 0; i < abSettle; i++ {
				renderAt(mr, buf, cam, view)
				view.Time += timeStep
				step()
			}
			mr.SetPipelined(pipelined)
			t0 := time.Now()
			for i := 0; i < frames; i++ {
				renderAt(mr, buf, cam, view)
				view.Time += timeStep
				if i < frames-1 {
					step()
				}
				if abDump != "" && abDumpSeq > 0 && r == 0 && i >= frames-abDumpSeq {
					tag := fmt.Sprintf("%s-%02d", vals[vi], i-(frames-abDumpSeq))
					abWrite(buf, viewName, tag)
					stabDumpMaybe(mr, abDump, viewName, tag, i-(frames-abDumpSeq))
				}
			}
			mr.SetPipelined(false)
			d := time.Since(t0) / time.Duration(frames)
			// -ab-dump-mean 0: the block's last frame as it moved, before
			// anything renders standing still.
			var moving []byte
			movingAt := moveClock - moveFrame
			if abDump != "" && r == 0 && abDumpMean == 0 {
				moving = append([]byte(nil), buf...)
			}
			// One untimed, profiled frame at the block's last pose: its shadow
			// ray count shows each round that the switch actually took effect.
			mr.SetProfiling(true)
			renderAt(mr, buf, cam, view)
			mr.SetProfiling(false)
			gp := mr.LastGPUProfile()
			if moving != nil {
				abWrite(moving, viewName, vals[vi])
				if abSettle2 > 0 {
					// The same pose held still until it converges: the
					// reference the moving frame's softness is judged by.
					// A -move-body body is held where it was dumped.
					moveHold = movingAt
					for i := 0; i < abSettle2; i++ {
						renderAt(mr, buf, cam, view)
						view.Time += timeStep
						if abDump != "" && abDumpSettleSeq > 0 && i < abDumpSettleSeq {
							abWrite(buf, viewName, fmt.Sprintf("%s-s%02d", vals[vi], i))
							stabDumpMaybe(mr, abDump, viewName, fmt.Sprintf("%s-s%02d", vals[vi], i), i)
						}
					}
					abWrite(buf, viewName, vals[vi]+"-settled")
					stabDumpMaybe(mr, abDump, viewName, vals[vi]+"-settled", 0)
					moveHold = -1
				}
			} else if abDump != "" && r == 0 {
				abWriteMean(mr, buf, cam, view, viewName, vals[vi])
			}
			restore()
			sums[vi] += d
			fmt.Printf("ab %s %d %s=%-6s %5.2f ms  (%d shadow rays, aa %d tasks: %d silhouette, %d shading)\n", viewName, r+1, name, vals[vi], float64(d.Microseconds())/1000, gp.ShadowRays, gp.AATasks, gp.AAGeom, gp.AAShade)
		}
	}
	for i, v := range vals {
		fmt.Printf("ab mean %s %s=%-6s %5.2f ms over %d rounds\n", viewName, name, v,
			float64((sums[i]/time.Duration(abRounds)).Microseconds())/1000, abRounds)
	}
}

// metalProfile is -profile on the Metal path: the last timed frame is
// profiled and its shadow rays reported.
var metalProfile bool

// passTiming is -passes: per-pass GPU times, accumulated over the timed loop.
var passTiming bool

// tracePath is -trace: where the timed loop's frame trace is written, and
// traceScene the scene it records, for its metadata.
var (
	tracePath  string
	traceScene string
)

// passStats sums pass times by name over frames, keeping first-seen order.
type passStats struct {
	order []string
	sum   map[string]float64
	seen  map[string]int
	gpu   float64
	n     int
}

func (s *passStats) add(passes []render.PassTiming, gpuMs float64) {
	if len(passes) == 0 {
		return
	}
	if s.sum == nil {
		s.sum, s.seen = map[string]float64{}, map[string]int{}
	}
	for _, p := range passes {
		if _, ok := s.sum[p.Name]; !ok {
			s.order = append(s.order, p.Name)
		}
		s.sum[p.Name] += p.Ms
		s.seen[p.Name]++
	}
	s.gpu += gpuMs
	s.n++
}

// print lists every pass's mean over the frames it ran in, its share of the
// summed passes, and how many frames ran it; then the passes' sum against the
// command buffer's GPU time, whose difference is MetalFX's own passes and the
// gaps between encoders.
func (s *passStats) print() {
	if s.n == 0 {
		fmt.Println("passes   no pass timings (unsupported device, or no frame completed)")
		return
	}
	var total float64
	for _, name := range s.order {
		total += s.sum[name] / float64(s.n)
	}
	fmt.Printf("passes   mean over %d frames\n", s.n)
	for _, name := range s.order {
		mean := s.sum[name] / float64(s.n)
		fmt.Printf("  %-34s %7.3f ms  %5.1f%%", name, mean, 100*mean/total)
		if s.seen[name] != s.n {
			fmt.Printf("  (ran in %d of %d frames)", s.seen[name], s.n)
		}
		fmt.Println()
	}
	fmt.Printf("  %-34s %7.3f ms\n", "sum of passes", total)
	fmt.Printf("  %-34s %7.3f ms  (the rest is MetalFX and gaps between encoders)\n", "command buffer GPU time", s.gpu/float64(s.n))
}

// doorToggleAt is -door-toggle-at: the timed frame at which every door is
// toggled. doorMgr animates them from then on, one 60 Hz step per frame.
var (
	doorToggleAt int
	doorOnly     string
	doorMgr      *door.Manager
	doorScene    *scene.Scene
)

// doorFar is where the doors are told the player stands: as door.OpenAll does,
// far below, so both-way doors pick a side and none waits on the player.
var doorFar = vec.New(0, -1e6, 0)

func toggleDoors() {
	for _, ds := range doorScene.DoorSpecs {
		if doorOnly != "" && !strings.Contains(ds.ID, doorOnly) {
			continue
		}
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
	if tracePath != "" {
		passTiming = true
	}
	if passTiming && !mr.SetPassTiming(true) {
		log.Fatal("-passes: this device cannot timestamp GPU passes")
	}
	var passes passStats
	for i := 0; i < primeFrames; i++ {
		renderAt(mr, buf, cam, view)
		view.Time += timeStep
	}
	for i := 0; i < warmup; i++ {
		renderAt(mr, buf, cam, view)
		view.Time += timeStep
		step()
	}
	if abEnv != "" {
		restore()
		runAB(mr, buf, cam, view, frames, warmup, motion, pipelined)
		return
	}
	mr.SetPipelined(pipelined)
	best := time.Duration(0)
	// The CPU side of each Render (renderer.go's phases): what a frame spends
	// packing and syncing acceleration structures while the GPU waits.
	var phSum render.PhaseTimings
	if tracePath != "" {
		frametrace.Start()
		meta := map[string]any{"scene": traceScene, "renderer": label,
			"resolution": fmt.Sprintf("%dx%d", renderW, renderH), "pipelined": pipelined}
		for k, v := range meta {
			frametrace.Meta(k, v)
		}
		frametrace.MarkArgs("info", "recording", meta)
	}
	loopStart := time.Now()
	for i := 0; i < frames; i++ {
		endFrame := frametrace.Span("gpuprof", fmt.Sprintf("frame %d", i))
		frametrace.Counters("camera", map[string]float64{
			"x": cam.Pos.X, "y": cam.Pos.Y, "z": cam.Pos.Z,
			"yaw deg": cam.Yaw * 180 / math.Pi, "pitch deg": cam.Pitch * 180 / math.Pi,
		})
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
		if heatPath != "" && last && !mr.SetHeatmap(true) {
			log.Fatal("-heat: needs -puremetal")
		}
		t0 := time.Now()
		renderAt(mr, buf, cam, view)
		view.Time += timeStep
		d := time.Since(t0)
		ph := mr.LastPhaseTimings()
		phSum.Pack += ph.Pack
		phSum.Upload += ph.Upload
		phSum.Accel += ph.Accel
		phSum.Submit += ph.Submit
		if passTiming {
			// Pipelined, these are the previous frame's, as ph.GPU is.
			pt, _ := mr.LastPassTimings()
			passes.add(pt, ph.GPU)
		}
		if metalProfile && last {
			mr.SetProfiling(false)
		}
		if heatPath != "" && last {
			mr.SetHeatmap(false)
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
		endFrame()
	}
	perFrame := time.Since(loopStart) / time.Duration(frames)
	if tracePath != "" {
		// The last frame, pipelined, completes in the drain below and is not
		// in the trace; every other one is.
		n, err := frametrace.Stop(tracePath)
		if err != nil {
			log.Fatalf("-trace: %v", err)
		}
		fmt.Printf("trace    wrote %s (%d events): open in ui.perfetto.dev\n", tracePath, n)
	}
	// A pipelined Render returns the previous frame; drain so the dump is
	// this pose's.
	mr.SetPipelined(false)
	if pipelined {
		renderAt(mr, buf, cam, view)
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
		if p.AATasks > 0 {
			fmt.Printf("aa       %d tasks (%.1f%% of pixels): %d silhouette, %d shading\n",
				p.AATasks, 100*float64(p.AATasks)/px, p.AAGeom, p.AAShade)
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
	if passTiming {
		passes.print()
	}
	if heatPath != "" {
		// The heat frame's counts slow it a little, and the loop with it.
		if err := writeHeat(heatPath, mr.LastHeatmap(), buf); err != nil {
			log.Fatalf("-heat: %v", err)
		}
	}
	if dump != "" {
		if err := os.WriteFile(dump, buf, 0o644); err != nil {
			log.Fatalf("dump: %v", err)
		}
		fmt.Printf("wrote %s\n", dump)
		writeFI(strings.TrimSuffix(dump, ".rgba") + "-fi.rgba")
	}
}
