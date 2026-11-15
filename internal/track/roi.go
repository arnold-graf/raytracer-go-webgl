// Package track reproduces MediaPipe Face Landmarker's detection and face
// mesh stages in Go: a rotated region of interest (ROI) is warped out of the
// camera frame on the CPU and fed to the ONNX conversions of MediaPipe's
// models, and the landmarks are mapped back into camera pixels.
//
// All geometry is in camera pixels as MediaPipe has it: normalized
// coordinates times the image size, so the frame spans [0, w] and the centre
// is (w/2, h/2). Warp then samples those coordinates as OpenCV pixel indices
// (pixel centres at integers), as MediaPipe's CPU path does by handing them
// to warpPerspective. The half-pixel inconsistency is part of what the models
// were trained on: centring the detector's letterbox at (w-1)/2 instead
// moved landmarks by 0.4 px and mouthPucker by 0.09 against MediaPipe.
package track

import "math"

// Rect is a rotated square or rectangle in camera pixels. Angle is in
// radians; a positive angle turns the rect's x axis towards +y (clockwise on
// screen, since y points down).
type Rect struct {
	CX, CY float64
	W, H   float64
	Angle  float64
}

// ToImage maps normalized rect coordinates (u, v in [0, 1], (0, 0) the rect's
// top-left corner before rotation) to camera pixels.
func (r Rect) ToImage(u, v float64) (x, y float64) {
	dx, dy := (u-0.5)*r.W, (v-0.5)*r.H
	s, c := math.Sincos(r.Angle)
	return r.CX + c*dx - s*dy, r.CY + s*dx + c*dy
}

// rectFromBox builds MediaPipe's ROI from an axis-aligned box and two
// keypoints that define the roll: DetectionsToRectsCalculator (rotation from
// the vector p0 -> p1, target angle 0) followed by RectTransformationCalculator
// (scale 1.5, square_long).
func rectFromBox(minX, minY, maxX, maxY, x0, y0, x1, y1 float64) Rect {
	angle := normalizeAngle(-math.Atan2(-(y1 - y0), x1-x0))
	w, h := (maxX-minX)*1.5, (maxY-minY)*1.5
	s := math.Max(w, h)
	return Rect{CX: (minX + maxX) / 2, CY: (minY + maxY) / 2, W: s, H: s, Angle: angle}
}

func normalizeAngle(a float64) float64 {
	return a - 2*math.Pi*math.Floor((a+math.Pi)/(2*math.Pi))
}

// Border is what the warp samples outside the camera frame.
type Border int

const (
	// BorderZero samples black.
	BorderZero Border = iota
	// BorderReplicate clamps to the nearest edge pixel.
	BorderReplicate
)

// Warp samples rect out of a tightly packed BGRA frame into dst, an n x n x 3
// RGB float32 tensor in NHWC order, mapping 0..255 linearly to lo..hi. It
// follows OpenCV's warpPerspective as MediaPipe drives it: output index i
// lands on the rect corner plus i/n of an edge, sampled bilinearly.
func Warp(pix []byte, w, h int, r Rect, n int, dst []float32, lo, hi float32, border Border) {
	scale := (hi - lo) / 255
	s, c := math.Sincos(r.Angle)
	// Source position of output (0, 0) and the per-step vectors along the
	// output's x and y axes.
	ox, oy := r.ToImage(0, 0)
	ux, uy := c*r.W/float64(n), s*r.W/float64(n)
	vx, vy := -s*r.H/float64(n), c*r.H/float64(n)
	stride := w * 4
	at := func(x, y int) (b, g, rr float32, ok bool) {
		if x < 0 || y < 0 || x >= w || y >= h {
			if border == BorderZero {
				return 0, 0, 0, false
			}
			x = min(max(x, 0), w-1)
			y = min(max(y, 0), h-1)
		}
		i := y*stride + x*4
		return float32(pix[i]), float32(pix[i+1]), float32(pix[i+2]), true
	}
	k := 0
	for j := 0; j < n; j++ {
		rx := ox + vx*float64(j)
		ry := oy + vy*float64(j)
		for i := 0; i < n; i++ {
			sx := rx + ux*float64(i)
			sy := ry + uy*float64(i)
			x0f, y0f := math.Floor(sx), math.Floor(sy)
			fx, fy := float32(sx-x0f), float32(sy-y0f)
			x0, y0 := int(x0f), int(y0f)
			var R, G, B float32
			if x0 >= 0 && y0 >= 0 && x0+1 < w && y0+1 < h {
				// Fast path: all four taps inside.
				p := pix[y0*stride+x0*4:]
				q := pix[(y0+1)*stride+x0*4:]
				w00, w10 := (1-fx)*(1-fy), fx*(1-fy)
				w01, w11 := (1-fx)*fy, fx*fy
				B = w00*float32(p[0]) + w10*float32(p[4]) + w01*float32(q[0]) + w11*float32(q[4])
				G = w00*float32(p[1]) + w10*float32(p[5]) + w01*float32(q[1]) + w11*float32(q[5])
				R = w00*float32(p[2]) + w10*float32(p[6]) + w01*float32(q[2]) + w11*float32(q[6])
			} else {
				b00, g00, r00, _ := at(x0, y0)
				b10, g10, r10, _ := at(x0+1, y0)
				b01, g01, r01, _ := at(x0, y0+1)
				b11, g11, r11, _ := at(x0+1, y0+1)
				w00, w10 := (1-fx)*(1-fy), fx*(1-fy)
				w01, w11 := (1-fx)*fy, fx*fy
				B = w00*b00 + w10*b10 + w01*b01 + w11*b11
				G = w00*g00 + w10*g10 + w01*g01 + w11*g11
				R = w00*r00 + w10*r10 + w01*r01 + w11*r11
			}
			dst[k] = lo + R*scale
			dst[k+1] = lo + G*scale
			dst[k+2] = lo + B*scale
			k += 3
		}
	}
}
