// Package gltf reads the node hierarchy and animations of binary glTF (.glb)
// files. Meshes, materials and skin weights are not decoded: the renderer
// draws characters from analytic primitives, so only skeletons and clips are
// needed.
package gltf

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
)

// Node is one scene node with its rest (bind) local transform.
type Node struct {
	Name        string
	Parent      int // -1 for scene roots
	Children    []int
	Translation [3]float64
	Rotation    [4]float64 // x, y, z, w
	Scale       [3]float64
}

// Path is the node property an animation channel drives.
type Path string

const (
	PathTranslation Path = "translation"
	PathRotation    Path = "rotation"
	PathScale       Path = "scale"
)

// Channel is one animated property of one node. Values holds 3 (translation,
// scale) or 4 (rotation) floats per key.
type Channel struct {
	Node   int
	Path   Path
	Step   bool // STEP interpolation; LINEAR otherwise
	Times  []float64
	Values []float64
}

// Animation is a named clip.
type Animation struct {
	Name     string
	Channels []Channel
	Duration float64
}

// Document is a parsed GLB file.
type Document struct {
	Nodes      []Node
	Animations []Animation
}

// NodeIndex returns the index of the first node named name, or -1.
func (d *Document) NodeIndex(name string) int {
	for i, n := range d.Nodes {
		if n.Name == name {
			return i
		}
	}
	return -1
}

// Animation returns the named clip, or nil.
func (d *Document) Animation(name string) *Animation {
	for i := range d.Animations {
		if d.Animations[i].Name == name {
			return &d.Animations[i]
		}
	}
	return nil
}

// ReadFile parses a .glb file.
func ReadFile(path string) (*Document, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	doc, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return doc, nil
}

const (
	glbMagic     = 0x46546C67 // "glTF"
	chunkJSON    = 0x4E4F534A
	chunkBIN     = 0x004E4942
	compFloat    = 5126
	interpStep   = "STEP"
	interpLinear = "LINEAR"
)

type jsonDoc struct {
	Nodes []struct {
		Name        string    `json:"name"`
		Children    []int     `json:"children"`
		Translation []float64 `json:"translation"`
		Rotation    []float64 `json:"rotation"`
		Scale       []float64 `json:"scale"`
		Matrix      []float64 `json:"matrix"`
	} `json:"nodes"`
	Animations []struct {
		Name     string `json:"name"`
		Channels []struct {
			Sampler int `json:"sampler"`
			Target  struct {
				Node *int   `json:"node"`
				Path string `json:"path"`
			} `json:"target"`
		} `json:"channels"`
		Samplers []struct {
			Input         int    `json:"input"`
			Output        int    `json:"output"`
			Interpolation string `json:"interpolation"`
		} `json:"samplers"`
	} `json:"animations"`
	Accessors []struct {
		BufferView    *int   `json:"bufferView"`
		ByteOffset    int    `json:"byteOffset"`
		ComponentType int    `json:"componentType"`
		Count         int    `json:"count"`
		Type          string `json:"type"`
	} `json:"accessors"`
	BufferViews []struct {
		Buffer     int `json:"buffer"`
		ByteOffset int `json:"byteOffset"`
		ByteLength int `json:"byteLength"`
		ByteStride int `json:"byteStride"`
	} `json:"bufferViews"`
}

