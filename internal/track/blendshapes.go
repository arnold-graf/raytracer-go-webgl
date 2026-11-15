package track

import "raytracer/internal/clay"

// blendshapeSubset is the 146 landmarks the blendshape model reads, from
// MediaPipe's face_blendshapes_graph.cc (kLandmarksSubsetIdxs, Apache 2.0).
var blendshapeSubset = [146]int{
	0, 1, 4, 5, 6, 7, 8, 10, 13, 14, 17, 21, 33, 37, 39,
	40, 46, 52, 53, 54, 55, 58, 61, 63, 65, 66, 67, 70, 78, 80,
	81, 82, 84, 87, 88, 91, 93, 95, 103, 105, 107, 109, 127, 132, 133,
	136, 144, 145, 146, 148, 149, 150, 152, 153, 154, 155, 157, 158, 159, 160,
	161, 162, 163, 168, 172, 173, 176, 178, 181, 185, 191, 195, 197, 234, 246,
	249, 251, 263, 267, 269, 270, 276, 282, 283, 284, 285, 288, 291, 293, 295,
	296, 297, 300, 308, 310, 311, 312, 314, 317, 318, 321, 323, 324, 332, 334,
	336, 338, 356, 361, 362, 365, 373, 374, 375, 377, 378, 379, 380, 381, 382,
	384, 385, 386, 387, 388, 389, 390, 397, 398, 400, 402, 405, 409, 415, 454,
	466, 468, 469, 470, 471, 472, 473, 474, 475, 476, 477,
}

// Weights are the 52 blendshape weights in [0, 1], indexed by clay.Channel.
type Weights [clay.NumChannels]float32

// Blendshapes runs MediaPipe's blendshape model on the landmarks' x and y
// in image pixels (LandmarksToTensorCalculator with the image size).
type Blendshapes struct {
	n *net
}

// NewBlendshapes loads face_blendshapes.onnx.
func NewBlendshapes(prov Provider) (*Blendshapes, error) {
	n, err := newNet("face_blendshapes.onnx", prov, 0,
		[]tensorSpec{{"serving_default_input_points:0", []int64{1, int64(len(blendshapeSubset)), 2}}},
		[]tensorSpec{{"StatefulPartitionedCall:0", []int64{int64(clay.NumChannels)}}})
	if err != nil {
		return nil, err
	}
	return &Blendshapes{n: n}, nil
}

// Run infers the weights for lm into dst.
func (b *Blendshapes) Run(lm *Landmarks, dst *Weights) error {
	in := b.n.inputs[0].GetData()
	for i, k := range blendshapeSubset {
		in[2*i], in[2*i+1] = lm[k][0], lm[k][1]
	}
	if err := b.n.Run(); err != nil {
		return err
	}
	copy(dst[:], b.n.outputs[0].GetData())
	return nil
}

// Close releases the model.
func (b *Blendshapes) Close() { b.n.Destroy() }
