package metal

/*
#include "metal.h"
*/
import "C"

import "unsafe"

// Debug reads of the pure backend's own shared-memory buffers, for
// investigations (gpuprof -stab-dump-frames). Not part of the renderer's
// contract: the buffers exist only when the feature does.

// DebugStab copies the stabiliser's whole history buffer: two parity sets,
// each quarter texel (margin included) 48 bytes as three float4s,
// col / geo / prev. Nil when the stabiliser is off or the read fails.
func (r *Renderer) DebugStab() []byte {
	if r.b == nil {
		return nil
	}
	n := int(C.mtl_stab_bytes(r.b))
	if n == 0 {
		return nil
	}
	out := make([]byte, n)
	if C.mtl_read_stab(r.b, unsafe.Pointer(&out[0]), C.size_t(n)) == 0 {
		return nil
	}
	return out
}
