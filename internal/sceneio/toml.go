// Package sceneio loads a Scene from a human-editable TOML description. The
// format mirrors the primitives in package scene: each primitive kind is an
// array of tables (e.g. [[box]]), and materials are referenced by name.
//
// The TOML format is documented by JSON Schema in schemas/scene.schema.json
// (and schemas/player.schema.json for movement config). Update those schemas
// when adding or changing tables or fields.
//
// Numbers must be written as floats (use 0.0, not 0) because vectors decode
// into fixed [3]float64 arrays.
package sceneio

import (
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"raytracer/internal/clay"
	"raytracer/internal/scene"
	"raytracer/internal/sceneparam"
	"raytracer/internal/texture"
	"raytracer/internal/vec"
)

// defaultIOR is applied when a surface omits "ior", matching scene.surf.
const defaultIOR = 1.5

// materialByName maps the TOML material strings to the engine's material ids.
var materialByName = map[string]int{
	"diffuse": scene.MatDiffuse,
	"mirror":  scene.MatMirror,
	"metal":   scene.MatMetal,
	"glass":   scene.MatGlass,
	"emit":    scene.MatEmit,
	"checker": scene.MatChecker,
}

type vec3 [3]float64

func (v vec3) toV() vec.V { return vec.New(v[0], v[1], v[2]) }

// AtVec returns the include placement vector.
func (inc includeDTO) AtVec() vec.V { return inc.At.toV() }

// surfaceDTO holds the shading fields shared by every primitive table.
type surfaceDTO struct {
	Material     string   `toml:"material"`
	Albedo       vec3     `toml:"albedo"`
	Albedo2      vec3     `toml:"albedo2"`
	Rough        float64  `toml:"rough"`
	IOR          *float64 `toml:"ior"`
	Texture      string   `toml:"texture"`
	Reflect      float64  `toml:"reflect"`
	ReflectBlur  float64  `toml:"reflect_blur"`
	TransmitBlur float64  `toml:"transmit_blur"`
	Specular     float64  `toml:"specular"`
	Shininess    float64  `toml:"shininess"`
	Transmit     float64  `toml:"transmit"`
	Thin         *bool    `toml:"thin"`
	TwoPane      *bool    `toml:"two_pane"`
	Collision    *bool    `toml:"collision"`
	// Shadow overrides whether the primitive casts a shadow. Omitted means the
	// material decides: glass casts none, everything else does. Set it true on
	// glass to get a (solid) shadow; see scene.Surface.CastsShadow.
	Shadow            *bool   `toml:"shadow"`
	TextureNormalMap  *bool   `toml:"texture_normal_map"`
	TextureScale      float64 `toml:"texture_scale"`
	TextureNormalBump float64 `toml:"texture_normal_bump"`
	// FlameFoot makes the part one of a swaying flame; see scene.Surface.Flame.
	FlameFoot *float64 `toml:"flame_foot"`
}

func (s surfaceDTO) toSurface() (scene.Surface, error) {
	mat, ok := materialByName[s.Material]
	if !ok {
		return scene.Surface{}, fmt.Errorf("unknown material %q", s.Material)
	}
	tex := texture.None
	var texU, texV float64
	var err error
	if s.Texture != "" {
		tex, texU, texV, err = texture.Parse(s.Texture)
		if err != nil {
			return scene.Surface{}, err
		}
	}
	ior := defaultIOR
	if s.IOR != nil {
		ior = *s.IOR
	}
	noCollision := false
	if s.Collision != nil && !*s.Collision {
		noCollision = true
	}
	thin := mat == scene.MatGlass
	if s.TwoPane != nil && *s.TwoPane {
		thin = false
	} else if s.Thin != nil {
		thin = *s.Thin
	}
	twoPane := s.TwoPane != nil && *s.TwoPane
	shadow := scene.ShadowAuto
	if s.Shadow != nil {
		if *s.Shadow {
			shadow = scene.ShadowOn
		} else {
			shadow = scene.ShadowOff
		}
	}
	texNormalMap := s.TextureNormalMap != nil && *s.TextureNormalMap
	flameFoot := 0.0
	if s.FlameFoot != nil {
		flameFoot = *s.FlameFoot
	}
	return scene.Surface{
		Flame: s.FlameFoot != nil, FlameFoot: flameFoot,
		Mat: mat, Albedo: s.Albedo.toV(), Albedo2: s.Albedo2.toV(), Rough: s.Rough, IOR: ior, Tex: tex,
		TexU: texU, TexV: texV,
		Reflect: s.Reflect, ReflectBlur: s.ReflectBlur, TransmitBlur: s.TransmitBlur,
		Specular: s.Specular, Shininess: s.Shininess,
		Transmit: s.Transmit, Thin: thin, TwoPane: twoPane, NoCollision: noCollision,
		Shadow:            shadow,
		TextureNormalMap:  texNormalMap,
		TextureScale:      s.TextureScale,
		TextureNormalBump: s.TextureNormalBump,
	}, nil
}

// transformDTO is defined in transform_origin.go.

func boxCenter(min, max vec.V) vec.V {
	return vec.V{
		X: (min.X + max.X) / 2,
		Y: (min.Y + max.Y) / 2,
		Z: (min.Z + max.Z) / 2,
	}
}

type sphereDTO struct {
	Center vec3    `toml:"center"`
	Radius float64 `toml:"radius"`
	CutOff float64 `toml:"cut_off"`
	transformDTO
	surfaceDTO
	interactPropsDTO
}

type planeDTO struct {
	Normal vec3    `toml:"normal"`
	D      float64 `toml:"d"`
	transformDTO
	surfaceDTO
	interactPropsDTO
}

// holeDTO is a rectangular opening subtracted from a box (see scene.AABB). It
// is authored as a [[box.hole]] sub-table and should pierce fully through the
// faces it cuts. Define with pos_x/pos_y/pos_z or center_x/center_y/center_z and
// width/height/depth.
type holeDTO struct {
	boxExtentDTO
	archDTO
}

// archDTO curves the top of a box or a hole (scene.Arch): arch is the rise of
// the curve, the part of the height above the springing line.
type archDTO struct {
	Arch      float64 `toml:"arch"`
	ArchShape string  `toml:"arch_shape"`
	ArchAxis  string  `toml:"arch_axis"`
	// ArchRadius sets the arcs' radius, instead of a shape's default.
	ArchRadius float64 `toml:"arch_radius"`
}

// build resolves the profile for a region min..max; alongX is the direction it
// runs through when arch_axis does not say.
func (d archDTO) build(min, max vec.V, alongX bool) (scene.Arch, error) {
	if d.Arch == 0 {
		if d.ArchShape != "" || d.ArchAxis != "" || d.ArchRadius != 0 {
			return scene.Arch{}, fmt.Errorf("arch_shape, arch_axis and arch_radius need arch, the rise of the curve")
		}
		return scene.Arch{}, nil
	}
	switch d.ArchAxis {
	case "":
	case "x":
		alongX = true
	case "z":
		alongX = false
	default:
		return scene.Arch{}, fmt.Errorf("unknown arch_axis %q (x, z)", d.ArchAxis)
	}
	if h := max.Y - min.Y; d.Arch > h+1e-6 {
		return scene.Arch{}, fmt.Errorf("arch rises %.3g, more than the height %.3g", d.Arch, h)
	}
	hw := (max.X - min.X) / 2
	if alongX {
		hw = (max.Z - min.Z) / 2
	}
	if d.ArchRadius != 0 {
		if d.ArchShape != "" {
			return scene.Arch{}, fmt.Errorf("set arch_shape or arch_radius, not both")
		}
		return scene.NewArchRadius(hw, d.Arch, d.ArchRadius, alongX)
	}
	return scene.NewArch(hw, d.Arch, d.ArchShape, alongX)
}

// outlineDTO breaks a box (scene.Broken) or chips it to a stone (scene.Chip).
type outlineDTO struct {
	Broken        float64 `toml:"broken"`
	BrokenLean    float64 `toml:"broken_lean"`
	BrokenSeed    float64 `toml:"broken_seed"`
	BrokenTexture string  `toml:"broken_texture"`
	BrokenAlbedo  vec3    `toml:"broken_albedo"`
	Chip          float64 `toml:"chip"`
	ChipSeed      float64 `toml:"chip_seed"`
}

func (d outlineDTO) apply(b *scene.Box) error {
	if (d.Broken != 0 && d.Chip != 0) || (b.Arch.Rise > 0 && (d.Broken != 0 || d.Chip != 0)) {
		return fmt.Errorf("set only one of arch, broken and chip")
	}
	switch {
	case d.Broken < 0 || d.Broken > b.Max.Y-b.Min.Y+1e-6:
		return fmt.Errorf("broken is %.3g, must be between 0 and the height %.3g", d.Broken, b.Max.Y-b.Min.Y)
	case d.Broken > 0:
		if math.Abs(d.BrokenLean) > 1 {
			return fmt.Errorf("broken_lean is %.3g, must be between -1 and 1", d.BrokenLean)
		}
		k := scene.NewBroken(b.Min, b.Max, d.Broken, d.BrokenLean, int(d.BrokenSeed))
		k.Tex, k.Albedo = b.Tex, d.BrokenAlbedo.toV()
		if d.BrokenTexture != "" {
			tex, _, _, err := texture.Parse(d.BrokenTexture)
			if err != nil {
				return err
			}
			k.Tex = tex
		}
		if k.Albedo == (vec.V{}) {
			k.Albedo = b.Albedo
		}
		b.Broken = k
	case d.BrokenLean != 0 || d.BrokenSeed != 0 || d.BrokenTexture != "" || d.BrokenAlbedo.toV() != (vec.V{}):
		return fmt.Errorf("broken_* settings need broken, the depth of the break")
	}
	if d.Chip < 0 || d.Chip > 1 {
		return fmt.Errorf("chip is %.3g, must be between 0 and 1", d.Chip)
	}
	b.Chip = scene.Chip{Depth: d.Chip, Seed: uint32(int(math.Abs(d.ChipSeed))) % (1 << 16)}
	if d.Chip == 0 {
		b.Chip = scene.Chip{}
	}
	return nil
}

type boxDTO struct {
	boxExtentDTO
	archDTO
	outlineDTO
	Hole []holeDTO `toml:"hole"`
	transformDTO
	surfaceDTO
	faceTextureDTO
	interactPropsDTO
}

