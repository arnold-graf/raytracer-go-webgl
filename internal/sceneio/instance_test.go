package sceneio_test

import (
	"path/filepath"
	"testing"

	"raytracer/internal/sceneio"
)

func TestInstancedMountainsTreeCount(t *testing.T) {
	root := filepath.Join("..", "..")
	mtn := filepath.Join(root, "scenes", "objects", "mountains.toml")
	sc, err := sceneio.Load(mtn)
	if err != nil {
		t.Fatal(err)
	}
	if !sc.HasInstancing() {
		t.Fatal("expected instancing on mountains scene")
	}
	cat := sc.Instancing()
	if len(cat.Templates) != 1 {
		t.Fatalf("templates = %d, want 1", len(cat.Templates))
	}
	if len(cat.Placements) != 60 {
		t.Fatalf("placements = %d, want 60 (4 clusters × 15 trees)", len(cat.Placements))
	}
}
