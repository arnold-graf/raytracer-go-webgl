package texture

import (
	"fmt"
	"hash/fnv"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"sync"

	"golang.org/x/image/draw"
)

// Image texture ids (TEX_IMAGE_* in the shader): pictures from files, one slice
// of a texture array each, stretched over the box face they are on.
const (
	ImageBase  = 128
	ImageCount = 48
	ImageSize  = 1024
)

// imageSlot is one picture. The aspect (width / height) of the canvas it hangs
// on decides how the file is cropped, and is known once the scene is loaded.
type imageSlot struct {
	path   string
	aspect float64
	stamp  string // file, time and aspect the pixels were made from
	pix    []byte
}

var (
	imageMu      sync.Mutex
	imageSlots   []*imageSlot
	imageVersion uint64
)

// IsImage reports whether id is a picture from a file.
func IsImage(id int) bool { return id >= ImageBase && id < ImageBase+ImageCount }

// imageID gives a path its slot. The same path always gets the same one.
func imageID(path string) (int, error) {
	if path == "" {
		return 0, fmt.Errorf("image texture wants image(path)")
	}
	imageMu.Lock()
	defer imageMu.Unlock()
	for i, s := range imageSlots {
		if s.path == path {
			return ImageBase + i, nil
		}
	}
	if len(imageSlots) == ImageCount {
		return 0, fmt.Errorf("image texture %q: more than %d images", path, ImageCount)
	}
	imageSlots = append(imageSlots, &imageSlot{path: path, aspect: 1})
	return ImageBase + len(imageSlots) - 1, nil
}

// LoadImages reads the pictures in use: aspects maps their ids to the shape of
// their canvas, resolve a path in the scene to one on disk. A file is cropped
// round its middle to fill the canvas. One that is missing gets a placeholder,
// so a scene can name paintings that are still to come; one that is there but
// unreadable gets it too, and the error is returned.
func LoadImages(aspects map[int]float64, resolve func(string) string) error {
	imageMu.Lock()
	defer imageMu.Unlock()
	var firstErr error
	var wg sync.WaitGroup
	var errMu sync.Mutex
	for id, a := range aspects {
		if !IsImage(id) || id-ImageBase >= len(imageSlots) || !(a > 0) {
			continue
		}
		s := imageSlots[id-ImageBase]
		file := resolve(s.path)
		stamp := fmt.Sprintf("%.4f", a)
		if st, err := os.Stat(file); err == nil {
			stamp += fmt.Sprint(file, st.ModTime().UnixNano(), st.Size())
		} else {
			file = ""
		}
		if stamp == s.stamp {
			continue
		}
		s.stamp, s.aspect = stamp, a
		imageVersion++
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if file != "" {
				if s.pix, err = readImage(file, a); err == nil {
					return
				}
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("image texture %s: %w", s.path, err)
				}
				errMu.Unlock()
			}
			s.pix = placeholderPainting(s.path, a)
		}()
	}
	wg.Wait()
	return firstErr
}

func readImage(file string, aspect float64) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	dst := image.NewRGBA(image.Rect(0, 0, ImageSize, ImageSize))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, coverCrop(src.Bounds(), aspect), draw.Src, nil)
	return dst.Pix, nil
}

// coverCrop is the largest part of r, round its middle, with the given aspect.
func coverCrop(r image.Rectangle, aspect float64) image.Rectangle {
	w, h := float64(r.Dx()), float64(r.Dy())
	if w > h*aspect {
		w = h * aspect
	} else {
		h = w / aspect
	}
	cw, ch := max(int(w+0.5), 1), max(int(h+0.5), 1)
	x, y := r.Min.X+(r.Dx()-cw)/2, r.Min.Y+(r.Dy()-ch)/2
	return image.Rect(x, y, x+cw, y+ch)
}

// Images returns every slot's sRGB pixels (nil for a picture not in use) and
// their version, which changes whenever a picture does.
func Images() ([][]byte, uint64) {
	imageMu.Lock()
	defer imageMu.Unlock()
	out := make([][]byte, len(imageSlots))
	for i, s := range imageSlots {
		out[i] = s.pix
	}
	return out, imageVersion
}

