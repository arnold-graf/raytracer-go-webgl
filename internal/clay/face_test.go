package clay

import (
	"math"
	"strings"
	"testing"
)

// A small face made for the tests: a jaw bone, a point on it, an ellipsoid,
// a cone between two points and an eye, with a few mappings.
const testFace = `
softness = 0.05
[materials]
skin = [0.5, 0.5, 0.5]
white = [1, 1, 1]
dark = [0, 0, 0]

[[bone]]
name = "jaw"
pivot = [0, 0, 1]

[[point]]
name = "a"
pos = [0, 0, 0]

[[point]]
name = "b"
bone = "jaw"
pos = [0, -1, 1]

[[part]]
name = "ball"
type = "ellipsoid"
at = [1, 2, 3]
size = [0.1, 0.2, 0.3]

[[part]]
name = "stick"
type = "cone"
from = "a"
to = "b"
radius = [0.1, 0.2]
softness = 0

[[part]]
name = "eye"
type = "eye"
material = "white"
pupil_material = "dark"
at = [0, 0, 0]
size = [0.5]
iris = 30
pupil = 10

[[part]]
name = "hole"
type = "box"
op = "carve"
size = [0.1, 0.1, 0.1, 0.02]

[[map]]
channel = "jawOpen"
target = "jaw.rot.x"
gain = -90
[[map]]
channel = "cheekPuff"
target = "ball.size.x"
gain = 0.4
[[map]]
channel = "mouthLeft"
target = "ball.at.x"
gain = -1
`

func evalTest(t *testing.T, set map[Channel]float32) (*Face, *Eval) {
	t.Helper()
	f, err := ParseFace(testFace)
	if err != nil {
		t.Fatal(err)
	}
	var w [NumChannels]float32
	for c, v := range set {
		w[c] = v
	}
	return f, f.Evaluate(&w)
}

// headToLocal applies a GPUPart's head -> part rows.
func headToLocal(g GPUPart, p [3]float64) [3]float64 {
	var o [3]float64
	for r := 0; r < 3; r++ {
		o[r] = float64(g[r*4])*p[0] + float64(g[r*4+1])*p[1] + float64(g[r*4+2])*p[2] + float64(g[r*4+3])
	}
	return o
}

func near(a, b [3]float64) bool {
	return math.Abs(a[0]-b[0]) < 1e-5 && math.Abs(a[1]-b[1]) < 1e-5 && math.Abs(a[2]-b[2]) < 1e-5
}

func TestFaceRestPose(t *testing.T) {
	f, ev := evalTest(t, nil)
	if len(ev.Parts) != 4 {
		t.Fatalf("%d parts, want 4", len(ev.Parts))
	}
	// The ellipsoid's centre maps to its origin.
	if got := headToLocal(ev.Parts[0], [3]float64{1, 2, 3}); !near(got, [3]float64{}) {
		t.Errorf("ball centre -> %v, want the origin", got)
	}
	if ev.Parts[0][12] != 0.1 || ev.Parts[0][16] != PartEllipsoid || ev.Parts[0][17] != 0.05 {
		t.Errorf("ball size/type/softness %v %v %v", ev.Parts[0][12], ev.Parts[0][16], ev.Parts[0][17])
	}
	// The cone runs along its local +x from a to b, length sqrt 2.
	c := ev.Parts[1]
	if got := headToLocal(c, [3]float64{0, -1, 1}); !near(got, [3]float64{math.Sqrt2, 0, 0}) {
		t.Errorf("cone end -> %v, want (sqrt 2, 0, 0)", got)
	}
	if math.Abs(float64(c[12])-math.Sqrt2) > 1e-6 || c[13] != 0.1 || c[14] != 0.2 || c[17] != 0 {
		t.Errorf("cone size %v, softness %v", c[12:15], c[17])
	}
	// Eye: iris and pupil as cosines, materials packed (palette sorted with
	// skin first: skin 0, dark 1, white 2).
	e := ev.Parts[2]
	if math.Abs(float64(e[13])-math.Cos(30*math.Pi/180)) > 1e-6 || math.Abs(float64(e[14])-math.Cos(10*math.Pi/180)) > 1e-6 {
		t.Errorf("eye cosines %v %v", e[13], e[14])
	}
	if e[19] != 2+16*2+256*1 {
		t.Errorf("eye materials %v, want white base and iris, dark pupil", e[19])
	}
	if ev.Palette[0] != [3]float32{0.5, 0.5, 0.5} {
		t.Errorf("palette[0] %v, want skin", ev.Palette[0])
	}
	// The carve is op 1 and does not widen the bounds.
	if ev.Parts[3][16] != PartBox+8*OpCarve {
		t.Errorf("hole type %v", ev.Parts[3][16])
	}
	// Bounds hold the ball (at x 1 +- 0.3 radius + 0.05 softness).
	if ev.Bounds[0] < 1.35-1e-5 || ev.Bounds[2] < 3.35-1e-5 {
		t.Errorf("bounds %v do not hold the ball", ev.Bounds)
	}
	if len(f.Unmapped) != int(NumChannels)-1-3 {
		t.Errorf("%d unmapped channels, want %d", len(f.Unmapped), int(NumChannels)-4)
	}
}

