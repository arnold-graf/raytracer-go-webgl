// tracer_state.h -- per-invocation state, as members of struct Tracer because
// MSL has no program-scope variables. Initialised per invocation.


    // --- from profile.h
    // BVH traversal-quality accumulators (Representative-Ray-Set style): node visits
    // and leaf primitive intersection tests are summed per-invocation in private
    // memory to avoid per-node atomic contention, then flushed once per pixel in
    // main(). Guarded by profile_enabled so normal frames pay nothing.
    uint bvh_steps_acc = 0u;
    uint prim_tests_acc = 0u;
    // Cost heatmap (profile_enabled bit PROF_HEAT): rays this invocation cast
    // through Apple's intersector, all of them and the shadow rays among them.
    // The hardware walk has no step count to read, so casts are the cost
    // signal; heat_flush writes them to the pixel's slot.
    // AA tap reuse: set when the path touched anything that changes quickly
    // with the animation clock -- a twinkling night sky, a campfire's moving
    // sub-lights, a flame, heat shimmer, water -- so its tap is never reused.
    bool tap_volatile = false;
    uint heat_rays = 0u;
    uint heat_shadow = 0u;

    // --- from shade.h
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
    // shadow ray exactly as before. See BOUNCE_SHADOW_RR_MIN_P in types.h.
    bool sh_rr_on = false;
    // Which caller a shadow ray is traced for: one of the SHR_* sources in
    // profile_decl.h. Read only by the profile counters.
    uint sh_src = 0u;
    // trace_main's first diffuse hit that is not the pixel's own (a wall seen
    // in a glossy floor, or through a pane) is being shaded.
    bool sec_first = false;
    uint sh_rr_state = 0u;
    // The ambient term shade_diffuse actually deposited, after AO. ray_color reads
    // it to take the constant back out when the traced diffuse bounce is on: the
    // two are the same quantity estimated two ways -- indirect light arriving from
    // the rest of the room -- so adding both counts it twice. See the bounce
    // section in trace.h.
    float3 sh_ambient = float3(0.0, 0.0, 0.0);

    // --- light_sample.h
    // The bounce-hit light sampler's one-slot reservoir. ls_on: armed for this
    // hit's light loop. ls_wsum / ls_sum: the offered lights' weights and
    // unshadowed sum. ls_kept: the kept light's contribution over its weight;
    // ls_ln / ls_dist: where its shadow ray goes.
    bool ls_on = false;
    float ls_wsum = 0.0;
    float3 ls_sum = float3(0.0, 0.0, 0.0);
    float3 ls_kept = float3(0.0, 0.0, 0.0);
    float3 ls_ln = float3(0.0, 1.0, 0.0);
    float ls_dist = 0.0;

    // --- from trace.h
    // The pixel this invocation is shading, for the screen-space half of the
    // low-discrepancy sampler. Set once in main(); never read on the AA path,
    // which does not gather a hemisphere at all.
    float2 bounce_pixel = float2(0.0, 0.0);
    uint2 bounce_gid = uint2(0u, 0u);
    // trace_main's ray through the pixel centre, without MetalFX AA's jitter;
    // zero elsewhere. lobe_seed pins glossy lobes to where it lands.
    float3 lobe_dir0 = float3(0.0, 0.0, 0.0);
    // trace_main's nearest hit along the ray it passes ray_color, when it
    // already traced it (taa_stable 2); ray_color takes it for its first
    // segment instead of tracing again.
    // Instance mask rt_nearest traces with (RT_MASK_*); trail_ab narrows it.
    uint ray_mask = 0xffu;
    // NearPayload.skip_u for rt_nearest; bounce_ray_hit sets it.
    float ray_skip_u = -1.0f;
    // The cell whose sky and ambient the current ray sees (Scene.cells), set
    // by ray_color for each segment it traces; 0, the root level, elsewhere.
    // Read only when Scene.cell_n is nonzero.
    uint env_cell = 0u;
    // The portals between the camera and the segment ray_color is on
    // (RAYSEG_PATH_SHIFT's code), and the camera moved through them; eye is
    // only valid while eye_path is nonzero. Read through eye_pos().
    uint eye_path = 0u;
    float3 eye = float3(0.0, 0.0, 0.0);
    // lobe_dir0 turned by the portals the primary ray went through. Read
    // through lobe_dir().
    float3 eye_dir = float3(0.0, 0.0, 0.0);
    Hit primary_pre = {};
    bool primary_pre_ok = false;
    // When not ~0u, bounce_frame() returns this: fxq_grad replays an earlier
    // frame's sample with that frame's random numbers.
    uint bounce_frame_replay = 0xffffffffu;
    // Quarter-resolution mode: ray_color left this pixel's true hit, behind
    // glass or through a portal, in its record for bounce_quarter to gather at.
    bool thru_recorded = false;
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

    // --- shadow visibility reuse (plans/shadow-visibility-reuse.md)
    // This pixel's index while its own diffuse hit is still to be shaded; set
    // only by trace_main, so AA taps, bounce hits and every other kernel's
    // shading never touch the slots. ~0u otherwise.
    uint sv_dst = 0xffffffffu;
    // The same for the pixel's first secondary diffuse hit (sec_first), whose
    // record is layer 1. And the record being shaded now: its pixel and layer.
    uint sv2_dst = 0xffffffffu;
    // Postponed shadow rays (ShadowRay), trace_main only: on, the pixel's list
    // so far, what the segment being shaded weighs in the pixel, and its
    // SQ_REFL / SQ_REFR.
    bool q_on = false;
    uint q_head = 0xffffffffu;
    float3 q_w = float3(1.0);
    uint q_chan = 0u;
    // How wide a pixel is at the surface being textured, in world units.
    float tex_px = 0.0;
    // Where sv_shadow wants a postponed ray's answer kept.
    uint q_slot = 0xffffffffu;
    uint q_key = 0u;
    // What the pixel has gathered before the segment being shaded, for the
    // gate that skips shadows too faint to show (add_point_light_raw).
    // Negative: not known, the segment is judged on its own.
    float3 gate_under = float3(-1.0);
    // The surface surface_at just evaluated, without its bump: what the reuse
    // tells surfaces apart by. The bumped normal differs between two points of
    // one plank, and a shadow ray does not depend on it.
    float3 surf_geo_n = float3(0.0, 1.0, 0.0);
    // Where the first secondary diffuse hit appears to be, seen from the
    // camera (sv_begin); zero when that is not known.
    float3 sv_image = float3(0.0);
    uint sv_cur = 0xffffffffu;
    uint sv_layer = 0u;
    // Last frame's pixel whose slots this hit may reuse (~0u: none), its
    // SvGeo meta, and whether it recorded a different point (a moved camera),
    // which makes its edge bits count.
    uint sv_src = 0xffffffffu;
    uint sv_src_meta = 0u;
    bool sv_shift = false;
    // Slots written so far, and whether the light being shaded goes through
    // them: the static lights of the own hit, never campfire sub-lights, whose
    // positions flicker every frame.
    uint sv_n = 0u;
    bool sv_on = false;

    // Threadgroup variables, declared in the one kernel that uses them
    // (see tracer.metal) and reached through these pointers.
    threadgroup atomic_uint* aa_wg_count = nullptr;
    threadgroup uint* aa_wg_base = nullptr;


