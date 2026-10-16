package gltf

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"
)

// buildGLB packs a JSON document and float buffers into a GLB.
func buildGLB(t *testing.T, doc map[string]any, bufs ...[]float32) []byte {
	t.Helper()
	var bin bytes.Buffer
	var views, accs []map[string]any
	for _, b := range bufs {
		off := bin.Len()
		for _, f := range b {
			binary.Write(&bin, binary.LittleEndian, f)
		}
		views = append(views, map[string]any{"buffer": 0, "byteOffset": off, "byteLength": 4 * len(b)})
	}
	if a, ok := doc["accessors"].([]map[string]any); ok {
		accs = a
	}
	doc["accessors"] = accs
	doc["bufferViews"] = views
	doc["buffers"] = []map[string]any{{"byteLength": bin.Len()}}
	js, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for len(js)%4 != 0 {
		js = append(js, ' ')
	}
	var out bytes.Buffer
	binary.Write(&out, binary.LittleEndian, uint32(glbMagic))
	binary.Write(&out, binary.LittleEndian, uint32(2))
	binary.Write(&out, binary.LittleEndian, uint32(12+8+len(js)+8+bin.Len()))
	binary.Write(&out, binary.LittleEndian, uint32(len(js)))
	binary.Write(&out, binary.LittleEndian, uint32(chunkJSON))
	out.Write(js)
	binary.Write(&out, binary.LittleEndian, uint32(bin.Len()))
	binary.Write(&out, binary.LittleEndian, uint32(chunkBIN))
	out.Write(bin.Bytes())
	return out.Bytes()
}

func TestParseHierarchyAndSampleRotation(t *testing.T) {
	s := float32(math.Sqrt(0.5))
	doc := map[string]any{
		"asset": map[string]any{"version": "2.0"},
		"nodes": []map[string]any{
			{"name": "root", "children": []int{1}, "translation": []float64{0, 1, 0}},
			{"name": "arm", "translation": []float64{0, 2, 0}},
		},
		"accessors": []map[string]any{
			{"bufferView": 0, "componentType": compFloat, "count": 2, "type": "SCALAR"},
			{"bufferView": 1, "componentType": compFloat, "count": 2, "type": "VEC4"},
		},
		"animations": []map[string]any{{
			"name":     "swing",
			"channels": []map[string]any{{"sampler": 0, "target": map[string]any{"node": 0, "path": "rotation"}}},
			"samplers": []map[string]any{{"input": 0, "output": 1}},
		}},
	}
	data := buildGLB(t, doc,
		[]float32{0, 2},
		[]float32{0, 0, 0, 1, s, 0, 0, s}, // identity -> 90° about X
	)
	d, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if d.Nodes[1].Parent != 0 || d.NodeIndex("arm") != 1 {
		t.Fatalf("hierarchy not linked: %+v", d.Nodes)
	}
	a := d.Animation("swing")
	if a == nil || a.Duration != 2 {
		t.Fatalf("animation = %+v", a)
	}
	// At t=2 the root is rotated 90° about X: the arm's +Y offset becomes +Z.
	poses := d.ModelPoses(d.SampleLocals(a, 2))
	if p := poses[1].Pos; math.Abs(p.Y-1) > 1e-5 || math.Abs(p.Z-2) > 1e-5 {
		t.Fatalf("arm at %+v, want (0,1,2)", p)
	}
	// Halfway the rotation is 45°.
	poses = d.ModelPoses(d.SampleLocals(a, 1))
	want := 2 * math.Sqrt(0.5)
	if p := poses[1].Pos; math.Abs(p.Y-1-want) > 1e-5 || math.Abs(p.Z-want) > 1e-5 {
		t.Fatalf("arm at %+v halfway, want (0,%.4f,%.4f)", p, 1+want, want)
	}
}
