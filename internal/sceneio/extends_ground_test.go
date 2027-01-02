package sceneio

import (
	"os"
	"path/filepath"
	"testing"
)

// A level that extends another keeps what follows the ground there, and can add
// NPCs of its own.
func TestExtendsKeepsGroundAndAddsNPCs(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"post.toml": "[[box]]\nmaterial = \"diffuse\"\nalbedo = [1, 1, 1]\npos = [0, 0, 0]\nsize = [1, 1, 1]\n",
		"base.toml": "[[terrain]]\norigin = [0, 0, 0]\nsize = [20, 20]\nbase = 5\n" +
			"[[include]]\nfile = \"post.toml\"\nat = [4, 0, 4]\ntransform_origin = [0, 0, 0]\nfollow_terrain = true\n",
		"child.toml": "extends = \"base.toml\"\n[[npc]]\nrig = \"some.yaml\"\nat = [8, 0, 8]\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Load(filepath.Join(dir, "child.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if mn, _ := s.Boxes[0].WorldBounds(); mn.Y < 4.9 || mn.Y > 5.1 {
		t.Errorf("the post stands at %.2f, want 5", mn.Y)
	}
	if len(s.Terrains) != 1 || len(s.NPCSpawns) != 1 {
		t.Errorf("%d terrains, %d NPCs, want 1 and 1", len(s.Terrains), len(s.NPCSpawns))
	}
}
