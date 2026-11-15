package session

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"raytracer/internal/platform"
)

// DetectClaps finds sharp transients in mono samples: the first sample of
// each burst whose level jumps above both thresh and 10x the take's median
// level, at least refractory seconds after the last. It returns sample
// indices.
func DetectClaps(s []float32, rate int, thresh float64, refractory float64) []int {
	if len(s) == 0 {
		return nil
	}
	// Median of 10 ms window peaks: the room's level.
	win := rate / 100
	var peaks []float64
	for i := 0; i+win <= len(s); i += win {
		p := 0.0
		for _, v := range s[i : i+win] {
			p = math.Max(p, math.Abs(float64(v)))
		}
		peaks = append(peaks, p)
	}
	sorted := append([]float64(nil), peaks...)
	sort.Float64s(sorted)
	floor := 0.0
	if len(sorted) > 0 {
		floor = sorted[len(sorted)/2]
	}
	t := math.Max(thresh, 10*floor)
	var out []int
	last := -int(refractory * float64(rate))
	for i, v := range s {
		if math.Abs(float64(v)) >= t && i-last >= int(refractory*float64(rate)) {
			out = append(out, i)
			last = i
		}
	}
	return out
}

// SyncFrame is one video frame near a clap.
type SyncFrame struct {
	OffsetMs float64 // frame host time minus the clap's
	Motion   float64 // mean absolute luma change from the previous frame, 0..255
}

// SyncClap is one detected clap and the video around it.
type SyncClap struct {
	AudioSec float64 // seconds into audio.wav
	Frames   []SyncFrame
	Sheet    string // contact sheet PNG
}

// SyncCheck runs the clap test on a take: every clap in audio.wav, the video
// frames from 200 ms before to 133 ms after it, with their motion energy, and
// a contact sheet per clap. In an aligned take the frame where the hands meet
// is the one at about 0 ms (within one frame, 33 ms). The motion column helps:
// it peaks as the hands close and falls once they have met.
func SyncCheck(dir, outDir string) ([]SyncClap, error) {
	meta, err := ReadMeta(dir)
	if err != nil {
		return nil, err
	}
	if meta.Audio == nil || meta.Video == nil {
		return nil, fmt.Errorf("%s: need both audio and video", dir)
	}
	samples, rate, err := ReadWAV(filepath.Join(dir, meta.Audio.File))
	if err != nil {
		return nil, err
	}
	claps := DetectClaps(samples, rate, 0.2, 0.3)
	if len(claps) == 0 {
		return nil, fmt.Errorf("no claps found in %s", meta.Audio.File)
	}
	clapNs := make([]int64, len(claps))
	for i, c := range claps {
		clapNs[i] = meta.Audio.FirstHostNs + int64(c)*1e9/int64(rate)
	}

	mv, err := platform.OpenMovie(filepath.Join(dir, meta.Video.File))
	if err != nil {
		return nil, err
	}
	defer mv.Close()
	const before, after = 200e6, 133e6
	const tw, th = 320, 180
	type kept struct {
		img    *image.RGBA
		offset float64
		motion float64
	}
	perClap := make([][]kept, len(claps))
	var prev []float64
	var pts0 int64
	first := true
	for {
		f, ok, err := mv.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		if first {
			pts0, first = f.HostNs, false
		}
		host := meta.Video.FirstHostNs + (f.HostNs - pts0)
		luma := lumaGrid(f, 64, 36)
		motion := 0.0
		if prev != nil {
			for i := range luma {
				motion += math.Abs(luma[i] - prev[i])
			}
			motion /= float64(len(luma))
		}
		prev = luma
		for i, cn := range clapNs {
			if host >= cn-before && host <= cn+after {
				perClap[i] = append(perClap[i], kept{img: thumb(f, tw, th), offset: float64(host-cn) / 1e6, motion: motion})
			}
		}
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	var out []SyncClap
	for i, ks := range perClap {
		sc := SyncClap{AudioSec: float64(claps[i]) / float64(rate)}
		if len(ks) == 0 {
			out = append(out, sc)
			continue
		}
		cols := 4
		rows := (len(ks) + cols - 1) / cols
		sheet := image.NewRGBA(image.Rect(0, 0, cols*tw, rows*(th+16)))
		draw.Draw(sheet, sheet.Bounds(), image.NewUniform(color.Gray{24}), image.Point{}, draw.Src)
		nearest := 0
		for j, k := range ks {
			if math.Abs(k.offset) < math.Abs(ks[nearest].offset) {
				nearest = j
			}
		}
		for j, k := range ks {
			x, y := (j%cols)*tw, (j/cols)*(th+16)
			draw.Draw(sheet, image.Rect(x, y+16, x+tw, y+16+th), k.img, image.Point{}, draw.Src)
			label := fmt.Sprintf("%+.0f ms  motion %.1f", k.offset, k.motion)
			c := color.RGBA{220, 220, 220, 255}
			if j == nearest {
				c = color.RGBA{255, 80, 60, 255}
				outline(sheet, image.Rect(x, y+16, x+tw, y+16+th), c)
			}
			drawText(sheet, x+4, y+12, label, c)
			sc.Frames = append(sc.Frames, SyncFrame{OffsetMs: k.offset, Motion: k.motion})
		}
		sc.Sheet = filepath.Join(outDir, fmt.Sprintf("clap-%02d-%06.2fs.png", i+1, sc.AudioSec))
		if err := writePNG(sc.Sheet, sheet); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, nil
}

// lumaGrid averages a BGRA frame down to gw x gh luma cells.
func lumaGrid(f platform.Frame, gw, gh int) []float64 {
	out := make([]float64, gw*gh)
	cnt := make([]float64, gw*gh)
	for y := 0; y < f.H; y += 2 {
		gy := y * gh / f.H
		for x := 0; x < f.W; x += 2 {
			gx := x * gw / f.W
			p := f.Pix[(y*f.W+x)*4:]
			out[gy*gw+gx] += 0.114*float64(p[0]) + 0.587*float64(p[1]) + 0.299*float64(p[2])
			cnt[gy*gw+gx]++
		}
	}
	for i := range out {
		if cnt[i] > 0 {
			out[i] /= cnt[i]
		}
	}
	return out
}

// thumb scales a BGRA frame to w x h RGBA, mirrored like the live preview so
// the sheet reads like a mirror.
func thumb(f platform.Frame, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sy := y * f.H / h
		for x := 0; x < w; x++ {
			sx := (w - 1 - x) * f.W / w
			p := f.Pix[(sy*f.W+sx)*4:]
			o := (y*w + x) * 4
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = p[2], p[1], p[0], 255
		}
	}
	return img
}

func outline(img *image.RGBA, r image.Rectangle, c color.Color) {
	for t := 0; t < 3; t++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.Set(x, r.Min.Y+t, c)
			img.Set(x, r.Max.Y-1-t, c)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			img.Set(r.Min.X+t, y, c)
			img.Set(r.Max.X-1-t, y, c)
		}
	}
}

func drawText(img *image.RGBA, x, y int, s string, c color.Color) {
	d := &font.Drawer{Dst: img, Src: image.NewUniform(c), Face: basicfont.Face7x13, Dot: fixed.P(x, y)}
	d.DrawString(s)
}

func writePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}
