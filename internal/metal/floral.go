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

// imageFrame uploads the pictures from files (internal/texture/image.go) when
// one of them has changed.
func (r *Renderer) imageFrame() {
	px, ver := texture.Images()
	if ver == r.imageVer {
		return
	}
	r.imageVer = ver
	if C.mtl_images(r.b, texture.ImageSize, C.int(len(px))) == 0 {
		log.Printf("metal: image textures: no room for %d", len(px))
		return
	}
	for i, p := range px {
		if p != nil {
			C.mtl_image(r.b, C.int(i), unsafe.Pointer(&p[0]))
		}
	}
	C.mtl_images_done(r.b)
}
