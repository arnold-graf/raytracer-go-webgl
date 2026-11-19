package clay

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// The face is data: face.toml lists bones, named points, parts and the
// channel mapping, and Face.Evaluate turns a frame's weights into the part
// list the shader marches (msl/clay.h). Changing the face never recompiles
// the shader.
//
// Head space: head units, y up, the face looking down -Z. The performer's
// right is +X (the face looks at the viewer, so their right is on screen
// left), their left -X.

// Part types and ops, as msl/clay_decl.h numbers them.
const (
	PartEllipsoid = 1
	PartCone      = 2
	PartBox       = 3
	PartShell     = 4
	PartEye       = 5

	OpAdd   = 0
	OpCarve = 1
)

// MaxParts and MaxMaterials are the shader's array sizes.
const (
	MaxParts     = 40
	MaxMaterials = 16
)

// GPUPart is one part as msl/clay_decl.h's ClayPart: the head -> part
// rotation and translation as three rows (xyz, t), the shape's size, an info
// vector (type + 8 * op, blend radius, unused, materials packed as base +
// 16 * iris + 256 * pupil) and a head-space bounding sphere (centre, radius).
type GPUPart [24]float32

// Eval is a face evaluated for one frame.
type Eval struct {
	Parts   []GPUPart
	Palette [MaxMaterials][3]float32
	// Surface per material: reflection, specular, shininess, roughness. A
	// negative specular or shininess means "the stage's default".
	Surface [MaxMaterials][4]float32
	// Bounds are the half extents of a head-space box around the origin
	// that holds every added part, with room for the smooth blend.
	Bounds [3]float32
}

// Face is a compiled face.toml.
type Face struct {
	// Path is where it was loaded from ("" when built in code).
	Path string
	// Unmapped lists the channels (other than _neutral) no mapping drives.
	Unmapped []string

	softness float64
	palette  [MaxMaterials][3]float32
	surface  [MaxMaterials][4]float32
	base     []float64 // every parameter slot, at rest
	bones    []bone
	points   []point
	parts    []part
	maps     []mapping

	// Scratch, reused by Evaluate.
	p      []float64
	boneM  []aff
	pointP [][3]float64
	out    Eval
}

type bone struct {
	parent int
	pivot  [3]float64
	slot   int // pos x,y,z then rot x,y,z (degrees)
}

type point struct {
	bone int
	slot int // pos x,y,z
}

// ref is a part position: a named point, or coordinates in the part's bone
// (three slots).
type ref struct {
	point int // -1: inline
	slot  int
}

type part struct {
	name           string
	typ, op        int
	bone           int
	at, from, to   ref
	slot           int // rot x,y,z; size x,y,z,w; radius 1,2; softness; iris, pupil (degrees)
	mat, iris, pup int
	// yarn is the packed yarn code (msl/clay_decl.h ClayPart.info.z), 0 for
	// a smooth part; yarnDepth its relief in head units.
	yarn      uint32
	yarnDepth float64
}

// Offsets of a part's fields within its slots.
const (
	pRot      = 0
	pSize     = 3
	pRadius   = 7
	pSoftness = 9
	pIris     = 10
	pPupil    = 11
	partSlots = 12
)

type mapping struct {
	ch   Channel
	slot int
	gain float64
}

// faceFile is face.toml as written.
type faceFile struct {
	Softness  float64        `toml:"softness"`
	Materials map[string]any `toml:"materials"`
	Bone      []boneFile     `toml:"bone"`
	Point     []pointFile    `toml:"point"`
	Part      []partFile     `toml:"part"`
	Map       []mapFile      `toml:"map"`
}

type boneFile struct {
	Name   string     `toml:"name"`
	Parent string     `toml:"parent"`
	Pivot  [3]float64 `toml:"pivot"`
	Pos    [3]float64 `toml:"pos"`
	Rot    [3]float64 `toml:"rot"`
}

type pointFile struct {
	Name string     `toml:"name"`
	Bone string     `toml:"bone"`
	Pos  [3]float64 `toml:"pos"`
}