// boxExtentDTO defines a box by its placement (see placementDTO: pos / center /
// anchor vectors, or the per-axis pos_* / center_* fields) plus positive
// extents along +X, +Y, +Z: size = [w, h, d], or width / height / depth.
type boxExtentDTO struct {
	placementDTO
	Size   *vec3   `toml:"size"`
	Width  float64 `toml:"width"`
	Height float64 `toml:"height"`
	Depth  float64 `toml:"depth"`
}

func (d boxExtentDTO) bounds() (min, max vec.V, err error) {
	w, h, dep, err := extentSize(d.Size, d.Width, d.Height, d.Depth)
	if err != nil {
		return vec.V{}, vec.V{}, err
	}
	w = math.Abs(w)
	h = math.Abs(h)
	dep = math.Abs(dep)
	if w <= 0 || h <= 0 || dep <= 0 {
		return vec.V{}, vec.V{}, fmt.Errorf("width, height, and depth must be positive")
	}
	px, py, pz, err := d.placementDTO.corner(w, h, dep)
	if err != nil {
		return vec.V{}, vec.V{}, err
	}
	return normalizeBounds(
		vec.New(px, py, pz),
		vec.New(px+w, py+h, pz+dep),
	)
}

func normalizeBounds(a, b vec.V) (vec.V, vec.V, error) {
	min := vec.V{
		X: math.Min(a.X, b.X),
		Y: math.Min(a.Y, b.Y),
		Z: math.Min(a.Z, b.Z),
	}
	max := vec.V{
		X: math.Max(a.X, b.X),
		Y: math.Max(a.Y, b.Y),
		Z: math.Max(a.Z, b.Z),
	}
	min, max = snapBounds(min, max)
	if min.X >= max.X || min.Y >= max.Y || min.Z >= max.Z {
		return vec.V{}, vec.V{}, fmt.Errorf("invalid box bounds (min must be strictly less than max on each axis)")
	}
	return min, max, nil
}

func snapBounds(min, max vec.V) (vec.V, vec.V) {
	snap := func(x float64) float64 {
		return math.Round(x*1e6) / 1e6
	}
	return vec.V{X: snap(min.X), Y: snap(min.Y), Z: snap(min.Z)},
		vec.V{X: snap(max.X), Y: snap(max.Y), Z: snap(max.Z)}
}

type cylinderDTO struct {
	placementDTO
	Width       float64 `toml:"width"` // uniform diameter when not tapered
	Height      float64 `toml:"height"`
	WidthBottom float64 `toml:"width_bottom"` // bottom diameter (defaults to width)
	WidthTop    float64 `toml:"width_top"`    // top diameter (defaults to width_bottom)
	OpenMin     bool    `toml:"open_min"`     // omit bottom end cap (hollow tube)
	OpenMax     bool    `toml:"open_max"`     // omit top end cap
	transformDTO
	surfaceDTO
	interactPropsDTO
}

// specs resolves the engine cylinder from box-style placement fields. pos_* or
// center_* place the footprint square (side = max(bottom, top) diameter); the
// cylinder axis runs through the center of that square.
func (d cylinderDTO) specs() (cx, cz, ymin, ymax, radius, radiusTop float64, err error) {
	bottomD := d.WidthBottom
	if bottomD == 0 {
		bottomD = d.Width
	}
	if bottomD <= 0 {
		return 0, 0, 0, 0, 0, 0, fmt.Errorf("width or width_bottom must be positive")
	}
	if d.Height <= 0 {
		return 0, 0, 0, 0, 0, 0, fmt.Errorf("height must be positive")
	}
	topD := d.WidthTop
	if topD == 0 {
		topD = bottomD
	}
	foot := bottomD
	if topD > foot {
		foot = topD
	}
	px, py, pz, err := d.placementDTO.corner(foot, d.Height, foot)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, err
	}
	cx = px + foot/2
	cz = pz + foot/2
	ymin = py
	ymax = py + d.Height
	radius = bottomD / 2
	radiusTop = topD / 2
	if math.Abs(topD-bottomD) < 1e-12 {
		radiusTop = 0 // uniform: engine treats 0 as same as Radius
	}
	return cx, cz, ymin, ymax, radius, radiusTop, nil
}

// roundedConeDTO is the hull of two balls: from and to are their centres, the
// widths their diameters.
type roundedConeDTO struct {
	From      vec3    `toml:"from"`
	To        vec3    `toml:"to"`
	Width     float64 `toml:"width"`      // both ends
	WidthFrom float64 `toml:"width_from"` // defaults to width
	WidthTo   float64 `toml:"width_to"`   // defaults to width, then width_from
	transformDTO
	surfaceDTO
	interactPropsDTO
}

func (d roundedConeDTO) build() (scene.Cylinder, error) {
	wf, wt := d.WidthFrom, d.WidthTo
	if wf == 0 {
		wf = d.Width
	}
	if wt == 0 {
		wt = d.Width
	}
	if wt == 0 {
		wt = wf
	}
	return scene.NewRoundedCone(d.From.toV(), d.To.toV(), wf/2, wt/2)
}

type coneDTO struct {
	placementDTO
	Width  float64 `toml:"width"`
	Height float64 `toml:"height"`
	Capped *bool   `toml:"capped"`
	transformDTO
	surfaceDTO
	interactPropsDTO
}

// specs resolves the engine cone from box-style placement fields. pos_* or
// center_* place the base footprint square (side = width); the cone axis runs
// through the center of that square. width is the base diameter; height spans
// base to tip.
func (d coneDTO) specs() (cx, cz, ybase, ytip, rbase float64, err error) {
	if d.Width <= 0 {
		return 0, 0, 0, 0, 0, fmt.Errorf("width must be positive")
	}
	if d.Height <= 0 {
		return 0, 0, 0, 0, 0, fmt.Errorf("height must be positive")
	}
	px, py, pz, err := d.placementDTO.corner(d.Width, d.Height, d.Width)
	if err != nil {
		return 0, 0, 0, 0, 0, err
	}
	cx = px + d.Width/2
	cz = pz + d.Width/2
	ybase = py
	ytip = py + d.Height
	rbase = d.Width / 2
	return cx, cz, ybase, ytip, rbase, nil
}

func coneCappedFromDTO(d *bool) bool {
	if d == nil {
		return true
	}
	return *d
}

type torusDTO struct {
	Center vec3    `toml:"center"`
	Major  float64 `toml:"major"`
	Minor  float64 `toml:"minor"`
	// Arc keeps the ring from arc[0] to arc[1] degrees (scene.Torus.ArcFrom).
	Arc *[2]float64 `toml:"arc"`
	transformDTO
	surfaceDTO
	interactPropsDTO
}

type ringDTO struct {
	CX     float64 `toml:"cx"`
	CZ     float64 `toml:"cz"`
	CY     float64 `toml:"cy"`
	Radius float64 `toml:"radius"`
	Height float64 `toml:"height"`
	// Thickness makes the hoop a solid washer (scene.Ring.Thickness).
	Thickness float64 `toml:"thickness"`
	// Arc keeps a solid ring from arc[0] to arc[1] degrees, as torusDTO.Arc.
	Arc *[2]float64 `toml:"arc"`
	transformDTO
	surfaceDTO
	interactPropsDTO
}

type lensDTO struct {
	CX        float64 `toml:"cx"`
	CY        float64 `toml:"cy"`
	CZ        float64 `toml:"cz"`
	Aperture  float64 `toml:"aperture"`
	RFront    float64 `toml:"r_front"`
	RBack     float64 `toml:"r_back"`
	Thickness float64 `toml:"thickness"`
	transformDTO
	surfaceDTO
	interactPropsDTO
}

// xformBounds re-bounds an axis-aligned box after a transform by taking the
// extent of its eight transformed corners. A rotated box is not axis aligned,
// so the result is conservative rather than exact.
func xformBounds(xf *scene.Transform, mn, mx vec.V) (vec.V, vec.V) {
	first := true
	var lo, hi vec.V
	for i := 0; i < 8; i++ {
		c := vec.V{X: mn.X, Y: mn.Y, Z: mn.Z}
		if i&1 != 0 {
			c.X = mx.X
		}
		if i&2 != 0 {
			c.Y = mx.Y
		}
		if i&4 != 0 {
			c.Z = mx.Z
		}
		w := xf.ToWorld(c)
		if first {
			lo, hi, first = w, w, false
			continue
		}
		lo = vec.V{X: math.Min(lo.X, w.X), Y: math.Min(lo.Y, w.Y), Z: math.Min(lo.Z, w.Z)}
		hi = vec.V{X: math.Max(hi.X, w.X), Y: math.Max(hi.Y, w.Y), Z: math.Max(hi.Z, w.Z)}
	}
	return lo, hi
}

type lightDTO struct {
	Pos    vec3    `toml:"pos"`
	Color  vec3    `toml:"color"`
	Radius float64 `toml:"radius"`
	Range  float64 `toml:"range"`
	Dir    vec3    `toml:"dir"`
	// ConeAngle is the full outer cone angle in degrees for spot lights.
	ConeAngle float64 `toml:"cone_angle"`
	// Brightness scales the light's intensity independently of its color/range
	// (1 = as authored), mirroring the campfire's brightness knob. It is folded
	// into the color at load time, so culling and shading honor it for free.
	Brightness  *float64 `toml:"brightness"`
	Interactive bool     `toml:"interactive"`
	Hint        string   `toml:"hint"`
	OnUse       string   `toml:"on_use"`
	// PenumbraBlurVote, when false, puts this light on the muted screen-space
	// penumbra channel (softens at its own width, never mixed with lamps).
	// Nil (omitted) means true.
	PenumbraBlurVote *bool `toml:"penumbra_blur_vote"`
	// Specular, when false, drops this light from specular highlights. It still
	// lights surfaces diffusely and still casts shadows. Nil (omitted) is true.
	Specular *bool `toml:"specular"`
}

// build resolves a light, applying the brightness multiplier (default 1) to the
// color so the rest of the engine only sees a single effective intensity.
func (d lightDTO) build() scene.Light {
	b := 1.0
	if d.Brightness != nil {
		b = *d.Brightness
	}
	dir := d.Dir.toV()
	if dir.LenSq() > 0 {
		dir = dir.Normalize()
	}
	skipVote := false
	if d.PenumbraBlurVote != nil {
		skipVote = !*d.PenumbraBlurVote
	}
	noSpec := false
	if d.Specular != nil {
		noSpec = !*d.Specular
	}
	return scene.Light{
		Pos: d.Pos.toV(), Color: d.Color.toV().Scale(b), Radius: d.Radius, Range: d.Range,
		Dir: dir, ConeDeg: d.ConeAngle,
		Interactive:          d.Interactive,
		Hint:                 lightHint(d.Interactive, d.Hint),
		SkipPenumbraBlurVote: skipVote,
		NoSpecular:           noSpec,
	}
}

