package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	"raytracer/internal/platform"
	"raytracer/internal/track"
)

// landmarkTolerancePx is the plan's M2 bar: mean landmark error against
// official MediaPipe under 1.5 px at 720p.
const landmarkTolerancePx = 1.5

type mpReference struct {
	Width, Height int
	Frames        []struct {
		Found bool
		LM    [][3]float64 `json:"lm"`
	}
}

// parseProvider reads -provider.
func parseProvider(s string) (track.Provider, error) {
	switch s {
	case "cpu":
		return track.CPU, nil
	case "coreml":
		return track.CoreML, nil
	}
	return 0, fmt.Errorf("unknown provider %q (cpu or coreml)", s)
}

// runLandmarkCheck is `clayface landmarkcheck <session>`: the Go tracker on
// the take's video.mov against tools/clayface/mp_reference.py's output, in
// image mode (detect every frame, the stage-by-stage check that gates M2)
// and video mode (tracking, reported for information: the trackers' ROI
// histories differ, and MediaPipe's video mode filters its output).
func runLandmarkCheck(dir string, prov track.Provider, pngDir string) error {
	pass := true
	for _, mode := range []string{"image", "video"} {
		ref, err := readReference(filepath.Join(dir, "reference", "mediapipe_"+mode+".json"))
		if err != nil {
			return fmt.Errorf("%w (run tmp/clayface-venv/bin/python -I tools/clayface/mp_reference.py %s)", err, dir)
		}
		tr, err := track.NewTracker(prov)
		if err != nil {
			return err
		}
		tr.DetectEveryFrame = mode == "image"
		st, err := compareMovie(filepath.Join(dir, "video.mov"), ref, tr, pngDir, mode)
		tr.Close()
		if err != nil {
			return err
		}
		verdict := "info"
		if mode == "image" {
			verdict = "PASS"
			if st.both == 0 || st.mean >= landmarkTolerancePx || st.onlyRef > 0 {
				verdict, pass = "FAIL", false
			}
		}
		fmt.Printf("%-5s %d frames: both found %d, only MediaPipe %d, only Go %d\n", mode, st.frames, st.both, st.onlyRef, st.onlyGo)
		fmt.Printf("      landmark error: mean %.3f px (bar %.1f), per-frame mean p95 %.3f px, worst frame %.3f px (#%d), worst point %.2f px  [%s]\n",
			st.mean, landmarkTolerancePx, st.p95, st.worstFrame, st.worstIdx, st.worstPoint, verdict)
		fmt.Printf("      tracker time per frame (%s): detector %.2f ms on %d frames, mesh %.2f ms\n",
			prov, st.detMs, st.detN, st.meshMs)
	}
	ok, err := reacquireCheck(filepath.Join(dir, "video.mov"), prov)
	if err != nil {
		return err
	}
	if !pass || !ok {
		return fmt.Errorf("landmark check failed")
	}
	return nil
}

// Re-acquisition: the plan wants the face found again within 200 ms of it
// returning. reacquireCheck replaces frames [gapStart, gapEnd) of the take
// with flat grey (the face leaves) and measures, in camera time plus compute,
// how long after the first real frame the tracker locks on again.
const (
	gapStart        = 60
	gapEnd          = 75
	reacquireBarMs  = 200
	cameraFrameMs   = 1000.0 / 30
	reacquireFrames = 40
)

func reacquireCheck(path string, prov track.Provider) (bool, error) {
	tr, err := track.NewTracker(prov)
	if err != nil {
		return false, err
	}
	defer tr.Close()
	mv, err := platform.OpenMovie(path)
	if err != nil {
		return false, err
	}
	defer mv.Close()
	var res track.Result
	var grey []byte
	lost, found := -1, -1
	var compute time.Duration
	for i := 0; i < gapEnd+reacquireFrames; i++ {
		f, ok, err := mv.Next()
		if err != nil {
			return false, err
		}
		if !ok {
			return false, fmt.Errorf("re-acquisition check needs %d frames, take has %d", gapEnd+reacquireFrames, i)
		}
		pix := f.Pix
		if i >= gapStart && i < gapEnd {
			if grey == nil {
				grey = make([]byte, len(f.Pix))
				for k := range grey {
					grey[k] = 128
				}
			}
			pix = grey
		}
		if err := tr.Process(pix, f.W, f.H, &res); err != nil {
			return false, err
		}
		switch {
		case i >= gapStart && i < gapEnd && !res.Found && lost < 0:
			lost = i
		case i >= gapEnd && res.Found && found < 0:
			found = i
			compute = res.DetectTime + res.MeshTime
		}
	}
	if lost < 0 || found < 0 {
		fmt.Printf("reacq lost on frame %d, found on frame %d  [FAIL]\n", lost, found)
		return false, nil
	}
	ms := float64(found-gapEnd)*cameraFrameMs + float64(compute.Microseconds())/1000
	verdict := "PASS"
	if ms >= reacquireBarMs {
		verdict = "FAIL"
	}
	fmt.Printf("reacq face removed on frames %d-%d: lost on frame %d, found again on frame %d, %.1f ms after it returned (bar %d ms)  [%s]\n",
		gapStart, gapEnd-1, lost, found, ms, reacquireBarMs, verdict)
	return verdict == "PASS", nil
}

