package scenepack

import (
	"bytes"
	"math"
	"path/filepath"
	"testing"

	"raytracer/internal/npc"
	"raytracer/internal/render"
	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
)

func TestInstancedNPCPartialTransformUpdate(t *testing.T) {
	root := filepath.Join("..", "..")
	sc, err := sceneio.Load(filepath.Join(root, "scenes", "office-sunset", "index.toml"))
	if err != nil {
		t.Fatal(err)
	}
	m := npc.NewManager()
	if err := m.Instantiate(sc, npc.FootWorld(sc)); err != nil {
		t.Fatal(err)
	}
	if len(sc.DynamicBodies) == 0 {
		t.Skip("server-room NPC spawn is commented out in server-room-1.toml")
	}

	var c sceneCache
	c.rebuild(&render.View{Scene: sc})
	tlasBefore := append([]GPUBVHNode(nil), c.bvhNodes[c.bvhNodeCount:]...)
	// A pose update: the first body moves. Only what moved is dirty, so a
	// touch with nothing moved would rightly produce no spans at all.
	db := sc.DynamicBodies[0]
	step := scene.Translation(vec.New(0, 0.01, 0))
	for i := db.Spheres[0]; i < db.Spheres[1]; i++ {
		sc.Spheres[i].Xform = step.Compose(sc.Spheres[i].Xform)
	}
	for i := db.Boxes[0]; i < db.Boxes[1]; i++ {
		sc.Boxes[i].Xform = step.Compose(sc.Boxes[i].Xform)
	}
	for i := db.Cylinders[0]; i < db.Cylinders[1]; i++ {
		sc.Cylinders[i].Xform = step.Compose(sc.Cylinders[i].Xform)
	}
	sc.TouchTransforms()
	c.updateDynamicTransforms(sc)
	if len(c.partialPrimSpans) == 0 {
		t.Fatal("expected partial spans for NPC pose update")
	}
	if len(c.partialBlockerSpans) == 0 {
		t.Fatal("expected partial blocker spans for NPC shadows")
	}
	// The static blocker tree holds the body's shadow casters and is refit
	// with them; everything else past the main tree (TLAS, template BLAS)
	// must come through untouched.
	after := c.bvhNodes[c.bvhNodeCount:]
	lo, hi := int(c.blockerSecStart-c.bvhNodeCount), int(c.blockerSecStart+c.blockerNodeCount-c.bvhNodeCount)
	if c.blockerNodeCount > 0 && lo >= 0 && hi <= len(after) {
		tlasBefore = append(append([]GPUBVHNode(nil), tlasBefore[:lo]...), tlasBefore[hi:]...)
		after = append(append([]GPUBVHNode(nil), after[:lo]...), after[hi:]...)
	}
	if !bytes.Equal(gpuBVHBytes(tlasBefore), gpuBVHBytes(after)) {
		t.Fatal("instanced TLAS/BLAS should not change on NPC transform refit")
	}
}

func gpuBVHBytes(nodes []GPUBVHNode) []byte {
	if len(nodes) == 0 {
		return nil
	}
	out := make([]byte, len(nodes)*48)
	for i := range nodes {
		copyNodeBytes(out[i*48:(i+1)*48], nodes[i])
	}
	return out
}

func copyNodeBytes(dst []byte, n GPUBVHNode) {
	putF32 := func(off int, v float32) {
		u := math.Float32bits(v)
		dst[off+0] = byte(u)
		dst[off+1] = byte(u >> 8)
		dst[off+2] = byte(u >> 16)
		dst[off+3] = byte(u >> 24)
	}
	putU32 := func(off int, u uint32) {
		dst[off+0] = byte(u)
		dst[off+1] = byte(u >> 8)
		dst[off+2] = byte(u >> 16)
		dst[off+3] = byte(u >> 24)
	}
	for i := 0; i < 4; i++ {
		putF32(i*4, n.Min[i])
		putF32(16+i*4, n.Max[i])
		putU32(32+i*4, n.Info[i])
	}
}
