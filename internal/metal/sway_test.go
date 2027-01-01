package metal

import (
	"math"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/scenepack"
)

// A swaying flame must stop asking for refits, and its box must hold it at all
// times; a part that travels must not drag an ever longer box behind it.
func TestRoomyBoxes(t *testing.T) {
	r := &Renderer{lastAcc: &scenepack.AccelPack{}}
	at := func(x float64, mat uint32) []scenepack.GPUPrimitive {
		s := scene.Scene{Spheres: []scene.Sphere{{Radius: 0.02, Surface: scene.Surface{Mat: int(mat)}}}}
		s.Spheres[0].Center.X = x
		return scenepack.PackPrimitives(&s)
	}
	step := func(prims []scenepack.GPUPrimitive) bool {
		t.Helper()
		asked := len(r.roomyBoxes(prims, []uint32{0})) > 0
		l, _ := scenepack.AccelLeafFor(prims, 0)
		if b, ok := r.swayBox[0]; ok {
			for k := 0; k < 3; k++ {
				if b.Min[k] > l.Min[k] || b.Max[k] < l.Max[k] {
					t.Fatalf("box %v..%v does not hold %v..%v", b.Min, b.Max, l.Min, l.Max)
				}
				if b.Max[k]-b.Min[k] > 1.01*roomyMax*(l.Max[k]-l.Min[k]) {
					t.Fatalf("box %v..%v is far larger than its part", b.Min, b.Max)
				}
			}
		}
		return asked
	}
	late := 0
	for i := 0; i < 600; i++ {
		if step(at(0.008*math.Sin(float64(i)*0.1), scene.MatEmit)) && i >= 120 {
			late++
		}
	}
	if late != 0 {
		t.Fatalf("a swaying flame asked for %d refits after two seconds", late)
	}
	for i := 0; i < 200; i++ {
		step(at(float64(i)*0.03, scene.MatEmit))
	}
	for i := 0; i < 5; i++ {
		if !step(at(float64(i)*0.001, scene.MatDiffuse)) {
			t.Fatal("a moving body that does not glow kept its old box")
		}
	}
}
