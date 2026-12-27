package scenepack

import (
	"path/filepath"
	"testing"

	"raytracer/internal/npc"
	"raytracer/internal/probe"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
)

func villaSceneWithSpider(t *testing.T) (*scene.Scene, *npc.Manager, *render.View) {
	t.Helper()
	sc, err := sceneio.Load(filepath.Join("..", "..", "scenes", "outdoors-night-villa.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := npc.NewManager()
	if err := m.Instantiate(sc, npc.FootWorld(sc)); err != nil {
		t.Fatal(err)
	}
	aoData, aoOK := probe.New(sc).BakeAO()
	view := &render.View{
		Scene:  sc,
		Shadow: true,
		Mirror: true,
		AO:     true,
		AOData: aoData,
		AOok:   aoOK,
	}
	return sc, m, view
}

func BenchmarkVillaTransformUpdate(b *testing.B) {
	sc, m, view := villaSceneWithSpider(&testing.T{})
	var c sceneCache
	c.rebuild(view)
	world := npc.FootWorld(sc)
	dt := 1.0 / 60.0
	for i := 0; i < 5; i++ {
		m.Update(sc, world, dt)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Update(sc, world, dt)
		sc.TouchTransforms()
		c.updateDynamicTransforms(sc)
	}
}
