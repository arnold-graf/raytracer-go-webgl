package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"sort"

	"raytracer/internal/render"
)

// heatPath is -heat: where the last timed frame's cost heatmap is written,
// as <heat>.png (false colour) and <heat>-overlay.png (over the frame).
var heatPath string

// heatRamp runs black, blue, magenta, orange, yellow, white: dark where a
// pixel is cheap, white at the scale's top.
var heatRamp = []color.RGBA{
	{0, 0, 0, 255}, {20, 30, 140, 255}, {150, 40, 160, 255},
	{235, 110, 40, 255}, {250, 220, 60, 255}, {255, 255, 255, 255},
}

func heatColor(v float64) color.RGBA {
	v = math.Max(0, math.Min(1, v))
	f := v * float64(len(heatRamp)-1)
	i := int(f)
	if i >= len(heatRamp)-1 {
		return heatRamp[len(heatRamp)-1]
	}
	t := f - float64(i)
	a, b := heatRamp[i], heatRamp[i+1]
	lerp := func(x, y uint8) uint8 { return uint8(float64(x) + (float64(y)-float64(x))*t + 0.5) }
	return color.RGBA{lerp(a.R, b.R), lerp(a.G, b.G), lerp(a.B, b.B), 255}
}

// writeHeat prints the heatmap's statistics and writes its two images. frame
// is the RGBA frame it was counted on, for the overlay.
func writeHeat(path string, hm render.Heatmap, frame []byte) error {
	px := hm.W * hm.H
	if px == 0 || len(hm.Rays[0]) < px {
		return fmt.Errorf("no heatmap was read back (pure Metal only)")
	}
	total := make([]float64, px)
	var sum [2]float64
	var shadow [2]float64
	for l := 0; l < 2; l++ {
		for i := 0; i < px; i++ {
			total[i] += float64(hm.Rays[l][i])
			sum[l] += float64(hm.Rays[l][i])
			shadow[l] += float64(hm.Shadow[l][i])
		}
	}
	sorted := append([]float64(nil), total...)
	sort.Float64s(sorted)
	pct := func(p float64) float64 { return sorted[int(p*float64(px-1))] }
	all := sum[0] + sum[1]
	fmt.Printf("heat     rays per pixel: mean %.1f  p50 %.0f  p95 %.0f  p99 %.0f  max %.0f\n",
		all/float64(px), pct(0.5), pct(0.95), pct(0.99), sorted[px-1])
	for l, name := range render.HeatmapLayers {
		if sum[l] == 0 {
			continue
		}
		fmt.Printf("  %-5s %5.1f%% of rays, %.0f%% of them shadow rays\n", name, 100*sum[l]/all, 100*shadow[l]/sum[l])
	}
	// Scale to p99, so a handful of extreme pixels don't wash the rest out.
	top := math.Max(pct(0.99), 1)
	heat := image.NewRGBA(image.Rect(0, 0, hm.W, hm.H))
	over := image.NewRGBA(image.Rect(0, 0, hm.W, hm.H))
	for i := 0; i < px; i++ {
		c := heatColor(total[i] / top)
		heat.SetRGBA(i%hm.W, i/hm.W, c)
		o := c
		if len(frame) >= px*4 {
			// The frame in grey underneath, so the hot spots can be placed.
			lum := 0.2126*float64(frame[i*4]) + 0.7152*float64(frame[i*4+1]) + 0.0722*float64(frame[i*4+2])
			mix := func(h uint8) uint8 { return uint8(0.35*lum + 0.65*float64(h) + 0.5) }
			o = color.RGBA{mix(c.R), mix(c.G), mix(c.B), 255}
		}
		over.SetRGBA(i%hm.W, i/hm.W, o)
	}
	// The raw planes too, for analysis: per pixel, little-endian uint32 rays
	// then shadow rays, main layer then AA layer.
	raw := make([]byte, 0, px*16)
	for l := 0; l < 2; l++ {
		for _, plane := range [][]uint32{hm.Rays[l], hm.Shadow[l]} {
			for _, v := range plane {
				raw = append(raw, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
			}
		}
	}
	if err := os.WriteFile(path+".raw", raw, 0o644); err != nil {
		return err
	}
	fmt.Printf("  wrote %s, %s and %s (white = %.0f rays, the p99)\n", path+".png", path+"-overlay.png", path+".raw", top)
	if err := writePNG(path+".png", heat); err != nil {
		return err
	}
	return writePNG(path+"-overlay.png", over)
}

func writePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
