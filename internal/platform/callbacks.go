package platform

/*
#include <stdint.h>
*/
import "C"

import (
	"math"
	"runtime/cgo"
	"unsafe"
)

// The shim's callbacks. They live apart from platform.go because a file with
// //export may only declare, not define, C in its preamble.

//export goCameraFrame
func goCameraFrame(handle C.uintptr_t, base unsafe.Pointer, w, h, stride C.int, hostNs C.int64_t) {
	if base == nil {
		return
	}
	cam, ok := cgo.Handle(handle).Value().(*Camera)
	if !ok {
		return
	}
	cam.deliver(base, int(w), int(h), int(stride), int64(hostNs))
}

//export goMicBuffer
func goMicBuffer(handle C.uintptr_t, samples *C.float, n C.int, hostNs C.int64_t) {
	if samples == nil || n <= 0 {
		return
	}
	mic, ok := cgo.Handle(handle).Value().(*Mic)
	if !ok {
		return
	}
	mic.deliver(unsafe.Pointer(samples), int(n), int64(hostNs))
}

func sqrt(v float64) float64 { return math.Sqrt(v) }
