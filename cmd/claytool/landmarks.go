package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	"raytracer/internal/clay"
	"raytracer/internal/platform"
	"raytracer/internal/track"
)

// The plan's bars against official MediaPipe: M2's mean landmark error
// under 1.5 px at 720p, and M3's max absolute blendshape difference.
const (
	landmarkTolerancePx  = 1.5
	blendshapeMaxAbsDiff = 0.05
)

type mpReference struct {
	Width, Height int
	Frames        []mpFrame
}

type mpFrame struct {
	Found       bool
	LM          [][3]float64 `json:"lm"`
	Blendshapes []float64    `json:"blendshapes"`
	Names       []string     `json:"names"`
	// Matrix is MediaPipe's facial transformation matrix, row-major.
	Matrix []float64 `json:"matrix"`
}

// runLandmarkCheck is `claytool landmarkcheck <session>`: the Go tracker on
// the take's video.mov against tools/clayface/mp_reference.py's output, in
// image mode (detect every frame, the stage-by-stage check that gates M2)
// and video mode (tracking, reported for information: the trackers' ROI
// histories differ, and MediaPipe's video mode One-Euro-filters its
// landmarks, where clayface filters weights and pose instead).
func runLandmarkCheck(dir string, prov track.Provider, pngDir string) error {
	pass := true
	for _, mode := range []string{"image", "video"} {
		ref, err := readReference(filepath.Join(dir, "reference", "mediapipe_"+mode+".json"))
		if err != nil {
			return fmt.Errorf("%w (run claytool frames %s, then tmp/clayface-venv/bin/python -I tools/clayface/mp_reference.py %s)", err, dir, dir)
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
		verdict, bsVerdict := "info", "info"
		if mode == "image" {
			verdict, bsVerdict = "PASS", "PASS"
			if st.both == 0 || st.mean >= landmarkTolerancePx || st.onlyRef > 0 {
				verdict, pass = "FAIL", false
			}
			if st.both == 0 || st.bsMax >= blendshapeMaxAbsDiff || st.nameErr != "" {
				bsVerdict, pass = "FAIL", false
			}
		}
		fmt.Printf("%-5s %d frames: both found %d, only MediaPipe %d, only Go %d\n", mode, st.frames, st.both, st.onlyRef, st.onlyGo)
		fmt.Printf("      landmark error: mean %.3f px (bar %.1f), per-frame mean p95 %.3f px, worst frame %.3f px (#%d), worst point %.2f px  [%s]\n",
			st.mean, landmarkTolerancePx, st.p95, st.worstFrame, st.worstIdx, st.worstPoint, verdict)
		names := "channel names match MediaPipe's categories"
		if st.nameErr != "" {
			names = st.nameErr
		}
		fmt.Printf("      blendshapes: max |diff| %.4f (bar %.2f, worst %s on frame %d), mean |diff| %.4f; %s  [%s]\n",
			st.bsMax, blendshapeMaxAbsDiff, st.bsWorstCh, st.bsWorstIdx, st.bsMean, names, bsVerdict)
		fmt.Printf("      blendshape model alone, on MediaPipe's landmarks: max |diff| %.5f\n", st.bsStageMax)
		fmt.Printf("      head pose vs MediaPipe's matrix: rotation mean %.2f° max %.2f°, yaw mean %.2f°, pitch mean %.2f°, translation mean %.2f cm  [info]\n",
			st.rotMean, st.rotMax, st.yawMean, st.pitchMean, st.transMean)
		fmt.Printf("      tracker time per frame (%s): detector %.2f ms on %d frames, mesh %.2f ms, blendshapes %.2f ms, pose %.3f ms\n",
			prov, st.detMs, st.detN, st.meshMs, st.bsMs, st.poseMs)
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
	detMs, meshMs, bsMs, poseMs   float64
	detN                          int

	bsMax, bsMean, bsStageMax float64
	bsWorstCh                 string
	bsWorstIdx                int
	nameErr                   string

	rotMean, rotMax, yawMean, pitchMean, transMean float64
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
	var det, mesh, bsT, poseT time.Duration
	stage, err := track.NewBlendshapes(track.CPU)
	if err != nil {
		return st, err
	}
	defer stage.Close()
	var bsSum float64
	var bsN int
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
		bsT += res.BlendTime
		poseT += res.PoseTime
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

		// Blendshapes: the whole Go pipeline, and the model alone on
		// MediaPipe's own landmarks.
		if st.nameErr == "" {
			st.nameErr = checkChannelNames(rf.Names)
		}
		for c, want := range rf.Blendshapes {
			d := math.Abs(float64(res.Weights[c]) - want)
			bsSum += d
			bsN++
			if d > st.bsMax {
				st.bsMax, st.bsWorstCh, st.bsWorstIdx = d, clay.Channel(c).String(), i
			}
		}
		var mpLM track.Landmarks
		for k := range mpLM {
			mpLM[k] = [3]float32{float32(rf.LM[k][0]), float32(rf.LM[k][1]), float32(rf.LM[k][2])}
		}
		var w track.Weights
		if err := stage.Run(&mpLM, &w); err != nil {
			return st, err
		}
		for c, want := range rf.Blendshapes {
			st.bsStageMax = math.Max(st.bsStageMax, math.Abs(float64(w[c])-want))
		}

		// Head pose against MediaPipe's transformation matrix.
		var mpPose track.Pose
		for r := 0; r < 3; r++ {
			for c := 0; c < 3; c++ {
				mpPose.R[r][c] = rf.Matrix[r*4+c]
			}
			mpPose.T[r] = rf.Matrix[r*4+3]
		}
		var tr float64
		for r := 0; r < 3; r++ {
			for c := 0; c < 3; c++ {
				tr += res.Pose.R[r][c] * mpPose.R[r][c]
			}
		}
		ang := math.Acos(math.Max(-1, math.Min(1, (tr-1)/2))) * 180 / math.Pi
		st.rotMean += ang
		st.rotMax = math.Max(st.rotMax, ang)
		gy, gp, _ := res.Pose.YawPitchRoll()
		my, mp, _ := mpPose.YawPitchRoll()
		st.yawMean += math.Abs(gy-my) * 180 / math.Pi
		st.pitchMean += math.Abs(gp-mp) * 180 / math.Pi
		st.transMean += math.Hypot(math.Hypot(res.Pose.T[0]-mpPose.T[0], res.Pose.T[1]-mpPose.T[1]), res.Pose.T[2]-mpPose.T[2])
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
	if bsN > 0 {
		st.bsMean = bsSum / float64(bsN)
	}
	if st.both > 0 {
		n := float64(st.both)
		st.rotMean /= n
		st.yawMean /= n
		st.pitchMean /= n
		st.transMean /= n
		st.bsMs = float64(bsT.Microseconds()) / 1000 / n
		st.poseMs = float64(poseT.Microseconds()) / 1000 / n
	}
	if st.frames > 0 {
		st.meshMs = float64(mesh.Microseconds()) / 1000 / float64(st.frames)
	}
	if st.detN > 0 {
		st.detMs = float64(det.Microseconds()) / 1000 / float64(st.detN)
	}
	return st, nil
}

// checkChannelNames compares MediaPipe's blendshape category names with
// clay's channel enum, index by index.
func checkChannelNames(names []string) string {
	if len(names) != int(clay.NumChannels) {
		return fmt.Sprintf("MediaPipe has %d categories, clay %d channels", len(names), clay.NumChannels)
	}
	for i, n := range names {
		if clay.Channel(i).String() != n {
			return fmt.Sprintf("channel %d is %q in clay, %q in MediaPipe", i, clay.Channel(i).String(), n)
		}
	}
	return ""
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

// runFrames is `claytool frames <session> [n]`: the first n frames of
// video.mov as decoded here (AVFoundation), written as raw 8-bit RGB to
// reference/frames.rgb (dimensions in frames.json), for mp_reference.py. Decoders disagree by a few
// levels on the same H.264 (OpenCV's YUV conversion is not AVFoundation's),
// which moves landmarks and blendshapes; the reference must see the pixels
// the Go pipeline sees.
func runFrames(dir string, n int) error {
	mv, err := platform.OpenMovie(filepath.Join(dir, "video.mov"))
	if err != nil {
		return err
	}
	defer mv.Close()
	if err := os.MkdirAll(filepath.Join(dir, "reference"), 0o755); err != nil {
		return err
	}
	out, err := os.Create(filepath.Join(dir, "reference", "frames.rgb"))
	if err != nil {
		return err
	}
	var rgb []byte
	var w, h, count int
	for count < n {
		f, ok, err := mv.Next()
		if err != nil {
			out.Close()
			return err
		}
		if !ok {
			break
		}
		w, h = f.W, f.H
		rgb = rgb[:0]
		for i := 0; i < len(f.Pix); i += 4 {
			rgb = append(rgb, f.Pix[i+2], f.Pix[i+1], f.Pix[i])
		}
		if _, err := out.Write(rgb); err != nil {
			out.Close()
			return err
		}
		count++
	}
	if err := out.Close(); err != nil {
		return err
	}
	dims, _ := json.Marshal(map[string]int{"width": w, "height": h, "frames": count})
	if err := os.WriteFile(filepath.Join(dir, "reference", "frames.json"), dims, 0o644); err != nil {
		return err
	}
	fmt.Printf("%d frames, %dx%d RGB -> %s\n", count, w, h, filepath.Join(dir, "reference", "frames.rgb"))
	return nil
}
