// Package frametrace records a timeline of what each frame spent its time on
// -- CPU spans by subsystem, GPU passes, and counters -- and writes it as a
// Chrome trace-event JSON file, which ui.perfetto.dev (or chrome://tracing)
// opens. It answers what averages cannot: which frame hitched, and what ran
// long in it.
//
// Recording is off by default and then costs one atomic load per span: Span
// returns a shared no-op without allocating. Turn it on with Start, and Stop
// writes the file.
//
//	defer frametrace.Span("update", "doors")()
package frametrace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// maxEvents caps a recording at roughly a minute of a busy frame: past it,
// events are dropped and the file says so.
const maxEvents = 1 << 20

type event struct {
	name, track string
	ph          byte // 'X' span, 'C' counter, 'i' instant
	start       time.Time
	dur         time.Duration
	value       float64
	// a counter with several series (Counters), or an instant's arguments
	args map[string]any
}

type recorder struct {
	mu      sync.Mutex
	t0      time.Time
	events  []event
	dropped int
	meta    map[string]any
}

var (
	active atomic.Bool
	rec    recorder
	noop   = func() {}
)

// Active reports whether a recording is running.
func Active() bool { return active.Load() }

// Start begins a new recording, discarding any unsaved one.
func Start() {
	rec.mu.Lock()
	rec.t0 = time.Now()
	rec.events = rec.events[:0]
	rec.dropped = 0
	rec.meta = map[string]any{"recorded": rec.t0.Format(time.RFC3339)}
	rec.mu.Unlock()
	active.Store(true)
}

// Meta records a fact about the whole recording -- the scene file, the
// renderer, the resolution -- written to the file's otherData, the trace-event
// format's slot for metadata. Call it after Start; a later call with the same
// key replaces the value.
func Meta(key string, v any) {
	if !active.Load() {
		return
	}
	rec.mu.Lock()
	rec.meta[key] = v
	rec.mu.Unlock()
}

// Counters records several values of one counter at this moment, each drawn
// as its own graph ("camera x", "camera y", ...): one event instead of one
// per value.
func Counters(name string, values map[string]float64) {
	if !active.Load() {
		return
	}
	args := make(map[string]any, len(values))
	for k, v := range values {
		args[k] = v
	}
	push(event{name: name, ph: 'C', start: time.Now(), args: args})
}

// MarkArgs is Mark with arguments, shown when the instant is selected.
func MarkArgs(track, name string, args map[string]any) {
	if !active.Load() {
		return
	}
	push(event{name: name, track: track, ph: 'i', start: time.Now(), args: args})
}

// Span starts a span on track (a row in the viewer: "update", "render", ...)
// and returns the function that ends it.
func Span(track, name string) func() {
	if !active.Load() {
		return noop
	}
	t0 := time.Now()
	return func() { Add(track, name, t0, time.Since(t0)) }
}

// Add records a span that has already happened, such as a GPU pass whose
// timing came back from the device.
func Add(track, name string, start time.Time, dur time.Duration) {
	if !active.Load() {
		return
	}
	push(event{name: name, track: track, ph: 'X', start: start, dur: dur})
}

// Counter records a value at this moment, drawn as a graph row (fps, GPU ms,
// lights, ...).
func Counter(name string, v float64) {
	if !active.Load() {
		return
	}
	push(event{name: name, ph: 'C', start: time.Now(), value: v})
}

// Mark records an instant on track: a scene reload, a door toggle.
func Mark(track, name string) {
	if !active.Load() {
		return
	}
	push(event{name: name, track: track, ph: 'i', start: time.Now()})
}

func push(e event) {
	rec.mu.Lock()
	if len(rec.events) < maxEvents {
		rec.events = append(rec.events, e)
	} else {
		rec.dropped++
	}
	rec.mu.Unlock()
}

// Stop ends the recording and writes it to path (directories are created).
// It returns how many events were written.
func Stop(path string) (int, error) {
	if !active.Swap(false) {
		return 0, fmt.Errorf("frametrace: not recording")
	}
	rec.mu.Lock()
	events := append([]event(nil), rec.events...)
	t0, dropped, meta := rec.t0, rec.dropped, rec.meta
	rec.events = rec.events[:0]
	rec.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	f, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if err := write(f, events, t0, dropped, meta); err != nil {
		return 0, err
	}
	return len(events), f.Close()
}

// The trace-event format: https://docs.google.com/document/d/1CvAClvFfyA5R-PhYUmn5OOQtYMH4h6I0nSsKchNAySU
type jsonEvent struct {
	Name string         `json:"name"`
	Ph   string         `json:"ph"`
	Ts   float64        `json:"ts"`
	Dur  *float64       `json:"dur,omitempty"`
	Pid  int            `json:"pid"`
	Tid  int            `json:"tid"`
	S    string         `json:"s,omitempty"`
	Args map[string]any `json:"args,omitempty"`
}

func write(f *os.File, events []event, t0 time.Time, dropped int, meta map[string]any) error {
	// One row per track, in the order tracks first appear.
	tids := map[string]int{}
	var tracks []string
	for _, e := range events {
		if e.ph == 'C' {
			continue
		}
		if _, ok := tids[e.track]; !ok {
			tids[e.track] = len(tids) + 1
			tracks = append(tracks, e.track)
		}
	}
	us := func(t time.Time) float64 { return float64(t.Sub(t0).Nanoseconds()) / 1000 }
	out := make([]jsonEvent, 0, len(events)+len(tracks)+2)
	out = append(out, jsonEvent{Name: "process_name", Ph: "M", Pid: 1, Args: map[string]any{"name": "raytracer"}})
	for i, tr := range tracks {
		out = append(out,
			jsonEvent{Name: "thread_name", Ph: "M", Pid: 1, Tid: tids[tr], Args: map[string]any{"name": tr}},
			jsonEvent{Name: "thread_sort_index", Ph: "M", Pid: 1, Tid: tids[tr], Args: map[string]any{"sort_index": i}})
	}
	if dropped > 0 {
		out = append(out, jsonEvent{Name: fmt.Sprintf("%d events dropped (recording full)", dropped), Ph: "i", Pid: 1, Tid: 1, S: "g"})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].start.Before(events[j].start) })
	for _, e := range events {
		je := jsonEvent{Name: e.name, Ph: string(e.ph), Ts: us(e.start), Pid: 1, Tid: tids[e.track]}
		switch e.ph {
		case 'X':
			d := float64(e.dur.Nanoseconds()) / 1000
			je.Dur = &d
		case 'C':
			je.Args = map[string]any{"value": e.value}
			if e.args != nil {
				je.Args = e.args
			}
		case 'i':
			je.S = "t"
			je.Args = e.args
		}
		out = append(out, je)
	}
	enc := json.NewEncoder(f)
	doc := map[string]any{"traceEvents": out, "displayTimeUnit": "ms"}
	if len(meta) > 0 {
		doc["otherData"] = meta
	}
	return enc.Encode(doc)
}