// Parse decodes a GLB byte stream.
func Parse(data []byte) (*Document, error) {
	if len(data) < 20 || binary.LittleEndian.Uint32(data[0:4]) != glbMagic {
		return nil, fmt.Errorf("not a binary glTF file")
	}
	if v := binary.LittleEndian.Uint32(data[4:8]); v != 2 {
		return nil, fmt.Errorf("unsupported glTF version %d", v)
	}
	var jsonChunk, bin []byte
	for off := 12; off+8 <= len(data); {
		n := int(binary.LittleEndian.Uint32(data[off:]))
		kind := binary.LittleEndian.Uint32(data[off+4:])
		start, end := off+8, off+8+n
		if end > len(data) {
			return nil, fmt.Errorf("truncated chunk")
		}
		switch kind {
		case chunkJSON:
			jsonChunk = data[start:end]
		case chunkBIN:
			if bin == nil {
				bin = data[start:end]
			}
		}
		off = end
	}
	if jsonChunk == nil {
		return nil, fmt.Errorf("missing JSON chunk")
	}
	var j jsonDoc
	if err := json.Unmarshal(jsonChunk, &j); err != nil {
		return nil, fmt.Errorf("parse JSON: %w", err)
	}

	doc := &Document{Nodes: make([]Node, len(j.Nodes))}
	for i, n := range j.Nodes {
		node := Node{Name: n.Name, Parent: -1, Children: n.Children,
			Rotation: [4]float64{0, 0, 0, 1}, Scale: [3]float64{1, 1, 1}}
		if len(n.Matrix) == 16 {
			node.Translation, node.Rotation, node.Scale = decompose(n.Matrix)
		}
		if len(n.Translation) == 3 {
			copy(node.Translation[:], n.Translation)
		}
		if len(n.Rotation) == 4 {
			copy(node.Rotation[:], n.Rotation)
		}
		if len(n.Scale) == 3 {
			copy(node.Scale[:], n.Scale)
		}
		doc.Nodes[i] = node
	}
	for i, n := range doc.Nodes {
		for _, c := range n.Children {
			if c < 0 || c >= len(doc.Nodes) {
				return nil, fmt.Errorf("node %d: child %d out of range", i, c)
			}
			doc.Nodes[c].Parent = i
		}
	}

	floats := func(acc int, wantComps int) ([]float64, error) {
		if acc < 0 || acc >= len(j.Accessors) {
			return nil, fmt.Errorf("accessor %d out of range", acc)
		}
		a := j.Accessors[acc]
		comps := map[string]int{"SCALAR": 1, "VEC2": 2, "VEC3": 3, "VEC4": 4}[a.Type]
		if comps != wantComps {
			return nil, fmt.Errorf("accessor %d: type %s, want %d components", acc, a.Type, wantComps)
		}
		if a.ComponentType != compFloat {
			return nil, fmt.Errorf("accessor %d: component type %d not supported (float only)", acc, a.ComponentType)
		}
		out := make([]float64, a.Count*comps)
		if a.BufferView == nil {
			return out, nil
		}
		bv := j.BufferViews[*a.BufferView]
		if bv.Buffer != 0 {
			return nil, fmt.Errorf("accessor %d: external buffers not supported", acc)
		}
		stride := bv.ByteStride
		if stride == 0 {
			stride = 4 * comps
		}
		base := bv.ByteOffset + a.ByteOffset
		for i := 0; i < a.Count; i++ {
			for c := 0; c < comps; c++ {
				p := base + i*stride + 4*c
				if p+4 > len(bin) {
					return nil, fmt.Errorf("accessor %d: data out of range", acc)
				}
				out[i*comps+c] = float64(math.Float32frombits(binary.LittleEndian.Uint32(bin[p:])))
			}
		}
		return out, nil
	}

	for _, a := range j.Animations {
		anim := Animation{Name: a.Name}
		for _, ch := range a.Channels {
			if ch.Target.Node == nil || ch.Sampler < 0 || ch.Sampler >= len(a.Samplers) {
				continue
			}
			path := Path(ch.Target.Path)
			comps := 3
			switch path {
			case PathRotation:
				comps = 4
			case PathTranslation, PathScale:
			default:
				continue // morph weights
			}
			s := a.Samplers[ch.Sampler]
			if s.Interpolation != "" && s.Interpolation != interpLinear && s.Interpolation != interpStep {
				return nil, fmt.Errorf("animation %q: interpolation %s not supported", a.Name, s.Interpolation)
			}
			times, err := floats(s.Input, 1)
			if err != nil {
				return nil, fmt.Errorf("animation %q: %w", a.Name, err)
			}
			values, err := floats(s.Output, comps)
			if err != nil {
				return nil, fmt.Errorf("animation %q: %w", a.Name, err)
			}
			if len(values) != len(times)*comps {
				return nil, fmt.Errorf("animation %q: %d keys but %d values", a.Name, len(times), len(values)/comps)
			}
			if n := len(times); n > 0 && times[n-1] > anim.Duration {
				anim.Duration = times[n-1]
			}
			anim.Channels = append(anim.Channels, Channel{
				Node: *ch.Target.Node, Path: path, Step: s.Interpolation == interpStep,
				Times: times, Values: values,
			})
		}
		doc.Animations = append(doc.Animations, anim)
	}
	return doc, nil
}

// decompose splits a column-major TRS matrix (no shear) into its parts.
func decompose(m []float64) (t [3]float64, r [4]float64, s [3]float64) {
	t = [3]float64{m[12], m[13], m[14]}
	col := func(c int) [3]float64 { return [3]float64{m[4*c], m[4*c+1], m[4*c+2]} }
	cols := [3][3]float64{col(0), col(1), col(2)}
	for i := range cols {
		s[i] = math.Sqrt(cols[i][0]*cols[i][0] + cols[i][1]*cols[i][1] + cols[i][2]*cols[i][2])
		if s[i] > 0 {
			for k := range cols[i] {
				cols[i][k] /= s[i]
			}
		}
	}
	// Row-major rotation: R[row][col] = cols[col][row].
	r = quatFromRows(
		cols[0][0], cols[1][0], cols[2][0],
		cols[0][1], cols[1][1], cols[2][1],
		cols[0][2], cols[1][2], cols[2][2])
	return t, r, s
}

func quatFromRows(m00, m01, m02, m10, m11, m12, m20, m21, m22 float64) [4]float64 {
	tr := m00 + m11 + m22
	switch {
	case tr > 0:
		s := math.Sqrt(tr+1) * 2
		return [4]float64{(m21 - m12) / s, (m02 - m20) / s, (m10 - m01) / s, 0.25 * s}
	case m00 > m11 && m00 > m22:
		s := math.Sqrt(1+m00-m11-m22) * 2
		return [4]float64{0.25 * s, (m01 + m10) / s, (m02 + m20) / s, (m21 - m12) / s}
	case m11 > m22:
		s := math.Sqrt(1+m11-m00-m22) * 2
		return [4]float64{(m01 + m10) / s, 0.25 * s, (m12 + m21) / s, (m02 - m20) / s}
	default:
		s := math.Sqrt(1+m22-m00-m11) * 2
		return [4]float64{(m02 + m20) / s, (m12 + m21) / s, 0.25 * s, (m10 - m01) / s}
	}
}