func lightHint(interactive bool, hint string) string {
	if hint != "" {
		return hint
	}
	if interactive {
		return "lamp"
	}
	return ""
}

type lightFlickeringDTO struct {
	Center             vec3     `toml:"center"`
	Color              vec3     `toml:"color"`
	Brightness         float64  `toml:"brightness"`
	Range              float64  `toml:"range"`
	Jitter             float64  `toml:"jitter"`
	MaxFlickerDistance *float64 `toml:"max_flicker_distance"`
	Flicker            float64  `toml:"flicker"`
	Speed              float64  `toml:"speed"`
	Seed               float64  `toml:"seed"`
	Radius             float64  `toml:"radius"`
	Lights             int      `toml:"lights"`
	Flame              *bool    `toml:"flame"`
	FlameEmber         *vec3    `toml:"flame_ember"`
	FlameMid           *vec3    `toml:"flame_mid"`
	FlameTip           *vec3    `toml:"flame_tip"`
	FlameAsh           *vec3    `toml:"flame_ash"`
	FlameScale         float64  `toml:"flame_scale"`
	Shimmer            float64  `toml:"shimmer"`
}

type soundDTO struct {
	Sound  string  `toml:"sound"`
	At     vec3    `toml:"at"`
	Gain   float64 `toml:"gain"`
	Radius float64 `toml:"radius"`
}

// build resolves a spatial ambience emitter, filling in sensible defaults.
func (d soundDTO) build() (scene.Ambience, error) {
	if d.Sound == "" {
		return scene.Ambience{}, fmt.Errorf("missing sound")
	}
	gain := d.Gain
	if gain == 0 {
		gain = 0.3
	}
	radius := d.Radius
	if radius == 0 {
		radius = 20
	}
	var file string
	if isAudioFile(d.Sound) {
		var err error
		if file, err = resolveAudioPath(d.Sound); err != nil {
			return scene.Ambience{}, err
		}
	}
	return scene.Ambience{
		Sound:  d.Sound,
		File:   file,
		Pos:    d.At.toV(),
		Gain:   gain,
		Radius: radius,
	}, nil
}

// build resolves a light_flickering source, filling in sensible defaults for
// any omitted flicker parameters so a bare [[light_flickering]] with just a
// center already looks like a fire.
func (d lightFlickeringDTO) build() scene.Campfire {
	c := scene.Campfire{
		Center:     d.Center.toV(),
		Color:      d.Color.toV(),
		Brightness: d.Brightness,
		Range:      d.Range,
		Jitter:     d.Jitter,
		Flicker:    d.Flicker,
		Speed:      d.Speed,
		Seed:       d.Seed,
		Radius:     d.Radius,
		Lights:     d.Lights,
	}
	if d.Flame != nil {
		c.Flame = *d.Flame
	}
	if d.FlameEmber != nil {
		c.FlameEmber = d.FlameEmber.toV()
	}
	if d.FlameMid != nil {
		c.FlameMid = d.FlameMid.toV()
	}
	if d.FlameTip != nil {
		c.FlameTip = d.FlameTip.toV()
	}
	if d.FlameAsh != nil {
		c.FlameAsh = d.FlameAsh.toV()
	}
	c.FlameScale = d.FlameScale
	c.Shimmer = d.Shimmer
	if c.Color == (vec.V{}) {
		c.Color = vec.New(3.6, 1.7, 0.55) // warm default
	}
	if c.Brightness == 0 {
		c.Brightness = 1
	}
	if c.Jitter == 0 {
		c.Jitter = 0.16
	}
	if c.Flicker == 0 {
		c.Flicker = 0.45
	}
	if c.Speed == 0 {
		c.Speed = 1
	}
	if c.Lights == 0 {
		c.Lights = scene.CampfireLights
	}
	// Applied after the jitter default, because a cap of 0 is expressed as zero
	// jitter: "travel no further than 0" and "do not wobble" are the same fire,
	// and canonicalizing here keeps a zero-valued Campfire meaning "uncapped".
	// An omitted key leaves the wobble uncapped, as every scene had it before.
	if d.MaxFlickerDistance != nil {
		if *d.MaxFlickerDistance <= 0 {
			c.Jitter = 0
		} else {
			c.MaxFlickerDistance = *d.MaxFlickerDistance
		}
	}
	return c
}

type waterDTO struct {
	Pos         [2]float64 `toml:"pos"`
	Radius      float64    `toml:"radius"`
	Level       float64    `toml:"level"`
	Mask        *bool      `toml:"mask"`
	Ripple      float64    `toml:"ripple"`
	RippleSpeed float64    `toml:"ripple_animation_speed"`
	RippleDir   [2]float64 `toml:"ripple_direction"`
	surfaceDTO
}

type terrainIslandDTO struct {
	Center [2]float64 `toml:"center"`
	Radius float64    `toml:"radius"`
	Margin float64    `toml:"margin"`
	Floor  float64    `toml:"floor"`
}

type terrainFeatureDTO struct {
	Kind      string     `toml:"kind"`
	Pos       [2]float64 `toml:"pos"`
	Height    float64    `toml:"height"`
	Width     float64    `toml:"width"`
	Steepness float64    `toml:"steepness"`
	Extend    [2]float64 `toml:"extend"`
	Angle     float64    `toml:"angle"`
}

type terrainDTO struct {
	Origin      vec3       `toml:"origin"`
	Size        [2]float64 `toml:"size"`
	Base        float64    `toml:"base"`
	Detail      float64    `toml:"detail"`
	DetailScale float64    `toml:"detail_scale"`
	Step        float64    `toml:"step"`
	GridCell    float64    `toml:"grid_cell"`
	CoarseCell  float64    `toml:"coarse_cell"`
	HybridNear  [2]float64 `toml:"hybrid_near"` // [start, end] camera distance band (m)

	Grass    string  `toml:"grass"`
	Rock     string  `toml:"rock"`
	Snow     string  `toml:"snow"`
	GrassCol vec3    `toml:"grass_col"`
	RockCol  vec3    `toml:"rock_col"`
	SnowCol  vec3    `toml:"snow_col"`
	SlopeLo  float64 `toml:"slope_lo"`
	SlopeHi  float64 `toml:"slope_hi"`
	SnowLo   float64 `toml:"snow_lo"`
	SnowHi   float64 `toml:"snow_hi"`

	Island  *terrainIslandDTO   `toml:"island"`
	Feature []terrainFeatureDTO `toml:"feature"`
	Pad     []terrainPadDTO     `toml:"pad"`
	Zone    []terrainZoneDTO    `toml:"zone"`
}

// terrainPadDTO flattens a building site into the terrain. center/half are the
// inner flat rectangle (X/Z); level is the flattened height; margin is the
// width of the smooth blend ring around it.
type terrainPadDTO struct {
	Center   [2]float64 `toml:"center"`
	Half     [2]float64 `toml:"half"`
	Level    float64    `toml:"level"`
	Margin   float64    `toml:"margin"`
	Absolute bool       `toml:"absolute"`
}

func (p terrainPadDTO) buildPad() scene.TerrainPad {
	return scene.TerrainPad{
		CenterX: p.Center[0], CenterZ: p.Center[1],
		HalfX: p.Half[0], HalfZ: p.Half[1],
		Level: p.Level, Margin: p.Margin, Absolute: p.Absolute,
	}
}

// terrainZoneDTO marks a convex cobble/stone polygon on the terrain.
// Author the outline in one of three ways (first match wins):
//   - vertex: explicit [x, z] corners in world space, CCW when viewed from above
//   - center + half: axis-aligned or rotated rectangle (like [[terrain.pad]])
//   - path + width: road strip along a centerline polyline
type terrainZoneDTO struct {
	Texture      string       `toml:"texture"`
	FadeTo       string       `toml:"fade_to"`
	FadeWidth    float64      `toml:"fade_width"`
	TextureScale float64      `toml:"texture_scale"`
	Angle        float64      `toml:"angle"`
	Bump         float64      `toml:"bump"`
	Albedo       vec3         `toml:"albedo"`
	Rough        float64      `toml:"rough"`
	Reflect      float64      `toml:"reflect"`
	Specular     float64      `toml:"specular"`
	Shininess    float64      `toml:"shininess"`
	ReflectBlur  float64      `toml:"reflect_blur"`
	Center       [2]float64   `toml:"center"`
	Half         [2]float64   `toml:"half"`
	Width        float64      `toml:"width"`
	Path         [][2]float64 `toml:"path"`
	Vertex       [][2]float64 `toml:"vertex"`
}

func (z terrainZoneDTO) zoneVertices() ([]vec.V, error) {
	if len(z.Vertex) >= 3 {
		verts := make([]vec.V, len(z.Vertex))
		for i, v := range z.Vertex {
			verts[i] = vec.V{X: v[0], Z: v[1]}
		}
		return verts, nil
	}
	if z.Half[0] > 0 && z.Half[1] > 0 {
		return scene.ZoneRectVertices(z.Center, z.Half, z.Angle*math.Pi/180), nil
	}
	return nil, fmt.Errorf("terrain.zone needs vertex (≥3), or center+half, or path (≥2)+width")
}

func (z terrainZoneDTO) buildZones() ([]scene.TerrainZone, error) {
	if len(z.Path) >= 2 && len(z.Vertex) < 3 && !(z.Half[0] > 0 && z.Half[1] > 0) {
		if z.Width <= 0 {
			return nil, fmt.Errorf("terrain.zone width must be > 0")
		}
		out := make([]scene.TerrainZone, 0, len(z.Path)-1)
		for i := 0; i < len(z.Path)-1; i++ {
			seg := [][2]float64{z.Path[i], z.Path[i+1]}
			verts, err := scene.ZonePathVertices(seg, z.Width)
			if err != nil {
				return nil, err
			}
			zone, err := z.buildZoneFromVerts(verts)
			if err != nil {
				return nil, err
			}
			out = append(out, zone)
		}
		return out, nil
	}
	verts, err := z.zoneVertices()
	if err != nil {
		return nil, err
	}
	zone, err := z.buildZoneFromVerts(verts)
	if err != nil {
		return nil, err
	}
	return []scene.TerrainZone{zone}, nil
}

