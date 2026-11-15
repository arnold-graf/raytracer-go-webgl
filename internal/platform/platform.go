// Package platform is clayface's macOS shim: AVFoundation camera and
// microphone capture and the raw webcam recording, behind a narrow C API
// (platform.h). It covers only what Ebiten cannot.
//
// Callbacks arrive on AVFoundation's queues. They only timestamp, copy and
// hand off; they never block and never do I/O.
package platform

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -fmodules -Wno-unused-command-line-argument
#cgo LDFLAGS: -framework AVFoundation -framework CoreMedia -framework CoreVideo -framework Foundation
#include <stdlib.h>
#include "platform.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime/cgo"
	"strings"
	"sync"
	"time"
	"unsafe"
)

// HostNowNs is host time now, in ns: the clock every sample is stamped with.
func HostNowNs() int64 { return int64(C.pf_host_now_ns()) }

// Media selects what Authorize asks for.
type Media int

const (
	Video Media = 0
	Audio Media = 1
)

// ErrUndecided means the permission prompt was still open at the timeout.
var ErrUndecided = errors.New("permission not decided yet")

// Authorize asks macOS for camera or microphone access if the user has not
// decided yet, and waits for the answer. A bare binary needs an embedded
// Info.plist with the usage strings for macOS to ask at all (cmd/clayface
// links one in); without it access is silently denied.
func Authorize(m Media, timeout time.Duration) error {
	switch C.pf_authorize(C.int(m), C.int(timeout/time.Second)) {
	case 1:
		return nil
	case -1:
		return ErrUndecided
	}
	what := "camera"
	if m == Audio {
		what = "microphone"
	}
	return fmt.Errorf("%s access denied: allow it in System Settings > Privacy & Security", what)
}

// Cameras lists the video capture devices by name, in the order Camera
// indices refer to.
func Cameras() []string {
	buf := make([]byte, 4096)
	C.pf_cam_list((*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf)))
	s := strings.TrimRight(C.GoString((*C.char)(unsafe.Pointer(&buf[0]))), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// Frame is one BGRA camera frame, tightly packed (stride W*4), unmirrored.
type Frame struct {
	W, H   int
	Pix    []byte
	HostNs int64
	// Seq counts frames since the camera opened.
	Seq uint64
}

// Camera captures from one video device. Latest always returns the newest
// frame; older ones are overwritten, never queued.
type Camera struct {
	c      *C.PFCamera
	handle cgo.Handle

	mu     sync.Mutex
	latest Frame // written by the callback
	spare  []byte
	seq    uint64
	// OnFrame, when set before frames arrive, is called on the camera queue
	// with every frame's host time (the recorder's frame log uses it). It must
	// not block.
	onFrame func(hostNs int64)
}

// OpenCamera opens device index at w x h and fps. Exposure and white balance
// lock lockAfter after the first frame, where the device supports it (0:
// never).
func OpenCamera(index, w, h, fps int, lockAfter time.Duration) (*Camera, error) {
	cam := &Camera{}
	cam.handle = cgo.NewHandle(cam)
	errBuf := make([]byte, 512)
	c := C.pf_cam_open(C.int(index), C.int(w), C.int(h), C.int(fps), C.double(lockAfter.Seconds()),
		C.uintptr_t(cam.handle), (*C.char)(unsafe.Pointer(&errBuf[0])), C.int(len(errBuf)))
	if c == nil {
		cam.handle.Delete()
		return nil, errors.New(cstr(errBuf))
	}
	cam.c = c
	return cam, nil
}

// SetOnFrame installs a per-frame hook (see Camera.onFrame).
func (c *Camera) SetOnFrame(f func(hostNs int64)) {
	c.mu.Lock()
	c.onFrame = f
	c.mu.Unlock()
}

// Latest copies the newest frame into dst (reusing its Pix) and reports
// whether there was one newer than dst.Seq.
func (c *Camera) Latest(dst *Frame) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.latest.Seq == 0 || c.latest.Seq == dst.Seq {
		return false
	}
	dst.W, dst.H, dst.HostNs, dst.Seq = c.latest.W, c.latest.H, c.latest.HostNs, c.latest.Seq
	dst.Pix = append(dst.Pix[:0], c.latest.Pix...)
	return true
}

// deliver is the camera callback's Go half: copy the frame into the spare
// buffer, then swap it in.
func (c *Camera) deliver(base unsafe.Pointer, w, h, stride int, hostNs int64) {
	n := w * h * 4
	if cap(c.spare) < n {
		c.spare = make([]byte, n)
	}
	buf := c.spare[:n]
	src := unsafe.Slice((*byte)(base), stride*h)
	for y := 0; y < h; y++ {
		copy(buf[y*w*4:(y+1)*w*4], src[y*stride:y*stride+w*4])
	}
	c.mu.Lock()
	c.seq++
	c.spare = c.latest.Pix
	c.latest = Frame{W: w, H: h, Pix: buf, HostNs: hostNs, Seq: c.seq}
	hook := c.onFrame
	c.mu.Unlock()
	if hook != nil {
		hook(hostNs)
	}
}

