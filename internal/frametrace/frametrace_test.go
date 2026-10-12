package frametrace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOffRecordsNothing(t *testing.T) {
	if Active() {
		t.Fatal("recording should start off")
	}
	Span("update", "doors")()
	Counter("fps", 60)
	if len(rec.events) != 0 {
		t.Fatalf("recorded %d events while off", len(rec.events))
	}
	if _, err := Stop(filepath.Join(t.TempDir(), "x.json")); err == nil {
		t.Fatal("Stop without Start should fail")
	}
}

func TestRecordingWritesTraceEvents(t *testing.T) {
	Start()
	end := Span("update", "doors")
	time.Sleep(time.Millisecond)
	end()
	Add("gpu", "trace_main", time.Now(), 9*time.Millisecond)
	Counter("gpu ms", 16.5)
	Mark("update", "reload")
	path := filepath.Join(t.TempDir(), "trace.json")
	n, err := Stop(path)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Fatalf("wrote %d events, want 4", n)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		TraceEvents []struct {
			Name string   `json:"name"`
			Ph   string   `json:"ph"`
			Dur  *float64 `json:"dur"`
			Tid  int      `json:"tid"`
		} `json:"traceEvents"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	found := map[string]string{}
	for _, e := range doc.TraceEvents {
		found[e.Name] = e.Ph
		if e.Name == "trace_main" && (e.Dur == nil || *e.Dur < 8999 || *e.Dur > 9001) {
			t.Fatalf("trace_main duration %v us, want 9000", e.Dur)
		}
	}
	for name, ph := range map[string]string{"doors": "X", "trace_main": "X", "gpu ms": "C", "reload": "i"} {
		if found[name] != ph {
			t.Fatalf("event %q has ph %q, want %q", name, found[name], ph)
		}
	}
	if Active() {
		t.Fatal("Stop should end the recording")
	}
}

func TestMetaAndMultiCounter(t *testing.T) {
	Meta("ignored", "while off")
	Start()
	Meta("scene", "scenes/office-sunset/index.toml")
	Counters("camera", map[string]float64{"x": 1.5, "yaw": 90})
	MarkArgs("info", "recording", map[string]any{"scene": "scenes/office-sunset/index.toml"})
	path := filepath.Join(t.TempDir(), "trace.json")
	if _, err := Stop(path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		OtherData   map[string]any `json:"otherData"`
		TraceEvents []struct {
			Name string         `json:"name"`
			Ph   string         `json:"ph"`
			Args map[string]any `json:"args"`
		} `json:"traceEvents"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OtherData["scene"] != "scenes/office-sunset/index.toml" || doc.OtherData["recorded"] == nil {
		t.Fatalf("otherData = %v", doc.OtherData)
	}
	if _, ok := doc.OtherData["ignored"]; ok {
		t.Fatal("Meta before Start must not survive into the recording")
	}
	var cam, mark bool
	for _, e := range doc.TraceEvents {
		if e.Name == "camera" && e.Ph == "C" && e.Args["x"] == 1.5 && e.Args["yaw"] == 90.0 {
			cam = true
		}
		if e.Name == "recording" && e.Ph == "i" && e.Args["scene"] != nil {
			mark = true
		}
	}
	if !cam || !mark {
		t.Fatalf("camera counter %v, recording mark %v", cam, mark)
	}
}
