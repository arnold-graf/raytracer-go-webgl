// tracer_state.h -- per-invocation state: WGSL's var<private> globals, which
// MSL has no program-scope equivalent for, as members of struct Tracer.
// Initialised per invocation, exactly as var<private> is.


    // --- from profile.wesl
    // BVH traversal-quality accumulators (Representative-Ray-Set style): node visits
    // and leaf primitive intersection tests are summed per-invocation in private
    // memory to avoid per-node atomic contention, then flushed once per pixel in
    // main(). Guarded by profile_enabled so normal frames pay nothing.
    uint bvh_steps_acc = 0u;
    uint prim_tests_acc = 0u;

    // --- from shade.wesl
    // Per-pixel shadow accumulators, filled in while shading and consumed by the
    // shadow_soften pass. Nothing here traces anything.
    //
    // These sum over *all* lights rather than picking a dominant one. Picking was
    // the original design and it is subtly wrong: which light wins can flip between
    // neighbouring pixels wherever two are comparably bright, and every downstream
    // rule then behaves differently on either side of the flip. That showed up as
    // speckle along shadow edges and as shadows where only part of the area got
    // softened.
    //
    // A sum has no such discontinuity. `sh_deficit` is the light every blocked
    // source is withholding, which means exactly the same thing at every pixel
    // whichever lights happen to be involved.
    float3 sh_deficit = float3(0.0, 0.0, 0.0);
    // Every light's contribution, blocked or not. sh_deficit / sh_full is the
    // blocked fraction, and dividing is what removes the surface from the quantity
    // the filter carries: both numerator and denominator share this point's albedo,
    // its AO and its throughput, so all three cancel and what is left is pure
    // visibility. What the two sums do *not* share cancels usefully too — a light
    // contributes to the fraction in proportion to how much light it is.
    float3 sh_full = float3(0.0, 0.0, 0.0);
    float sh_pen_sum = 0.0;
    float sh_pen_w = 0.0;
    // Muted channel: lights with penumbra_blur_vote = false. Same sums, never mixed
    // into the local fraction, so a blocked moon cannot flatten a campfire edge and
    // a sun shaft still has a width of its own to filter at.
    float3 sh_deficit_m = float3(0.0, 0.0, 0.0);
    float3 sh_full_m = float3(0.0, 0.0, 0.0);
    float sh_pen_sum_m = 0.0;
    float sh_pen_w_m = 0.0;
    // Ambient occlusion is applied to `lit` *after* the light loop, so the deficit
    // above is the direct light before it. The snapshot scales by this so the
    // recorded value matches the light the frame actually deposited; without it the
    // filter restores un-attenuated light, too bright by 1/ao exactly where AO
    // darkens, which is corners and creases — where shadow fringes are.
    // True only while shading the hit whose ShadowAux the penumbra filter will
    // actually read — the primary diffuse hit, with soft shadows on. Everything
    // else (bounce segments, the specular and ghost passes) resets these
    // accumulators and throws them away, so it neither needs the record nor has to
    // pay the gate's correctness price for it. See the gate in add_point_light_raw.
    bool sh_record = false;
    float sh_ao = 1.0;
    // The occlusion actually applied to *direct* light. One when AO is restricted
    // to the ambient term, because then the penumbra filter must restore direct
    // light unattenuated or it puts back more than the frame deposited.
    float sh_ao_direct = 1.0;
    // Russian-roulette state for shadow rays cast from bounce hits. sh_rr_on is set
    // only by shade_diffuse when its caller hands it a nonzero seed, which only
    // bounce_gather does; every other shading path leaves it false and traces every
    // shadow ray exactly as before. See BOUNCE_SHADOW_RR_MIN_P in types.wesl.
    bool sh_rr_on = false;
    uint sh_rr_state = 0u;
    // The ambient term shade_diffuse actually deposited, after AO. ray_color reads
    // it to take the constant back out when the traced diffuse bounce is on: the
    // two are the same quantity estimated two ways -- indirect light arriving from
    // the rest of the room -- so adding both counts it twice. See the bounce
    // section in trace.wesl.
    float3 sh_ambient = float3(0.0, 0.0, 0.0);

    // --- from trace.wesl
    // The pixel this invocation is shading, for the screen-space half of the
    // low-discrepancy sampler. Set once in main(); never read on the AA path,
    // which does not gather a hemisphere at all.
    float2 bounce_pixel = float2(0.0, 0.0);
    uint2 bounce_gid = uint2(0u, 0u);
    // When not ~0u, bounce_frame() returns this: fxq_grad replays an earlier
    // frame's sample with that frame's random numbers.
    uint bounce_frame_replay = 0xffffffffu;
    // The quarter-resolution modes: ray_color gathered this pixel's bounce
    // itself, behind glass, at the true hit (see ray_color's `own`).
    bool thru_gathered = false;
    // ... and scene_time() returns time_replay, the animation clock that
    // sample saw, so flicker and drift cancel out of the comparison.
    bool time_replay_on = false;
    float time_replay = 0.0f;
    // Cleared by aa_resolve before it re-enters ray_color. An AA tap must not
    // gather its own hemisphere: it would pay a second full bounce on the most
    // expensive pixels in the frame and get back an unfiltered, single-sample
    // estimate to blend at 30% over a filtered one -- the same mistake the glossy
    // lobe comment above describes, with more noise. supersample_edge hands the tap
    // the centre's filtered indirect instead.
    bool bounce_allowed = true;

    // Threadgroup variables, declared in the one kernel that uses them
    // (see tracer.metal) and reached through these pointers.
    threadgroup atomic_uint* aa_wg_count = nullptr;
    threadgroup uint* aa_wg_base = nullptr;

    // --- MetalFX G-buffer: the first surface the camera ray hit, recorded by
    // ray_color at depth 0. fx_t < 0 means the ray reached the sky.
    float fx_t = -1.0f;
    float3 fx_n = float3(0.0f);
    float3 fx_alb = float3(0.0f);
    float4 fx_surf = float4(0.0f);
    uint fx_mat = 0u;

    // Surface replacement ("store what the viewer sees"): when the primary hit
    // is glass, a mirror or metal, the G-buffer describes the depth-1 surface
    // carrying the most throughput instead, at its virtual distance t0 + |p0 hp|.
    bool fx_specular_primary = false;
    float3 fx_p0 = float3(0.0f);
    float fx_repl_tw = 0.0f;
    bool fx_repl = false;
    bool fx_repl_sky = false;
    float fx_repl_t = 0.0f;
    float3 fx_repl_n = float3(0.0f);
    float3 fx_repl_alb = float3(0.0f);
    float4 fx_repl_surf = float4(0.0f);
    uint fx_repl_mat = 0u;
    // Radiance from the RAYSEG_FXOVER subtree: the transparency overlay.
    float3 fx_over = float3(0.0f);