type partFile struct {
	Name          string     `toml:"name"`
	Type          string     `toml:"type"`
	Op            string     `toml:"op"`
	Bone          string     `toml:"bone"`
	Material      string     `toml:"material"`
	IrisMaterial  string     `toml:"iris_material"`
	PupilMaterial string     `toml:"pupil_material"`
	At            any        `toml:"at"`
	From          any        `toml:"from"`
	To            any        `toml:"to"`
	Rot           [3]float64 `toml:"rot"`
	Size          []float64  `toml:"size"`
	Radius        []float64  `toml:"radius"`
	Softness      *float64   `toml:"softness"`
	Iris          float64    `toml:"iris"`
	Pupil         float64    `toml:"pupil"`
	Yarn          *yarnFile  `toml:"yarn"`
}

type mapFile struct {
	Channel string  `toml:"channel"`
	Target  string  `toml:"target"`
	Gain    float64 `toml:"gain"`
}

// LoadFace reads and compiles a face.toml.
func LoadFace(path string) (*Face, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := ParseFace(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	f.Path = path
	return f, nil
}

// ParseFace compiles face.toml source.
func ParseFace(src string) (*Face, error) {
	var ff faceFile
	md, err := toml.Decode(src, &ff)
	if err != nil {
		return nil, err
	}
	// Keys inside a material table are decoded into any and count as
	// undecoded here; parseMaterial checks those itself.
	var keys []string
	for _, k := range md.Undecoded() {
		if len(k) > 2 && k[0] == "materials" {
			continue
		}
		keys = append(keys, k.String())
	}
	if len(keys) > 0 {
		return nil, fmt.Errorf("unknown keys: %s", strings.Join(keys, ", "))
	}
	return compileFace(&ff)
}

func compileFace(ff *faceFile) (*Face, error) {
	f := &Face{softness: ff.Softness}
	// Materials: sorted by name for a stable palette, "skin" first.
	matIdx := map[string]int{}
	names := make([]string, 0, len(ff.Materials))
	for n := range ff.Materials {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if (names[i] == "skin") != (names[j] == "skin") {
			return names[i] == "skin"
		}
		return names[i] < names[j]
	})
	if len(names) > MaxMaterials {
		return nil, fmt.Errorf("%d materials, at most %d", len(names), MaxMaterials)
	}
	for i, n := range names {
		m, err := parseMaterial(ff.Materials[n])
		if err != nil {
			return nil, fmt.Errorf("material %s: %w", n, err)
		}
		f.palette[i] = [3]float32{float32(m.color[0]), float32(m.color[1]), float32(m.color[2])}
		f.surface[i] = [4]float32{float32(m.reflect), float32(m.specular), float32(m.shininess), float32(m.rough)}
		matIdx[n] = i
	}
	material := func(owner, name string, def int) (int, error) {
		if name == "" {
			return def, nil
		}
		i, ok := matIdx[name]
		if !ok {
			return 0, fmt.Errorf("%s: unknown material %q", owner, name)
		}
		return i, nil
	}

	slots := func(n int) int {
		s := len(f.base)
		f.base = append(f.base, make([]float64, n)...)
		return s
	}
	kinds := map[string]string{} // name -> "bone" | "point" | "part"
	claim := func(kind, name string) error {
		if name == "" {
			return fmt.Errorf("a %s without a name", kind)
		}
		if k, ok := kinds[name]; ok {
			return fmt.Errorf("%q is both a %s and a %s", name, k, kind)
		}
		kinds[name] = kind
		return nil
	}

	// Bones: "head" is implicit, index 0. A parent must come first.
	boneIdx := map[string]int{"head": 0}
	kinds["head"] = "bone"
	f.bones = append(f.bones, bone{parent: -1, slot: slots(6)})
	for _, b := range ff.Bone {
		if err := claim("bone", b.Name); err != nil {
			return nil, err
		}
		parent := 0
		if b.Parent != "" {
			p, ok := boneIdx[b.Parent]
			if !ok {
				return nil, fmt.Errorf("bone %s: parent %q is not defined above it", b.Name, b.Parent)
			}
			parent = p
		}
		s := slots(6)
		copy(f.base[s:], b.Pos[:])
		copy(f.base[s+3:], b.Rot[:])
		boneIdx[b.Name] = len(f.bones)
		f.bones = append(f.bones, bone{parent: parent, pivot: b.Pivot, slot: s})
	}
	boneOf := func(owner, name string) (int, error) {
		if name == "" {
			return 0, nil
		}
		i, ok := boneIdx[name]
		if !ok {
			return 0, fmt.Errorf("%s: unknown bone %q", owner, name)
		}
		return i, nil
	}

	pointIdx := map[string]int{}
	for _, p := range ff.Point {
		if err := claim("point", p.Name); err != nil {
			return nil, err
		}
		bi, err := boneOf("point "+p.Name, p.Bone)
		if err != nil {
			return nil, err
		}
		s := slots(3)
		copy(f.base[s:], p.Pos[:])
		pointIdx[p.Name] = len(f.points)
		f.points = append(f.points, point{bone: bi, slot: s})
	}
	refOf := func(owner, field string, v any, required bool) (ref, error) {
		switch x := v.(type) {
		case nil:
			if required {
				return ref{}, fmt.Errorf("%s: %s is required", owner, field)
			}
			s := slots(3)
			return ref{point: -1, slot: s}, nil
		case string:
			i, ok := pointIdx[x]
			if !ok {
				return ref{}, fmt.Errorf("%s: %s: unknown point %q", owner, field, x)
			}
			return ref{point: i}, nil
		case []any:
			if len(x) != 3 {
				return ref{}, fmt.Errorf("%s: %s needs 3 coordinates", owner, field)
			}
			s := slots(3)
			for k, c := range x {
				switch n := c.(type) {
				case float64:
					f.base[s+k] = n
				case int64:
					f.base[s+k] = float64(n)
				default:
					return ref{}, fmt.Errorf("%s: %s: %v is not a number", owner, field, c)
				}
			}
			return ref{point: -1, slot: s}, nil
		}
		return ref{}, fmt.Errorf("%s: %s must be a point name or [x, y, z]", owner, field)
	}

	partIdx := map[string]int{}
	for _, pf := range ff.Part {
		if err := claim("part", pf.Name); err != nil {
			return nil, err
		}
		owner := "part " + pf.Name
		var p part
		p.name = pf.Name
		switch pf.Type {
		case "ellipsoid":
			p.typ = PartEllipsoid
		case "cone":
			p.typ = PartCone
		case "box":
			p.typ = PartBox
		case "shell":
			p.typ = PartShell
		case "eye":
			p.typ = PartEye
		default:
			return nil, fmt.Errorf("%s: type %q (ellipsoid, cone, box, shell or eye)", owner, pf.Type)
		}
		switch pf.Op {
		case "", "add":
			p.op = OpAdd
		case "carve":
			p.op = OpCarve
		default:
			return nil, fmt.Errorf("%s: op %q (add or carve)", owner, pf.Op)
		}
		var err error
		if p.bone, err = boneOf(owner, pf.Bone); err != nil {
			return nil, err
		}
		if p.mat, err = material(owner, pf.Material, 0); err != nil {
			return nil, err
		}
		if p.iris, err = material(owner, pf.IrisMaterial, p.mat); err != nil {
			return nil, err
		}
		if p.pup, err = material(owner, pf.PupilMaterial, p.mat); err != nil {
			return nil, err
		}
		if pf.Yarn != nil {
			if p.yarn, p.yarnDepth, err = pf.Yarn.pack(); err != nil {
				return nil, fmt.Errorf("%s: yarn: %w", owner, err)
			}
		}
		if p.typ == PartCone {
			if p.from, err = refOf(owner, "from", pf.From, true); err != nil {
				return nil, err
			}
			if p.to, err = refOf(owner, "to", pf.To, true); err != nil {
				return nil, err
			}
			if pf.At != nil {
				return nil, fmt.Errorf("%s: a cone takes from and to, not at", owner)
			}
			if len(pf.Radius) != 2 {
				return nil, fmt.Errorf("%s: radius needs [at from, at to]", owner)
			}
		} else {
			if p.at, err = refOf(owner, "at", pf.At, false); err != nil {
				return nil, err
			}
			if pf.From != nil || pf.To != nil {
				return nil, fmt.Errorf("%s: only cones take from and to", owner)
			}
			want := map[int]int{PartEllipsoid: 3, PartBox: 4, PartShell: 3, PartEye: 1}[p.typ]
			if len(pf.Size) != want {
				return nil, fmt.Errorf("%s: size needs %d values for a %s", owner, want, pf.Type)
			}
		}
		p.slot = slots(partSlots)
		copy(f.base[p.slot+pRot:], pf.Rot[:])
		copy(f.base[p.slot+pSize:], pf.Size)
		copy(f.base[p.slot+pRadius:], pf.Radius)
		f.base[p.slot+pSoftness] = f.softness
		if pf.Softness != nil {
			f.base[p.slot+pSoftness] = *pf.Softness
		}
		f.base[p.slot+pIris] = pf.Iris
		f.base[p.slot+pPupil] = pf.Pupil
		partIdx[p.name] = len(f.parts)
		f.parts = append(f.parts, p)
	}
	if len(f.parts) > MaxParts {
		return nil, fmt.Errorf("%d parts, at most %d", len(f.parts), MaxParts)
	}

	mapped := map[Channel]bool{}
	for _, m := range ff.Map {
		ch, ok := ChannelByName(m.Channel)
		if !ok {
			return nil, fmt.Errorf("map: unknown channel %q", m.Channel)
		}
		slot, err := f.target(m.Target, kinds, boneIdx, pointIdx, partIdx)
		if err != nil {
			return nil, fmt.Errorf("map %s -> %s: %w", m.Channel, m.Target, err)
		}
		f.maps = append(f.maps, mapping{ch: ch, slot: slot, gain: m.Gain})
		mapped[ch] = true
	}
	for c := Channel(1); c < NumChannels; c++ {
		if !mapped[c] {
			f.Unmapped = append(f.Unmapped, c.String())
		}
	}
	f.p = make([]float64, len(f.base))
	f.boneM = make([]aff, len(f.bones))
	f.pointP = make([][3]float64, len(f.points))
	f.out.Parts = make([]GPUPart, len(f.parts))
	f.out.Palette = f.palette
	f.out.Surface = f.surface
	return f, nil
}