func TestFaceMapping(t *testing.T) {
	_, ev := evalTest(t, map[Channel]float32{JawOpen: 1, CheekPuff: 0.5, MouthLeft: 1})
	// The ball moved 1 to -x and grew 0.2 in x.
	if got := headToLocal(ev.Parts[0], [3]float64{0, 2, 3}); !near(got, [3]float64{}) {
		t.Errorf("ball centre after mouthLeft -> %v, want at x 0", got)
	}
	if math.Abs(float64(ev.Parts[0][12])-0.3) > 1e-6 {
		t.Errorf("ball size.x %v, want 0.3", ev.Parts[0][12])
	}
	// The jaw turned -90 degrees about x through its pivot (0, 0, 1): b at
	// (0, -1, 1) swings to (0, 0, 0)... from the pivot, (0, -1, 0) rotated
	// by -90 about x is (0, 0, 1), so b lands at (0, 0, 2).
	c := ev.Parts[1]
	if got := headToLocal(c, [3]float64{0, 0, 2}); !near(got, [3]float64{2, 0, 0}) {
		t.Errorf("cone end after jawOpen -> %v, want (2, 0, 0)", got)
	}
}

func TestFaceErrors(t *testing.T) {
	for _, c := range []struct{ edit, want string }{
		{`target = "jaw.rot.x"`, ""},
		{`target = "jaw.spin.x"`, "a bone has pos and rot"},
		{`target = "nobody.pos.x"`, "no bone, point or part"},
	} {
		src := strings.Replace(testFace, `target = "jaw.rot.x"`, c.edit, 1)
		_, err := ParseFace(src)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: error %v, want %q", c.edit, err, c.want)
		}
	}
	bad := map[string]string{
		"unknown channel":            strings.Replace(testFace, `channel = "jawOpen"`, `channel = "jawOpn"`, 1),
		"unknown point":              strings.Replace(testFace, `from = "a"`, `from = "z"`, 1),
		"a cone takes from":          strings.Replace(testFace, "from = \"a\"\n", "from = \"a\"\nat = [0, 0, 0]\n", 1),
		"unknown keys":               testFace + "\nwobble = 1\n",
		"named point: map the point": strings.Replace(testFace, `target = "ball.at.x"`, `target = "stick.from.x"`, 1),
	}
	for want, src := range bad {
		if _, err := ParseFace(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error containing %q, got %v", want, err)
		}
	}
}

func TestSweepCoversEveryChannel(t *testing.T) {
	seen := map[Channel]float32{}
	for ts := 0.0; ts < SweepSeconds*float64(NumChannels-1); ts += 0.05 {
		f, c := Sweep(ts)
		if c == Neutral {
			t.Fatal("swept _neutral")
		}
		seen[c] = max(seen[c], f.Weights[c])
		for k, w := range f.Weights {
			if Channel(k) != c && w != 0 {
				t.Fatalf("t %.2f: %s at %v while sweeping %s", ts, Channel(k), w, c)
			}
		}
	}
	if len(seen) != int(NumChannels)-1 {
		t.Fatalf("swept %d channels, want %d", len(seen), NumChannels-1)
	}
	for c, w := range seen {
		if w < 0.99 {
			t.Errorf("%s peaked at %v", c, w)
		}
	}
}

func TestFaceMaterialTables(t *testing.T) {
	src := strings.Replace(testFace, "white = [1, 1, 1]", "white = { color = [1, 1, 1], reflect = 0.25, specular = 0.9, shininess = 300 }", 1)
	f, err := ParseFace(src)
	if err != nil {
		t.Fatal(err)
	}
	var w [NumChannels]float32
	ev := f.Evaluate(&w)
	// Palette order: skin 0, dark 1, white 2.
	if ev.Palette[2] != [3]float32{1, 1, 1} || ev.Surface[2] != [4]float32{0.25, 0.9, 300, 0} {
		t.Errorf("white: colour %v surface %v", ev.Palette[2], ev.Surface[2])
	}
	if ev.Surface[0] != [4]float32{0, -1, -1, 0} {
		t.Errorf("skin (plain colour) surface %v, want no reflection and the stage's specular", ev.Surface[0])
	}
	for _, bad := range []string{
		"white = { reflect = 0.2 }",
		"white = { color = [1, 1, 1], reflect = 2 }",
		"white = { color = [1, 1, 1], glow = 1 }",
	} {
		if _, err := ParseFace(strings.Replace(testFace, "white = [1, 1, 1]", bad, 1)); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestFaceYarn(t *testing.T) {
	src := strings.Replace(testFace, "size = [0.1, 0.2, 0.3]\n", "size = [0.1, 0.2, 0.3]\nyarn = { depth = 0.012, strands = 70, twist = 5, axis = \"x\" }\n", 1)
	f, err := ParseFace(src)
	if err != nil {
		t.Fatal(err)
	}
	var w [NumChannels]float32
	ev := f.Evaluate(&w)
	g := ev.Parts[0]
	// 70 + 256*5 + 4096*1 (x) + 16384*24 (0.012 / 0.0005)
	if want := float32(70 + 256*5 + 4096 + 16384*24); g[18] != want {
		t.Errorf("yarn code %v, want %v", g[18], want)
	}
	if float32(int32(g[18])) != g[18] {
		t.Errorf("yarn code %v is not an exact integer", g[18])
	}
	if math.Abs(float64(g[23])-(0.3+0.012)) > 1e-6 {
		t.Errorf("bounding radius %v, want the shape's 0.3 plus the yarn's 0.012", g[23])
	}
	if ev.Parts[1][18] != 0 {
		t.Errorf("a part without yarn has code %v", ev.Parts[1][18])
	}
	for _, bad := range []string{
		`yarn = { depth = 0.012, strands = 0 }`,
		`yarn = { depth = 0.012, strands = 70, twist = 16 }`,
		`yarn = { depth = 0, strands = 70 }`,
		`yarn = { depth = 0.012, strands = 70, axis = "w" }`,
	} {
		if _, err := ParseFace(strings.Replace(testFace, "size = [0.1, 0.2, 0.3]\n", "size = [0.1, 0.2, 0.3]\n"+bad+"\n", 1)); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