func (z terrainZoneDTO) buildZoneFromVerts(verts []vec.V) (scene.TerrainZone, error) {
	if len(verts) < 3 {
		return scene.TerrainZone{}, fmt.Errorf("terrain.zone needs at least 3 vertices")
	}
	texName := z.Texture
	if texName == "" {
		texName = "stone_wall"
	}
	texID, _, _, err := texture.Parse(texName)
	if err != nil {
		return scene.TerrainZone{}, err
	}
	fade := scene.TerrainZoneFadeGrass
	switch z.FadeTo {
	case "", "grass":
	case "dirt", "mud":
		fade = scene.TerrainZoneFadeDirt
	default:
		return scene.TerrainZone{}, fmt.Errorf("terrain.zone fade_to %q: want grass or dirt", z.FadeTo)
	}
	textureScale := z.TextureScale
	if textureScale <= 0 {
		textureScale = 0.34
	}
	fadeW := z.FadeWidth
	if fadeW <= 0 {
		fadeW = 2
	}
	return scene.TerrainZone{
		Vertices:     verts,
		Texture:      texID,
		FadeTo:       fade,
		FadeWidth:    fadeW,
		TextureScale: textureScale,
		Angle:        z.Angle * math.Pi / 180,
		Bump:         z.Bump,
		Albedo:       tintOrWhite(z.Albedo),
		Rough:        z.Rough,
		Reflect:      z.Reflect,
		Specular:     z.Specular,
		Shininess:    z.Shininess,
		ReflectBlur:  z.ReflectBlur,
	}, nil
}

func (z terrainZoneDTO) buildZone() (scene.TerrainZone, error) {
	zones, err := z.buildZones()
	if err != nil {
		return scene.TerrainZone{}, err
	}
	return zones[0], nil
}

type cameraDTO struct {
	Pos   vec3    `toml:"pos"`
	Yaw   float64 `toml:"yaw"`
	Pitch float64 `toml:"pitch"`
}

type environmentDTO struct {
	Sky           string  `toml:"sky"`
	AmbientSky    vec3    `toml:"ambient_sky"`
	AmbientGround vec3    `toml:"ambient_ground"`
	SunDir        vec3    `toml:"sun_dir"`
	SunColor      vec3    `toml:"sun_color"`
	Sun           *sunDTO `toml:"sun"`
}

// fogDTO is the [fog] table: a homogeneous participating medium along camera
// rays (scene.Fog; msl/fog.h's fog_march).
type fogDTO struct {
	// Density is the extinction sigma_t per world unit.
	Density float64 `toml:"density"`
	// Albedo is the single-scattering albedo; omitted means white.
	Albedo vec3 `toml:"albedo"`
	// Anisotropy is the Henyey-Greenstein g, clamped to [-0.95, 0.95].
	// Positive forward-scatters: beams read when looking toward the light.
	Anisotropy float64 `toml:"anisotropy"`
	// AttenuateLights, when false, keeps the authored lighting and applies
	// only the camera-path fog. Nil (omitted) means true.
	AttenuateLights *bool `toml:"attenuate_lights"`
	Lights          int   `toml:"lights"`
}

func (d fogDTO) build() (*scene.Fog, error) {
	if d.Density < 0 {
		return nil, fmt.Errorf("density must be >= 0")
	}
	if d.Anisotropy < -0.95 || d.Anisotropy > 0.95 {
		return nil, fmt.Errorf("anisotropy must be within [-0.95, 0.95]")
	}
	f := &scene.Fog{Density: d.Density, Albedo: vec.New(1, 1, 1), Anisotropy: d.Anisotropy, AttenuateLights: true, Lights: min(max(d.Lights, 0), 4)}
	if d.Albedo != (vec3{}) {
		f.Albedo = d.Albedo.toV()
	}
	if d.AttenuateLights != nil {
		f.AttenuateLights = *d.AttenuateLights
	}
	return f, nil
}

// fogBoxDTO is one [[fog_box]]: haze in a box, for a smoky room in a clear
// level (scene.FogBox).
type fogBoxDTO struct {
	Pos        vec3    `toml:"pos"` // lowest corner
	Size       vec3    `toml:"size"`
	Density    float64 `toml:"density"`
	Albedo     vec3    `toml:"albedo"`
	Anisotropy float64 `toml:"anisotropy"`
	Lights     int     `toml:"lights"`
}

func (d fogBoxDTO) build() (scene.FogBox, error) {
	f, err := fogDTO{Density: d.Density, Albedo: d.Albedo, Anisotropy: d.Anisotropy, Lights: d.Lights}.build()
	if err != nil {
		return scene.FogBox{}, err
	}
	f.AttenuateLights = false
	h := d.Size.toV().Scale(0.5)
	if h.X <= 0 || h.Y <= 0 || h.Z <= 0 {
		return scene.FogBox{}, fmt.Errorf("size must be positive")
	}
	return scene.FogBox{Fog: *f, Center: d.Pos.toV().Add(h),
		HX: vec.New(h.X, 0, 0), HY: vec.New(0, h.Y, 0), HZ: vec.New(0, 0, h.Z)}, nil
}

func appendFogBoxes(s *scene.Scene, boxes []fogBoxDTO) error {
	for i, d := range boxes {
		b, err := d.build()
		if err != nil {
			return fmt.Errorf("fog_box[%d]: %w", i, err)
		}
		if b.Density > 0 {
			s.FogBoxes = append(s.FogBoxes, b)
		}
	}
	return nil
}

// clayFaceDTO is the [clay_face] table: clayface's SDF head (scene.ClayFace;
// msl/clay.h). Its pose comes from clayface at run time; the table only places
// and colours it.
type clayFaceDTO struct {
	Pos       vec3     `toml:"pos"`
	Scale     *float64 `toml:"scale"`
	Yaw       float64  `toml:"yaw"` // degrees
	Albedo    vec3     `toml:"albedo"`
	Specular  *float64 `toml:"specular"`
	Shininess float64  `toml:"shininess"`
	Softness  *float64 `toml:"softness"`
	// Face is the face model (face.toml), relative to this scene file.
	Face string `toml:"face"`
}

func (d clayFaceDTO) build() (*scene.ClayFace, error) {
	c := &scene.ClayFace{
		Pos:       d.Pos.toV(),
		Scale:     0.25,
		Yaw:       d.Yaw * math.Pi / 180,
		Albedo:    vec.New(0.75, 0.45, 0.35),
		Specular:  0.25,
		Shininess: 24,
		Softness:  0.08,
		Frame:     clay.NeutralFrame(),
		FacePath:  d.Face,
	}
	if d.Scale != nil {
		if *d.Scale <= 0 {
			return nil, fmt.Errorf("scale must be > 0")
		}
		c.Scale = *d.Scale
	}
	if d.Albedo != (vec3{}) {
		c.Albedo = d.Albedo.toV()
	}
	if d.Specular != nil {
		c.Specular = *d.Specular
	}
	if d.Shininess > 0 {
		c.Shininess = d.Shininess
	}
	if d.Softness != nil {
		if *d.Softness < 0 {
			return nil, fmt.Errorf("softness must be >= 0")
		}
		c.Softness = *d.Softness
	}
	return c, nil
}

// sunDTO configures the visible celestial body (sun/moon disc). Its position is
// taken from the environment's sun_dir, so only its appearance lives here.
type sunDTO struct {
	Color vec3    `toml:"color"`
	Size  float64 `toml:"size"` // angular diameter in degrees
	Glow  float64 `toml:"glow"` // halo strength (omitted/0 -> default 1.0)
}

// includeDTO references another TOML file as a composite object. The included
// file's primitives are merged into the parent scene after applying the instance
// transform (rotate about transform_origin, then translate so origin lands at at).
//
// When the parent scene has a terrain height field, at.y is an offset above the
// ground at (at.x, at.z) — 0 places the object's origin on the ground. If the
// included object declares a [[terrain.pad]] covering its origin, the pad's
// grade is used instead of the wild terrain height (relative pads add their
// level offset to natural terrain at the anchor). The pad is merged after
// placement and defines the object's grade. Object files that only carry pad
// stubs without a footprint do not count as height fields for nested includes.
//
// follow_terrain defers Y placement to a post-pass after all terrain (including
// features from other includes) is merged and baked. Only the [[include]] line
// that sets follow_terrain = true is snapped; nested includes without the flag
// move rigidly with the parent assembly. For scattered props (e.g. a tree row),
// set follow_terrain on each child include, not on the layout file.
//
// Props listed on the [[include]] are merged into the child's [props] table
// (see internal/sceneparam). Parent [props] are not inherited: only keys in the
// include's props table are passed. Expressions in those props (e.g.
// width = 'width') are evaluated in the parent env during expansion, so values
// can still be derived from parent props without cascading the whole map.
// Door panel_file loads receive the parent's resolved [props] unless
// panel_file_props is set on [[door]] (same semantics as [[include]].props).
// Object files use valid TOML with [props], [const],
// single-quoted expressions, and comment directives (# for, # if, # let).
// Files without [props]/[const] are passed through verbatim.
type includeDTO struct {
	File            string              `toml:"file"`
	At              vec3                `toml:"at"`
	RotateX         float64             `toml:"rotate_x"`
	RotateY         float64             `toml:"rotate_y"`
	RotateZ         float64             `toml:"rotate_z"`
	TransformOrigin *transformOriginDTO `toml:"transform_origin"`
	FollowTerrain   bool                `toml:"follow_terrain"`
	Instance        bool                `toml:"instance"`
	// Joint hangs the part on a joint of an NPC's rig (look files).
	Joint           string              `toml:"joint"`
	Props           map[string]any      `toml:"props"`
	Physics         *physicsDTO         `toml:"physics"`
	// Interact = "pickup" lets the player carry and throw the object; it
	// needs a single dynamic body (physics mode compound or dynamic). Hint is
	// shown while aiming at it.
	Interact string `toml:"interact"`
	Hint     string `toml:"hint"`
}

type pointDTO struct {
	ID     string   `toml:"id"`
	Pos    vec3     `toml:"pos"`
	FloorY *float64 `toml:"floor_y"`
	Yaw    float64  `toml:"yaw"`
	Pitch  float64  `toml:"pitch"`
}

func (d pointDTO) build() (scene.Point, error) {
	if d.ID == "" {
		return scene.Point{}, fmt.Errorf("missing id")
	}
	p := scene.Point{
		ID:    d.ID,
		Pos:   d.Pos.toV(),
		Yaw:   d.Yaw,
		Pitch: d.Pitch,
	}
	if d.FloorY != nil {
		p.FloorY = *d.FloorY
		p.UseFloor = true
	}
	return p, nil
}