type material struct {
	color                               [3]float64
	reflect, specular, shininess, rough float64
}

// parseMaterial reads a material: [r, g, b], or a table with color and
// optional reflect, specular, shininess and rough.
func parseMaterial(v any) (material, error) {
	m := material{specular: -1, shininess: -1}
	num := func(x any) (float64, bool) {
		switch n := x.(type) {
		case float64:
			return n, true
		case int64:
			return float64(n), true
		}
		return 0, false
	}
	rgb := func(x any) error {
		a, ok := x.([]any)
		if !ok || len(a) != 3 {
			return fmt.Errorf("color must be [r, g, b]")
		}
		for i := range a {
			c, ok := num(a[i])
			if !ok {
				return fmt.Errorf("color must be numbers")
			}
			m.color[i] = c
		}
		return nil
	}
	switch x := v.(type) {
	case []any:
		return m, rgb(x)
	case map[string]any:
		if _, ok := x["color"]; !ok {
			return m, fmt.Errorf("a material table needs color")
		}
		for k, val := range x {
			if k == "color" {
				if err := rgb(val); err != nil {
					return m, err
				}
				continue
			}
			n, ok := num(val)
			if !ok {
				return m, fmt.Errorf("%s must be a number", k)
			}
			switch k {
			case "reflect":
				if n < 0 || n > 1 {
					return m, fmt.Errorf("reflect must be in [0, 1]")
				}
				m.reflect = n
			case "specular":
				m.specular = n
			case "shininess":
				m.shininess = n
			case "rough":
				m.rough = n
			default:
				return m, fmt.Errorf("unknown key %q (color, reflect, specular, shininess, rough)", k)
			}
		}
		return m, nil
	}
	return m, fmt.Errorf("must be [r, g, b] or a table")
}

