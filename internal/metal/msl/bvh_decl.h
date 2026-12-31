// bvh_decl.h -- declarations for bvh.h.
// Structs and constants. Namespace scope, ahead of struct Tracer, because a
// type or constant named in a member's signature must be declared first.

#pragma once

// A leaf's primitive data is two words: the prims[] / blockers[] index, and
// which placement (inst_records index) the primitive stands in, or one of
// these. A placement's primitives stay in their template's space, so the
// intersection function carries the ray there (accel_placed).
constant uint ACCEL_NO_PLACEMENT = 0xffffffffu;
constant uint ACCEL_DYNAMIC = 0xfffffffeu; // a moving body's; no placement
inline bool accel_placed(uint w) { return w < ACCEL_DYNAMIC; }
