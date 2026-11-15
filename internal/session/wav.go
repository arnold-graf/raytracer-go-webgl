package session

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
)

// WAVWriter streams mono 32-bit float samples into a WAVE file
// (WAVE_FORMAT_IEEE_FLOAT). The sizes in the header are patched on Close, so
// a take cut off by a crash still has its samples, just a header that says
// zero.
type WAVWriter struct {
	f       *os.File
	w       *bufio.Writer
	rate    int
	samples int64
	scratch []byte
}

const wavHeaderBytes = 58 // RIFF + fmt (18) + fact + data headers

// CreateWAV creates path for mono float32 at rate Hz.
func CreateWAV(path string, rate int) (*WAVWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	w := &WAVWriter{f: f, w: bufio.NewWriterSize(f, 1<<16), rate: rate}
	if err := w.header(); err != nil {
		f.Close()
		return nil, err
	}
	return w, nil
}

func (w *WAVWriter) header() error {
	var h [wavHeaderBytes]byte
	le := binary.LittleEndian
	dataBytes := uint32(w.samples * 4)
	copy(h[0:], "RIFF")
	le.PutUint32(h[4:], uint32(wavHeaderBytes-8)+dataBytes)
	copy(h[8:], "WAVE")
	copy(h[12:], "fmt ")
	le.PutUint32(h[16:], 18)
	le.PutUint16(h[20:], 3) // WAVE_FORMAT_IEEE_FLOAT
	le.PutUint16(h[22:], 1) // mono
	le.PutUint32(h[24:], uint32(w.rate))
	le.PutUint32(h[28:], uint32(w.rate*4))
	le.PutUint16(h[32:], 4)
	le.PutUint16(h[34:], 32)
	le.PutUint16(h[36:], 0) // cbSize
	copy(h[38:], "fact")
	le.PutUint32(h[42:], 4)
	le.PutUint32(h[46:], uint32(w.samples))
	copy(h[50:], "data")
	le.PutUint32(h[54:], dataBytes)
	_, err := w.w.Write(h[:])
	return err
}

// Write appends samples.
func (w *WAVWriter) Write(samples []float32) error {
	if cap(w.scratch) < len(samples)*4 {
		w.scratch = make([]byte, len(samples)*4)
	}
	b := w.scratch[:len(samples)*4]
	for i, s := range samples {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(s))
	}
	if _, err := w.w.Write(b); err != nil {
		return err
	}
	w.samples += int64(len(samples))
	return nil
}

// Samples is how many samples have been written.
func (w *WAVWriter) Samples() int64 { return w.samples }

// Close patches the header and closes the file.
func (w *WAVWriter) Close() error {
	if err := w.w.Flush(); err != nil {
		w.f.Close()
		return err
	}
	if _, err := w.f.Seek(0, io.SeekStart); err != nil {
		w.f.Close()
		return err
	}
	w.w.Reset(w.f)
	if err := w.header(); err != nil {
		w.f.Close()
		return err
	}
	if err := w.w.Flush(); err != nil {
		w.f.Close()
		return err
	}
	return w.f.Close()
}

// ReadWAV reads a file CreateWAV wrote: mono float32. It returns the samples
// and the rate.
func ReadWAV(path string) ([]float32, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	le := binary.LittleEndian
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, errors.New("not a WAVE file")
	}
	var rate int
	var format, channels, bits uint16
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		size := int(le.Uint32(b[off+4:]))
		body := off + 8
		switch id {
		case "fmt ":
			if size < 16 || body+16 > len(b) {
				return nil, 0, errors.New("short fmt chunk")
			}
			format = le.Uint16(b[body:])
			channels = le.Uint16(b[body+2:])
			rate = int(le.Uint32(b[body+4:]))
			bits = le.Uint16(b[body+14:])
		case "data":
			if format != 3 || channels != 1 || bits != 32 {
				return nil, 0, errors.New("want mono 32-bit float")
			}
			end := body + size
			// A header never patched (the take was cut off) says 0: take the rest.
			if size == 0 || end > len(b) {
				end = len(b)
			}
			n := (end - body) / 4
			out := make([]float32, n)
			for i := range out {
				out[i] = math.Float32frombits(le.Uint32(b[body+i*4:]))
			}
			return out, rate, nil
		}
		off = body + size + size&1
	}
	return nil, 0, errors.New("no data chunk")
}
