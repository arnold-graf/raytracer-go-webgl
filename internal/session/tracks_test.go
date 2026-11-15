package session

import (
	"path/filepath"
	"testing"

	"raytracer/internal/clay"
	"raytracer/internal/track"
)

func TestTracksRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tracks.bin")
	w, err := CreateTracks(path)
	if err != nil {
		t.Fatal(err)
	}
	var in []track.Sample
	for i := 0; i < 5; i++ {
		s := track.Sample{TimeNs: int64(i) * 33_333_333, Found: i != 2, Presence: 0.9}
		for c := range s.Raw {
			s.Raw[c] = float32(i*100+c) / 1000
			s.Calibrated[c] = float32(c) / 52
		}
		s.Pose, s.Head = clay.Identity, clay.HeadRotation(0.1*float64(i), 0, 0, [3]float64{1, 2, 3})
		in = append(in, s)
		if err := w.Write(&s); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := ReadTracks(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(in) {
		t.Fatalf("%d records, want %d", len(out), len(in))
	}
	for i := range in {
		if out[i] != in[i] {
			t.Fatalf("record %d: %+v, want %+v", i, out[i], in[i])
		}
	}
}

func TestTrackRecordSize(t *testing.T) {
	// Changing the record changes the file format: bump TracksVersion.
	if TrackRecordSize != 560 {
		t.Fatalf("record is %d bytes; the version 1 format is 560", TrackRecordSize)
	}
}
