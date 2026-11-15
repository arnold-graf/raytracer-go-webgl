package main

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"raytracer/internal/clay"
	"raytracer/internal/clayrender"
)

const (
	sweepW, sweepH = 512, 320 // the app's render size
	// sweepTicks frames per pose let MetalFX's temporal AA settle.
	sweepTicks = 12
	// sweepMinPixels: a channel at 1 that changes fewer pixels than this
	// (by more than sweepLevel in any channel) is reported as not moving
	// anything.
	sweepMinPixels = 30
	sweepLevel     = 12
)

// runSweep is `claytool sweep [-scene s] <outdir>`: the face at rest, then
// every channel at 1 on its own, rendered headless. It writes one PNG per
// channel, a labelled contact sheet and, per channel, how many pixels moved.
func runSweep(scenePath, dir string, only string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ren, err := clayrender.New(scenePath, sweepW, sweepH, false)
	if err != nil {
		return err
	}
	defer ren.Release()
	t := 0.0
	render := func(f clay.Frame) ([]byte, error) {
		var buf []byte
		for i := 0; i < sweepTicks; i++ {
			b, err := ren.Render(f, t)
			if err != nil {
				return nil, err
			}
			t += 1.0 / 60
			buf = b
		}
		return append([]byte(nil), buf...), nil
	}
	start := time.Now()
	log.Printf("sweep: rendering the rest pose (the first frame waits for the pipeline compile, minutes after a shader change)")
	rest, err := render(clay.NeutralFrame())
	if err != nil {
		return err
	}
	log.Printf("sweep: rest pose after %.1f s, GPU %.2f ms", time.Since(start).Seconds(), ren.GPUms())
	if err := writePNG(filepath.Join(dir, "00-rest.png"), rest, sweepW, sweepH); err != nil {
		return err
	}
	type tile struct {
		name string
		pix  []byte
	}
	tiles := []tile{{"rest", rest}}
	still := 0
	for c := clay.Channel(1); c < clay.NumChannels; c++ {
		if only != "" && c.String() != only {
			continue
		}
		f := clay.NeutralFrame()
		f.Weights[c] = 1
		pix, err := render(f)
		if err != nil {
			return err
		}
		moved := 0
		for i := 0; i < len(pix); i += 4 {
			for k := 0; k < 3; k++ {
				d := int(pix[i+k]) - int(rest[i+k])
				if d > sweepLevel || d < -sweepLevel {
					moved++
					break
				}
			}
		}
		note := ""
		if moved < sweepMinPixels {
			note = "  <- moves nothing visible"
			still++
		}
		fmt.Printf("%2d %-20s %6d px moved%s\n", int(c), c, moved, note)
		if err := writePNG(filepath.Join(dir, fmt.Sprintf("%02d-%s.png", int(c), c)), pix, sweepW, sweepH); err != nil {
			return err
		}
		tiles = append(tiles, tile{c.String(), pix})
	}
	// Contact sheet: the face region at full resolution, 8 across, labelled.
	const cols, cx, cy, tw, th = 8, 156, 28, 200, 240
	rows := (len(tiles) + cols - 1) / cols
	sheet := image.NewRGBA(image.Rect(0, 0, cols*tw, rows*th))
	draw.Draw(sheet, sheet.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	for i, tl := range tiles {
		ox, oy := (i%cols)*tw, (i/cols)*th
		for y := 0; y < th; y++ {
			for x := 0; x < tw; x++ {
				j := ((cy+y)*sweepW + cx + x) * 4
				sheet.Set(ox+x, oy+y, color.RGBA{tl.pix[j], tl.pix[j+1], tl.pix[j+2], 255})
			}
		}
		d := font.Drawer{Dst: sheet, Src: image.NewUniform(color.RGBA{255, 230, 80, 255}), Face: basicfont.Face7x13,
			Dot: fixed.P(ox+4, oy+14)}
		d.DrawString(tl.name)
	}
	out := filepath.Join(dir, "sheet.png")
	fh, err := os.Create(out)
	if err != nil {
		return err
	}
	if err := png.Encode(fh, sheet); err != nil {
		fh.Close()
		return err
	}
	if err := fh.Close(); err != nil {
		return err
	}
	log.Printf("sweep: %d channels, %d move nothing visible; sheet %s (%.0f s)", len(tiles)-1, still, out, time.Since(start).Seconds())
	return nil
}
