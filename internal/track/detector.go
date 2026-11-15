package track

import (
	"math"
	"sort"
)

// Detection is one face found by BlazeFace, in camera pixels.
type Detection struct {
	MinX, MinY, MaxX, MaxY float64
	// Keypoints: right eye, left eye, nose tip, mouth centre, right ear
	// tragion, left ear tragion (the subject's right and left).
	Keypoints [6][2]float64
	Score     float64
}

// ROI is MediaPipe's face mesh crop for the detection: rotated so the eyes
// are level, square, 1.5x the box.
func (d Detection) ROI() Rect {
	return rectFromBox(d.MinX, d.MinY, d.MaxX, d.MaxY,
		d.Keypoints[0][0], d.Keypoints[0][1], d.Keypoints[1][0], d.Keypoints[1][1])
}

const (
	detInput    = 128
	detBoxes    = 896
	detCoords   = 16
	detMinScore = 0.5
	detNMSIoU   = 0.3
	detClip     = 100
)

// Detector runs BlazeFace short-range on the whole frame, letterboxed to
// 128x128 and normalized to [-1, 1], as face_detector_graph does.
type Detector struct {
	n       *net
	anchors []anchor
	cands   []Detection
}

// NewDetector loads face_detector.onnx.
func NewDetector(prov Provider) (*Detector, error) {
	n, err := newNet("face_detector.onnx", prov, 0,
		[]tensorSpec{{"input", []int64{1, detInput, detInput, 3}}},
		[]tensorSpec{{"regressors", []int64{1, detBoxes, detCoords}}, {"classificators", []int64{1, detBoxes, 1}}})
	if err != nil {
		return nil, err
	}
	return &Detector{n: n, anchors: faceDetectorAnchors(detInput)}, nil
}

// Detect returns the best face in the frame, or ok = false.
func (d *Detector) Detect(pix []byte, w, h int) (best Detection, ok bool, err error) {
	// Letterbox: the whole frame, padded to a square about its centre (w/2,
	// not (w-1)/2: see the package comment).
	s := float64(max(w, h))
	lb := Rect{CX: float64(w) / 2, CY: float64(h) / 2, W: s, H: s}
	Warp(pix, w, h, lb, detInput, d.n.inputs[0].GetData(), -1, 1, BorderZero)
	if err := d.n.Run(); err != nil {
		return Detection{}, false, err
	}
	d.cands = decodeDetections(d.n.outputs[0].GetData(), d.n.outputs[1].GetData(), d.anchors, lb, d.cands[:0])
	best, ok = weightedNMSBest(d.cands)
	return best, ok, nil
}

// Close releases the model.
func (d *Detector) Close() { d.n.Destroy() }

// decodeDetections is TensorsToDetectionsCalculator for this model: sigmoid
// scores clipped at +-100, boxes and keypoints as (x, y) offsets in input
// pixels from the anchor centre, and finally mapped through the letterbox
// rect into camera pixels.
func decodeDetections(reg, cls []float32, anchors []anchor, lb Rect, out []Detection) []Detection {
	for i, a := range anchors {
		logit := math.Max(-detClip, math.Min(detClip, float64(cls[i])))
		score := 1 / (1 + math.Exp(-logit))
		if score < detMinScore {
			continue
		}
		r := reg[i*detCoords : (i+1)*detCoords]
		cx := float64(r[0])/detInput + float64(a.x)
		cy := float64(r[1])/detInput + float64(a.y)
		bw := float64(r[2]) / detInput
		bh := float64(r[3]) / detInput
		var det Detection
		det.Score = score
		det.MinX, det.MinY = lb.ToImage(cx-bw/2, cy-bh/2)
		det.MaxX, det.MaxY = lb.ToImage(cx+bw/2, cy+bh/2)
		for k := 0; k < 6; k++ {
			kx := float64(r[4+2*k])/detInput + float64(a.x)
			ky := float64(r[5+2*k])/detInput + float64(a.y)
			det.Keypoints[k][0], det.Keypoints[k][1] = lb.ToImage(kx, ky)
		}
		out = append(out, det)
	}
	return out
}

// weightedNMSBest is NonMaxSuppressionCalculator's WEIGHTED algorithm, kept
// to the top face: the highest-scoring candidate, with its box and keypoints
// replaced by the score-weighted mean of every candidate overlapping it by
// more than the IoU threshold.
func weightedNMSBest(c []Detection) (Detection, bool) {
	if len(c) == 0 {
		return Detection{}, false
	}
	sort.Slice(c, func(i, j int) bool { return c[i].Score > c[j].Score })
	top := c[0]
	var acc Detection
	var total float64
	for _, d := range c {
		if iou(top, d) <= detNMSIoU {
			continue
		}
		w := d.Score
		total += w
		acc.MinX += w * d.MinX
		acc.MinY += w * d.MinY
		acc.MaxX += w * d.MaxX
		acc.MaxY += w * d.MaxY
		for k := range acc.Keypoints {
			acc.Keypoints[k][0] += w * d.Keypoints[k][0]
			acc.Keypoints[k][1] += w * d.Keypoints[k][1]
		}
	}
	acc.MinX /= total
	acc.MinY /= total
	acc.MaxX /= total
	acc.MaxY /= total
	for k := range acc.Keypoints {
		acc.Keypoints[k][0] /= total
		acc.Keypoints[k][1] /= total
	}
	acc.Score = top.Score
	return acc, true
}

func iou(a, b Detection) float64 {
	ix := math.Min(a.MaxX, b.MaxX) - math.Max(a.MinX, b.MinX)
	iy := math.Min(a.MaxY, b.MaxY) - math.Max(a.MinY, b.MinY)
	if ix <= 0 || iy <= 0 {
		return 0
	}
	inter := ix * iy
	ua := (a.MaxX-a.MinX)*(a.MaxY-a.MinY) + (b.MaxX-b.MinX)*(b.MaxY-b.MinY) - inter
	if ua <= 0 {
		return 0
	}
	return inter / ua
}
