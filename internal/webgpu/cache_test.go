package webgpu

import (
	"testing"

	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func TestRefitBVHAfterTransformMove(t *testing.T) {
	sc := &scene.Scene{
		Boxes: []scene.Box{{
			Min:     vec.V{},
			Max:     vec.V{X: 1, Y: 1, Z: 1},
			Surface: scene.Surface{Mat: scene.MatDiffuse, Xform: scene.NewRigidTransform(0, 0, 0, vec.V{})},
		}},
	}
	prims := PackPrimitives(sc)
	nodes := PackBVH(prims)
	rootMaxY := nodes[0].Max[1]

	sc.Boxes[0].Xform = scene.NewRigidTransform(0, 0, 0, vec.V{Y: 2})
	repackBox(sc, 0, &prims[0])
	RefitBVH(nodes, prims)

	if nodes[0].Max[1] <= rootMaxY+0.5 {
		t.Fatalf("refit BVH max Y = %v, expected rise after move (was %v)", nodes[0].Max[1], rootMaxY)
	}
}

func TestSceneCachePartialTransformUpdate(t *testing.T) {
	sc := &scene.Scene{
		Boxes: []scene.Box{{
			Min:     vec.V{},
			Max:     vec.V{X: 1, Y: 1, Z: 1},
			Surface: scene.Surface{Mat: scene.MatDiffuse, Xform: scene.NewRigidTransform(0, 0, 0, vec.V{})},
		}},
		DynamicBodies: []scene.DynamicBody{{Boxes: [2]int{0, 1}}},
	}
	v := &render.View{Scene: sc}
	var c sceneCache
	c.rebuild(v)
	gen0 := sc.Generation()
	x0 := sc.TransformGeneration()

	sc.Boxes[0].Xform = scene.NewRigidTransform(0, 0, 0, vec.V{X: 3})
	sc.TouchTransforms()

	if !c.fresh(v) {
		t.Fatal("geometry cache should remain fresh after TouchTransforms")
	}
	if c.transformsFresh(v) {
		t.Fatal("transform cache should be stale after TouchTransforms")
	}
	if sc.Generation() != gen0 {
		t.Fatal("TouchTransforms should not bump Generation")
	}

	c.updateDynamicTransforms(sc)
	if !c.transformsFresh(v) {
		t.Fatal("transform cache should be fresh after partial update")
	}
	if len(c.partialPrimSpans) == 0 {
		t.Fatal("expected partial prim spans")
	}
	if len(c.partialBlockerSpans) == 0 {
		t.Fatal("expected partial blocker spans")
	}
	if sc.TransformGeneration() <= x0 {
		t.Fatal("TransformGeneration should have advanced")
	}
}

func TestRebuildFlatSingleDynamicBox(t *testing.T) {
	sc := &scene.Scene{
		Boxes: []scene.Box{
			{Min: vec.V{}, Max: vec.V{X: 1}, Surface: scene.Surface{Mat: scene.MatDiffuse}},
			{Min: vec.V{X: 2}, Max: vec.V{X: 3}, Surface: scene.Surface{Mat: scene.MatDiffuse, Tex: 1}},
		},
		DynamicBodies: []scene.DynamicBody{{Boxes: [2]int{1, 2}}},
	}
	var c sceneCache
	c.rebuildFlat(sc)
	if len(c.prims) != 2 {
		t.Fatalf("prims = %d, want 2 (static box + one dynamic copy)", len(c.prims))
	}
	if gi, ok := c.layout.gpu.box[1]; !ok || gi != 1 {
		t.Fatalf("dynamic box GPU index = %v ok=%v, want 1", gi, ok)
	}
}

// A dynamic torus leaves the static list for the dynamic tail, and a move
// repacks it there with its transform.
func TestDynamicTorusRepacked(t *testing.T) {
	sc := &scene.Scene{
		Tori: []scene.Torus{
			{Center: vec.V{X: -3}, R: 0.5, Rm: 0.1, Surface: scene.Surface{Mat: scene.MatDiffuse}},
			{Center: vec.V{}, R: 0.2, Rm: 0.02, Surface: scene.Surface{Mat: scene.MatDiffuse, Xform: scene.NewRigidTransform(0, 0, 0, vec.V{})}},
		},
		DynamicBodies: []scene.DynamicBody{{Tori: [2]int{1, 2}}},
	}
	v := &render.View{Scene: sc}
	var c sceneCache
	c.rebuild(v)
	gi, ok := c.layout.torusGPU(1)
	if !ok || gi != 1 {
		t.Fatalf("dynamic torus GPU index = %v ok=%v, want 1 (after the static one)", gi, ok)
	}
	if c.prims[0].GeoA[0] != -3 {
		t.Fatalf("static torus at prim 0 has centre x %v, want -3", c.prims[0].GeoA[0])
	}

	sc.Tori[1].Xform = scene.NewRigidTransform(90, 0, 0, vec.V{Y: 2})
	sc.TouchTransforms()
	c.updateDynamicTransforms(sc)
	if len(c.partialPrimSpans) != 1 || c.partialPrimSpans[0] != [2]int{1, 2} {
		t.Fatalf("partial prim spans = %v, want [[1 2]]", c.partialPrimSpans)
	}
	p := c.prims[1]
	if p.Meta[0] != primTorus || p.Meta[3]&primFlagTransformed == 0 {
		t.Fatalf("moved torus kind %d flags %#x, want a transformed torus", p.Meta[0], p.Meta[3])
	}
	if ref, ok := primBounds(1, &p); !ok || ref.min.Y > 1.8 || ref.max.Y < 2.2 {
		t.Fatalf("stood-up torus bounds y %v..%v, want its 0.22 radius round y = 2", ref.min.Y, ref.max.Y)
	}
}
