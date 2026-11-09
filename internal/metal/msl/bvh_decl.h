// bvh_decl.h -- ported from internal/webgpu/shaders/modules/bvh.wesl.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// The top bit of a leaf's primitive data: the leaf is in a rotation group's
// structure (webgpu.AccelPack.GroupRotations), whose instance carries a pure
// rotation, so the intersection functions test the world-space ray -- the
// primitive's own transform already undoes that rotation. The rest of the
// word is the prims[] / blockers[] index.
constant uint ACCEL_WORLD_RAY = 0x80000000u;

// bvh.wesl — Spatial acceleration and visibility queries.
// Walks the flat BVH (+ instanced TLAS/BLAS) to find the nearest surface along a
// ray (nearest_hit) or any blocker along a shadow ray (shadowed). Also walks
// infinite plane index lists that sit outside the BVH.

// BVH_STACK_SIZE is the depth of every depth-first traversal stack below. These
// are per-thread scratch arrays and several are live at once along the trace
// call chain, so the size costs GPU occupancy directly. A DFS that pushes both
// children then pops one holds at most depth+1 entries; the deepest tree any
// scene packs is far shallower. Keep in sync with gpuscene.BVHStackSize, which
// TestBVHTraversalStackDepth checks against every packed scene.
//
// **Sized from that measurement, not from a round number.** `stack[sp]` is a
// dynamically indexed local array, and on Metal that is backed by thread scratch
// and pins the kernel's per-thread allocation — the same mechanism
// box_holed_nearest in intersect.wesl documents, charged here to every ray in
// every scene. This was 32 for no reason anyone recorded. The deepest tree
// across all of scenes/ is 18 levels (office-sunset's static tree), so 19 is the
// requirement and 24 leaves five levels of headroom; going to 20 bought a
// further 0.2 ms and is not worth being one bad split away from dropped
// geometry. 32 -> 24 measured 19.8 ms -> 18.4 on the office-sunset atrium view
// at 512x320, frame-for-frame identical output.
//
// A separate, smaller stack for the nested BLAS traversals was tried and
// measured nothing: template trees are 6 levels deep, but the compiler is
// evidently already reusing the scratch across that call boundary. The win here
// is the top-level trees, which are the ones that were oversized.
constant uint BVH_STACK_SIZE = 24u;
