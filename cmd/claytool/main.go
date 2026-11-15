// Command claytool holds clayface's headless commands: everything that works
// on recorded takes and needs no window. It is a separate binary because
// Ebiten's package initialization needs a display: clayface cannot even
// start while the screen sleeps, and these commands (and M7's export) must
// run then too.
//
//	claytool devices                       list the cameras
//	claytool synccheck <session>           the clap test: audio/video alignment of a take
//	claytool tracks <session>              track a take's video.mov into tracks.bin
//	claytool dump <session>                print tracks.bin as JSON lines
//	claytool frames <session> [n]          decode a take's first n frames for mp_reference.py
//	claytool landmarkcheck <session>       Go tracking against official MediaPipe on a take
//	claytool sweep <outdir>                render every channel at 1 against the rest pose
package main

import (
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"

	"raytracer/internal/track"
)

func main() {
	provider := flag.String("provider", "cpu", "inference execution provider: cpu or coreml")
	fovY := flag.Float64("fov", track.DefaultFovYDeg, "camera's vertical field of view in degrees, for the head pose's depth")
	checkPNG := flag.String("png", "", "with landmarkcheck: write overlay PNGs of the first frame into this directory")
	scenePath := flag.String("scene", "scenes/clayface/stage.toml", "with sweep: the stage scene")
	only := flag.String("channel", "", "with sweep: render only this channel (and the rest pose)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: claytool [flags] devices | synccheck | tracks | dump | frames | landmarkcheck <session dir> | sweep <outdir>")
		flag.PrintDefaults()
	}
	flag.Parse()
	prov, err := track.ParseProvider(*provider)
	if err != nil {
		log.Fatal(err)
	}
	session := func() string {
		if flag.NArg() < 2 {
			log.Fatalf("usage: claytool %s <session dir>", flag.Arg(0))
		}
		return flag.Arg(1)
	}
	switch flag.Arg(0) {
	case "devices":
		runDevices()
	case "synccheck":
		err = runSyncCheck(session())
	case "tracks":
		err = runOfflineTracks(session(), prov, *fovY)
	case "dump":
		err = runDump(session())
	case "frames":
		n := 200
		if flag.NArg() == 3 {
			if _, err := fmt.Sscan(flag.Arg(2), &n); err != nil {
				log.Fatal(err)
			}
		}
		err = runFrames(session(), n)
	case "landmarkcheck":
		err = runLandmarkCheck(session(), prov, *checkPNG)
	case "sweep":
		err = runSweep(*scenePath, session(), *only)
	default:
		flag.Usage()
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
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
