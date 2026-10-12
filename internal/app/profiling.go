package app

import (
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/ebitenutil"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"raytracer/internal/frametrace"
	"raytracer/internal/render"
)

// profiling holds the two in-app profiling tools:
//
//   - G toggles a HUD line with the GPU's most expensive passes (timestamp
//     counters per kernel; renderers that implement render.PassTimer).
//   - T starts and stops a frame-trace recording (internal/frametrace): CPU
//     spans by subsystem, the renderer's phases and every GPU pass, written to
//     tmp/traces/ for ui.perfetto.dev. RAYTRACER_TRACE=<seconds> records the
//     first seconds after startup and stops by itself.
type profiling struct {
	passHUD  bool
	passLine string
	// pass means accumulated since passLine was last rebuilt
	passSum   map[string]float64
	passN     int
	passLast  time.Time // the frame last added, so a held frame counts once
	passFlush time.Time

	traceAuto  time.Duration // RAYTRACER_TRACE: stop after this long
	traceStart time.Time
}

func newProfiling() profiling {
	p := profiling{}
	if s := os.Getenv("RAYTRACER_TRACE"); s != "" {
		secs, err := strconv.ParseFloat(s, 64)
		if err != nil || secs <= 0 {
			log.Printf("RAYTRACER_TRACE=%q: want a number of seconds", s)
		} else {
			p.traceAuto = time.Duration(secs * float64(time.Second))
		}
	}
	return p
}

func (g *Game) passTimer() (render.PassTimer, bool) {
	pt, ok := g.ren.(render.PassTimer)
	return pt, ok
}

// handleProfilingKeys runs every Update: the G and T keys, and the automatic
// recording RAYTRACER_TRACE asks for.
func (g *Game) handleProfilingKeys() {
	p := &g.prof
	if p.traceAuto > 0 && p.traceStart.IsZero() && !frametrace.Active() {
		g.startTrace()
	}
	if p.traceAuto > 0 && frametrace.Active() && time.Since(p.traceStart) >= p.traceAuto {
		p.traceAuto = 0
		g.stopTrace()
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyG) {
		pt, ok := g.passTimer()
		if !ok {
			g.setReloadMsg("GPU pass timing: not available with this renderer")
			return
		}
		p.passHUD = !p.passHUD
		if p.passHUD && !pt.SetPassTiming(true) {
			p.passHUD = false
			g.setReloadMsg("GPU pass timing: this GPU cannot timestamp passes")
			return
		}
		if !p.passHUD && !frametrace.Active() {
			pt.SetPassTiming(false)
		}
		p.passLine, p.passSum, p.passN = "", nil, 0
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyT) {
		if frametrace.Active() {
			g.stopTrace()
		} else {
			g.startTrace()
		}
	}
}

func (g *Game) startTrace() {
	if pt, ok := g.passTimer(); ok {
		pt.SetPassTiming(true)
	}
	frametrace.Start()
	g.traceMeta()
	g.prof.traceStart = time.Now()
	g.setReloadMsg("trace: recording -- T to stop")
	log.Printf("frametrace: recording")
}

func (g *Game) stopTrace() {
	if pt, ok := g.passTimer(); ok && !g.prof.passHUD {
		pt.SetPassTiming(false)
	}
	path := filepath.Join("tmp", "traces", "trace-"+time.Now().Format("2006-01-02-150405")+".json")
	n, err := frametrace.Stop(path)
	if err != nil {
		g.setReloadMsg("trace: " + err.Error())
		log.Printf("frametrace: %v", err)
		return
	}
	secs := time.Since(g.prof.traceStart).Seconds()
	g.setReloadMsg(fmt.Sprintf("trace: %.1f s, %d events -> %s (open in ui.perfetto.dev)", secs, n, path))
	log.Printf("frametrace: wrote %s (%.1f s, %d events)", path, secs, n)
}

// traceMeta records what the recording is of: the scene file, the renderer
// and the resolution, in the file's otherData and on a "recording" marker
// (Perfetto shows a marker's arguments when it is selected). Called at the
// start and again after a scene reload.
func (g *Game) traceMeta() {
	meta := map[string]any{
		"scene":      g.scenePath,
		"renderer":   g.backendName(),
		"resolution": fmt.Sprintf("%dx%d", g.rw, g.rh),
	}
	for k, v := range meta {
		frametrace.Meta(k, v)
	}
	frametrace.MarkArgs("info", "recording", meta)
}

// traceCamera records the camera pose for the frame being traced, as the
// "camera" counter: x, y, z and yaw and pitch in degrees, the units
// gpuprof's -cam-x/-cam-y/-cam-z and -yaw-deg/-pitch-deg take.
func (g *Game) traceCamera() {
	if !frametrace.Active() {
		return
	}
	frametrace.Counters("camera", map[string]float64{
		"x": g.cam.Pos.X, "y": g.cam.Pos.Y, "z": g.cam.Pos.Z,
		"yaw deg": g.cam.Yaw * 180 / math.Pi, "pitch deg": g.cam.Pitch * 180 / math.Pi,
	})
}

// drawPassHUD shows the GPU's costliest passes, averaged over half a second,
// while G is on.
func (g *Game) drawPassHUD(screen *ebiten.Image) {
	p := &g.prof
	if !p.passHUD {
		return
	}
	if pt, ok := g.passTimer(); ok {
		passes, at := pt.LastPassTimings()
		if len(passes) > 0 && !at.Equal(p.passLast) {
			p.passLast = at
			if p.passSum == nil {
				p.passSum = map[string]float64{}
			}
			for _, ps := range passes {
				p.passSum[ps.Name] += ps.Ms
			}
			p.passN++
		}
	}
	if p.passN > 0 && time.Since(p.passFlush) >= 500*time.Millisecond {
		p.passLine = passLine(p.passSum, p.passN)
		p.passSum, p.passN, p.passFlush = nil, 0, time.Now()
	}
	line := p.passLine
	if line == "" {
		line = "gpu passes: waiting for frames"
	}
	ebitenutil.DebugPrintAt(screen, line, 4, g.rh-28)
}

// passLine is the costliest passes by mean ms, as many as fit a HUD line.
func passLine(sum map[string]float64, n int) string {
	type pass struct {
		name string
		ms   float64
	}
	var ps []pass
	var total float64
	for name, s := range sum {
		ps = append(ps, pass{name, s / float64(n)})
		total += s / float64(n)
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].ms > ps[j].ms })
	var b strings.Builder
	fmt.Fprintf(&b, "gpu %.1f ms:", total)
	for i, x := range ps {
		if i == 5 {
			break
		}
		fmt.Fprintf(&b, " %s %.1f", x.name, x.ms)
	}
	return b.String()
}