// target resolves "name.field[.component]" to a parameter slot.
func (f *Face) target(t string, kinds map[string]string, bones, points, parts map[string]int) (int, error) {
	fs := strings.Split(t, ".")
	if len(fs) < 2 {
		return 0, fmt.Errorf("want name.field[.x|y|z|w]")
	}
	comp := func(i int, n int) (int, error) {
		if len(fs) != i+1 {
			return 0, fmt.Errorf("%s needs a component", fs[i-1])
		}
		c := strings.Index("xyzw", fs[i])
		if len(fs[i]) != 1 || c < 0 || c >= n {
			return 0, fmt.Errorf("component %q", fs[i])
		}
		return c, nil
	}
	name, field := fs[0], fs[1]
	switch kinds[name] {
	case "bone":
		b := f.bones[bones[name]]
		off := map[string]int{"pos": 0, "rot": 3}
		o, ok := off[field]
		if !ok {
			return 0, fmt.Errorf("a bone has pos and rot")
		}
		c, err := comp(2, 3)
		return b.slot + o + c, err
	case "point":
		if field != "pos" {
			return 0, fmt.Errorf("a point has pos")
		}
		c, err := comp(2, 3)
		return f.points[points[name]].slot + c, err
	case "part":
		p := f.parts[parts[name]]
		switch field {
		case "rot":
			c, err := comp(2, 3)
			return p.slot + pRot + c, err
		case "size":
			c, err := comp(2, 4)
			return p.slot + pSize + c, err
		case "radius":
			c, err := comp(2, 2)
			return p.slot + pRadius + c, err
		case "softness", "iris", "pupil":
			if len(fs) != 2 {
				return 0, fmt.Errorf("%s has no components", field)
			}
			return p.slot + map[string]int{"softness": pSoftness, "iris": pIris, "pupil": pPupil}[field], nil
		case "at", "from", "to":
			r := map[string]ref{"at": p.at, "from": p.from, "to": p.to}[field]
			if r.point >= 0 {
				return 0, fmt.Errorf("%s.%s is a named point: map the point instead", name, field)
			}
			c, err := comp(2, 3)
			return r.slot + c, err
		}
		return 0, fmt.Errorf("a part has at, from, to, rot, size, radius, softness, iris and pupil")
	}
	return 0, fmt.Errorf("no bone, point or part is called %q", name)
}

