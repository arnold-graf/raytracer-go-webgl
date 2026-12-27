package scenepack

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func holedScene(boxes, holesEach int) *scene.Scene {
	s := &scene.Scene{}
	for i := 0; i < boxes; i++ {
		b := scene.Box{Max: vec.New(1, 1, 1)}
		for h := 0; h < holesEach; h++ {
			b.Holes = append(b.Holes, scene.AABB{Min: vec.New(float64(i), float64(h), 0), Max: vec.New(1, 1, 1)})
		}
		s.Boxes = append(s.Boxes, b)
	}
	return s
}

// Several furnished levels joined by portals pass a thousand holes between
// them. Every one has to reach the GPU, in box order: a dropped hole is a doorway
// drawn as solid wall.
func TestPackHolesKeepsEveryHoleOfALargeLevel(t *testing.T) {
	s := holedScene(2000, 2)
	holes := PackHoles(s)
	if len(holes) != 4000 {
		t.Fatalf("packed %d holes, want 4000", len(holes))
	}
	if got := holes[2*1999+1].Min; got != [4]float32{1999, 1, 0, 0} {
		t.Fatalf("last hole = %v, want box 1999's second", got)
	}
	if size := BindingSizes(64)[12]; size < uint64(len(holeBytes(holes))) {
		t.Fatalf("hole buffer is %d bytes, too small for %d", size, len(holeBytes(holes)))
	}
}

func TestPackHolesSaysWhenItDropsSome(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	if n := len(PackHoles(holedScene(maxHoles+1, 1))); n != maxHoles {
		t.Fatalf("packed %d holes, want the cap %d", n, maxHoles)
	}
	if !strings.Contains(buf.String(), "maxHoles") {
		t.Fatal("holes were dropped without a word")
	}
}
