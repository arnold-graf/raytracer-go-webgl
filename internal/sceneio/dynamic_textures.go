package sceneio

import (
	"fmt"
	"log"
	"math"
	"path/filepath"

	"raytracer/internal/scene"
	"raytracer/internal/texture"
	"raytracer/internal/vec"
)

func finalizeDynamicTextures(s *scene.Scene) error {
	imgs := map[int]*texture.CaptureImage{}
	slot := 0
	for i := range s.DocumentSpecs {
		spec := &s.DocumentSpecs[i]
		if slot >= texture.DocumentCount {
			return fmt.Errorf("too many dynamic text textures (max %d)", texture.DocumentCount)
		}
		texID := texture.DocumentBase + slot
		img, err := texture.RasterizeDocument(spec.Headline, spec.Paragraphs, spec.Font, spec.FontSizePx)
		if err != nil {
			return fmt.Errorf("document %q: %w", spec.ID, err)
		}
		imgs[texID] = img
		spec.TexID = texID
		slot++
	}
	for i := range s.ScreenSpecs {
		spec := &s.ScreenSpecs[i]
		if slot >= texture.DocumentCount {
			return fmt.Errorf("too many dynamic text textures (max %d)", texture.DocumentCount)
		}
		texID := texture.DocumentBase + slot
		bg := spec.Albedo
		if bg == (vec.V{}) {
			bg = vec.New(0.05, 0.06, 0.09)
		}
		img, err := texture.RasterizeScreen(spec.Headline, spec.Paragraphs, spec.Font, spec.FontSizePx, bg, spec.FontColor)
		if err != nil {
			return fmt.Errorf("screen %q: %w", spec.ID, err)
		}
		imgs[texID] = img
		spec.TexID = texID
		slot++
	}
	texture.CommitDocuments(imgs)
	loadImageTextures(s)
	return nil
}

// loadImageTextures reads the pictures the scene's boxes show (texture =
// "image(path)"), each cropped to the shape of the first box that names it.
// Paths count from the repository's root. A missing file is no error.
func loadImageTextures(s *scene.Scene) {
	aspects := map[int]float64{}
	add := func(id int, aspect float64) {
		if texture.IsImage(id) && aspects[id] == 0 {
			aspects[id] = aspect
		}
	}
	boxes := func(s *scene.Scene) {
		for i := range s.Boxes {
			b := &s.Boxes[i]
			d := b.Max.Sub(b.Min)
			for face, id := range b.FaceTex {
				add(id, faceAspect(d, face))
			}
			big := texture.BoxFacePosZ // the face a picture on every side is cropped for
			if d.X*d.Z > d.Y*math.Max(d.X, d.Z) {
				big = texture.BoxFacePosY
			} else if d.Z > d.X {
				big = texture.BoxFacePosX
			}
			add(b.Tex, faceAspect(d, big))
		}
	}
	boxes(s)
	if cat := s.Instancing(); cat != nil {
		for _, t := range cat.Templates {
			if t.Scene != nil {
				boxes(t.Scene)
			}
		}
	}
	if len(aspects) == 0 {
		return
	}
	root, err := moduleRoot()
	if err != nil {
		root = "."
	}
	if err := texture.LoadImages(aspects, func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(root, p)
	}); err != nil {
		log.Print(err)
	}
}

// faceAspect is width over height of a face of a box of size d, as pictures lie
// on it (box_face_uv in the shader).
func faceAspect(d vec.V, face int) float64 {
	switch face {
	case texture.BoxFacePosX, texture.BoxFaceNegX:
		return d.Z / d.Y
	case texture.BoxFacePosY, texture.BoxFaceNegY:
		return d.X / d.Z
	}
	return d.X / d.Y
}