type sceneDTO struct {
	Extends         string               `toml:"extends"`
	Camera          *cameraDTO           `toml:"camera"`
	Player          *playerSceneDTO      `toml:"player"`
	Environment     *environmentDTO      `toml:"environment"`
	Fog             *fogDTO              `toml:"fog"`
	FogBox          []fogBoxDTO          `toml:"fog_box"`
	ClayFace        *clayFaceDTO         `toml:"clay_face"`
	Include         []includeDTO         `toml:"include"`
	Sphere          []sphereDTO          `toml:"sphere"`
	Plane           []planeDTO           `toml:"plane"`
	Box             []boxDTO             `toml:"box"`
	Cylinder        []cylinderDTO        `toml:"cylinder"`
	RoundedCone     []roundedConeDTO     `toml:"rounded_cone"`
	Cone            []coneDTO            `toml:"cone"`
	Torus           []torusDTO           `toml:"torus"`
	Ring            []ringDTO            `toml:"ring"`
	Lens            []lensDTO            `toml:"lens"`
	Terrain         []terrainDTO         `toml:"terrain"`
	Water           []waterDTO           `toml:"water"`
	Light           []lightDTO           `toml:"light"`
	LightFlickering []lightFlickeringDTO `toml:"light_flickering"`
	Sound           []soundDTO           `toml:"sound"`
	Point           []pointDTO           `toml:"point"`
	NPC             []npcDTO             `toml:"npc"`
	Door            []doorDTO            `toml:"door"`
	Portal          []portalDTO          `toml:"portal"`
	Document        []documentDTO        `toml:"document"`
	Screen          []screenDTO          `toml:"screen"`
	Physics         *physicsDTO          `toml:"physics"`

	// src holds each [[table]] entry's authored line, for scene.Surface.Src.
	src sourceLines
}

// tintOrWhite returns v as a color, defaulting an omitted (all-zero) vector to
// white so a textured layer shows its natural colors.
func tintOrWhite(v vec3) vec.V {
	if v[0] == 0 && v[1] == 0 && v[2] == 0 {
		return vec.New(1, 1, 1)
	}
	return v.toV()
}

// texOrDefault resolves a texture name, falling back to def when empty.
func texOrDefault(name string, def int) (int, error) {
	if name == "" {
		return def, nil
	}
	id, _, _, err := texture.Parse(name)
	if err != nil {
		return 0, err
	}
	return id, nil
}

// Load reads and decodes a TOML scene file from disk.
func Load(path string) (*scene.Scene, error) {
	s, _, err := LoadDeps(path)
	return s, err
}

// LoadDeps is Load that also reports every file the scene depends on: the file
// itself plus everything reached through "extends" and [[include]]. Callers
// (e.g. the hot-reload watcher) can stat these to detect edits to included
// sub-scenes, not just the top-level file. Paths are absolute and deduplicated.
func LoadDeps(path string) (*scene.Scene, []string, error) {
	var deps []string
	var followPlacements []scene.TerrainFollowPlacement
	s, err := load(path, nil, map[string]bool{}, &deps, &followPlacements)
	if err != nil {
		return nil, deps, err
	}
	// Levels the portals lead to load alongside this one, as cells.
	if err := loadPortalCells(s, path, &deps, &followPlacements); err != nil {
		return nil, deps, err
	}
	if len(s.FogBoxes) > scene.FogBoxMax {
		return nil, deps, fmt.Errorf("%d fog_box tables: at most %d", len(s.FogBoxes), scene.FogBoxMax)
	}
	if err := finalizeDocuments(s); err != nil {
		return nil, deps, err
	}
	s.PrepareTerrains()
	s.ApplyTerrainFollow(followPlacements)
	s.ApplyInstanceTerrainFollow()
	s.FinalizeInstancing()
	return s, deps, nil
}

// recordDep appends path's absolute form to *deps if not already present.
func recordDep(deps *[]string, path string) {
	if deps == nil {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	for _, d := range *deps {
		if d == abs {
			return
		}
	}
	*deps = append(*deps, abs)
}

// load reads, expands parameterized objects when needed, and decodes the scene
// at path. props from a parent [[include]] are merged into the object's [props] table.
// data supplied by a parent [[include]] (nil for the top-level file and for
// "extends" bases, which take no parameters).
func load(path string, params map[string]any, seen map[string]bool, deps *[]string, followPlacements *[]scene.TerrainFollowPlacement) (*scene.Scene, error) {
	recordDep(deps, path)
	abs, err := filepath.Abs(path)
	if err == nil {
		if seen[abs] {
			return nil, fmt.Errorf("scene extends cycle at %q", path)
		}
		seen[abs] = true
		defer delete(seen, abs)
	}

	dto, resolved, reactive, err := decodeSceneFile(path, params)
	if err != nil {
		return nil, err
	}
	if dto.Extends != "" {
		basePath := dto.Extends
		if !filepath.IsAbs(basePath) {
			basePath = filepath.Join(filepath.Dir(path), basePath)
		}
		base, err := load(basePath, nil, seen, deps, nil)
		if err != nil {
			return nil, err
		}
		if err := dto.applyOverrides(base); err != nil {
			return nil, fmt.Errorf("apply scene overrides %q: %w", path, err)
		}
		var extendPlacements []scene.TerrainFollowPlacement
		for i, inc := range dto.Include {
			if err := mergeInclude(base, path, inc, filepath.Dir(path), i, dto.src.id("include", i), seen, deps, &extendPlacements); err != nil {
				return nil, err
			}
		}
		if err := resolveDoors(base, dto.Door, dto.src, filepath.Dir(path), params, seen, deps); err != nil {
			return nil, err
		}
		if err := resolvePortals(base, dto.Portal, filepath.Dir(path)); err != nil {
			return nil, err
		}
		base.PrepareTerrains()
		base.ApplyTerrainFollow(extendPlacements)
		base.ApplyInstanceTerrainFollow()
		base.FinalizeInstancing()
		if err := loadClayFaceModel(base, dto.ClayFace, path, deps); err != nil {
			return nil, err
		}
		return base, nil
	}
	s, err := dto.buildWithIncludes(path, resolved, reactive, seen, deps, followPlacements)
	if err != nil {
		return nil, err
	}
	if err := loadClayFaceModel(s, dto.ClayFace, path, deps); err != nil {
		return nil, err
	}
	return s, nil
}

// loadClayFaceModel loads the face model of a [clay_face] table declared in
// the scene file at path (d nil: none here), resolving it against that file.
func loadClayFaceModel(s *scene.Scene, d *clayFaceDTO, path string, deps *[]string) error {
	if d == nil || d.Face == "" || s.ClayFace == nil {
		return nil
	}
	p := d.Face
	if !filepath.IsAbs(p) {
		p = filepath.Join(filepath.Dir(path), p)
	}
	recordDep(deps, p)
	m, err := clay.LoadFace(p)
	if err != nil {
		return fmt.Errorf("clay_face: %w", err)
	}
	s.ClayFace.FacePath, s.ClayFace.Model = p, m
	return nil
}

// decodeSceneFile reads the file at path, expands parameterized object syntax
// when present, and decodes the resulting TOML into a sceneDTO. resolved holds
// merged [props] values (used for door panel loads; [[include]] children only
// receive their own explicit props).
func decodeSceneFile(path string, params map[string]any) (sceneDTO, map[string]any, *sceneparam.ReactiveMeta, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return sceneDTO{}, nil, nil, fmt.Errorf("read scene %q: %w", path, err)
	}
	return expandAndDecode(path, raw, params, nil)
}

// expandAndDecode expands parameterized syntax in raw and decodes the result,
// recording each [[table]] entry's authored line in dto.src.
func expandAndDecode(path string, raw []byte, params map[string]any, stateOverride map[string]sceneparam.StateValue) (sceneDTO, map[string]any, *sceneparam.ReactiveMeta, error) {
	rendered, resolved, reactive, err := sceneparam.ExpandWithReactive(path, tagHeaders(raw), params, scopeIDForPath(path), stateOverride)
	if err != nil {
		return sceneDTO{}, nil, nil, err
	}
	var dto sceneDTO
	if _, err := toml.Decode(string(rendered), &dto); err != nil {
		return sceneDTO{}, nil, nil, fmt.Errorf("load scene %q: %w", path, err)
	}
	dto.src = scanHeaders(path, rendered)
	return dto, resolved, reactive, nil
}

// Decode decodes a TOML scene from an in-memory byte slice (used for the
// embedded default scene).
func Decode(data []byte) (*scene.Scene, error) {
	var dto sceneDTO
	if err := toml.Unmarshal(data, &dto); err != nil {
		return nil, fmt.Errorf("decode scene: %w", err)
	}
	s, err := dto.build()
	if err != nil {
		return nil, err
	}
	if err := resolveDocuments(s, dto.Document, "."); err != nil {
		return nil, err
	}
	if err := resolveScreens(s, dto.Screen, "."); err != nil {
		return nil, err
	}
	if err := resolvePortals(s, dto.Portal, "."); err != nil {
		return nil, err
	}

	if err := finalizeDocuments(s); err != nil {
		return nil, err
	}
	return s, nil
}

func (dto sceneDTO) applyOverrides(s *scene.Scene) error {
	if dto.Camera != nil {
		s.Start = scene.CameraStart{Set: true, Pos: dto.Camera.Pos.toV(), Yaw: dto.Camera.Yaw, Pitch: dto.Camera.Pitch}
	}
	if dto.Player != nil {
		s.PlayerMovement = dto.Player.Movement.toScene()
	}
	if dto.Environment != nil {
		env, err := dto.Environment.build()
		if err != nil {
			return err
		}
		s.Env = env
	}
	if dto.Fog != nil {
		fog, err := dto.Fog.build()
		if err != nil {
			return fmt.Errorf("fog: %w", err)
		}
		s.Fog = fog
	}
	if err := appendFogBoxes(s, dto.FogBox); err != nil {
		return err
	}
	if dto.ClayFace != nil {
		cf, err := dto.ClayFace.build()
		if err != nil {
			return fmt.Errorf("clay_face: %w", err)
		}
		s.ClayFace = cf
	}
	if dto.Light != nil {
		s.Lights = s.Lights[:0]
		for _, d := range dto.Light {
			s.Lights = append(s.Lights, d.build())
		}
	}
	if dto.LightFlickering != nil {
		s.Campfires = s.Campfires[:0]
		for _, d := range dto.LightFlickering {
			s.Campfires = append(s.Campfires, d.build())
		}
	}
	// Extends children may add [[terrain.pad]] tables (with a stub [[terrain]]
	// header so TOML decode succeeds). Merge pads into the base heightfield.
	var pads []scene.TerrainPad
	for _, td := range dto.Terrain {
		for _, p := range td.Pad {
			pads = append(pads, p.buildPad())
		}
	}
	if len(pads) > 0 && len(s.Terrains) == 0 {
		return fmt.Errorf("scene defines terrain.pad but base has no terrain")
	}
	addTerrainPads(s, pads)
	return nil
}

