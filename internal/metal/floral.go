//go:build darwin

package metal

// #include "metal.h"
import "C"

import (
	"log"
	"unsafe"

	"raytracer/internal/texture"
)

// floralFrame uploads the floral wallpaper's tile (internal/texture/floral.go)
// the first time a scene names it.
func (r *Renderer) floralFrame() {
	if r.floralUp || !texture.FloralWanted() {
		return
	}
	r.floralUp = true
	for i, m := range texture.FloralMips() {
		if C.mtl_floral(r.b, texture.FloralSize, C.int(i), unsafe.Pointer(&m[0])) == 0 {
			log.Printf("metal: floral wallpaper: no texture")
			return
		}
	}
}
