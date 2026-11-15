package track

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"raytracer/internal/clay"
)

// runCalibration performs every step: it waits a while (nothing may be
// recorded before the key press), presses Record, and feeds the step's
// weights until the step completes. Neutral gets the neutral weights, every
// pose the peak weights.
func runCalibration(t *testing.T, neutral, peak Weights, neutralYaw float64) *Calibration {
	t.Helper()
	c := NewCalibrator()
	pose := Pose{R: rotYPR(neutralYaw, 0, 0), Scale: 1}
	ts := 10.0
	junk := Weights{}
	for i := range junk {
		junk[i] = 0.9
	}
	for step := range CalibSteps {
		// Getting into the pose: frames before the press are ignored.
		for k := 0; k < 20; k++ {
			c.Feed(&junk, pose, true, ts)
			ts += 1.0 / 30
		}
		w := peak
		if step == 0 {
			w = neutral
		}
		c.Record(ts)
		for k := 0; k < 200 && !c.Done() && !strings.Contains(c.Prompt(ts), fmt.Sprintf("%d/", step+2)); k++ {
			c.Feed(&w, pose, true, ts)
			ts += 1.0 / 30
		}
	}
	if !c.Done() {
		t.Fatal("calibration did not finish")
	}
	cal, err := c.Result()
	if err != nil {
		t.Fatal(err)
	}
	return cal
}

func TestCalibrationGainsOnlyChannelsThatMoved(t *testing.T) {
	var neutral, peak Weights
	neutral[clay.JawOpen], peak[clay.JawOpen] = 0.1, 0.6             // moved 0.5: gain 2
	neutral[clay.EyeLookInLeft], peak[clay.EyeLookInLeft] = 0.1, 0.2 // moved 0.1: no gain
	cal := runCalibration(t, neutral, peak, 0.2)
	if g := cal.Gain[clay.JawOpen]; math.Abs(float64(g)-2) > 1e-4 {
		t.Errorf("jawOpen gain %v, want 2", g)
	}
	if g := cal.Gain[clay.EyeLookInLeft]; g != 1 {
		t.Errorf("eyeLookInLeft gain %v, want 1 (below the %.1f threshold)", g, GainThreshold)
	}
	if b := cal.Baseline[clay.JawOpen]; math.Abs(float64(b)-0.1) > 1e-6 {
		t.Errorf("jawOpen baseline %v, want 0.1", b)
	}
	in := Weights{}
	in[clay.JawOpen], in[clay.EyeLookInLeft] = 0.35, 0.05
	var out Weights
	cal.Apply(&in, &out)
	if math.Abs(float64(out[clay.JawOpen])-0.5) > 1e-5 || out[clay.EyeLookInLeft] != 0 {
		t.Errorf("Apply: jawOpen %v (want 0.5), eyeLookInLeft %v (want clamped to 0)", out[clay.JawOpen], out[clay.EyeLookInLeft])
	}
	// The neutral head pose becomes identity.
	rel := cal.Relative(Pose{R: rotYPR(0.2, 0, 0), Scale: 1})
	if a := angleBetween(rel.R, rotYPR(0, 0, 0)); a > 1e-3 {
		t.Errorf("neutral pose relative to itself is %.4f° off identity", a)
	}
}

func TestCalibrationWaitsForRecord(t *testing.T) {
	c := NewCalibrator()
	var w Weights
	p := Pose{R: rotYPR(0, 0, 0), Scale: 1}
	for ts := 0.0; ts < 10; ts += 1.0 / 30 {
		c.Feed(&w, p, true, ts)
	}
	if c.Done() || !strings.Contains(c.Prompt(10), "1/") {
		t.Fatalf("advanced without a key press: %q", c.Prompt(10))
	}
}

func TestCalibrationRetriesStepWhenFaceLost(t *testing.T) {
	c := NewCalibrator()
	var w Weights
	p := Pose{R: rotYPR(0, 0, 0), Scale: 1}
	c.Record(0)
	c.Feed(&w, p, true, 0.5)
	c.Feed(&w, p, false, 0.6)
	if c.Done() {
		t.Fatal("losing the face ended the calibration")
	}
	if pr := c.Prompt(0.7); !strings.Contains(pr, "1/") || !strings.Contains(pr, "face lost") || strings.Contains(pr, "HOLD") {
		t.Fatalf("after losing the face: %q, want step 1 waiting again", pr)
	}
	c.Cancel()
	if _, err := c.Result(); !c.Done() || err == nil {
		t.Fatal("cancel did not end the calibration with an error")
	}
}

func TestCalibrationFileRemapsChannelsByName(t *testing.T) {
	cal := IdentityCalibration()
	cal.Baseline[clay.JawOpen], cal.Gain[clay.JawOpen] = 0.1, 2
	path := filepath.Join(t.TempDir(), "calibration.json")
	if err := cal.Save(path); err != nil {
		t.Fatal(err)
	}
	// Reorder the file's channels: swap the first two entries everywhere.
	var raw map[string]any
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	ch := raw["channels"].([]any)
	j := int(clay.JawOpen)
	ch[0], ch[j] = ch[j], ch[0]
	for _, k := range []string{"baseline", "gain"} {
		a := raw[k].([]any)
		a[0], a[j] = a[j], a[0]
	}
	b, _ = json.Marshal(raw)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LoadCalibration(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Baseline[clay.JawOpen] != 0.1 || got.Gain[clay.JawOpen] != 2 || got.Gain[clay.Neutral] != 1 {
		t.Fatalf("after remapping: jawOpen %v/%v, _neutral gain %v", got.Baseline[clay.JawOpen], got.Gain[clay.JawOpen], got.Gain[clay.Neutral])
	}
}

func TestPipelineResetsFiltersAfterLoss(t *testing.T) {
	p := NewPipeline(nil)
	var res Result
	res.Found = true
	res.Pose = Pose{R: rotYPR(0, 0, 0), Scale: 1}
	res.Weights[clay.JawOpen] = 0
	var s Sample
	p.Step(&res, 0, &s)
	res.Found = false
	p.Step(&res, 33e6, &s)
	if s.Found || s.Calibrated[clay.JawOpen] != 0 {
		t.Fatalf("lost frame carried weights: %+v", s.Calibrated[clay.JawOpen])
	}
	// After the loss, a new face is taken as is, not blended with the old one.
	res.Found = true
	res.Weights[clay.JawOpen] = 0.8
	p.Step(&res, 66e6, &s)
	if math.Abs(float64(s.Calibrated[clay.JawOpen])-0.8) > 1e-6 {
		t.Fatalf("first frame after loss filtered to %v, want 0.8", s.Calibrated[clay.JawOpen])
	}
}
