package sceneio_test

import (
	"path/filepath"
	"testing"

	"raytracer/internal/sceneio"
)

func TestLoadDeskAnglepoiseLamp(t *testing.T) {
	path := filepath.Join("..", "..", "scenes", "objects", "desk-anglepoise-lamp.toml")
	sc, err := sceneio.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Cylinders) < 4 || len(sc.Cones) != 1 {
		t.Fatalf("cylinders=%d cones=%d", len(sc.Cylinders), len(sc.Cones))
	}
	if len(sc.Lights) != 1 {
		t.Fatalf("lights=%d", len(sc.Lights))
	}
}

func TestLoadServerRoomDesk(t *testing.T) {
	path := filepath.Join("..", "..", "scenes", "office-sunset", "objects", "server-room-desk.toml")
	sc, err := sceneio.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Lights) < 1 {
		t.Fatal("desk lamp light missing")
	}
}
