package texture

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestImageTextureCropsToCanvasAndFallsBack(t *testing.T) {
	dir := t.TempDir()
	// Twice as wide as high: green in the middle half, red outside it.
	src := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			c := color.RGBA{255, 0, 0, 255}
			if x >= 50 && x < 150 {
				c = color.RGBA{0, 255, 0, 255}
			}
			src.Set(x, y, c)
		}
	}
	f, err := os.Create(filepath.Join(dir, "a.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, src); err != nil {
		t.Fatal(err)
	}
	f.Close()
	resolve := func(p string) string { return filepath.Join(dir, p) }
	a, _, _, err := Parse("image(a.png)")
	if err != nil || !IsImage(a) {
		t.Fatalf("Parse: id %d, %v", a, err)
	}
	if b, _, _, _ := Parse("image(a.png)"); b != a {
		t.Fatalf("same path, different ids %d and %d", a, b)
	}
	missing, _, _, _ := Parse("image(not-there.png)")
	if err := LoadImages(map[int]float64{a: 1, missing: 1.5}, resolve); err != nil {
		t.Fatal(err)
	}
	px, v := Images()
	pic := px[a-ImageBase]
	for _, x := range []int{8, ImageSize / 2, ImageSize - 8} { // a square canvas shows the middle only
		i := (ImageSize/2*ImageSize + x) * 4
		if pic[i] > 40 || pic[i+1] < 215 {
			t.Errorf("x %d: got %v, want green", x, pic[i:i+3])
		}
	}
	if len(px[missing-ImageBase]) != ImageSize*ImageSize*4 {
		t.Error("no placeholder for a missing file")
	}
	if err := LoadImages(map[int]float64{a: 1, missing: 1.5}, resolve); err != nil {
		t.Fatal(err)
	}
	if _, v2 := Images(); v2 != v {
		t.Error("nothing changed, but the version did")
	}
	// The painting arrives.
	if err := os.Link(filepath.Join(dir, "a.png"), filepath.Join(dir, "not-there.png")); err != nil {
		t.Fatal(err)
	}
	if err := LoadImages(map[int]float64{missing: 1.5}, resolve); err != nil {
		t.Fatal(err)
	}
	if _, v2 := Images(); v2 == v {
		t.Error("a new file did not change the version")
	}
	if IsDocument(ImageBase) || IsDocument(ImageBase+ImageCount-1) || IsCapture(ImageBase) {
		t.Error("image ids overlap another range")
	}
}
