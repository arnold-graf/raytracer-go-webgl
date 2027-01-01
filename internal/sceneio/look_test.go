package sceneio

import (
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/vec"
)

func TestNPCLook(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("part.toml", "[[sphere]]\ncenter = [0, 0, 0]\nradius = 0.1\nmaterial = \"diffuse\"\nalbedo = [1, 1, 1]\n")
	write("person.toml", "[[include]]\nfile = \"part.toml\"\njoint = \"head\"\nat = [0, 1.6, 0]\n\n[[include]]\nfile = \"part.toml\"\njoint = \"hand_l\"\nat = [-0.7, 1.4, 0]\ntransform_origin = [0, 0, 0]\n")
	level := write("level.toml", "[[npc]]\nrig = \"x.yaml\"\nlook = \"person.toml\"\nat = [0, 0, 0]\n\n[[npc]]\nrig = \"x.yaml\"\nlook = \"person.toml\"\nat = [1, 0, 0]\n")
	sc, deps, err := LoadDeps(level)
	if err != nil {
		t.Fatal(err)
	}
	look := sc.NPCSpawns[0].Look
	if look == nil || look != sc.NPCSpawns[1].Look {
		t.Fatal("the two NPCs should share one look")
	}
	if len(sc.Spheres) != 0 {
		t.Fatal("a look adds nothing to the level itself")
	}
	if p := look.JointParts; len(p) != 2 || p[1].Joint != "hand_l" || p[1].From.Spheres != 1 || p[1].To.Spheres != 2 || p[1].Pivot.Sub(vec.New(-0.7, 1.4, 0)).Len() > 1e-9 {
		t.Fatalf("joint parts %+v", p)
	}
	if len(deps) != 3 {
		t.Fatalf("dependencies %v: the look should reload the level", deps)
	}
	write("plain.toml", "[[sphere]]\ncenter = [0, 0, 0]\nradius = 0.1\nmaterial = \"diffuse\"\nalbedo = [1, 1, 1]\n")
	if _, err := Load(write("bad.toml", "[[npc]]\nrig = \"x.yaml\"\nlook = \"plain.toml\"\nat = [0, 0, 0]\n")); err == nil {
		t.Fatal("a look without joints was accepted")
	}
}