// Evaluate applies the mapping to w and returns the parts in head space. The
// result is reused by the next call.
func (f *Face) Evaluate(w *[NumChannels]float32) *Eval {
	p := f.p
	copy(p, f.base)
	for _, m := range f.maps {
		p[m.slot] += m.gain * float64(w[m.ch])
	}
	// Bones, parents first: M = parent * T(pos) * T(pivot) * R(rot) * T(-pivot).
	for i, b := range f.bones {
		local := translate(vadd(v3(p[b.slot:]), b.pivot)).mul(eulerDeg(v3(p[b.slot+3:]))).mul(translate(vneg(b.pivot)))
		if b.parent < 0 {
			f.boneM[i] = local
		} else {
			f.boneM[i] = f.boneM[b.parent].mul(local)
		}
	}
	for i, pt := range f.points {
		f.pointP[i] = f.boneM[pt.bone].apply(v3(p[pt.slot:]))
	}
	pos := func(r ref, bone int) [3]float64 {
		if r.point >= 0 {
			return f.pointP[r.point]
		}
		return f.boneM[bone].apply(v3(p[r.slot:]))
	}
	var lo, hi [3]float64
	first := true
	for i, pt := range f.parts {
		s := p[pt.slot:]
		k := math.Max(s[pSoftness], 0)
		var frame aff
		var size [4]float64
		var centre [3]float64
		var radius float64
		switch pt.typ {
		case PartCone:
			a, b := pos(pt.from, pt.bone), pos(pt.to, pt.bone)
			d := vsub(b, a)
			l := math.Max(vlen(d), 1e-4)
			x := vscale(d, 1/l)
			if vlen(d) < 1e-4 {
				x = [3]float64{1, 0, 0}
			}
			y, z := perpendicular(x)
			frame = aff{{x[0], y[0], z[0], a[0]}, {x[1], y[1], z[1], a[1]}, {x[2], y[2], z[2], a[2]}}
			r1, r2 := math.Max(s[pRadius], 1e-4), math.Max(s[pRadius+1], 1e-4)
			size = [4]float64{l, r1, r2, 0}
			centre = vadd(a, vscale(d, 0.5))
			radius = l/2 + math.Max(r1, r2)
		default:
			at := pos(pt.at, pt.bone)
			frame = translate(at).mul(f.boneM[pt.bone].rotation()).mul(eulerDeg(v3(s[pRot:])))
			copy(size[:], s[pSize:pSize+4])
			for c := 0; c < 4; c++ {
				// A shell's size.z is where its cut plane sits along local
				// y, and may be negative (more than half the sphere kept).
				if pt.typ == PartShell && c == 2 {
					continue
				}
				size[c] = math.Max(size[c], 0)
			}
			centre = at
			switch pt.typ {
			case PartEllipsoid:
				radius = math.Max(size[0], math.Max(size[1], size[2]))
			case PartBox:
				radius = vlen([3]float64{size[0], size[1], size[2]})
			case PartShell:
				radius = size[0] + size[1]
			case PartEye:
				radius = size[0]
				// size.y, size.z: cosines of the iris and pupil's angular
				// radii, measured from the gaze (-Z).
				size[1] = math.Cos(s[pIris] * math.Pi / 180)
				size[2] = math.Cos(s[pPupil] * math.Pi / 180)
			}
		}
		inv := frame.inverseRigid()
		g := &f.out.Parts[i]
		for r := 0; r < 3; r++ {
			for c := 0; c < 4; c++ {
				g[r*4+c] = float32(inv[r][c])
			}
		}
		for c := 0; c < 4; c++ {
			g[12+c] = float32(size[c])
		}
		g[16] = float32(pt.typ + 8*pt.op)
		g[17] = float32(k)
		g[18] = float32(pt.yarn)
		g[19] = float32(pt.mat + 16*pt.iris + 256*pt.pup)
		radius += pt.yarnDepth
		g[20], g[21], g[22], g[23] = float32(centre[0]), float32(centre[1]), float32(centre[2]), float32(radius)
		if pt.op == OpAdd {
			for c := 0; c < 3; c++ {
				l, h := centre[c]-radius-k, centre[c]+radius+k
				if first || l < lo[c] {
					lo[c] = l
				}
				if first || h > hi[c] {
					hi[c] = h
				}
			}
			first = false
		}
	}
	for c := 0; c < 3; c++ {
		f.out.Bounds[c] = float32(math.Max(math.Abs(lo[c]), math.Abs(hi[c])))
	}
	return &f.out
}

