package session

import (
	"path/filepath"
	"testing"
)

func TestWAVRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.wav")
	w, err := CreateWAV(path, 48000)
	if err != nil {
		t.Fatal(err)
	}
	want := []float32{0, 0.5, -0.25, 1, -1}
	if err := w.Write(want[:2]); err != nil {
		t.Fatal(err)
	}
	if err := w.Write(want[2:]); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, rate, err := ReadWAV(path)
	if err != nil {
		t.Fatal(err)
	}
	if rate != 48000 || len(got) != len(want) {
		t.Fatalf("rate %d, %d samples; want 48000, %d", rate, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sample %d = %v, want %v", i, got[i], want[i])
		}
	}
}
