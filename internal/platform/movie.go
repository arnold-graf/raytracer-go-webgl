package platform

/*
#include <stdlib.h>
#include "platform.h"
*/
import "C"

import (
	"errors"
	"unsafe"
)

// Movie reads a recorded video.mov frame by frame.
type Movie struct {
	m   *C.PFMovie
	buf []byte
}

// OpenMovie opens path for reading.
func OpenMovie(path string) (*Movie, error) {
	cp := C.CString(path)
	defer C.free(unsafe.Pointer(cp))
	errBuf := make([]byte, 512)
	m := C.pf_mov_open(cp, (*C.char)(unsafe.Pointer(&errBuf[0])), C.int(len(errBuf)))
	if m == nil {
		return nil, errors.New(cstr(errBuf))
	}
	return &Movie{m: m, buf: make([]byte, 1280*720*4)}, nil
}

// Next returns the next frame (Pix is reused by the following call; HostNs
// holds the presentation time in ns) or ok = false at the end.
func (mv *Movie) Next() (f Frame, ok bool, err error) {
	var w, h C.int
	var pts C.int64_t
	switch C.pf_mov_next(mv.m, unsafe.Pointer(&mv.buf[0]), C.int(len(mv.buf)), &w, &h, &pts) {
	case 1:
		n := int(w) * int(h) * 4
		return Frame{W: int(w), H: int(h), Pix: mv.buf[:n], HostNs: int64(pts)}, true, nil
	case 0:
		return Frame{}, false, nil
	case -2:
		return Frame{}, false, errors.New("movie frames are larger than 1280x720")
	default:
		return Frame{}, false, errors.New("reading movie failed")
	}
}

// Close releases the reader.
func (mv *Movie) Close() {
	if mv.m != nil {
		C.pf_mov_close(mv.m)
		mv.m = nil
	}
}