// aff is a 3x4 affine map, rows (xyz, translation).
type aff [3][4]float64

func translate(t [3]float64) aff {
	return aff{{1, 0, 0, t[0]}, {0, 1, 0, t[1]}, {0, 0, 1, t[2]}}
}

func (a aff) mul(b aff) aff {
	var o aff
	for r := 0; r < 3; r++ {
		for c := 0; c < 4; c++ {
			v := a[r][0]*b[0][c] + a[r][1]*b[1][c] + a[r][2]*b[2][c]
			if c == 3 {
				v += a[r][3]
			}
			o[r][c] = v
		}
	}
	return o
}

func (a aff) apply(p [3]float64) [3]float64 {
	var o [3]float64
	for r := 0; r < 3; r++ {
		o[r] = a[r][0]*p[0] + a[r][1]*p[1] + a[r][2]*p[2] + a[r][3]
	}
	return o
}

func (a aff) rotation() aff {
	a[0][3], a[1][3], a[2][3] = 0, 0, 0
	return a
}

// inverseRigid inverts a rotation plus translation.
func (a aff) inverseRigid() aff {
	var o aff
	for r := 0; r < 3; r++ {
		for c := 0; c < 3; c++ {
			o[r][c] = a[c][r]
		}
	}
	for r := 0; r < 3; r++ {
		o[r][3] = -(o[r][0]*a[0][3] + o[r][1]*a[1][3] + o[r][2]*a[2][3])
	}
	return o
}

