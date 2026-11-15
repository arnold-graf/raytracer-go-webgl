// Command clayface captures a face from the webcam and a voice from the
// microphone and drives a claymation SDF head with them, rendered by the
// pure-Metal renderer. See plans/Claymation Face Capture — Implementation
// Plan.md.
//
// M0: the head is a placeholder animated by a dummy ClayFrame. M1: live
// camera and microphone capture on the host clock, recorded per take. M2:
// MediaPipe's face detector and mesh in Go, 478 landmarks on the preview.
//
//	clayface                               live view: head, camera preview, mic level
//	clayface -record [-record-video]       ... and record a take straight away (R toggles)
//	clayface devices                       list the cameras
//	clayface capturetest                   record a 3 s take without a window and report it
//	clayface synccheck <session>           the clap test: audio/video alignment of a take
//	clayface landmarkcheck <session>       Go landmarks against official MediaPipe on a take
//	clayface -dump tmp/x                   render 3 s of the head offline to PNGs, no window
package main

import (
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"raytracer/internal/clay"
	"raytracer/internal/clayapp"
	"raytracer/internal/clayrender"
)

const (
	renderW = 512 // the game's internal resolution
	renderH = 320
	scale   = 2
)

func main() {
	scenePath := flag.String("scene", "scenes/clayface/stage.toml", "stage scene; must have a [clay_face] table")
	dump := flag.String("dump", "", "render offline into this directory and exit, no window")
	dumpSeconds := flag.Float64("dump-seconds", 3, "with -dump: seconds of animation to render")
	dumpFPS := flag.Float64("dump-fps", 60, "with -dump: display ticks per second (MetalFX accumulates across them)")
	dumpEvery := flag.Int("dump-every", 6, "with -dump: write the last tick of every n-th held frame")
	camIndex := flag.Int("camera", 0, "camera index (see `clayface devices`)")
	noCapture := flag.Bool("no-capture", false, "do not open the camera and microphone (M0's view only)")
	record := flag.Bool("record", false, "start recording a take at launch (R toggles it at any time)")
	recordVideo := flag.Bool("record-video", false, "also record the raw webcam video (video.mov) with each take")
	takeName := flag.String("name", "", "take name (default take01, take02, ... per day)")
	sessions := flag.String("sessions", "sessions", "directory takes are written into")
	provider := flag.String("provider", "cpu", "inference execution provider: cpu or coreml")
	noTrack := flag.Bool("no-track", false, "capture without face tracking")
	checkPNG := flag.String("png", "", "with landmarkcheck: write overlay PNGs of the first frame into this directory")
	flag.Parse()

	switch flag.Arg(0) {
	case "devices":
		runDevices()
		return
	case "capturetest":
		if err := runCaptureTest(*camIndex, *sessions, *dumpSeconds); err != nil {
			log.Fatal(err)
		}
		return
	case "synccheck":
		if flag.NArg() != 2 {
			log.Fatal("usage: clayface synccheck <session dir>")
		}
		if err := runSyncCheck(flag.Arg(1)); err != nil {
			log.Fatal(err)
		}
		return
	case "landmarkcheck":
		if flag.NArg() != 2 {
			log.Fatal("usage: clayface landmarkcheck <session dir>")
		}
		prov, err := parseProvider(*provider)
		if err != nil {
			log.Fatal(err)
		}
		if err := runLandmarkCheck(flag.Arg(1), prov, *checkPNG); err != nil {
			log.Fatal(err)
		}
		return
	case "":
	default:
		log.Fatalf("unknown command %q", flag.Arg(0))
	}

	if *dump != "" {
		if err := dumpFrames(*scenePath, *dump, *dumpSeconds, *dumpFPS, *dumpEvery); err != nil {
			log.Fatal(err)
		}
		return
	}

	ren, err := clayrender.New(*scenePath, renderW, renderH, true)
	if err != nil {
		log.Fatal(err)
	}
	defer ren.Release()
	game := clayapp.New(ren, clay.Dummy)

	var capt *capture
	if !*noCapture {
		config := map[string]any{"args": os.Args[1:], "scene": *scenePath, "camera": *camIndex,
			"record_video": *recordVideo, "camera_request": "1280x720@30 BGRA"}
		capt, err = openCapture(*camIndex, *sessions, *takeName, *recordVideo, config)
		if err != nil {
			log.Fatal(err)
		}
		defer capt.close()
		if !*noTrack {
			prov, err := parseProvider(*provider)
			if err != nil {
				log.Fatal(err)
			}
			if capt.tracker, err = startTracker(capt.cam, prov); err != nil {
				log.Fatal(err)
			}
		}
		capt.hook(game)
		if *record {
			if err := capt.startTake(); err != nil {
				log.Fatal(err)
			}
		}
	}

	ebiten.SetWindowSize(renderW*scale, renderH*scale)
	ebiten.SetWindowTitle("clayface")
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	if err := ebiten.RunGame(game); err != nil {
		log.Print(err)
	}
}

// dumpFrames renders the dummy animation offline at fps display ticks a
// second and writes the last tick of every n-th held frame as a PNG, so a held
// pose is seen after MetalFX has accumulated over its ticks, as on screen.
func dumpFrames(scenePath, dir string, seconds, fps float64, every int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ren, err := clayrender.New(scenePath, renderW, renderH, false)
	if err != nil {
		return err
	}
	defer ren.Release()
	ticks := int(seconds * fps)
	log.Printf("dump: %d ticks at %.0f Hz into %s (the first frame waits for the pipeline compile)", ticks, fps, dir)
	start := time.Now()
	var gpu float64
	written := 0
	for i := 0; i < ticks; i++ {
		t := float64(i) / fps
		f := clay.Dummy(t)
		buf, err := ren.Render(f, t)
		if err != nil {
			return err
		}
		if i == 0 {
			log.Printf("dump: first frame after %.1f s", time.Since(start).Seconds())
		}
		gpu += ren.GPUms()
		next := clay.Dummy(float64(i+1) / fps)
		if next.HeldFrameIndex != f.HeldFrameIndex && int(f.HeldFrameIndex)%every == 0 {
			name := filepath.Join(dir, fmt.Sprintf("held-%03d.png", f.HeldFrameIndex))
			if err := writePNG(name, buf, ren.W, ren.H); err != nil {
				return err
			}
			written++
			log.Printf("dump: %s  jawOpen %.2f  cheekPuff %.2f", name, f.Weights[clay.JawOpen], f.Weights[clay.CheekPuff])
		}
	}
	log.Printf("dump: %d frames written, mean GPU %.2f ms over %d ticks", written, gpu/float64(ticks), ticks)
	return nil
}

func writePNG(path string, rgba []byte, w, h int) error {
	img := &image.NRGBA{Pix: append([]byte(nil), rgba...), Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}
