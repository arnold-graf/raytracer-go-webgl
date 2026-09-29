package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"strconv"
)

func main() {
	if len(os.Args) != 5 {
		os.Exit(2)
	}
	w, _ := strconv.Atoi(os.Args[2])
	h, _ := strconv.Atoi(os.Args[3])
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * 4
			img.SetRGBA(x, y, color.RGBA{raw[off], raw[off+1], raw[off+2], raw[off+3]})
		}
	}
	f, _ := os.Create(os.Args[4])
	png.Encode(f, img)
	f.Close()
}