// StartRecording writes the raw frames as H.264 into a QuickTime file at
// path from the next frame on.
func (c *Camera) StartRecording(path string) error {
	cp := C.CString(path)
	defer C.free(unsafe.Pointer(cp))
	errBuf := make([]byte, 512)
	if C.pf_cam_record_start(c.c, cp, (*C.char)(unsafe.Pointer(&errBuf[0])), C.int(len(errBuf))) == 0 {
		return errors.New(cstr(errBuf))
	}
	return nil
}

// RecordingStats describes a finished recording.
type RecordingStats struct {
	FirstHostNs     int64
	Frames, Dropped int64
}

// StopRecording finishes the file and waits for it to be written.
func (c *Camera) StopRecording() (RecordingStats, error) {
	var first, frames, dropped C.int64_t
	errBuf := make([]byte, 512)
	ok := C.pf_cam_record_stop(c.c, &first, &frames, &dropped, (*C.char)(unsafe.Pointer(&errBuf[0])), C.int(len(errBuf)))
	st := RecordingStats{FirstHostNs: int64(first), Frames: int64(frames), Dropped: int64(dropped)}
	if ok == 0 {
		return st, errors.New(cstr(errBuf))
	}
	return st, nil
}

// Info is the device name and what exposure / white balance locking did.
func (c *Camera) Info() (name, lock string) {
	nb, lb := make([]byte, 256), make([]byte, 256)
	C.pf_cam_info(c.c, (*C.char)(unsafe.Pointer(&nb[0])), C.int(len(nb)), (*C.char)(unsafe.Pointer(&lb[0])), C.int(len(lb)))
	return cstr(nb), cstr(lb)
}

// Close stops capture. No callback runs after it returns.
func (c *Camera) Close() {
	if c.c == nil {
		return
	}
	C.pf_cam_close(c.c)
	c.c = nil
	c.handle.Delete()
}

// MicRate is the sample rate every microphone buffer arrives in.
const MicRate = 48000

// MicBuffer is one buffer of 48 kHz mono float32 samples. Samples is owned by
// the receiver.
type MicBuffer struct {
	Samples []float32
	// HostNs is the host time of Samples[0].
	HostNs int64
	// RMS is the buffer's root-mean-square level, for the clay layer's
	// audio-assisted mouth (M4).
	RMS float32
}

// Mic captures the default input device. Buffers go to C, a buffered channel;
// when the reader falls behind, buffers are dropped and counted, never
// blocking the audio thread.
type Mic struct {
	m      *C.PFMic
	handle cgo.Handle
	C      chan MicBuffer

	mu      sync.Mutex
	dropped int64
	level   float32
}

// OpenMic opens the default input with a channel of depth buffers (about
// 21 ms each).
func OpenMic(depth int) (*Mic, error) {
	mic := &Mic{C: make(chan MicBuffer, depth)}
	mic.handle = cgo.NewHandle(mic)
	errBuf := make([]byte, 512)
	m := C.pf_mic_open(C.uintptr_t(mic.handle), (*C.char)(unsafe.Pointer(&errBuf[0])), C.int(len(errBuf)))
	if m == nil {
		mic.handle.Delete()
		return nil, errors.New(cstr(errBuf))
	}
	mic.m = m
	return mic, nil
}

func (m *Mic) deliver(samples unsafe.Pointer, n int, hostNs int64) {
	src := unsafe.Slice((*float32)(samples), n)
	buf := make([]float32, n)
	copy(buf, src)
	var sum float64
	for _, s := range buf {
		sum += float64(s) * float64(s)
	}
	rms := float32(0)
	if n > 0 {
		rms = float32(sqrt(sum / float64(n)))
	}
	m.mu.Lock()
	m.level = rms
	m.mu.Unlock()
	select {
	case m.C <- MicBuffer{Samples: buf, HostNs: hostNs, RMS: rms}:
	default:
		m.mu.Lock()
		m.dropped++
		m.mu.Unlock()
	}
}

// Level is the last buffer's RMS level.
func (m *Mic) Level() float32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.level
}

// Dropped counts buffers lost because C was full.
func (m *Mic) Dropped() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dropped
}

// NativeFormat is the input device's own sample rate and channel count.
func (m *Mic) NativeFormat() (rate float64, channels int) {
	var r C.double
	var ch C.int
	C.pf_mic_info(m.m, &r, &ch)
	return float64(r), int(ch)
}

// Close stops capture. C is not closed: a callback may still be finishing.
func (m *Mic) Close() {
	if m.m == nil {
		return
	}
	C.pf_mic_close(m.m)
	m.m = nil
	m.handle.Delete()
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}
