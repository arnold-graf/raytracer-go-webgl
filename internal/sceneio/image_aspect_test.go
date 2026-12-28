package sceneio

import (
	"testing"

	"raytracer/internal/texture"
	"raytracer/internal/vec"
)

// A picture is cropped for the face it is on, not for the box's upright sides.
func TestFaceAspectFollowsTheFace(t *testing.T) {
	d := vec.New(8, 0.5, 4)
	for face, want := range map[int]float64{
		texture.BoxFacePosX: 8, texture.BoxFaceNegX: 8,
		texture.BoxFacePosY: 2, texture.BoxFaceNegY: 2,
		texture.BoxFacePosZ: 16, texture.BoxFaceNegZ: 16,
	} {
		if got := faceAspect(d, face); got != want {
			t.Errorf("face %d: aspect %v, want %v", face, got, want)
		}
	}
}
