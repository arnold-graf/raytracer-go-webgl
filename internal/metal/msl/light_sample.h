// light_sample.h -- bounce-hit light sampling (see light_sample_decl.h).
//
// The interface the light loop uses:
//   ls_begin(on)        before the loop: arm or disarm the sampler, empty it
//   ls_gate_lit(lit)    what the display-level gate should count as landed
//   ls_offer(...)       a light the gate would trace; true if the sampler took it
//   ls_resolve(ep)      after the loop: the kept light's shadowed estimate
// Member functions of Tracer; the state lives in tracer_state.h.

void ls_begin(bool on) {
    ls_on = on;
    ls_wsum = 0.0;
    ls_sum = float3(0.0);
}

// The deferred candidates have not been added to `lit` yet, but the full loop
// would have added (most of) them by now; counting them keeps the gate's
// per-light decisions the same as with the sampler off. Zero while disarmed.
float3 ls_gate_lit(float3 lit) {
    return lit + ls_sum;
}

// Weighted reservoir of one: keep this light with probability peak / wsum. The
// kept contribution is stored already divided by its weight, which ls_resolve
// multiplies back by the final wsum.
bool ls_offer(float3 total, float peak, float3 ln, float ldist) {
    if (!ls_on) {
        return false;
    }
    ls_wsum = ls_wsum + peak;
    ls_sum = ls_sum + total;
    if (sh_rr_u01() * ls_wsum < peak) {
        ls_kept = total / peak;
        ls_ln = ln;
        ls_dist = ldist;
    }
    return true;
}

// Traces the one kept light's shadow and returns its estimate for all the
// offered lights. Disarms the sampler; shade_diffuse calls it after the
// campfire loop, so the campfire's sub-lights are among the offered lights.
float3 ls_resolve(float3 ep) {
    if (!ls_on) {
        return float3(0.0);
    }
    ls_on = false;
    auto est = float3(0.0);
    if (ls_wsum > 0.0) {
        // Only bounce hits arm the sampler. Said here because shade_diffuse
        // resolves after its campfire loop, which has set sh_src to that.
        sh_src = SHR_BOUNCE;
        const auto blk = shadow_blocker_t(ep, ls_ln, ls_dist);
        // x < 0: nothing in the way. Otherwise y is the transmittance: 0
        // behind anything opaque, GLASS_SHADOW_TRANSMIT behind a casting pane.
        const auto vis = select(blk.y, 1.0, blk.x < 0.0);
        est = ls_kept * (vis * ls_wsum);
    }
    ls_wsum = 0.0;
    ls_sum = float3(0.0);
    return est;
}
