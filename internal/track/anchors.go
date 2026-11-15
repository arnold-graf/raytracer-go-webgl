package track

// anchor is one SSD anchor centre, normalized to the detector input. The
// short-range face detector uses fixed-size anchors, so width and height are
// always 1 and are left out.
type anchor struct{ x, y float32 }

// faceDetectorAnchors reproduces SsdAnchorsCalculator for BlazeFace
// short-range, as MediaPipe's face_detector_graph configures it: input
// 128x128, 4 layers with strides 8, 16, 16, 16, aspect ratio 1 plus the
// interpolated scale (2 anchors per layer per cell), anchor offset 0.5 and
// fixed anchor size. Consecutive layers with the same stride share a grid.
// The result has 896 anchors: 16x16x2 then 8x8x6.
func faceDetectorAnchors(input int) []anchor {
	strides := []int{8, 16, 16, 16}
	var out []anchor
	for l := 0; l < len(strides); {
		// Layers sharing this stride, 2 anchors each.
		last := l
		for last < len(strides) && strides[last] == strides[l] {
			last++
		}
		perCell := 2 * (last - l)
		fm := (input + strides[l] - 1) / strides[l]
		for y := 0; y < fm; y++ {
			for x := 0; x < fm; x++ {
				cx := (float32(x) + 0.5) / float32(fm)
				cy := (float32(y) + 0.5) / float32(fm)
				for a := 0; a < perCell; a++ {
					out = append(out, anchor{cx, cy})
				}
			}
		}
		l = last
	}
	return out
}
