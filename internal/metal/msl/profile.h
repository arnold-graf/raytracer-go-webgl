// profile.h -- ported from internal/webgpu/shaders/modules/profile.wesl.
// Member functions of struct Tracer: included inside its body by
// tracer.metal, so they call each other in any order and reach the scene
// and the per-invocation state as members.

void prof_inc(uint idx, uint delta) {
    if (params.profile_enabled != 0u && idx < PROF_COUNTER_COUNT) {
        atomic_fetch_add_explicit(&S.profile_counters[idx], delta, memory_order_relaxed);
    }
}

void prof_max(uint idx, uint v) {
    if (params.profile_enabled != 0u && idx < PROF_COUNTER_COUNT) {
        atomic_fetch_max_explicit(&S.profile_counters[idx], v, memory_order_relaxed);
    }
}

void prof_step() {
    if (params.profile_enabled != 0u) {
        bvh_steps_acc = bvh_steps_acc + 1u;
    }
}

void prof_tests(uint n) {
    if (params.profile_enabled != 0u) {
        prim_tests_acc = prim_tests_acc + n;
    }
}
