// Package chartest writes a small synthetic biped (GLB + rig YAML) for tests,
// so they never depend on authored characters or animation files.
package chartest

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// Biped writes the test rig into a temp dir and returns the YAML path.
//
// Skeleton (facing +Z like glTF characters): pelvis at 0.9 m, a spine, two
// legs of thigh 0.45 m + calf 0.4 m + foot, all bones along local +Y.
// Clips: "idle" (still, 1 s) and "walk" (thighs swing ±25° over 1 s; the
// planted foot sweeps 0.72 m per half cycle, so it is authored at 1.44 m/s).
func Biped(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "biped.glb"), bipedGLB(), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "biped.yaml")
	if err := os.WriteFile(path, []byte(bipedYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const bipedYAML = `name: test-biped
source:
  file: ./biped.glb
  forward: +z
  reference_clip: idle
gaits:
  - { clip: idle, speed: 0 }
  - { clip: walk, speed: 1.44 }
motor: { frequency: 25, damping: 1 }
joints:
  - name: pelvis
    shapes: [{ kind: box, size: [0.3, 0.2, 0.2] }]
  - name: spine
    parent: pelvis
    limits: { bend_axis: [1, 0, 0], bend: [-30, 30], side: 20, twist: [-30, 30] }
    shapes: [{ kind: box, size: [0.3, 0.5, 0.2], center: [0, 0.25, 0] }]
  - name: thigh_l
    parent: pelvis
    limits: { bend_axis: [1, 0, 0], bend: [-45, 120], side: 30, twist: [-30, 30] }
    shapes: [{ kind: limb, radius: 0.07 }]
  - name: calf_l
    parent: thigh_l
    limits: { bend_axis: [1, 0, 0], bend: [-140, 5], side: 10, twist: [-20, 20] }
    shapes: [{ kind: limb, radius: 0.06 }]
  - name: foot_l
    parent: calf_l
    length: 0.15
    limits: { bend_axis: [1, 0, 0], bend: [-40, 40], side: 20, twist: [-20, 20] }
    shapes: [{ kind: box, size: [0.1, 0.04, 0.2], center: [0, -0.02, -0.05] }]
  - name: thigh_r
    parent: pelvis
    limits: { bend_axis: [1, 0, 0], bend: [-45, 120], side: 30, twist: [-30, 30] }
    shapes: [{ kind: limb, radius: 0.07 }]
  - name: calf_r
    parent: thigh_r
    limits: { bend_axis: [1, 0, 0], bend: [-140, 5], side: 10, twist: [-20, 20] }
    shapes: [{ kind: limb, radius: 0.06 }]
  - name: foot_r
    parent: calf_r
    length: 0.15
    limits: { bend_axis: [1, 0, 0], bend: [-40, 40], side: 20, twist: [-20, 20] }
    shapes: [{ kind: box, size: [0.1, 0.04, 0.2], center: [0, -0.02, -0.05] }]
`

// Node indices in the synthetic GLB.
const (
	nPelvis = iota
	nSpine
	nThighL
	nCalfL
	nFootL
	nThighR
	nCalfR
	nFootR
)

func axisAngle(x, y, z, deg float64) []float64 {
	s, c := math.Sincos(deg * math.Pi / 360)
	return []float64{x * s, y * s, z * s, c}
}

func bipedGLB() []byte {
	down := axisAngle(1, 0, 0, 180) // local +Y points down the leg
	nodes := []map[string]any{
		{"name": "pelvis", "translation": []float64{0, 0.9, 0}, "children": []int{nSpine, nThighL, nThighR}},
		{"name": "spine", "translation": []float64{0, 0.1, 0}},
		{"name": "thigh_l", "translation": []float64{0.1, 0, 0}, "rotation": down, "children": []int{nCalfL}},
		{"name": "calf_l", "translation": []float64{0, 0.45, 0}, "children": []int{nFootL}},
		{"name": "foot_l", "translation": []float64{0, 0.4, 0}, "rotation": axisAngle(1, 0, 0, 90)},
		{"name": "thigh_r", "translation": []float64{-0.1, 0, 0}, "rotation": down, "children": []int{nCalfR}},
		{"name": "calf_r", "translation": []float64{0, 0.45, 0}, "children": []int{nFootR}},
		{"name": "foot_r", "translation": []float64{0, 0.4, 0}, "rotation": axisAngle(1, 0, 0, 90)},
	}

	var bin bytes.Buffer
	var views, accessors []map[string]any
	add := func(vals []float64, typ string) int {
		off := bin.Len()
		for _, v := range vals {
			binary.Write(&bin, binary.LittleEndian, float32(v))
		}
		comps := map[string]int{"SCALAR": 1, "VEC4": 4}[typ]
		views = append(views, map[string]any{"buffer": 0, "byteOffset": off, "byteLength": 4 * len(vals)})
		accessors = append(accessors, map[string]any{
			"bufferView": len(views) - 1, "componentType": 5126, "count": len(vals) / comps, "type": typ,
		})
		return len(accessors) - 1
	}
	times := add([]float64{0, 0.25, 0.5, 0.75, 1}, "SCALAR")
	swing := func(sign float64) []float64 {
		var out []float64
		for _, a := range []float64{0, 25, 0, -25, 0} {
			q := axisAngle(1, 0, 0, 180+sign*a)
			out = append(out, q...)
		}
		return out
	}
	walkL, walkR := add(swing(1), "VEC4"), add(swing(-1), "VEC4")
	still := add(append(append([]float64{}, down...), down...), "VEC4")
	idleTimes := add([]float64{0, 1}, "SCALAR")

	anim := func(name string, channels [][3]int) map[string]any {
		var ch, samplers []map[string]any
		for i, c := range channels {
			ch = append(ch, map[string]any{"sampler": i, "target": map[string]any{"node": c[0], "path": "rotation"}})
			samplers = append(samplers, map[string]any{"input": c[1], "output": c[2], "interpolation": "LINEAR"})
		}
		return map[string]any{"name": name, "channels": ch, "samplers": samplers}
	}
	doc := map[string]any{
		"asset":  map[string]any{"version": "2.0"},
		"scene":  0,
		"scenes": []map[string]any{{"nodes": []int{nPelvis}}},
		"nodes":  nodes,
		"animations": []map[string]any{
			anim("idle", [][3]int{{nThighL, idleTimes, still}, {nThighR, idleTimes, still}}),
			anim("walk", [][3]int{{nThighL, times, walkL}, {nThighR, times, walkR}}),
		},
		"accessors":   accessors,
		"bufferViews": views,
		"buffers":     []map[string]any{{"byteLength": bin.Len()}},
	}
	js, _ := json.Marshal(doc)
	for len(js)%4 != 0 {
		js = append(js, ' ')
	}
	for bin.Len()%4 != 0 {
		bin.WriteByte(0)
	}
	var out bytes.Buffer
	w := func(v uint32) { binary.Write(&out, binary.LittleEndian, v) }
	w(0x46546C67)
	w(2)
	w(uint32(12 + 8 + len(js) + 8 + bin.Len()))
	w(uint32(len(js)))
	w(0x4E4F534A)
	out.Write(js)
	w(uint32(bin.Len()))
	w(0x004E4942)
	out.Write(bin.Bytes())
	return out.Bytes()
}