func (dto sceneDTO) build() (*scene.Scene, error) {
	s := &scene.Scene{}

	for i, d := range dto.Sphere {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("sphere[%d]: %w", i, err)
		}
		center := d.Center.toV()
		surf.Xform = d.transformDTO.buildPlacement(center)
		surf.Src = dto.src.id("sphere", i)
		s.Spheres = append(s.Spheres, scene.Sphere{Center: center, Radius: d.Radius, CutOff: d.CutOff, Surface: surf})
		if d.OnUse != "" {
			iaIdx := s.RegisterInteractable(d.interactPropsDTO.build())
			s.SetSphereInteract(len(s.Spheres)-1, iaIdx)
		}
	}
	for i, d := range dto.Plane {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("plane[%d]: %w", i, err)
		}
		surf.Xform = d.transformDTO.buildPlacement(vec.V{})
		surf.Src = dto.src.id("plane", i)
		s.Planes = append(s.Planes, scene.Plane{N: d.Normal.toV(), D: d.D, Surface: surf})
		d.interactPropsDTO.register(s, scene.PrimRef{Kind: scene.PrimPlane, Index: len(s.Planes) - 1})
	}
	for i, d := range dto.Box {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("box[%d]: %w", i, err)
		}
		min, max, err := d.bounds()
		if err != nil {
			return nil, fmt.Errorf("box[%d]: %w", i, err)
		}
		surf.Xform = d.transformDTO.buildPlacement(boxCenter(min, max))
		surf.Src = dto.src.id("box", i)
		faceTex, err := d.faceTextureDTO.resolve()
		if err != nil {
			return nil, fmt.Errorf("box[%d]: %w", i, err)
		}
		var holes []scene.AABB
		for j, h := range d.Hole {
			hmin, hmax, err := h.bounds()
			if err != nil {
				return nil, fmt.Errorf("box[%d].hole[%d]: %w", i, j, err)
			}
			// A hole's arch runs along the axis it pierces the box on.
			throughX := hmin.X <= min.X && hmax.X >= max.X && !(hmin.Z <= min.Z && hmax.Z >= max.Z)
			arch, err := h.archDTO.build(hmin, hmax, throughX)
			if err != nil {
				return nil, fmt.Errorf("box[%d].hole[%d]: %w", i, j, err)
			}
			holes = append(holes, scene.AABB{Min: hmin, Max: hmax, Arch: arch})
		}
		arch, err := d.archDTO.build(min, max, max.X-min.X < max.Z-min.Z)
		if err != nil {
			return nil, fmt.Errorf("box[%d]: %w", i, err)
		}
		box := scene.Box{Min: min, Max: max, Holes: holes, Arch: arch, Surface: surf, FaceTex: faceTex}
		if err := d.outlineDTO.apply(&box); err != nil {
			return nil, fmt.Errorf("box[%d]: %w", i, err)
		}
		s.Boxes = append(s.Boxes, box)
		if d.OnUse != "" {
			iaIdx := s.RegisterInteractable(d.interactPropsDTO.build())
			s.SetBoxInteract(len(s.Boxes)-1, iaIdx)
		}
	}
	for i, d := range dto.Cylinder {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("cylinder[%d]: %w", i, err)
		}
		cx, cz, ymin, ymax, radius, radiusTop, err := d.specs()
		if err != nil {
			return nil, fmt.Errorf("cylinder[%d]: %w", i, err)
		}
		center := vec.New(cx, (ymin+ymax)/2, cz)
		surf.Xform = d.transformDTO.buildPlacement(center)
		surf.Src = dto.src.id("cylinder", i)
		s.Cylinders = append(s.Cylinders, scene.Cylinder{
			CX: cx, CZ: cz, Radius: radius, RadiusTop: radiusTop,
			YMin: ymin, YMax: ymax, OpenMin: d.OpenMin, OpenMax: d.OpenMax,
			Surface: surf,
		})
		d.interactPropsDTO.register(s, scene.PrimRef{Kind: scene.PrimCylinder, Index: len(s.Cylinders) - 1})
	}
	for i, d := range dto.RoundedCone {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("rounded_cone[%d]: %w", i, err)
		}
		c, err := d.build()
		if err != nil {
			return nil, fmt.Errorf("rounded_cone[%d]: %w", i, err)
		}
		axis := c.Xform
		c.Surface = surf
		c.Xform = axis
		if turn := d.transformDTO.buildPlacement(d.From.toV().Add(d.To.toV()).Scale(0.5)); turn != nil {
			c.Xform = turn.Compose(axis)
		}
		c.Src = dto.src.id("rounded_cone", i)
		s.Cylinders = append(s.Cylinders, c)
		d.interactPropsDTO.register(s, scene.PrimRef{Kind: scene.PrimCylinder, Index: len(s.Cylinders) - 1})
	}
	for i, d := range dto.Cone {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("cone[%d]: %w", i, err)
		}
		cx, cz, ybase, ytip, rbase, err := d.specs()
		if err != nil {
			return nil, fmt.Errorf("cone[%d]: %w", i, err)
		}
		center := vec.New(cx, (ybase+ytip)/2, cz)
		surf.Xform = d.transformDTO.buildPlacement(center)
		surf.Src = dto.src.id("cone", i)
		s.Cones = append(s.Cones, scene.Cone{
			CX: cx, CZ: cz, YBase: ybase, YTip: ytip, RBase: rbase,
			Capped: coneCappedFromDTO(d.Capped), Surface: surf,
		})
		d.interactPropsDTO.register(s, scene.PrimRef{Kind: scene.PrimCone, Index: len(s.Cones) - 1})
	}
	for i, d := range dto.Torus {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("torus[%d]: %w", i, err)
		}
		center := d.Center.toV()
		surf.Xform = d.transformDTO.buildPlacement(center)
		surf.Src = dto.src.id("torus", i)
		tor := scene.Torus{Center: center, R: d.Major, Rm: d.Minor, Surface: surf}
		if d.Arc != nil {
			tor.ArcFrom, tor.ArcSweep = d.Arc[0], d.Arc[1]-d.Arc[0]
			if tor.ArcSweep <= 0 || tor.ArcSweep > 360 {
				return nil, fmt.Errorf("torus[%d]: arc must run from a smaller to a larger angle, at most 360 degrees apart", i)
			}
		}
		s.Tori = append(s.Tori, tor)
		d.interactPropsDTO.register(s, scene.PrimRef{Kind: scene.PrimTorus, Index: len(s.Tori) - 1})
	}
	for i, d := range dto.Ring {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("ring[%d]: %w", i, err)
		}
		if d.Radius <= 0 {
			return nil, fmt.Errorf("ring[%d]: radius must be > 0", i)
		}
		if d.Thickness < 0 || d.Thickness >= 2*d.Radius {
			return nil, fmt.Errorf("ring[%d]: thickness must be from 0 to twice the radius", i)
		}
		var from, sweep float64
		if d.Arc != nil {
			from, sweep = d.Arc[0], d.Arc[1]-d.Arc[0]
			if sweep <= 0 || sweep > 360 {
				return nil, fmt.Errorf("ring[%d]: arc must run from a smaller to a larger angle, at most 360 degrees apart", i)
			}
			if d.Thickness == 0 {
				return nil, fmt.Errorf("ring[%d]: arc needs a thickness", i)
			}
		}
		center := vec.New(d.CX, d.CY, d.CZ)
		surf.Xform = d.transformDTO.buildPlacement(center)
		surf.Src = dto.src.id("ring", i)
		s.Rings = append(s.Rings, scene.Ring{CX: d.CX, CZ: d.CZ, CY: d.CY, Radius: d.Radius, Height: d.Height, Thickness: d.Thickness, ArcFrom: from, ArcSweep: sweep, Surface: surf})
		d.interactPropsDTO.register(s, scene.PrimRef{Kind: scene.PrimRing, Index: len(s.Rings) - 1})
	}
	for i, d := range dto.Lens {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("lens[%d]: %w", i, err)
		}
		if d.Aperture <= 0 || d.RFront <= 0 || d.RBack <= 0 {
			return nil, fmt.Errorf("lens[%d]: aperture, r_front, and r_back must be > 0", i)
		}
		center := vec.New(d.CX, d.CY, d.CZ)
		surf.Xform = d.transformDTO.buildPlacement(center)
		surf.Src = dto.src.id("lens", i)
		s.Lenses = append(s.Lenses, scene.Lens{
			CX: d.CX, CY: d.CY, CZ: d.CZ,
			Aperture: d.Aperture, RFront: d.RFront, RBack: d.RBack, Thickness: d.Thickness,
			Surface: surf,
		})
		d.interactPropsDTO.register(s, scene.PrimRef{Kind: scene.PrimLens, Index: len(s.Lenses) - 1})
	}
	for i, d := range dto.Terrain {
		ter, err := d.build()
		if err != nil {
			return nil, fmt.Errorf("terrain[%d]: %w", i, err)
		}
		s.Terrains = append(s.Terrains, ter)
	}
	for i, d := range dto.Water {
		surf, err := d.toSurface()
		if err != nil {
			return nil, fmt.Errorf("water[%d]: %w", i, err)
		}
		dirX, dirZ := d.RippleDir[0], d.RippleDir[1]
		if d.RippleSpeed != 0 && dirX == 0 && dirZ == 0 {
			dirX, dirZ = 1, 0.4 // default wind drift when a speed is set
		}
		mask := d.Radius <= 0
		if d.Mask != nil {
			mask = *d.Mask
		}
		s.Waters = append(s.Waters, scene.WaterPool{
			CX: d.Pos[0], CZ: d.Pos[1], Radius: d.Radius, Level: d.Level, MaskShoreline: mask,
			Ripple: d.Ripple, RippleSpeed: d.RippleSpeed, RippleDirX: dirX, RippleDirZ: dirZ, Surface: surf,
		})
	}
	for _, d := range dto.Light {
		s.Lights = append(s.Lights, d.build())
		if d.OnUse != "" && scene.IsStateAction(d.OnUse) {
			ia := scene.InteractFromOnUse(lightHint(true, d.Hint), d.OnUse, 0)
			iaIdx := s.RegisterInteractable(ia)
			s.SetLightInteract(len(s.Lights)-1, iaIdx)
		}
	}
	for _, d := range dto.LightFlickering {
		s.Campfires = append(s.Campfires, d.build())
	}
	for i, d := range dto.Sound {
		a, err := d.build()
		if err != nil {
			return nil, fmt.Errorf("sound[%d]: %w", i, err)
		}
		s.Ambiences = append(s.Ambiences, a)
	}
	if dto.Camera != nil {
		s.Start = scene.CameraStart{Set: true, Pos: dto.Camera.Pos.toV(), Yaw: dto.Camera.Yaw, Pitch: dto.Camera.Pitch}
	}
	if dto.Player != nil {
		s.PlayerMovement = dto.Player.Movement.toScene()
	}
	if e := dto.Environment; e != nil {
		env, err := e.build()
		if err != nil {
			return nil, err
		}
		s.Env = env
	}
	if dto.Fog != nil {
		fog, err := dto.Fog.build()
		if err != nil {
			return nil, fmt.Errorf("fog: %w", err)
		}
		s.Fog = fog
	}
	if err := appendFogBoxes(s, dto.FogBox); err != nil {
		return nil, err
	}
	if dto.ClayFace != nil {
		cf, err := dto.ClayFace.build()
		if err != nil {
			return nil, fmt.Errorf("clay_face: %w", err)
		}
		s.ClayFace = cf
	}
	seenPoint := map[string]bool{}
	for i, d := range dto.Point {
		p, err := d.build()
		if err != nil {
			return nil, fmt.Errorf("point[%d]: %w", i, err)
		}
		if seenPoint[p.ID] {
			return nil, fmt.Errorf("point[%d]: duplicate id %q", i, p.ID)
		}
		seenPoint[p.ID] = true
		s.Points = append(s.Points, p)
	}
	for i, d := range dto.NPC {
		sp, err := d.build()
		if err != nil {
			return nil, fmt.Errorf("npc[%d]: %w", i, err)
		}
		s.NPCSpawns = append(s.NPCSpawns, sp)
		if s.NPCSpawns[len(s.NPCSpawns)-1].Rig == "" {
			return nil, fmt.Errorf("npc[%d]: missing rig", i)
		}
	}
	if dto.Physics != nil {
		spec, err := dto.Physics.build()
		if err != nil {
			return nil, fmt.Errorf("physics: %w", err)
		}
		s.FilePhysics = spec
	}

	return s, nil
}

