package sceneio

import (
	"fmt"
	"path/filepath"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

type npcDTO struct {
	Rig          string   `toml:"rig"`
	Look         string   `toml:"look"`
	At           vec3     `toml:"at"`
	Yaw          float64  `toml:"yaw"`
	Speed        float64  `toml:"speed"`
	Heading      *float64 `toml:"heading"`
	Patrol       []vec3   `toml:"patrol"`
	Goal         *vec3    `toml:"goal"`
	TargetRadius float64  `toml:"target_radius"`
}

// spawnNPCs adds the spawns of npcs to s, without their looks.
func spawnNPCs(s *scene.Scene, npcs []npcDTO) error {
	for i, d := range npcs {
		sp, err := d.build()
		if err != nil {
			return fmt.Errorf("npc[%d]: %w", i, err)
		}
		if sp.Rig == "" {
			return fmt.Errorf("npc[%d]: missing rig", i)
		}
		s.NPCSpawns = append(s.NPCSpawns, sp)
	}
	return nil
}

// addNPCs adds npcs, looks and all, to a scene that is already built.
func addNPCs(s *scene.Scene, npcs []npcDTO, parentDir string, seen map[string]bool, deps *[]string) error {
	if err := spawnNPCs(s, npcs); err != nil {
		return err
	}
	return resolveLooks(s, npcs, parentDir, seen, deps)
}

// resolveLooks loads what the NPCs look like, npcs being the last spawned in s:
// scenes whose includes each name a joint. NPCs with the same look share one.
func resolveLooks(s *scene.Scene, npcs []npcDTO, parentDir string, seen map[string]bool, deps *[]string) error {
	looks := map[string]*scene.Scene{}
	spawns := s.NPCSpawns[len(s.NPCSpawns)-len(npcs):]
	for i, d := range npcs {
		if d.Look == "" {
			continue
		}
		path := d.Look
		if !filepath.IsAbs(path) {
			path = filepath.Join(parentDir, path)
		}
		look := looks[path]
		if look == nil {
			var err error
			if look, err = load(path, nil, seen, deps, nil); err != nil {
				return fmt.Errorf("npc[%d] look %q: %w", i, d.Look, err)
			}
			if len(look.JointParts) == 0 {
				return fmt.Errorf("npc[%d] look %q: no [[include]] names a joint", i, d.Look)
			}
			looks[path] = look
		}
		spawns[i].Look = look
	}
	return nil
}

func (d npcDTO) build() (scene.NPCSpawn, error) {
	heading := d.Yaw
	if d.Heading != nil {
		heading = *d.Heading
	}
	var patrol []vec.V
	for _, p := range d.Patrol {
		patrol = append(patrol, p.toV())
	}
	var goal *vec.V
	if d.Goal != nil {
		g := d.Goal.toV()
		goal = &g
	}
	if len(patrol) > 0 && goal != nil {
		return scene.NPCSpawn{}, fmt.Errorf("npc: set patrol or goal, not both")
	}
	return scene.NPCSpawn{
		Rig:          d.Rig,
		Pos:          d.At.toV(),
		Yaw:          d.Yaw,
		Speed:        d.Speed,
		Heading:      heading,
		Patrol:       patrol,
		Goal:         goal,
		TargetRadius: d.TargetRadius,
	}, nil
}
