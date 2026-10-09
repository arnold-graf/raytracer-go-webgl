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