func (dto sceneDTO) buildWithIncludes(path string, parentResolved map[string]any, reactive *sceneparam.ReactiveMeta, seen map[string]bool, deps *[]string, followPlacements *[]scene.TerrainFollowPlacement) (*scene.Scene, error) {
	s, err := dto.build()
	if err != nil {
		return nil, err
	}
	attachReactive(s, reactive, path, scene.PrimitiveCounts{}, 0)
	if err := resolveDoors(s, dto.Door, dto.src, filepath.Dir(path), parentResolved, seen, deps); err != nil {
		return nil, err
	}
	if err := resolveDocuments(s, dto.Document, filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := resolveLooks(s, dto.NPC, filepath.Dir(path), seen, deps); err != nil {
		return nil, err
	}
	if err := resolveScreens(s, dto.Screen, filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := resolvePortals(s, dto.Portal, filepath.Dir(path)); err != nil {
		return nil, err
	}

	for i, inc := range dto.Include {
		if err := mergeInclude(s, path, inc, filepath.Dir(path), i, dto.src.id("include", i), seen, deps, followPlacements); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// frame is the interned source of the [[include]] line; everything the include
// adds is rerooted under it so picking can name the placing line.
func mergeInclude(dst *scene.Scene, parentPath string, inc includeDTO, parentDir string, index int, frame int32, seen map[string]bool, deps *[]string, followPlacements *[]scene.TerrainFollowPlacement) error {
	incPath := inc.File
	if !filepath.IsAbs(incPath) {
		incPath = filepath.Join(parentDir, incPath)
	}
	follow := inc.FollowTerrain

	// Instanced includes share BLAS templates; physics needs real primitives in dst.
	if inc.Instance && inc.Physics == nil && inc.Interact == "" {
		if err := registerLeafInstance(dst, inc, parentDir, frame, seen, deps); err != nil {
			return fmt.Errorf("include[%d] %q: %w", index, inc.File, err)
		}
		return nil
	}

	var subFollow []scene.TerrainFollowPlacement
	fp := &subFollow
	if follow {
		fp = nil
	}
	sub, err := load(incPath, inc.Props, seen, deps, fp)
	if err != nil {
		return fmt.Errorf("include[%d] %q: %w", index, inc.File, err)
	}
	xf, err := instanceTransform(dst, sub, inc, follow)
	if err != nil {
		return fmt.Errorf("include[%d] %q: %w", index, inc.File, err)
	}
	// Inside a template a physics body or pickup would be shared by every
	// placement; each placement merges it instead (registerInstancePlacement).
	if inTemplate(seen) && isDynamicInclude(inc, sub) {
		if follow {
			return fmt.Errorf("include[%d] %q: a pickup or physics body cannot follow terrain inside an instanced template", index, inc.File)
		}
		dst.Deferred = append(dst.Deferred, scene.DeferredInclude{
			Spec: &deferredSpec{inc: inc, incPath: incPath, parentPath: parentPath, index: index, sub: sub},
			Xf:   xf,
			Src:  frame,
		})
		return nil
	}
	return mergeLoadedInclude(dst, parentPath, inc, incPath, index, frame, sub, xf, follow, subFollow, followPlacements)
}

// mergeLoadedInclude merges an include's loaded scene into dst at xf, with
// everything that comes with it: sources, physics, interactables, reactive
// state, nested instancing and terrain follow. A template's deferred pickups
// and physics bodies come here once per placement.
func mergeLoadedInclude(dst *scene.Scene, parentPath string, inc includeDTO, incPath string, index int, frame int32, sub *scene.Scene, xf *scene.Transform, follow bool, subFollow []scene.TerrainFollowPlacement, followPlacements *[]scene.TerrainFollowPlacement) error {
	before := scene.CountPrimitives(dst)
	iaBefore := len(dst.Interactables)
	mergeScene(dst, sub, xf)
	dst.RerootSources(before, frame)
	mergeScenePhysics(dst, sub, before)
	after := scene.CountPrimitives(dst)
	if inc.Joint != "" {
		dst.JointParts = append(dst.JointParts, scene.JointPart{Joint: inc.Joint, From: before, To: after, Pivot: xf.ToWorld(vec.V{})})
	}
	iaAfter := len(dst.Interactables)
	mergeReactive(dst, sub, parentPath, index, incPath, inc.Props, before, after, iaBefore, iaAfter, xf, frame)
	if err := mergeBoundInclude(dst, parentPath, incPath, index, inc.Props, before, after, iaBefore, iaAfter, xf, frame); err != nil {
		return fmt.Errorf("include[%d] %q: %w", index, inc.File, err)
	}
	spec, err := mergeIncludePhysics(dst, sub, inc, incPath, index, before, after)
	if err != nil {
		return fmt.Errorf("include[%d] %q physics: %w", index, inc.File, err)
	}
	if err := registerIncludeInteract(dst, inc, spec, before, after); err != nil {
		return fmt.Errorf("include[%d] %q: %w", index, inc.File, err)
	}
	mergeInstancingCatalog(dst, sub, xf, frame)
	// A template's pickups and physics bodies found further down travel up
	// with it, placed and sourced like everything else this include added.
	for _, d := range sub.Deferred {
		d.Xf = composeXf(xf, d.Xf)
		d.Src = scene.RerootSource(d.Src, frame)
		dst.Deferred = append(dst.Deferred, d)
	}
	if followPlacements == nil {
		return nil
	}
	if follow {
		after := scene.CountPrimitives(dst)
		p := scene.PlacementFromRange(before, after, inc.At.toV().Y)
		p.Anchor = xf.PlacementAnchor()
		*followPlacements = append(*followPlacements, p)
		return nil
	}
	if len(subFollow) > 0 {
		for i := range subFollow {
			subFollow[i].Anchor = xf.ToWorld(subFollow[i].Anchor)
		}
		scene.OffsetPlacements(subFollow, before)
		*followPlacements = append(*followPlacements, subFollow...)
	}
	return nil
}

// includePlacementAt resolves the world-space include anchor (at). at.x/at.z place
// transform_origin; at.y is adjusted so local (0,0,0) — the object's grade —
// sits on a pad or terrain. Sampling uses the grade footprint in XZ, not the
// pivot anchor, so center-pivot objects still flatten under the building.
func includePlacementAt(dst, sub *scene.Scene, inc includeDTO, follow bool) (vec.V, error) {
	at := inc.At.toV()
	if sub == nil {
		if !follow {
			if h, ok := dst.TerrainHeightAt(at.X, at.Z); ok {
				at.Y = h + at.Y
			}
		}
		return at, nil
	}
	origin, err := inc.resolvedOrigin(sub)
	if err != nil {
		return vec.V{}, err
	}
	probe := scene.PlacementTransform(inc.RotateX, inc.RotateY, inc.RotateZ, at, origin)
	grade := probe.ToWorld(vec.V{})
	if g, ok := sub.PadGradeAt(0, 0, dst, grade.X, grade.Z); ok {
		at.Y = g + at.Y
	} else if g, ok := dst.TerrainPadGradeAt(grade.X, grade.Z); ok {
		at.Y = g + at.Y
	} else if !follow {
		if h, ok := dst.TerrainHeightAt(grade.X, grade.Z); ok {
			at.Y = h + at.Y
		}
	}
	return at, nil
}

func instanceTransformForInclude(dst *scene.Scene, inc includeDTO, follow bool, sub *scene.Scene) (*scene.Transform, error) {
	at, err := includePlacementAt(dst, sub, inc, follow)
	if err != nil {
		return nil, err
	}
	return buildIncludeTransform(inc, at, sub)
}

// instanceTransform builds the world placement for an include. When follow is
// false, at.y is raised by the pad or terrain height at (at.x, at.z) when
// available. When follow is true, Y is deferred to ApplyTerrainFollow and at.y
// is kept as an offset above the sampled ground.
func instanceTransform(dst *scene.Scene, sub *scene.Scene, inc includeDTO, follow bool) (*scene.Transform, error) {
	at, err := includePlacementAt(dst, sub, inc, follow)
	if err != nil {
		return nil, err
	}
	return buildIncludeTransform(inc, at, sub)
}

// mergeScene appends every primitive from sub into dst, composing each
// primitive's local transform with the instance transform xf.
func mergeScene(dst, sub *scene.Scene, xf *scene.Transform) {
	boxOffset := len(dst.Boxes)
	sphereOffset := len(dst.Spheres)
	cylinderOffset := len(dst.Cylinders)
	// Finite primitives keep their geometry in the sub-scene's local space and
	// carry the composed instance transform; the BVH, CPU tracer and GPU all
	// intersect in local space and map back via Xform (see bvh.addBounded and
	// trace.intersect). Baking the placement into the center/extent as well as
	// the Xform would translate the primitive twice, so we only compose Xform —
	// exactly as boxes already did.
	for i := range sub.Spheres {
		o := sub.Spheres[i]
		o.Xform = xf.Compose(o.Xform)
		dst.Spheres = append(dst.Spheres, o)
	}
	for i := range sub.Planes {
		o := sub.Planes[i]
		o.Xform = xf.Compose(o.Xform)
		if xf != nil {
			// Planes are not in the BVH; the tracer uses their world-space N/D
			// directly (ignoring Xform), so bake the placement into N and D.
			pp := planePoint(o.N, o.D)
			o.N = xf.WorldNormal(o.N)
			o.D = -o.N.Dot(xf.ToWorld(pp))
		}
		dst.Planes = append(dst.Planes, o)
	}
	for i := range sub.Boxes {
		o := sub.Boxes[i]
		o.Xform = xf.Compose(o.Xform)
		dst.Boxes = append(dst.Boxes, o)
	}
	for i := range sub.Cylinders {
		o := sub.Cylinders[i]
		o.Xform = xf.Compose(o.Xform)
		dst.Cylinders = append(dst.Cylinders, o)
	}
	for i := range sub.Cones {
		o := sub.Cones[i]
		o.Xform = xf.Compose(o.Xform)
		dst.Cones = append(dst.Cones, o)
	}
	for i := range sub.Tori {
		o := sub.Tori[i]
		o.Xform = xf.Compose(o.Xform)
		dst.Tori = append(dst.Tori, o)
	}
	for i := range sub.Rings {
		o := sub.Rings[i]
		o.Xform = xf.Compose(o.Xform)
		dst.Rings = append(dst.Rings, o)
	}
	for i := range sub.Lenses {
		o := sub.Lenses[i]
		o.Xform = xf.Compose(o.Xform)
		dst.Lenses = append(dst.Lenses, o)
	}
	for _, b := range sub.FogBoxes {
		dst.FogBoxes = append(dst.FogBoxes, b.Placed(xf))
	}
	for i := range sub.Lights {
		l := sub.Lights[i]
		if xf != nil {
			l.Pos = xf.ToWorld(l.Pos)
		}
		dst.Lights = append(dst.Lights, l)
	}
	for i := range sub.Campfires {
		c := sub.Campfires[i]
		if xf != nil {
			c.Center = xf.ToWorld(c.Center)
		}
		dst.Campfires = append(dst.Campfires, c)
	}
	for i := range sub.Ambiences {
		a := sub.Ambiences[i]
		if xf != nil {
			a.Pos = xf.ToWorld(a.Pos)
		}
		dst.Ambiences = append(dst.Ambiences, a)
	}
	// An included object can flatten the ground under itself by declaring
	// [[terrain.pad]] entries (with a stub [[terrain]] header so the TOML
	// decodes). It can also contribute [[terrain.feature]] peaks/valleys/ridges;
	// features are merged into the parent height field with the instance transform
	// applied to each feature's position (and yaw added to its angle).
	var pads []scene.TerrainPad
	var features []scene.TerrainFeature
	for i := range sub.Terrains {
		yaw := xf.YawRad()
		for _, p := range sub.Terrains[i].Pads {
			if xf != nil {
				c := xf.ToWorld(vec.New(p.CenterX, 0, p.CenterZ))
				p.CenterX, p.CenterZ = c.X, c.Z
				p.Angle += yaw
			}
			pads = append(pads, p)
		}
		for _, f := range sub.Terrains[i].Features {
			if xf != nil {
				w := xf.ToWorld(vec.New(f.PosX, 0, f.PosZ))
				f.PosX, f.PosZ = w.X, w.Z
				f.Angle += yaw
			}
			features = append(features, f)
		}
	}
	addTerrainPads(dst, pads)
	addTerrainFeatures(dst, features)
	dst.MergeInteractables(sub, boxOffset)
	for _, p := range sub.Points {
		dst.Points = append(dst.Points, p.Placed(xf))
	}
	for _, sp := range sub.NPCSpawns {
		dst.NPCSpawns = append(dst.NPCSpawns, sp.Placed(xf))
	}
	mergeDoorSpecs(dst, sub, xf, boxOffset, sphereOffset, cylinderOffset)
	mergeDocumentSpecs(dst, sub, xf)
	mergeScreenSpecs(dst, sub, xf)
	mergePortalFrames(dst, sub, xf, boxOffset)
}

// addTerrainZones appends surface zones to every terrain in dst.
func addTerrainZones(dst *scene.Scene, zones []scene.TerrainZone) {
	if len(zones) == 0 || len(dst.Terrains) == 0 {
		return
	}
	for i := range dst.Terrains {
		dst.Terrains[i].Zones = append(dst.Terrains[i].Zones, zones...)
	}
}

// addTerrainPads appends pads to every terrain in dst and re-Prepares the
// affected height fields. Pads on a scene with no terrain are dropped (an
// object may be included in a scene that has no ground).
func addTerrainPads(dst *scene.Scene, pads []scene.TerrainPad) {
	if len(pads) == 0 || len(dst.Terrains) == 0 {
		return
	}
	for i := range dst.Terrains {
		dst.Terrains[i].Pads = append(dst.Terrains[i].Pads, pads...)
		dst.Terrains[i].Invalidate()
	}
}

// addTerrainFeatures appends sculpted peaks/valleys/ridges to every terrain in
// dst and rebuilds the height cache.
func addTerrainFeatures(dst *scene.Scene, features []scene.TerrainFeature) {
	if len(features) == 0 || len(dst.Terrains) == 0 {
		return
	}
	for i := range dst.Terrains {
		dst.Terrains[i].Features = append(dst.Terrains[i].Features, features...)
		dst.Terrains[i].Invalidate()
	}
}

// planePoint returns any point on the plane n·x + D = 0.
func planePoint(n vec.V, d float64) vec.V {
	if math.Abs(n.Y) > 1e-6 {
		return vec.V{Y: -d / n.Y}
	}
	if math.Abs(n.X) > 1e-6 {
		return vec.V{X: -d / n.X}
	}
	return vec.V{Z: -d / n.Z}
}

func (e *environmentDTO) build() (scene.Environment, error) {
	env := scene.Environment{
		AmbientSky:    e.AmbientSky.toV(),
		AmbientGround: e.AmbientGround.toV(),
		SunColor:      e.SunColor.toV(),
	}
	if sd := e.SunDir.toV(); sd != (vec.V{}) {
		env.SunDir = sd.Normalize()
	}
	if e.Sun != nil {
		glow := e.Sun.Glow
		if glow == 0 {
			glow = 1.0 // a configured body defaults to a normal halo
		}
		env.Sun = scene.CelestialBody{
			Color: e.Sun.Color.toV(),
			Size:  e.Sun.Size,
			Glow:  glow,
		}
	}
	if e.Sky != "" {
		id, ok := scene.SkyID(e.Sky)
		if !ok {
			return scene.Environment{}, fmt.Errorf("unknown sky %q", e.Sky)
		}
		env.Sky = id
	}
	return env, nil
}

func (d terrainDTO) build() (scene.Terrain, error) {
	grass, err := texOrDefault(d.Grass, texture.Grass)
	if err != nil {
		return scene.Terrain{}, err
	}
	rock, err := texOrDefault(d.Rock, texture.Stone)
	if err != nil {
		return scene.Terrain{}, err
	}
	snow, err := texOrDefault(d.Snow, texture.Snow)
	if err != nil {
		return scene.Terrain{}, err
	}

	ter := scene.Terrain{
		OriginX: d.Origin[0], OriginZ: d.Origin[2],
		SizeX: d.Size[0], SizeZ: d.Size[1],
		Base: d.Base, Detail: d.Detail, DetailScale: d.DetailScale, Step: d.Step,
		GridCell: d.GridCell, CoarseCell: d.CoarseCell,
		Grass: grass, Rock: rock, Snow: snow,
		GrassCol: tintOrWhite(d.GrassCol), RockCol: tintOrWhite(d.RockCol), SnowCol: tintOrWhite(d.SnowCol),
		SlopeLo: d.SlopeLo, SlopeHi: d.SlopeHi, SnowLo: d.SnowLo, SnowHi: d.SnowHi,
	}
	if ter.DetailScale == 0 {
		ter.DetailScale = 0.1
	}
	for _, f := range d.Feature {
		ext := f.Extend
		if ext[0] == 0 {
			ext[0] = 1
		}
		if ext[1] == 0 {
			ext[1] = 1
		}
		w := f.Width
		if w == 0 {
			w = 1
		}
		st := f.Steepness
		if st == 0 {
			st = 2
		}
		h := f.Height
		if f.Kind == "valley" && h > 0 {
			h = -h // allow positive magnitudes for valleys
		}
		ter.Features = append(ter.Features, scene.TerrainFeature{
			PosX: f.Pos[0], PosZ: f.Pos[1], Height: h, Width: w, Steepness: st,
			ExtendX: ext[0], ExtendZ: ext[1], Angle: f.Angle,
		})
	}
	for _, p := range d.Pad {
		ter.Pads = append(ter.Pads, p.buildPad())
	}
	for _, z := range d.Zone {
		zones, err := z.buildZones()
		if err != nil {
			return scene.Terrain{}, err
		}
		ter.Zones = append(ter.Zones, zones...)
	}
	if d.Island != nil {
		ter.Island = scene.TerrainIsland{
			CenterX: d.Island.Center[0], CenterZ: d.Island.Center[1],
			Radius: d.Island.Radius, Margin: d.Island.Margin, Floor: d.Island.Floor,
		}
	}
	if len(d.HybridNear) > 0 {
		ter.HybridNearStart = d.HybridNear[0]
	}
	if len(d.HybridNear) > 1 {
		ter.HybridNearEnd = d.HybridNear[1]
	}
	return ter, nil
}
