package track

import (
	"math"
	"testing"
)

// testImage is a BGRA image whose channels encode the pixel position: R = x,
// G = y, B = 7.
func testImage(w, h int) []byte {
	pix := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := (y*w + x) * 4
			pix[i], pix[i+1], pix[i+2], pix[i+3] = 7, byte(y), byte(x), 255
		}
	}
	return pix
}

func TestWarpIdentity(t *testing.T) {
	const n = 32
	pix := testImage(n, n)
	dst := make([]float32, n*n*3)
	Warp(pix, n, n, Rect{CX: n / 2, CY: n / 2, W: n, H: n}, n, dst, 0, 255, BorderZero)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			k := (y*n + x) * 3
			if dst[k] != float32(x) || dst[k+1] != float32(y) || dst[k+2] != 7 {
				t.Fatalf("(%d,%d) = %v, want R=%d G=%d B=7", x, y, dst[k:k+3], x, y)
			}
		}
	}
}

func TestWarpRotationFollowsToImage(t *testing.T) {
	const w, h, n = 64, 48, 16
	pix := testImage(w, h)
	r := Rect{CX: 30, CY: 22, W: 20, H: 20, Angle: 0.4}
	dst := make([]float32, n*n*3)
	Warp(pix, w, h, r, n, dst, 0, 255, BorderZero)
	for j := 0; j < n; j++ {
		for i := 0; i < n; i++ {
			// The test image is linear in x and y, so bilinear sampling
			// reproduces the source position exactly.
			x, y := r.ToImage(float64(i)/n, float64(j)/n)
			k := (j*n + i) * 3
			if math.Abs(float64(dst[k])-x) > 1e-3 || math.Abs(float64(dst[k+1])-y) > 1e-3 {
				t.Fatalf("output (%d,%d) sampled (%.3f,%.3f), want (%.3f,%.3f)", i, j, dst[k], dst[k+1], x, y)
			}
		}
	}
}

func TestWarpRangeAndBorder(t *testing.T) {
	pix := []byte{255, 255, 255, 255} // one white pixel
	dst := make([]float32, 2*2*3)
	// A 2x2 output over a 4-pixel square centred on the pixel: (0,0) lands
	// outside at (-1,-1), (1,1) on the pixel.
	Warp(pix, 1, 1, Rect{CX: 0, CY: 0, W: 2, H: 2}, 2, dst, -1, 1, BorderZero)
	if dst[0] != -1 || math.Abs(float64(dst[9])-1) > 1e-5 {
		t.Fatalf("zero border %v, want -1 outside and 1 on the pixel", dst)
	}
	Warp(pix, 1, 1, Rect{CX: 0, CY: 0, W: 2, H: 2}, 2, dst, -1, 1, BorderReplicate)
	if math.Abs(float64(dst[0])-1) > 1e-5 {
		t.Fatalf("replicate border gave %v outside, want 1", dst[0])
	}
}

func TestRectFromBoxRoll(t *testing.T) {
	// Eyes level: no roll, square of 1.5x the long side.
	r := rectFromBox(100, 100, 200, 160, 120, 120, 180, 120)
	if r.Angle != 0 || r.W != 150 || r.H != 150 || r.CX != 150 || r.CY != 130 {
		t.Fatalf("level eyes: %+v", r)
	}
	// The second eye lower on screen: the crop's x axis must run along the
	// eye line, so the eyes come out level.
	x0, y0, x1, y1 := 120.0, 120.0, 180.0, 140.0
	r = rectFromBox(100, 100, 200, 160, x0, y0, x1, y1)
	ax, ay := r.ToImage(0, 0.5)
	bx, by := r.ToImage(1, 0.5)
	cross := (bx-ax)*(y1-y0) - (by-ay)*(x1-x0)
	dot := (bx-ax)*(x1-x0) + (by-ay)*(y1-y0)
	if math.Abs(cross) > 1e-9 || dot <= 0 {
		t.Fatalf("crop x axis (%.2f,%.2f) not along the eye line (%.0f,%.0f)", bx-ax, by-ay, x1-x0, y1-y0)
	}
}

