package session

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"raytracer/internal/clay"
	"raytracer/internal/track"
)

// tracks.bin: a 24-byte header, then one fixed-size little-endian record per
// tracker frame.
//
//	header:  magic "CFTRACKS", uint32 version, uint32 record size,
//	         uint32 channel count, uint32 reserved
//	record:  int64 host time (ns), float32 presence, uint32 flags (bit 0:
//	         face found), float32 raw[channels], float32 calibrated[channels],
//	         float32 pose[16] (metric camera space, cm, column-major),
//	         float32 head[16] (filtered, neutral-relative)
const (
	tracksMagic   = "CFTRACKS"
	TracksVersion = 1
	tracksHeader  = 24
	// TrackRecordSize is one record's size in bytes.
	TrackRecordSize = 8 + 4 + 4 + 2*4*int(clay.NumChannels) + 2*4*16
)

const trackFound = 1

// TracksWriter writes tracks.bin.
type TracksWriter struct {
	f   *os.File
	w   *bufio.Writer
	buf []byte
	n   int64
}

// CreateTracks creates path and writes the header.
func CreateTracks(path string) (*TracksWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	t := &TracksWriter{f: f, w: bufio.NewWriterSize(f, 64<<10), buf: make([]byte, TrackRecordSize)}
	h := make([]byte, tracksHeader)
	copy(h, tracksMagic)
	binary.LittleEndian.PutUint32(h[8:], TracksVersion)
	binary.LittleEndian.PutUint32(h[12:], uint32(TrackRecordSize))
	binary.LittleEndian.PutUint32(h[16:], uint32(clay.NumChannels))
	if _, err := t.w.Write(h); err != nil {
		f.Close()
		return nil, err
	}
	return t, nil
}

// Write appends one sample.
func (t *TracksWriter) Write(s *track.Sample) error {
	encodeSample(t.buf, s)
	t.n++
	_, err := t.w.Write(t.buf)
	return err
}

// Records is the number written so far.
func (t *TracksWriter) Records() int64 { return t.n }

// Close flushes and closes the file.
func (t *TracksWriter) Close() error {
	err := t.w.Flush()
	if cerr := t.f.Close(); err == nil {
		err = cerr
	}
	return err
}

func encodeSample(b []byte, s *track.Sample) {
	le := binary.LittleEndian
	le.PutUint64(b[0:], uint64(s.TimeNs))
	le.PutUint32(b[8:], math.Float32bits(s.Presence))
	var flags uint32
	if s.Found {
		flags |= trackFound
	}
	le.PutUint32(b[12:], flags)
	o := 16
	for _, arr := range [][]float32{s.Raw[:], s.Calibrated[:], s.Pose[:], s.Head[:]} {
		for _, v := range arr {
			le.PutUint32(b[o:], math.Float32bits(v))
			o += 4
		}
	}
}

func decodeSample(b []byte, s *track.Sample) {
	le := binary.LittleEndian
	s.TimeNs = int64(le.Uint64(b[0:]))
	s.Presence = math.Float32frombits(le.Uint32(b[8:]))
	s.Found = le.Uint32(b[12:])&trackFound != 0
	o := 16
	for _, arr := range [][]float32{s.Raw[:], s.Calibrated[:], s.Pose[:], s.Head[:]} {
		for i := range arr {
			arr[i] = math.Float32frombits(le.Uint32(b[o:]))
			o += 4
		}
	}
}

// ReadTracks reads a whole tracks.bin.
func ReadTracks(path string) ([]track.Sample, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < tracksHeader || !bytes.Equal(b[:8], []byte(tracksMagic)) {
		return nil, errors.New(path + ": not a tracks.bin")
	}
	le := binary.LittleEndian
	if v := le.Uint32(b[8:]); v != TracksVersion {
		return nil, fmt.Errorf("%s: version %d, want %d", path, v, TracksVersion)
	}
	if rs, ch := le.Uint32(b[12:]), le.Uint32(b[16:]); rs != uint32(TrackRecordSize) || ch != uint32(clay.NumChannels) {
		return nil, fmt.Errorf("%s: record size %d with %d channels, want %d with %d", path, rs, ch, TrackRecordSize, clay.NumChannels)
	}
	body := b[tracksHeader:]
	if len(body)%TrackRecordSize != 0 {
		return nil, fmt.Errorf("%s: %w (%d trailing bytes)", path, io.ErrUnexpectedEOF, len(body)%TrackRecordSize)
	}
	out := make([]track.Sample, len(body)/TrackRecordSize)
	for i := range out {
		decodeSample(body[i*TrackRecordSize:], &out[i])
	}
	return out, nil
}
