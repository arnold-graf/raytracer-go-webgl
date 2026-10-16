package npc

import (
	"encoding/json"
	"io"
	"os"
	"sync"
	"time"

	"raytracer/internal/character"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

var rigCache struct {
	sync.Mutex
	rigs map[string]cachedRig
}

type cachedRig struct {
	rig     *character.Rig
	modTime time.Time
}

// loadRigCached shares imported rigs across managers (scene reloads), and
// re-imports when the rig file changes on disk.
func loadRigCached(path, root string) (*character.Rig, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	rigCache.Lock()
	defer rigCache.Unlock()
	if c, ok := rigCache.rigs[path]; ok && c.modTime.Equal(st.ModTime()) {
		return c.rig, nil
	}
	r, err := character.LoadRig(path, root)
	if err != nil {
		return nil, err
	}
	if rigCache.rigs == nil {
		rigCache.rigs = map[string]cachedRig{}
	}
	rigCache.rigs[path] = cachedRig{rig: r, modTime: st.ModTime()}
	return r, nil
}

// DebugLine is a world-space overlay segment.
type DebugLine struct {
	From, To vec.V
	Kind     string // "bone", "travel"
}

// DebugLines returns each agent's shown skeleton and its travel direction.
func (m *Manager) DebugLines() []DebugLine {
	var out []DebugLine
	for i := range m.agents {
		a := &m.agents[i]
		poses := m.JointPoses(i)
		for j, jt := range a.Rig.Joints {
			if jt.Parent >= 0 && j < len(poses) {
				out = append(out, DebugLine{From: poses[jt.Parent].Pos, To: poses[j].Pos, Kind: "bone"})
			}
		}
		hip := a.Driver.HipPos()
		out = append(out, DebugLine{From: hip, To: hip.Add(a.Driver.Forward().Scale(0.3 + a.Driver.Speed()*0.5)), Kind: "travel"})
	}
	return out
}

// PoseRecord is one agent's shown joint positions in one frame.
type PoseRecord struct {
	Frame   int                   `json:"frame"`
	Agent   string                `json:"agent"`
	Speed   float64               `json:"speed"`
	Heading float64               `json:"heading"`
	Joints  map[string][3]float64 `json:"joints"`
}

// PoseRecords snapshots every agent's shown pose.
func (m *Manager) PoseRecords(frame int) []PoseRecord {
	var out []PoseRecord
	for i := range m.agents {
		a := &m.agents[i]
		rec := PoseRecord{Frame: frame, Agent: a.Name, Speed: a.Driver.Speed(), Heading: a.Driver.Heading(), Joints: map[string][3]float64{}}
		for j, p := range m.JointPoses(i) {
			rec.Joints[a.Rig.Joints[j].Name] = [3]float64{p.Pos.X, p.Pos.Y, p.Pos.Z}
		}
		out = append(out, rec)
	}
	return out
}

// WritePoseRecords writes records as JSON lines.
func WritePoseRecords(w io.Writer, recs []PoseRecord) error {
	enc := json.NewEncoder(w)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}

// DumpPoses instantiates sc's NPCs, steps them for frames ticks at 60 Hz
// without physics, and writes their poses as JSON lines to outPath.
func DumpPoses(sc *scene.Scene, world character.FootWorld, frames int, outPath string) error {
	m := NewManager()
	defer m.Destroy()
	if err := m.Instantiate(sc, world); err != nil {
		return err
	}
	var recs []PoseRecord
	for f := 0; f < frames; f++ {
		m.Update(sc, world, 1.0/60)
		recs = append(recs, m.PoseRecords(f)...)
	}
	file, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer file.Close()
	return WritePoseRecords(file, recs)
}