func readReference(path string) (*mpReference, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r mpReference
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}

type compareStats struct {
	frames, both, onlyRef, onlyGo int
	mean, p95, worstFrame         float64
	worstIdx                      int
	worstPoint                    float64
	detMs, meshMs                 float64
	detN                          int
}

func compareMovie(path string, ref *mpReference, tr *track.Tracker, pngDir, mode string) (compareStats, error) {
	var st compareStats
	mv, err := platform.OpenMovie(path)
	if err != nil {
		return st, err
	}
	defer mv.Close()
	var res track.Result
	var perFrame []float64
	var det, mesh time.Duration
	for i := range ref.Frames {
		f, ok, err := mv.Next()
		if err != nil {
			return st, err
		}
		if !ok {
			break
		}
		if f.W != ref.Width || f.H != ref.Height {
			return st, fmt.Errorf("frame %d is %dx%d, reference %dx%d", i, f.W, f.H, ref.Width, ref.Height)
		}
		if err := tr.Process(f.Pix, f.W, f.H, &res); err != nil {
			return st, err
		}
		st.frames++
		det += res.DetectTime
		mesh += res.MeshTime
		if res.Detected {
			st.detN++
		}
		rf := ref.Frames[i]
		switch {
		case rf.Found && res.Found:
			st.both++
		case rf.Found:
			st.onlyRef++
			continue
		case res.Found:
			st.onlyGo++
			continue
		default:
			continue
		}
		var sum float64
		for k := range res.Landmarks {
			d := math.Hypot(float64(res.Landmarks[k][0])-rf.LM[k][0], float64(res.Landmarks[k][1])-rf.LM[k][1])
			sum += d
			st.worstPoint = math.Max(st.worstPoint, d)
		}
		m := sum / track.NumLandmarks
		if m > st.worstFrame {
			st.worstFrame, st.worstIdx = m, i
		}
		perFrame = append(perFrame, m)
		if pngDir != "" && i == 0 {
			if err := writeLandmarkPNG(filepath.Join(pngDir, "landmarks-"+mode+"-000.png"), f, &res.Landmarks, rf.LM); err != nil {
				return st, err
			}
		}
	}
	if len(perFrame) > 0 {
		var total float64
		for _, m := range perFrame {
			total += m
		}
		st.mean = total / float64(len(perFrame))
		sort.Float64s(perFrame)
		st.p95 = perFrame[min(len(perFrame)-1, int(0.95*float64(len(perFrame))))]
	}
	if st.frames > 0 {
		st.meshMs = float64(mesh.Microseconds()) / 1000 / float64(st.frames)
	}
	if st.detN > 0 {
		st.detMs = float64(det.Microseconds()) / 1000 / float64(st.detN)
	}
	return st, nil
}

// writeLandmarkPNG draws Go's landmarks (green) and MediaPipe's (magenta)
// over the frame.
func writeLandmarkPNG(path string, f platform.Frame, got *track.Landmarks, want [][3]float64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	rgba := make([]byte, len(f.Pix))
	for i := 0; i < len(rgba); i += 4 {
		rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = f.Pix[i+2], f.Pix[i+1], f.Pix[i], 255
	}
	dot := func(x, y float64, r, g, b byte) {
		cx, cy := int(math.Round(x)), int(math.Round(y))
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				px, py := cx+dx, cy+dy
				if px < 0 || py < 0 || px >= f.W || py >= f.H {
					continue
				}
				i := (py*f.W + px) * 4
				rgba[i], rgba[i+1], rgba[i+2] = r, g, b
			}
		}
	}
	for _, p := range want {
		dot(p[0], p[1], 255, 0, 255)
	}
	for _, p := range got {
		dot(float64(p[0]), float64(p[1]), 0, 255, 0)
	}
	return writePNG(path, rgba, f.W, f.H)
}
