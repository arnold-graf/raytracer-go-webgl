// profile.h -- ported from internal/webgpu/shaders/modules/profile.wesl.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

void prof_inc(uint idx, uint delta) {
    if ((params.profile_enabled & PROF_COUNTERS) != 0u && idx < PROF_COUNTER_COUNT) {
        atomic_fetch_add_explicit(&S.profile_counters[idx], delta, memory_order_relaxed);
    }
}

void prof_max(uint idx, uint v) {
    if ((params.profile_enabled & PROF_COUNTERS) != 0u && idx < PROF_COUNTER_COUNT) {
        atomic_fetch_max_explicit(&S.profile_counters[idx], v, memory_order_relaxed);
    }
}

void prof_step() {
    if ((params.profile_enabled & PROF_COUNTERS) != 0u) {
        bvh_steps_acc = bvh_steps_acc + 1u;
    }
}

void prof_tests(uint n) {
    if ((params.profile_enabled & PROF_COUNTERS) != 0u) {
        prim_tests_acc = prim_tests_acc + n;
    }
}

// heat_cast counts one ray through the intersector, for the cost heatmap.
void heat_cast(bool shadow) {
    if ((params.profile_enabled & PROF_HEAT) != 0u) {
        heat_rays = heat_rays + 1u;
        heat_shadow = heat_shadow + select(0u, 1u, shadow);
    }
}

// heat_flush adds this invocation's casts to pixel idx's slots in heat layer
// layer (PROF_HEAT_MAIN, PROF_HEAT_AA). The planes follow the counters in the
// profile buffer, one uint per pixel each: layer * 2 for all casts, + 1 for
// the shadow casts. Added, not stored: AA tasks may share a pixel.
void heat_flush(uint idx, uint layer) {
    if ((params.profile_enabled & PROF_HEAT) != 0u && heat_rays != 0u) {
        const auto px = params.width * params.height;
        const auto base = PROF_COUNTER_COUNT + layer * 2u * px + idx;
        atomic_fetch_add_explicit(&S.profile_counters[base], heat_rays, memory_order_relaxed);
        atomic_fetch_add_explicit(&S.profile_counters[base + px], heat_shadow, memory_order_relaxed);
    }
    heat_rays = 0u;
    heat_shadow = 0u;
}