func TestFaceDetectorAnchors(t *testing.T) {
	a := faceDetectorAnchors(128)
	if len(a) != 896 {
		t.Fatalf("%d anchors, want 896", len(a))
	}
	// 16x16 grid, 2 per cell, then 8x8, 6 per cell.
	if a[0] != (anchor{0.5 / 16, 0.5 / 16}) || a[1] != a[0] || a[2] != (anchor{1.5 / 16, 0.5 / 16}) {
		t.Fatalf("first anchors %v", a[:3])
	}
	if a[512] != (anchor{0.5 / 8, 0.5 / 8}) || a[517] != a[512] || a[518] != (anchor{1.5 / 8, 0.5 / 8}) {
		t.Fatalf("first 8x8 anchors %v", a[512:519])
	}
	if a[895] != (anchor{7.5 / 8, 7.5 / 8}) {
		t.Fatalf("last anchor %v", a[895])
	}
}

func TestDecodeDetections(t *testing.T) {
	anchors := []anchor{{0.25, 0.5}, {0.75, 0.5}}
	reg := make([]float32, 2*detCoords)
	cls := []float32{3, -3} // only the first scores above 0.5
	// Box centred 16 input pixels right of the anchor, 32x64 input pixels;
	// right eye keypoint on the anchor.
	reg[0], reg[1], reg[2], reg[3] = 16, 0, 32, 64
	lb := Rect{CX: 64, CY: 64, W: 128, H: 128} // input pixels == camera pixels
	got := decodeDetections(reg, cls, anchors, lb, nil)
	if len(got) != 1 {
		t.Fatalf("%d detections, want 1", len(got))
	}
	d := got[0]
	if d.MinX != 32 || d.MaxX != 64 || d.MinY != 32 || d.MaxY != 96 {
		t.Fatalf("box %+v, want x 32..64, y 32..96", d)
	}
	if d.Keypoints[0] != [2]float64{32, 64} {
		t.Fatalf("keypoint %v, want (32, 64)", d.Keypoints[0])
	}
}

func TestWeightedNMSBest(t *testing.T) {
	c := []Detection{
		{MinX: 10, MinY: 10, MaxX: 20, MaxY: 20, Score: 0.6},
		{MinX: 0, MinY: 0, MaxX: 10, MaxY: 10, Score: 0.9},
		{MinX: 50, MinY: 50, MaxX: 60, MaxY: 60, Score: 0.8}, // no overlap
		{MinX: 1, MinY: 1, MaxX: 11, MaxY: 11, Score: 0.3},
	}
	b, ok := weightedNMSBest(c)
	if !ok || b.Score != 0.9 {
		t.Fatalf("best %+v", b)
	}
	// The 0.9 and 0.3 boxes overlap (IoU 0.68); the others do not.
	want := (0.9*0 + 0.3*1) / 1.2
	if math.Abs(b.MinX-want) > 1e-12 {
		t.Fatalf("MinX %.4f, want %.4f", b.MinX, want)
	}
	if _, ok := weightedNMSBest(nil); ok {
		t.Fatal("found a face among no candidates")
	}
}

// TestTrackerFindsNoFaceInGrey loads the real models; it skips when the
// runtime has not been fetched.
func TestTrackerFindsNoFaceInGrey(t *testing.T) {
	if err := InitRuntime(); err != nil {
		t.Skip(err)
	}
	tr, err := NewTracker(CPU)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	const w, h = 320, 240
	pix := make([]byte, w*h*4)
	for i := range pix {
		pix[i] = 128
	}
	var res Result
	if err := tr.Process(pix, w, h, &res); err != nil {
		t.Fatal(err)
	}
	if res.Found || !res.Detected {
		t.Fatalf("grey frame: found %v, detected %v", res.Found, res.Detected)
	}
}