// placeholderPainting stands in for a file that is not there yet: an old master
// under brown varnish, too dark to make out much but a lit figure, a stormy
// landscape or a table with fruit, whichever the name happens to pick.
func placeholderPainting(name string, aspect float64) []byte {
	h := fnv.New32a()
	h.Write([]byte(name))
	seed := h.Sum32()
	rnd := func() float64 {
		seed = seed*1664525 + 1013904223
		return float64(seed>>8) / (1 << 24)
	}
	kind := int(rnd() * 3)
	const n = ImageSize
	type rgb [3]float64
	pix := make([]rgb, n*n)
	ox, oy := rnd()*100, rnd()*100
	horizon := 0.55 + 0.15*rnd()
	lx, ly := 0.25+0.5*rnd(), 0.2+0.15*rnd()
	for i := range pix {
		x, y := float64(i%n)/n, float64(i/n)/n
		m := 0.5 + 0.5*fbm(ox+x*4*aspect, oy+y*4, 0, 5)
		c := rgb{0.10 + 0.08*m, 0.068 + 0.055*m, 0.04 + 0.03*m}
		if kind == 1 {
			d := math.Hypot((x-lx)*aspect, (y-horizon+0.16)*2)
			g := math.Exp(-d*d*7) * (0.5 + m)
			if y < horizon+0.02*fbm(ox+x*9*aspect, 3, 0, 4) {
				c = rgb{0.13 + 0.16*m + 0.55*g, 0.13 + 0.13*m + 0.38*g, 0.13 + 0.09*m + 0.16*g}
			}
		} else {
			d := math.Hypot((x-lx)*aspect, y-ly)
			g := math.Exp(-d * d * 3)
			c = rgb{c[0] + 0.16*g, c[1] + 0.10*g, c[2] + 0.04*g}
		}
		pix[i] = c
	}
	// dab lays a soft-edged ellipse lit from the upper left, in canvas heights.
	dab := func(cx, cy, rx, ry, ang float64, col rgb) {
		s, co := math.Sincos(ang)
		R := math.Max(rx, ry) * 1.1
		x0, x1 := int((cx-R)/aspect*n), int((cx+R)/aspect*n)
		y0, y1 := int((cy-R)*n), int((cy+R)*n)
		for j := max(y0, 0); j < min(y1, n); j++ {
			for i := max(x0, 0); i < min(x1, n); i++ {
				px, py := float64(i)/n*aspect-cx, float64(j)/n-cy
				u, v := (px*co+py*s)/rx, (py*co-px*s)/ry
				wob := 0.12 * fbm(float64(i)*0.02, float64(j)*0.02, ox, 3)
				r := math.Sqrt(u*u+v*v) + wob
				if r >= 1.08 {
					continue
				}
				a := math.Min((1.08-r)/0.14, 1)
				li := math.Max(0.12, 0.62-0.5*(px/rx*0.7+py/ry*0.7)) * (0.86 + 0.5*wob*4)
				p := &pix[j*n+i]
				for k := range p {
					p[k] += (col[k]*li - p[k]) * a
				}
			}
		}
	}
	reds := []rgb{{0.62, 0.10, 0.07}, {0.12, 0.17, 0.36}, {0.48, 0.33, 0.10}, {0.30, 0.28, 0.24}}
	skin := rgb{0.95, 0.68, 0.46}
	switch kind {
	case 0: // figures, one of them in the light
		k := 1
		if aspect > 1.1 {
			k = 2 + int(rnd()*2)
		}
		for i := k - 1; i >= 0; i-- {
			cx := aspect * (0.5 + (float64(i)-float64(k-1)/2)*0.62/float64(k))
			f := 1.0
			if i != k/2 {
				f = 0.45
			}
			t := 0.24 + 0.05*rnd()
			robe := reds[int(rnd()*4)]
			for q := range robe {
				robe[q] *= f
			}
			sk := rgb{skin[0] * f, skin[1] * f, skin[2] * f}
			dab(cx, t+0.52, 0.25, 0.42, 0, robe)
			dab(cx-0.10, t+0.40, 0.09, 0.26, 0.5, rgb{robe[0] * 1.3, robe[1] * 1.3, robe[2] * 1.3})
			dab(cx+0.12, t+0.50, 0.07, 0.30, -0.35, rgb{robe[0] * 0.6, robe[1] * 0.6, robe[2] * 0.6})
			dab(cx, t+0.12, 0.10, 0.045, 0, rgb{0.8 * f, 0.76 * f, 0.66 * f})
			dab(cx+0.012, t-0.02, 0.085, 0.105, 0.1, rgb{0.10, 0.06, 0.04})
			dab(cx-0.005, t+0.012, 0.062, 0.085, 0.1, sk)
			dab(cx-0.03, t+0.42, 0.05, 0.032, 0.4, sk)
		}
	case 1: // trees and a ruin against the light
		for i := 0; i < 9; i++ {
			x := aspect * rnd()
			if math.Abs(x/aspect-lx) < 0.18 {
				continue
			}
			r := 0.07 + 0.13*rnd()
			dab(x, horizon-r*0.7, r, r*1.1, rnd(), rgb{0.10, 0.10, 0.045})
			dab(x, horizon+0.03, 0.012, r, 0, rgb{0.08, 0.05, 0.03})
		}
		for i := 0; i < 3; i++ {
			dab(aspect*lx+0.05+float64(i)*0.05, horizon-0.06, 0.013, 0.085, 0, rgb{0.55, 0.45, 0.30})
		}
		dab(aspect*0.5, 1.0, aspect*0.6, 0.2, 0.05, rgb{0.14, 0.11, 0.05})
	case 2: // a table with fruit, a jug, a white cloth
		dab(aspect*0.5, 1.02, aspect*0.75, 0.32, 0, rgb{0.24, 0.13, 0.07})
		dab(aspect*(lx+0.08), 0.78, 0.20, 0.10, 0.3, rgb{0.85, 0.80, 0.70})
		dab(aspect*lx, 0.55, 0.10, 0.20, 0, rgb{0.42, 0.33, 0.20})
		dab(aspect*lx, 0.36, 0.045, 0.06, 0, rgb{0.38, 0.30, 0.18})
		for i := 0; i < 11; i++ {
			r := 0.035 + 0.03*rnd()
			c := []rgb{{0.80, 0.22, 0.08}, {0.85, 0.52, 0.12}, {0.42, 0.45, 0.12}, {0.22, 0.07, 0.16}}[int(rnd()*4)]
			dab(aspect*(0.42+0.42*rnd()), 0.68+0.08*rnd(), r, r, 0, c)
		}
	}
	out := make([]byte, n*n*4)
	for i, c := range pix {
		x, y := float64(i%n)/n, float64(i/n)/n
		weave := 1 + 0.05*perlin(x*170*aspect, y*170, 0) + 0.10*fbm(x*30*aspect, y*8, oy, 3)
		edge := math.Min(math.Min(x, 1-x)*aspect, math.Min(y, 1-y))
		vig := 0.55 + 0.45*math.Min(edge/0.22, 1)
		for k := range c {
			out[i*4+k] = byte(255 * math.Min(math.Max(1.45*c[k]*weave*vig, 0), 1))
		}
		out[i*4+3] = 255
	}
	return out
}