// eulerDeg is Rz * Ry * Rx: rotate about X first, then Y, then Z.
func eulerDeg(r [3]float64) aff {
	sx, cx := math.Sincos(r[0] * math.Pi / 180)
	sy, cy := math.Sincos(r[1] * math.Pi / 180)
	sz, cz := math.Sincos(r[2] * math.Pi / 180)
	rx := aff{{1, 0, 0, 0}, {0, cx, -sx, 0}, {0, sx, cx, 0}}
	ry := aff{{cy, 0, sy, 0}, {0, 1, 0, 0}, {-sy, 0, cy, 0}}
	rz := aff{{cz, -sz, 0, 0}, {sz, cz, 0, 0}, {0, 0, 1, 0}}
	return rz.mul(ry).mul(rx)
}

func perpendicular(x [3]float64) (y, z [3]float64) {
	up := [3]float64{0, 1, 0}
	if math.Abs(x[1]) > 0.9 {
		up = [3]float64{0, 0, 1}
	}
	z = vnorm(vcross(x, up))
	y = vcross(z, x)
	return y, z
}

func v3(s []float64) [3]float64       { return [3]float64{s[0], s[1], s[2]} }
func vadd(a, b [3]float64) [3]float64 { return [3]float64{a[0] + b[0], a[1] + b[1], a[2] + b[2]} }
func vsub(a, b [3]float64) [3]float64 { return [3]float64{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func vneg(a [3]float64) [3]float64    { return [3]float64{-a[0], -a[1], -a[2]} }
func vscale(a [3]float64, s float64) [3]float64 {
	return [3]float64{a[0] * s, a[1] * s, a[2] * s}
}
func vlen(a [3]float64) float64 { return math.Sqrt(a[0]*a[0] + a[1]*a[1] + a[2]*a[2]) }
func vnorm(a [3]float64) [3]float64 {
	l := vlen(a)
	if l == 0 {
		return a
	}
	return vscale(a, 1/l)
}
func vcross(a, b [3]float64) [3]float64 {
	return [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

// yarnFile is a part's yarn: a strand relief on its surface (msl/clay.h
// clay_yarn), laid around one of the part's axes.
type yarnFile struct {
	// Depth is how far the strands stand out, in head units.
	Depth float64 `toml:"depth"`
	// Strands around the axis (1-255).
	Strands int `toml:"strands"`
	// Twist: ply turns along a strand from the pole to the equator (0-15).
	Twist int `toml:"twist"`
	// Axis the strands run away from: "x", "y" (default) or "z", in the
	// part's own frame.
	Axis string `toml:"axis"`
}

// yarnDepthUnit is msl/clay_decl.h's CLAY_YARN_DEPTH_UNIT.
const yarnDepthUnit = 0.0005

// pack encodes the yarn as msl/clay_decl.h's info.z: strands + 256 * twist
// + 4096 * axis + 16384 * depth steps, an integer below 2^24 so a float
// holds it exactly.
func (y *yarnFile) pack() (uint32, float64, error) {
	if y.Strands < 1 || y.Strands > 255 {
		return 0, 0, fmt.Errorf("strands %d (1-255)", y.Strands)
	}
	if y.Twist < 0 || y.Twist > 15 {
		return 0, 0, fmt.Errorf("twist %d (0-15)", y.Twist)
	}
	steps := math.Round(y.Depth / yarnDepthUnit)
	if steps < 1 || steps > 1023 {
		return 0, 0, fmt.Errorf("depth %g (%g to %g head units)", y.Depth, yarnDepthUnit, 1023*yarnDepthUnit)
	}
	axis := map[string]uint32{"": 0, "y": 0, "x": 1, "z": 2}
	a, ok := axis[y.Axis]
	if !ok {
		return 0, 0, fmt.Errorf("axis %q (x, y or z)", y.Axis)
	}
	code := uint32(y.Strands) + 256*uint32(y.Twist) + 4096*a + 16384*uint32(steps)
	return code, steps * yarnDepthUnit, nil
}
