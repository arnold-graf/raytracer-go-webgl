// Command raytracer is a realtime Metal ray tracer shown with Ebiten. It is
// a modular Go port of the original single-file realtime_raytracer_dos_geo.html,
// preserving the WASD + mouse-look FPS controls (click to capture the mouse,
// ESC to release) and jump.
//
// The scene is described in TOML. A copy of the default scene is embedded in
// the binary; pass -scene <file> to load and iterate on an external scene.
package main

import (
	_ "embed"
	"flag"
	"log"
	"os"

	"github.com/hajimehoshi/ebiten/v2"

	"raytracer/internal/activity"
	"raytracer/internal/app"
	"raytracer/internal/camera"
	"raytracer/internal/joltphys"
	"raytracer/internal/metal"
	"raytracer/internal/npc"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
)

const (
	renderW = 512 // internal render resolution
	renderH = renderW * 0.625
	scale   = 2 // window is scale x the internal resolution
)

//go:embed scenes/default.toml
var defaultSceneTOML []byte

//go:embed player.toml
var defaultPlayerTOML []byte

func main() {
	scenePath := flag.String("scene", "", "path to a TOML scene file (default: built-in scene)")
	playerPath := flag.String("player", "", "path to a TOML player-movement config (default: built-in)")
	dumpPoses := flag.String("dump-npc-poses", "", "write JSONL NPC pose dump to path and exit")
	dumpFrames := flag.Int("dump-npc-frames", 120, "frames for -dump-npc-poses")
	flag.Parse()

	var (
		sc  *scene.Scene
		err error
	)
	if *scenePath != "" {
		sc, err = sceneio.Load(*scenePath)
	} else {
		sc, err = sceneio.Decode(defaultSceneTOML)
	}
	if err != nil {
		log.Fatal(err)
	}

	if *dumpPoses != "" {
		if err := npc.DumpPoses(sc, npc.FootWorld(sc), *dumpFrames, *dumpPoses); err != nil {
			log.Fatal(err)
		}
		return
	}

	var basePlayerCfg camera.Config
	if *playerPath != "" {
		basePlayerCfg, err = sceneio.LoadPlayer(*playerPath)
	} else {
		basePlayerCfg, err = sceneio.DecodePlayer(defaultPlayerTOML)
	}
	if err != nil {
		log.Fatal(err)
	}

	ren, err := metal.New(renderW, renderH)
	if err != nil {
		log.Fatal(err)
	}
	// One frame in flight: the GPU renders while the game updates and draws.
	ren.SetPipelined(true)

	if err := joltphys.Init(); err != nil {
		log.Fatalf("jolt physics: %v", err)
	}
	defer joltphys.Shutdown()

	game := app.New(renderW, renderH, sc, basePlayerCfg, *scenePath, *playerPath, ren)

	ebiten.SetWindowSize(renderW*scale, renderH*scale)
	ebiten.SetWindowTitle("Realtime Raytracer (Go + Metal)")
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)

	// An attempt at the fullscreen slowdowns (docs/profiling.md); 0 turns it off
	// to compare.
	if os.Getenv("RAYTRACER_LATENCY_CRITICAL") != "0" {
		log.Printf("macOS: latency-critical activity: %v", activity.Begin())
		defer activity.End()
	} else {
		log.Print("macOS: latency-critical activity: off")
	}

	if err := ebiten.RunGame(game); err != nil {
		log.Fatal(err)
	}
}
