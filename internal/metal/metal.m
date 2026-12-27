// Metal backend: the same megakernel, with Apple's intersector in place of the
// WGSL BVH traversal. The shader is generated from the same WGSL the portable
// backend runs (see gen.sh) and the scene bytes come from the same packer
// (internal/webgpu.Packer), so traversal is the only thing that differs.
//
// Compiled without ARC, as cgo does: every object stored past its autorelease
// pool is CFRetain'd and released in mtl_free.

#import <Metal/Metal.h>
#import <MetalFX/MetalFX.h>
#import <Foundation/Foundation.h>
#include <string.h>
#include <stdlib.h>
#include <pthread.h>
#include <dispatch/dispatch.h>
#include <mach/mach_time.h>
#include <unistd.h>
#include "metal.h"

#define MAX_BUFFERS 40
#define MAX_BLAS 64
// One slot per entry in kernels.go's chain, which is now 16: main_, the three
// reflection passes, the six bounce passes, the four penumbra passes and the
// two AA passes.
#define MAX_KERNELS 32
#define MAX_PASSES MAX_KERNELS
// FEAT_* function constants in msl/types.h: terrain, water, campfire, the
// eight primitive kinds, the clay face, portals, then the
// gather inside trace_main.
#define PURE_FEAT_COUNT 14
// Scene.clay (msl/clay_decl.h ClayFace).
#define CLAY_BYTES 4736
// The portal block: Scene.portal_n to the end (msl/scene.h; metal/portal.go).
#define PORTAL_BYTES 784

// naga numbers a kernel's arguments in signature order, so the same buffer sits
// at a different index in main_ than in aa_resolve; each kernel carries its own
// map from Metal argument index to WGSL binding.
//
// Intersection function tables are created from a pipeline and their handles
// are valid only for that pipeline, so each tracing kernel owns its own tables
// and its own argument buffer. Sharing them leaves the others dispatching to
// nothing, and every ray silently misses.
typedef struct {
    id<MTLComputePipelineState> pipe;
    int map[MAX_BUFFERS];
    int nmap, tx, ty, indirect;
    // No barrier after this dispatch: the next one may run alongside it
    // (mtl_kernel_overlap_next). Everything else is barriered.
    int overlap_next;
    int tg_bytes[8], n_tg;
    id<MTLIntersectionFunctionTable> geom_table, block_table;
    id<MTLBuffer> handle;
    int rt_handle_idx;
    // Bindless (pure Metal) kernels take the scene argument buffer at index 0
    // and, if they trace, their RTTables at index 1 -- held in handle.
    int pure;
    // What mtl_pure_set_features needs to rebuild a pure kernel.
    char name[48];
    int traces;
} Kernel;

typedef struct {
    id<MTLAccelerationStructure> as;
    id<MTLBuffer> boxes, pdata;
    int count;
} Blas;

// ReSTIR GI's spatial partners per texel (GI_PAIRS in msl/scene.h).
#define GI_PAIRS 3

struct MTLBackend {
    id<MTLDevice> dev;
    id<MTLCommandQueue> queue;
    id<MTLLibrary> lib;

    id<MTLBuffer> buffers[MAX_BUFFERS];
    Kernel kernels[MAX_KERNELS];
    int n_kernels;

    int n_geom, n_blocker, n_inst, inst_written;
    Blas geom[MAX_BLAS], block[MAX_BLAS];
    id<MTLBuffer> inst_desc;
    id<MTLAccelerationStructure> geom_tlas, block_tlas;
    id<MTLBuffer> refit_scratch;
    size_t refit_scratch_len;
    // Set by mtl_accel_update's completion handler when the GPU reported an
    // error; the next refit returns it (mtl_accel_update).
    int refit_failed;
    // Scene.accel_rot (mtl_accel_frame).
    float accel_frame[12];

    // The frame the GPU is still rendering when pipelined (mtl_wait).
    id<MTLCommandBuffer> inflight;

    // struct Scene from msl/scene.h: every binding's GPU address, then the
    // acceleration structures. Written each frame by mtl_pure_frame.
    id<MTLBuffer> scene;

    // Quarter-resolution MetalFX bounce (pure mode only): the denoiser, 1:1
    // at quarter resolution plus a margin, on its own low-resolution inputs in
    // struct Scene's colour..output order. See bounce_quarter.
    id<MTLFXTemporalDenoisedScaler> fx_quarter;
    id<MTLTexture> fx_q[8];
    id<MTLTexture> fx_q_reactive;  // Scene.fx_reactive: new-to-view pixels
    uint32_t fx_guard;   // Scene.fx_guard: the quarter image's margin, per side
    id<MTLBuffer> fxq_grad; // Scene.fxq_grad: temporal gradient slots
    id<MTLBuffer> fxq_rep, fxq_pair; // Scene.fxq_rep / fxq_pair (RT_FXQ_PAIR)
    // The second denoiser (RT_FXQ_BEHIND): the moving bodies' G-buffer, while
    // fx_quarter gets the static scene behind them. Same size and settings.
    id<MTLFXTemporalDenoisedScaler> fx_mov;
    id<MTLTexture> fx_m[8], fx_m_reactive;
    int fx_mov_live; // this frame uses it (Scene.fxq_behind)
    int fx_mov_want; // something moved this frame (mtl_fx_mov_frame)
    int fx_mov_was;  // fx_mov_live last frame: a restart resets its history
    id<MTLBuffer> fxq_hist;  // Scene.fxq_hist: fxq_stab's two history sets
    // Scene.sf_*: the soft-shadow filter's packed neighbour reads (geo, pen,
    // r, frac, frac_h), sized to the dispatch grid; sf_px is that size.
    id<MTLBuffer> sf[5];
    size_t sf_px;
    // Scene.sv_*: shadow visibility reuse (plans/shadow-visibility-reuse.md),
    // four sets of slots and surface records per dispatch-grid pixel (two
    // frames' worth for the own hit, two for the first secondary hit). sv_valid:
    // the records (bits, as sv_on) the last frame wrote, readable by the next
    // (same grid, no reset since).
    id<MTLBuffer> sv_slot, sv_geo;
    // Postponed shadow rays (msl/scene.h ShadowRay): the lists, sized for
    // sq_px pixels, and one counter per recent frame, so the CPU never zeroes
    // one a frame in flight still counts in.
    id<MTLBuffer> sq, sq_n;
    id<MTLTexture> floral; // mtl_floral
    size_t sq_px;
    uint32_t sq_frame;
    size_t sv_px;
    uint32_t sv_frame;
    // AA tap reuse (msl/trace_decl.h AA_MODE_REUSE): one AaTapRec per pixel,
    // the frame counter, the first frame since the last change, and whether
    // the host found this frame unchanged (mtl_aa_frame).
    id<MTLBuffer> aa_cache;
    size_t aa_px;
    uint32_t aa_frame, aa_since;
    int aa_static;
    int sv_on, sv_reset, sv_valid;
    uint32_t sv_refresh, sv_dyn_n;
    float sv_prev[16];
    float sv_dyn[SV_DYN_MAX * 8];
    // ReSTIR GI (Scene.gi_*): reservoirs and receivers (two sets), working
    // reservoirs, paired shifts, duplication map, pairing textures.
    id<MTLBuffer> gi_res, gi_surf, gi_tmp, gi_pair, gi_dup, gi_ptex;
    uint32_t fxq_kx, fxq_ky; // Scene.fxq_kx, fxq_ky: the bounce image's block
    int fx_active;       // this frame goes through MetalFX
    int fx_after;        // index of the kernel after which the denoiser is encoded
    int fx_reset;
    float fx_told[2];    // the sample's offset from its texel centre, as MetalFX is told it
    simd_float4x4 fx_w2v, fx_v2c;
    float fx_prev[16];   // previous camera: pos, fwd, right, up as float4s
    uint32_t gi_xf[GI_PAIRS]; // Scene.gi_xf: this frame's pairing-texture transforms

    // MetalFX frame interpolation (pure mode). Encoded at the end of every
    // frame it is on for: the finished output buffer is copied into
    // fi_color[fi_cur], the interpolator builds the frame halfway between it
    // and fi_color[fi_cur ^ 1] (last frame's copy), and the result is copied
    // into fi_read for the host.
    id<MTLFXFrameInterpolator> fi;
    id<MTLTexture> fi_color[2];
    id<MTLTexture> fi_depth, fi_motion, fi_out; // Scene.fi_depth, Scene.fi_motion
    // MetalFX AA: a temporal scaler over the frame in linear light, fed
    // fi_depth and fi_motion. taa_hin is the frame as traced (RGBA16Float,
    // written by write_pixel), taa_hout the resolution at taa_scale times
    // its size, which taa_post filters down, tonemaps and dithers. taa_exp is
    // the exposure MetalFX is told, 1.0 -- the tonemapper takes radiance as
    // it is -- and taa_react its reactive mask, written by fi_gbuffer.
    id<MTLFXTemporalScaler> taa;
    id<MTLTexture> taa_hin, taa_hout, taa_exp, taa_react;
    id<MTLBuffer> taa_hold; // Scene.taa_hold: taa_post's quantization hysteresis
    // Moving bodies (mtl_dyn_frame): Scene.dyn_fade, one float per prims[]
    // entry, and Scene.dyn_proxy. dyn_on: this frame has any.
    id<MTLBuffer> dyn_fade, dyn_proxy, dyn_probe;
    size_t dyn_fade_cap;
    uint32_t dyn_proxy_n;
    int dyn_on;
    // Volumetric fog (msl/trace.h's fog_march, mtl_fog): the medium's
    // parameters as the host was told them, and the quarter-resolution
    // in-scatter buffer (rgb, transmittance) it is rendered into.
    id<MTLBuffer> fog_tex;
    id<MTLBuffer> fog_hist;  // Scene.fog_hist: two parity sets of fog texels
    int fog_w, fog_h;
    int fog_on, fog_attenuate;
    int fog_reset;  // one-shot: the fog history is invalid this frame
    int fog_res;
    uint32_t fog_frame;  // Scene.fog_frame: frames since the history reset
    float fog_density;
    float fog_albedo[3];
    float fog_g;
    int taa_scale;       // taa_hout's size over the frame's (RT_TAA_2X=0: 1)
    // Object motion: last frame's prims (binding 2) and instance records
    // (binding 15), copied at the end of every frame, and the per-pixel
    // world motion trace_main writes. mot_reset: the prims were reallocated
    // since the copy, so it is not this scene's.
    id<MTLBuffer> prev_prims, prev_inst, mot_buf;
    size_t mot_px;
    int mot_reset;
    // The prims or instance records were written since encode_prev last
    // copied them: until then last frame's copy still equals this frame's.
    int mot_dirty;
    int taa_on, taa_reset;
    int taa_post;        // kernel index of taa_post, dispatched after the scaler
    int gbuf_post;       // kernel index of gbuf_show, dispatched last (mtl_gbuf_view)
    int gbuf_view;       // Scene.gbuf_view; 0: gbuf_show does not run
    float taa_j[2];      // Scene.taa_jitter
    id<MTLBuffer> fi_read;
    int fi_output;       // binding index of the frame's RGBA8 output buffer
    int fi_w, fi_h;
    float fi_fov;        // vertical field of view in degrees (camera.FOVDeg)
    int fi_cur;
    int fi_on;           // this frame is interpolated against the last
    int fi_have_prev;    // fi_color[fi_cur ^ 1] holds last frame
    int fi_reset;
    int fi_valid;        // fi_read holds the frame the last commit produces
    float fi_dt;
    double gpu_ms;       // the last completed frame's GPU time
    // The clay face (mtl_clay): Scene.clay as the host was last told it,
    // copied into the scene buffer every frame. All zero (clay.on = 0) until
    // a scene with [clay_face] sets it.
    uint8_t clay[CLAY_BYTES];
    // The live portals' links and the cells' environments (mtl_portals):
    // Scene.portal_n onwards, copied into the scene buffer every frame. All
    // zero (no portals, no cells) for a scene without [[portal]].
    uint8_t portals[PORTAL_BYTES];

    // Per-pass GPU timing (mtl_pass_timing). While on, every kernel (or
    // overlapping pair) gets an encoder of its own with a timestamp at its
    // start and end -- Apple GPUs sample only at encoder boundaries. pass_*
    // describes the frame being encoded, done_* the last completed one.
    int pass_timing;
    id<MTLCounterSampleBuffer> pass_samples;
    double pass_ns_per_tick;
    int pass_n;
    int pass_k1[MAX_PASSES], pass_k2[MAX_PASSES];
    int done_n;
    int done_k1[MAX_PASSES], done_k2[MAX_PASSES];
    double done_start_ms[MAX_PASSES], done_ms[MAX_PASSES];
    double done_gpu_start; // the completed frame's GPUStartTime, host seconds

    // The pure pipelines' FEAT_* function constants: bit i is constant i + 1.
    uint32_t feat_mask;
    // Specialized rebuilds run on feat_queue, off the render thread: the
    // megakernel's pipelines take seconds to compile, and blocking a frame on
    // that froze the app. feat_target is the newest mask asked for; a finished
    // build waits in feat_ready until mtl_pure_frame swaps it in.
    dispatch_queue_t feat_queue;
    pthread_mutex_t feat_lock;
    uint32_t feat_target;
    int feat_have_ready;
    uint32_t feat_ready_mask;
    Kernel *feat_ready;   // n_kernels entries, only the pipeline fields used
};

static void set_err(char *err, int errn, NSString *s) {
    if (err && errn > 0) snprintf(err, errn, "%s", [s UTF8String]);
}

static id keep(id obj) {
    if (obj) CFRetain((__bridge CFTypeRef)obj);
    return obj;
}

int mtl_supported(void) {
    @autoreleasepool {
        id<MTLDevice> d = MTLCreateSystemDefaultDevice();
        return (d && [d supportsRaytracing]) ? 1 : 0;
    }
}

MTLBackend *mtl_new(const void *lib, size_t lib_len, char *err, int errn) {
    @autoreleasepool {
        MTLBackend *b = calloc(1, sizeof(MTLBackend));
        b->feat_mask = (1u << PURE_FEAT_COUNT) - 1u;
        // Diagnostics (pure.go syncFeatures): start on the forced set, so a
        // variant costs one pipeline compile, not two.
        const char *fm = getenv("RT_FEAT_MASK");
        if (fm) b->feat_mask = (uint32_t)strtoul(fm, NULL, 0);
        b->feat_target = b->feat_mask;
        pthread_mutex_init(&b->feat_lock, NULL);
        b->dev = keep(MTLCreateSystemDefaultDevice());
        if (!b->dev) { set_err(err, errn, @"no Metal device"); free(b); return NULL; }
        if (![b->dev supportsRaytracing]) {
            set_err(err, errn, @"device does not support raytracing");
            free(b); return NULL;
        }
        b->queue = keep([b->dev newCommandQueue]);
        NSError *e = nil;
        dispatch_data_t dd = dispatch_data_create(lib, lib_len, NULL,
                                                  DISPATCH_DATA_DESTRUCTOR_DEFAULT);
        b->lib = keep([b->dev newLibraryWithData:dd error:&e]);
        if (!b->lib) {
            set_err(err, errn, [NSString stringWithFormat:@"load library: %@", e]);
            free(b); return NULL;
        }
        return b;
    }
}

static void release_pure_pipes(Kernel *k);

void mtl_free(MTLBackend *b) {
    if (!b) return;
    mtl_wait(b, NULL, 0);
    if (b->pass_samples) CFRelease((__bridge CFTypeRef)b->pass_samples);
    if (b->aa_cache) CFRelease((__bridge CFTypeRef)b->aa_cache);
    if (b->feat_queue) {
        // A specialized build still running reads b->kernels and stores into
        // b->feat_ready: mark anything queued stale, then wait out the one in
        // progress. Freeing under it crashed the test run.
        pthread_mutex_lock(&b->feat_lock);
        b->feat_target = ~0u;
        pthread_mutex_unlock(&b->feat_lock);
        dispatch_sync(b->feat_queue, ^{});
        if (b->feat_have_ready) {
            for (int i = 0; i < b->n_kernels; i++) release_pure_pipes(&b->feat_ready[i]);
            free(b->feat_ready);
        }
    }
    @autoreleasepool {
        for (int i = 0; i < MAX_BUFFERS; i++)
            if (b->buffers[i]) CFRelease((__bridge CFTypeRef)b->buffers[i]);
        for (int i = 0; i < b->n_kernels; i++) {
            Kernel *k = &b->kernels[i];
            if (k->pipe) CFRelease((__bridge CFTypeRef)k->pipe);
            if (k->geom_table) CFRelease((__bridge CFTypeRef)k->geom_table);
            if (k->block_table) CFRelease((__bridge CFTypeRef)k->block_table);
            if (k->handle) CFRelease((__bridge CFTypeRef)k->handle);
        }
        for (int i = 0; i < b->n_geom; i++) {
            if (b->geom[i].as) CFRelease((__bridge CFTypeRef)b->geom[i].as);
            if (b->geom[i].boxes) CFRelease((__bridge CFTypeRef)b->geom[i].boxes);
            if (b->geom[i].pdata) CFRelease((__bridge CFTypeRef)b->geom[i].pdata);
        }
        for (int i = 0; i < b->n_blocker; i++) {
            if (b->block[i].as) CFRelease((__bridge CFTypeRef)b->block[i].as);
            if (b->block[i].boxes) CFRelease((__bridge CFTypeRef)b->block[i].boxes);
            if (b->block[i].pdata) CFRelease((__bridge CFTypeRef)b->block[i].pdata);
        }
        if (b->inst_desc) CFRelease((__bridge CFTypeRef)b->inst_desc);
        if (b->geom_tlas) CFRelease((__bridge CFTypeRef)b->geom_tlas);
        if (b->block_tlas) CFRelease((__bridge CFTypeRef)b->block_tlas);
        if (b->refit_scratch) CFRelease((__bridge CFTypeRef)b->refit_scratch);
        if (b->scene) CFRelease((__bridge CFTypeRef)b->scene);
        if (b->fx_quarter) CFRelease((__bridge CFTypeRef)b->fx_quarter);
        for (int i = 0; i < 8; i++)
            if (b->fx_q[i]) CFRelease((__bridge CFTypeRef)b->fx_q[i]);
        if (b->fx_q_reactive) CFRelease((__bridge CFTypeRef)b->fx_q_reactive);
        if (b->fi) CFRelease((__bridge CFTypeRef)b->fi);
        for (int i = 0; i < 2; i++)
            if (b->fi_color[i]) CFRelease((__bridge CFTypeRef)b->fi_color[i]);
        if (b->fi_depth) CFRelease((__bridge CFTypeRef)b->fi_depth);
        if (b->fi_motion) CFRelease((__bridge CFTypeRef)b->fi_motion);
        if (b->fi_out) CFRelease((__bridge CFTypeRef)b->fi_out);
        if (b->fi_read) CFRelease((__bridge CFTypeRef)b->fi_read);
        if (b->taa) CFRelease((__bridge CFTypeRef)b->taa);
        if (b->taa_hin) CFRelease((__bridge CFTypeRef)b->taa_hin);
        if (b->taa_hout) CFRelease((__bridge CFTypeRef)b->taa_hout);
        if (b->taa_exp) CFRelease((__bridge CFTypeRef)b->taa_exp);
        if (b->taa_react) CFRelease((__bridge CFTypeRef)b->taa_react);
        if (b->prev_prims) CFRelease((__bridge CFTypeRef)b->prev_prims);
        if (b->prev_inst) CFRelease((__bridge CFTypeRef)b->prev_inst);
        if (b->mot_buf) CFRelease((__bridge CFTypeRef)b->mot_buf);
        if (b->fxq_grad) CFRelease((__bridge CFTypeRef)b->fxq_grad);
        if (b->fxq_rep) CFRelease((__bridge CFTypeRef)b->fxq_rep);
        if (b->fx_mov) CFRelease((__bridge CFTypeRef)b->fx_mov);
        for (int i = 0; i < 8; i++)
            if (b->fx_m[i]) CFRelease((__bridge CFTypeRef)b->fx_m[i]);
        if (b->fx_m_reactive) CFRelease((__bridge CFTypeRef)b->fx_m_reactive);
        if (b->fxq_pair) CFRelease((__bridge CFTypeRef)b->fxq_pair);
        if (b->taa_hold) CFRelease((__bridge CFTypeRef)b->taa_hold);
        if (b->dyn_fade) CFRelease((__bridge CFTypeRef)b->dyn_fade);
        if (b->dyn_proxy) CFRelease((__bridge CFTypeRef)b->dyn_proxy);
        if (b->dyn_probe) CFRelease((__bridge CFTypeRef)b->dyn_probe);
        if (b->fog_tex) CFRelease((__bridge CFTypeRef)b->fog_tex);
        if (b->fog_hist) CFRelease((__bridge CFTypeRef)b->fog_hist);
        if (b->fxq_hist) CFRelease((__bridge CFTypeRef)b->fxq_hist);
        for (int i = 0; i < 5; i++)
            if (b->sf[i]) CFRelease((__bridge CFTypeRef)b->sf[i]);
        if (b->floral) CFRelease((__bridge CFTypeRef)b->floral);
        if (b->sq) CFRelease((__bridge CFTypeRef)b->sq);
        if (b->sq_n) CFRelease((__bridge CFTypeRef)b->sq_n);
        if (b->sv_slot) CFRelease((__bridge CFTypeRef)b->sv_slot);
        if (b->sv_geo) CFRelease((__bridge CFTypeRef)b->sv_geo);
        id gi[] = { b->gi_res, b->gi_surf, b->gi_tmp, b->gi_pair, b->gi_dup, b->gi_ptex };
        for (int i = 0; i < 6; i++)
            if (gi[i]) CFRelease((__bridge CFTypeRef)gi[i]);
        if (b->lib) CFRelease((__bridge CFTypeRef)b->lib);
        if (b->queue) CFRelease((__bridge CFTypeRef)b->queue);
        if (b->dev) CFRelease((__bridge CFTypeRef)b->dev);
        free(b);
    }
}

int mtl_alloc(MTLBackend *b, int binding, size_t size) {
    if (binding < 0 || binding >= MAX_BUFFERS) return 0;
    // New prims or instances: last frame's copy is not this scene's.
    if (binding == 2 || binding == 15) b->mot_reset = b->mot_dirty = 1;
    @autoreleasepool {
        if (b->buffers[binding]) CFRelease((__bridge CFTypeRef)b->buffers[binding]);
        b->buffers[binding] = keep([b->dev newBufferWithLength:(size ? size : 16)
                                                      options:MTLResourceStorageModeShared]);
        if (!b->buffers[binding]) return 0;
        memset([b->buffers[binding] contents], 0, size ? size : 16);
        return 1;
    }
}

int mtl_write(MTLBackend *b, int binding, const void *data, size_t len) {
    if (binding < 0 || binding >= MAX_BUFFERS || !b->buffers[binding]) return 0;
    if (len > [b->buffers[binding] length]) return 0;
    memcpy([b->buffers[binding] contents], data, len);
    if (binding == 2 || binding == 15) b->mot_dirty = 1;
    return 1;
}

int mtl_write_at(MTLBackend *b, int binding, size_t off, const void *data, size_t len) {
    if (binding < 0 || binding >= MAX_BUFFERS || !b->buffers[binding]) return 0;
    if (off + len > [b->buffers[binding] length]) return 0;
    memcpy((char *)[b->buffers[binding] contents] + off, data, len);
    if (binding == 2 || binding == 15) b->mot_dirty = 1;
    return 1;
}

int mtl_zero(MTLBackend *b, int binding, size_t len) {
    if (binding < 0 || binding >= MAX_BUFFERS || !b->buffers[binding]) return 0;
    if (len > [b->buffers[binding] length]) len = [b->buffers[binding] length];
    memset([b->buffers[binding] contents], 0, len);
    if (binding == 2 || binding == 15) b->mot_dirty = 1;
    return 1;
}

int mtl_read(MTLBackend *b, int binding, void *dst, size_t len) {
    if (binding < 0 || binding >= MAX_BUFFERS || !b->buffers[binding]) return 0;
    if (len > [b->buffers[binding] length]) return 0;
    memcpy(dst, [b->buffers[binding] contents], len);
    return 1;
}

int mtl_accel_begin(MTLBackend *b, int n_geom, int n_blocker, int n_inst) {
    if (n_geom > MAX_BLAS || n_blocker > MAX_BLAS) return 0;
    @autoreleasepool {
        for (int i = 0; i < b->n_geom; i++) {
            if (b->geom[i].as) CFRelease((__bridge CFTypeRef)b->geom[i].as);
            if (b->geom[i].boxes) CFRelease((__bridge CFTypeRef)b->geom[i].boxes);
            if (b->geom[i].pdata) CFRelease((__bridge CFTypeRef)b->geom[i].pdata);
        }
        for (int i = 0; i < b->n_blocker; i++) {
            if (b->block[i].as) CFRelease((__bridge CFTypeRef)b->block[i].as);
            if (b->block[i].boxes) CFRelease((__bridge CFTypeRef)b->block[i].boxes);
            if (b->block[i].pdata) CFRelease((__bridge CFTypeRef)b->block[i].pdata);
        }
        memset(b->geom, 0, sizeof(b->geom));
        memset(b->block, 0, sizeof(b->block));
        b->n_geom = n_geom; b->n_blocker = n_blocker; b->n_inst = n_inst;
        b->inst_written = 0;
        if (b->inst_desc) CFRelease((__bridge CFTypeRef)b->inst_desc);
        size_t sz = sizeof(MTLAccelerationStructureInstanceDescriptor) * (size_t)(n_inst ? n_inst : 1);
        b->inst_desc = keep([b->dev newBufferWithLength:sz options:MTLResourceStorageModeShared]);
        return b->inst_desc != nil;
    }
}

// bounds is count * 6 floats; gidx carries absolute prims[]/blockers[] indices,
// which ride in the structure as primitive data because a bounding box
// intersection function may not read instance_id: two words a leaf, the index
// and the placement (msl/bvh_decl.h).
int mtl_accel_blas(MTLBackend *b, int blocker, int slot, const float *bounds,
                   const uint32_t *gidx, int count) {
    if (slot < 0 || slot >= MAX_BLAS) return 0;
    Blas *dst = blocker ? &b->block[slot] : &b->geom[slot];
    @autoreleasepool {
        int n = count > 0 ? count : 1;
        if (!dst->boxes || dst->count != count) {
            if (dst->boxes) CFRelease((__bridge CFTypeRef)dst->boxes);
            if (dst->pdata) CFRelease((__bridge CFTypeRef)dst->pdata);
            dst->boxes = keep([b->dev newBufferWithLength:sizeof(MTLAxisAlignedBoundingBox) * n
                                                  options:MTLResourceStorageModeShared]);
            dst->pdata = keep([b->dev newBufferWithLength:2 * sizeof(uint32_t) * n
                                                  options:MTLResourceStorageModeShared]);
            if (!dst->boxes || !dst->pdata) return 0;
        }
        MTLAxisAlignedBoundingBox *bb = (MTLAxisAlignedBoundingBox *)[dst->boxes contents];
        uint32_t *pd = (uint32_t *)[dst->pdata contents];
        for (int i = 0; i < count; i++) {
            bb[i].min = (MTLPackedFloat3){ bounds[i*6+0], bounds[i*6+1], bounds[i*6+2] };
            bb[i].max = (MTLPackedFloat3){ bounds[i*6+3], bounds[i*6+4], bounds[i*6+5] };
            pd[i*2+0] = gidx[i*2+0];
            pd[i*2+1] = gidx[i*2+1];
        }
        dst->count = count;
        return 1;
    }
}

// xf12 is object->world, three rows of four. MTLPackedFloat4x3 is four columns
// of three, so this transposes; getting it backwards places every instance at
// the inverse of where it belongs.
int mtl_accel_instance(MTLBackend *b, const float *xf12, uint32_t blas, uint32_t mask) {
    if (b->inst_written >= b->n_inst) return 0;
    MTLAccelerationStructureInstanceDescriptor *d =
        (MTLAccelerationStructureInstanceDescriptor *)[b->inst_desc contents];
    d += b->inst_written;
    for (int c = 0; c < 4; c++)
        for (int r = 0; r < 3; r++)
            d->transformationMatrix.columns[c].elements[r] = xf12[r*4+c];
    // Not opaque: an opaque bounding box skips the intersection function, which
    // is the entire mechanism for procedural primitives.
    d->options = MTLAccelerationStructureInstanceOptionNone;
    d->mask = mask;
    d->intersectionFunctionTableOffset = 0;
    d->accelerationStructureIndex = blas;
    b->inst_written++;
    return 1;
}

static MTLPrimitiveAccelerationStructureDescriptor *bbox_desc(Blas *bl) {
    MTLAccelerationStructureBoundingBoxGeometryDescriptor *g =
        [MTLAccelerationStructureBoundingBoxGeometryDescriptor descriptor];
    g.boundingBoxBuffer = bl->boxes;
    g.boundingBoxCount = bl->count;
    g.primitiveDataBuffer = bl->pdata;
    g.primitiveDataStride = 2 * sizeof(uint32_t);
    g.primitiveDataElementSize = 2 * sizeof(uint32_t);
    g.opaque = NO;
    MTLPrimitiveAccelerationStructureDescriptor *d =
        [MTLPrimitiveAccelerationStructureDescriptor descriptor];
    // Refit is only legal on a structure *built* for it. Without this flag the
    // build succeeds, the refit is accepted, and the GPU then runs until the
    // watchdog kills the command buffer -- which on this machine took the whole
    // window server down with it. The header is explicit: "Enable refitting for
    // this acceleration structure. Note that this may reduce acceleration
    // structure quality."
    d.usage = MTLAccelerationStructureUsageRefit;
    d.geometryDescriptors = @[g];
    return d;
}

static MTLInstanceAccelerationStructureDescriptor *inst_desc(MTLBackend *b, NSArray *blases) {
    MTLInstanceAccelerationStructureDescriptor *d =
        [MTLInstanceAccelerationStructureDescriptor descriptor];
    d.usage = MTLAccelerationStructureUsageRefit;
    d.instanceDescriptorType = MTLAccelerationStructureInstanceDescriptorTypeDefault;
    d.instanceDescriptorStride = sizeof(MTLAccelerationStructureInstanceDescriptor);
    d.instancedAccelerationStructures = blases;
    d.instanceCount = b->inst_written;
    d.instanceDescriptorBuffer = b->inst_desc;
    return d;
}

static id<MTLAccelerationStructure> build_one(MTLBackend *b, MTLAccelerationStructureDescriptor *desc) {
    MTLAccelerationStructureSizes sz = [b->dev accelerationStructureSizesWithDescriptor:desc];
    id<MTLAccelerationStructure> as = [b->dev newAccelerationStructureWithSize:sz.accelerationStructureSize];
    id<MTLBuffer> scratch = [b->dev newBufferWithLength:(sz.buildScratchBufferSize ? sz.buildScratchBufferSize : 16)
                                                options:MTLResourceStorageModePrivate];
    id<MTLCommandBuffer> cb = [b->queue commandBuffer];
    id<MTLAccelerationStructureCommandEncoder> enc = [cb accelerationStructureCommandEncoder];
    [enc buildAccelerationStructure:as descriptor:desc scratchBuffer:scratch scratchBufferOffset:0];
    [enc endEncoding];
    [cb commit];
    [cb waitUntilCompleted];
    if ([cb error]) return nil;
    return keep(as);
}

int mtl_accel_build(MTLBackend *b, char *err, int errn) {
    @autoreleasepool {
        NSMutableArray *g = [NSMutableArray array], *bl = [NSMutableArray array];
        for (int i = 0; i < b->n_geom; i++) {
            if (b->geom[i].as) CFRelease((__bridge CFTypeRef)b->geom[i].as);
            b->geom[i].as = build_one(b, bbox_desc(&b->geom[i]));
            if (!b->geom[i].as) { set_err(err, errn, @"geometry BLAS build failed"); return 0; }
            [g addObject:b->geom[i].as];
        }
        for (int i = 0; i < b->n_blocker; i++) {
            if (b->block[i].as) CFRelease((__bridge CFTypeRef)b->block[i].as);
            b->block[i].as = build_one(b, bbox_desc(&b->block[i]));
            if (!b->block[i].as) { set_err(err, errn, @"blocker BLAS build failed"); return 0; }
            [bl addObject:b->block[i].as];
        }
        if (b->geom_tlas) CFRelease((__bridge CFTypeRef)b->geom_tlas);
        if (b->block_tlas) CFRelease((__bridge CFTypeRef)b->block_tlas);
        b->geom_tlas = b->block_tlas = nil;
        if (b->n_inst == 0) return 1; // one structure of each, traced directly
        b->geom_tlas = build_one(b, inst_desc(b, g));
        b->block_tlas = build_one(b, inst_desc(b, bl));
        if (!b->geom_tlas || !b->block_tlas) { set_err(err, errn, @"TLAS build failed"); return 0; }
        return 1;
    }
}

// mtl_accel_refit updates bounds in place, keeping topology -- the analogue of
// bvh_refit.go, and the same trade: cheap, and it degrades as geometry moves
// away from where the tree was built. The caller decides when a rebuild is due.
// mtl_accel_refit updates bounds in place, keeping topology -- the analogue of
// bvh_refit.go, and the same trade: cheap, and it degrades as geometry moves
// away from where the tree was built. The caller decides when a rebuild is due.
//
// Two things here are not optional, and getting either wrong wedges the GPU
// until the watchdog kills the command buffer (which surfaces as
// kIOGPUCommandBufferCallbackErrorImpactingInteractivity, and as a beachball):
//
//   - Every refit in flight needs its *own* scratch. Refits encoded together
//     may run concurrently, and one shared buffer means they overwrite each
//     other's working memory.
//   - The top level must be refit after the bottom level has finished, because
//     its bounds are derived from theirs. Separate encoders give that ordering;
//     commands within one encoder do not.
#define REFIT_SCRATCH_ALIGN 256

static size_t refit_need(MTLBackend *b, MTLAccelerationStructureDescriptor *d) {
    size_t n = [b->dev accelerationStructureSizesWithDescriptor:d].refitScratchBufferSize;
    if (n == 0) n = REFIT_SCRATCH_ALIGN;
    return (n + REFIT_SCRATCH_ALIGN - 1) / REFIT_SCRATCH_ALIGN * REFIT_SCRATCH_ALIGN;
}

int mtl_accel_refit(MTLBackend *b, char *err, int errn) {
    @autoreleasepool {
        if (!b->geom_tlas || !b->block_tlas) { set_err(err, errn, @"refit before build"); return 0; }
        NSMutableArray *g = [NSMutableArray array], *bl = [NSMutableArray array];
        for (int i = 0; i < b->n_geom; i++) [g addObject:b->geom[i].as];
        for (int i = 0; i < b->n_blocker; i++) [bl addObject:b->block[i].as];

        // Lay every concurrent refit out at its own offset in one buffer.
        size_t total = 0;
        size_t goff[MAX_BLAS], boff[MAX_BLAS];
        for (int i = 0; i < b->n_geom; i++) {
            goff[i] = total; total += refit_need(b, bbox_desc(&b->geom[i]));
        }
        for (int i = 0; i < b->n_blocker; i++) {
            boff[i] = total; total += refit_need(b, bbox_desc(&b->block[i]));
        }
        size_t tg_off = total; total += refit_need(b, inst_desc(b, g));
        size_t tb_off = total; total += refit_need(b, inst_desc(b, bl));

        if (total > b->refit_scratch_len) {
            if (b->refit_scratch) CFRelease((__bridge CFTypeRef)b->refit_scratch);
            b->refit_scratch = keep([b->dev newBufferWithLength:total
                                                       options:MTLResourceStorageModePrivate]);
            b->refit_scratch_len = total;
        }
        if (getenv("RT_METAL_REFIT_TRACE"))
            fprintf(stderr, "  refit: %d+%d blas, scratch=%zu\n", b->n_geom, b->n_blocker, total);

        const char *only = getenv("RT_METAL_REFIT_ONLY");
        int do_bot = !only || strcmp(only, "tlas") != 0;
        int do_top = !only || strcmp(only, "blas") != 0;
        id<MTLCommandBuffer> cb = [b->queue commandBuffer];
        id<MTLAccelerationStructureCommandEncoder> bot = [cb accelerationStructureCommandEncoder];
        if (do_bot)
        for (int i = 0; i < b->n_geom; i++)
            [bot refitAccelerationStructure:b->geom[i].as descriptor:bbox_desc(&b->geom[i])
                                destination:nil scratchBuffer:b->refit_scratch
                        scratchBufferOffset:goff[i]];
        if (do_bot)
        for (int i = 0; i < b->n_blocker; i++)
            [bot refitAccelerationStructure:b->block[i].as descriptor:bbox_desc(&b->block[i])
                                destination:nil scratchBuffer:b->refit_scratch
                        scratchBufferOffset:boff[i]];
        [bot endEncoding];

        id<MTLAccelerationStructureCommandEncoder> top = [cb accelerationStructureCommandEncoder];
        if (do_top) {
        [top refitAccelerationStructure:b->geom_tlas descriptor:inst_desc(b, g)
                            destination:nil scratchBuffer:b->refit_scratch
                    scratchBufferOffset:tg_off];
        [top refitAccelerationStructure:b->block_tlas descriptor:inst_desc(b, bl)
                            destination:nil scratchBuffer:b->refit_scratch
                    scratchBufferOffset:tb_off];
        }
        [top endEncoding];

        [cb commit];
        [cb waitUntilCompleted];
        if ([cb error]) {
            set_err(err, errn, [NSString stringWithFormat:@"refit: %@", [cb error]]);
            return 0;
        }
        return 1;
    }
}

void mtl_accel_move(MTLBackend *b, int blocker, int at, const float *box) {
    Blas *bl = blocker ? &b->block[0] : &b->geom[0];
    if (at < 0 || at >= bl->count) return;
    MTLAxisAlignedBoundingBox *bb = (MTLAxisAlignedBoundingBox *)[bl->boxes contents];
    bb[at].min = (MTLPackedFloat3){ box[0], box[1], box[2] };
    bb[at].max = (MTLPackedFloat3){ box[3], box[4], box[5] };
}

// No wait. This runs every frame something moves, and waiting put a whole GPU
// round trip on the CPU's critical path: the frame cannot be packed while the
// previous one is in flight, so every stalled microsecond lands on the frame
// time. The frame's own command buffer goes to this same queue after this one,
// and the structures are hazard-tracked, so it reads the result. A GPU error is
// kept for the next update to report (the caller fails the frame). The command
// buffer keeps a replaced structure and the scratch alive until the GPU is
// done with them. Each refit has its own scratch, as mtl_accel_refit's.
int mtl_accel_update(MTLBackend *b, int rebuild, char *err, int errn) {
    @autoreleasepool {
        if (__atomic_exchange_n(&b->refit_failed, 0, __ATOMIC_ACQ_REL)) {
            set_err(err, errn, @"accel update: the previous one failed on the GPU");
            return 0;
        }
        Blas *bl[2] = { &b->geom[0], &b->block[0] };
        if (b->n_geom < 1 || b->n_blocker < 1 || !bl[0]->as || !bl[1]->as) {
            set_err(err, errn, @"accel update before build"); return 0;
        }
        id<MTLCommandBuffer> cb = [b->queue commandBuffer];
        id<MTLAccelerationStructureCommandEncoder> enc = [cb accelerationStructureCommandEncoder];
        if (rebuild) {
            for (int i = 0; i < 2; i++) {
                MTLPrimitiveAccelerationStructureDescriptor *d = bbox_desc(bl[i]);
                MTLAccelerationStructureSizes sz = [b->dev accelerationStructureSizesWithDescriptor:d];
                id<MTLAccelerationStructure> as = [b->dev newAccelerationStructureWithSize:sz.accelerationStructureSize];
                id<MTLBuffer> scratch = [b->dev newBufferWithLength:(sz.buildScratchBufferSize ? sz.buildScratchBufferSize : 16)
                                                            options:MTLResourceStorageModePrivate];
                if (!as || !scratch) { [enc endEncoding]; set_err(err, errn, @"accel update: out of memory"); return 0; }
                [enc buildAccelerationStructure:as descriptor:d scratchBuffer:scratch scratchBufferOffset:0];
                CFRelease((__bridge CFTypeRef)bl[i]->as);
                bl[i]->as = keep(as);
            }
        } else {
            size_t go = 0, bo = refit_need(b, bbox_desc(bl[0]));
            size_t total = bo + refit_need(b, bbox_desc(bl[1]));
            if (total > b->refit_scratch_len) {
                if (b->refit_scratch) CFRelease((__bridge CFTypeRef)b->refit_scratch);
                b->refit_scratch = keep([b->dev newBufferWithLength:total options:MTLResourceStorageModePrivate]);
                b->refit_scratch_len = total;
            }
            [enc refitAccelerationStructure:bl[0]->as descriptor:bbox_desc(bl[0])
                                destination:nil scratchBuffer:b->refit_scratch scratchBufferOffset:go];
            [enc refitAccelerationStructure:bl[1]->as descriptor:bbox_desc(bl[1])
                                destination:nil scratchBuffer:b->refit_scratch scratchBufferOffset:bo];
        }
        [enc endEncoding];
        MTLBackend *bk = b;
        [cb addCompletedHandler:^(id<MTLCommandBuffer> done) {
            if ([done error]) __atomic_store_n(&bk->refit_failed, 1, __ATOMIC_RELEASE);
        }];
        [cb commit];
        return 1;
    }
}

void mtl_accel_frame(MTLBackend *b, const float *rows9) {
    memset(b->accel_frame, 0, sizeof(b->accel_frame));
    if (!rows9) return;
    for (int r = 0; r < 3; r++) memcpy(&b->accel_frame[4 * r], &rows9[3 * r], 12);
    b->accel_frame[3] = 1.0f; // Scene.accel_rot[0].w: rotated
}

int mtl_kernel(MTLBackend *b, const char *name, const int *map, int nmap,
               int tx, int ty, int indirect, const int *tg_bytes, int n_tg,
               int traces, int prims_b, int blockers_b, int holes_b,
               int sizes_b, int rt_handle_idx, char *err, int errn) {
    @autoreleasepool {
        if (b->n_kernels >= MAX_KERNELS) { set_err(err, errn, @"too many kernels"); return 0; }
        NSError *e = nil;
        id<MTLFunction> kf = [b->lib newFunctionWithName:[NSString stringWithUTF8String:name]];
        if (!kf) { set_err(err, errn, [NSString stringWithFormat:@"no kernel %s", name]); return 0; }
        id<MTLFunction> pf = traces ? [b->lib newFunctionWithName:@"prim_isect"] : nil;
        id<MTLFunction> bf = traces ? [b->lib newFunctionWithName:@"blocker_isect"] : nil;

        MTLComputePipelineDescriptor *pd = [[MTLComputePipelineDescriptor alloc] init];
        pd.computeFunction = kf;
        if (pf && bf) {
            MTLLinkedFunctions *lf = [MTLLinkedFunctions linkedFunctions];
            lf.functions = @[pf, bf];
            pd.linkedFunctions = lf;
        }
        id<MTLComputePipelineState> ps =
            [b->dev newComputePipelineStateWithDescriptor:pd options:MTLPipelineOptionNone
                                               reflection:nil error:&e];
        if (!ps) { set_err(err, errn, [NSString stringWithFormat:@"pipeline %s: %@", name, e]); return 0; }

        Kernel *k = &b->kernels[b->n_kernels++];
        k->pipe = keep(ps); k->nmap = nmap; k->tx = tx; k->ty = ty; k->indirect = indirect;
        for (int i = 0; i < MAX_BUFFERS; i++) k->map[i] = -2;
        for (int i = 0; i < nmap && i < MAX_BUFFERS; i++) k->map[i] = map[i];
        k->n_tg = n_tg > 8 ? 8 : n_tg;
        for (int i = 0; i < k->n_tg; i++) k->tg_bytes[i] = tg_bytes[i];

        if (pf && bf) {
            MTLIntersectionFunctionTableDescriptor *td =
                [MTLIntersectionFunctionTableDescriptor intersectionFunctionTableDescriptor];
            td.functionCount = 1;
            k->geom_table = keep([ps newIntersectionFunctionTableWithDescriptor:td]);
            k->block_table = keep([ps newIntersectionFunctionTableWithDescriptor:td]);
            id<MTLFunctionHandle> ph = [ps functionHandleWithFunction:pf];
            id<MTLFunctionHandle> bh = [ps functionHandleWithFunction:bf];
            if (!ph || !bh) { set_err(err, errn, @"intersection function not linked"); return 0; }
            [k->geom_table setFunction:ph atIndex:0];
            [k->block_table setFunction:bh atIndex:0];
            [k->geom_table setBuffer:b->buffers[prims_b] offset:0 atIndex:0];
            [k->geom_table setBuffer:b->buffers[holes_b] offset:0 atIndex:1];
            [k->geom_table setBuffer:b->buffers[sizes_b] offset:0 atIndex:2];
            [k->block_table setBuffer:b->buffers[blockers_b] offset:0 atIndex:0];
            [k->block_table setBuffer:b->buffers[holes_b] offset:0 atIndex:1];
            [k->block_table setBuffer:b->buffers[sizes_b] offset:0 atIndex:2];

            id<MTLArgumentEncoder> ae = [kf newArgumentEncoderWithBufferIndex:rt_handle_idx];
            if (!ae) { set_err(err, errn, @"no argument encoder for rt_handle"); return 0; }
            k->handle = keep([b->dev newBufferWithLength:[ae encodedLength]
                                                 options:MTLResourceStorageModeShared]);
            k->rt_handle_idx = rt_handle_idx;
        }
        return 1;
    }
}

// The acceleration structures are rebuilt between frames, so the argument
// buffer's resource IDs have to be refreshed before each frame rather than
// written once at kernel creation.
static void refresh_handles(MTLBackend *b) {
    @autoreleasepool {
        for (int i = 0; i < b->n_kernels; i++) {
            Kernel *k = &b->kernels[i];
            if (!k->handle) continue;
            id<MTLFunction> kf = nil; // encoder is cheap to recreate from the pipeline's function
            (void)kf;
            uint64_t *h = (uint64_t *)[k->handle contents];
            MTLResourceID g = [b->geom_tlas gpuResourceID];
            MTLResourceID bl = [b->block_tlas gpuResourceID];
            MTLResourceID gt = [k->geom_table gpuResourceID];
            MTLResourceID bt = [k->block_table gpuResourceID];
            memcpy(&h[0], &g, 8);
            memcpy(&h[1], &bl, 8);
            memcpy(&h[2], &gt, 8);
            memcpy(&h[3], &bt, 8);
        }
    }
}

static void bind_kernel(MTLBackend *b, id<MTLComputeCommandEncoder> enc, Kernel *k) {
    [enc setComputePipelineState:k->pipe];
    if (k->pure) {
        [enc setBuffer:b->scene offset:0 atIndex:0];
        if (k->handle) [enc setBuffer:k->handle offset:0 atIndex:1];
        return;
    }
    for (int i = 0; i < k->nmap; i++) {
        int bi = k->map[i];
        if (bi >= 0 && bi < MAX_BUFFERS && b->buffers[bi])
            [enc setBuffer:b->buffers[bi] offset:0 atIndex:i];
    }
    if (k->handle) [enc setBuffer:k->handle offset:0 atIndex:k->rt_handle_idx];
    // Threadgroup memory is not allocated by declaring it; unsized, every
    // shared read returns zero and the kernel fails silently.
    for (int i = 0; i < k->n_tg; i++)
        [enc setThreadgroupMemoryLength:(k->tg_bytes[i] < 16 ? 16 : k->tg_bytes[i]) atIndex:i];
}

static void make_resident(MTLBackend *b, id<MTLComputeCommandEncoder> enc) {
    if (b->geom_tlas) [enc useResource:b->geom_tlas usage:MTLResourceUsageRead];
    if (b->block_tlas) [enc useResource:b->block_tlas usage:MTLResourceUsageRead];
    for (int i = 0; i < b->n_kernels; i++) {
        if (b->kernels[i].geom_table) [enc useResource:b->kernels[i].geom_table usage:MTLResourceUsageRead];
        if (b->kernels[i].block_table) [enc useResource:b->kernels[i].block_table usage:MTLResourceUsageRead];
    }
    for (int i = 0; i < b->n_geom; i++) {
        [enc useResource:b->geom[i].as usage:MTLResourceUsageRead];
        [enc useResource:b->geom[i].pdata usage:MTLResourceUsageRead];
    }
    for (int i = 0; i < b->n_blocker; i++) {
        [enc useResource:b->block[i].as usage:MTLResourceUsageRead];
        [enc useResource:b->block[i].pdata usage:MTLResourceUsageRead];
    }
    for (int i = 0; i < MAX_BUFFERS; i++)
        if (b->buffers[i])
            [enc useResource:b->buffers[i] usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    // Reached only through the scene argument buffer, so never bound directly.
    if (b->fx_q_reactive)
        [enc useResource:b->fx_q_reactive usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    for (int i = 0; i < 8; i++)
        if (b->fx_q[i])
            [enc useResource:b->fx_q[i] usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fi_depth)
        [enc useResource:b->fi_depth usage:MTLResourceUsageWrite];
    if (b->fxq_grad)
        [enc useResource:b->fxq_grad usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fxq_rep) [enc useResource:b->fxq_rep usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    for (int i = 0; i < 8; i++)
        if (b->fx_m[i]) [enc useResource:b->fx_m[i] usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fx_m_reactive) [enc useResource:b->fx_m_reactive usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fxq_pair) [enc useResource:b->fxq_pair usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->taa_hold) [enc useResource:b->taa_hold usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->dyn_fade) [enc useResource:b->dyn_fade usage:MTLResourceUsageRead];
    if (b->dyn_proxy) [enc useResource:b->dyn_proxy usage:MTLResourceUsageRead];
    if (b->dyn_probe) [enc useResource:b->dyn_probe usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fog_tex) [enc useResource:b->fog_tex usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fog_hist) [enc useResource:b->fog_hist usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fxq_hist)
        [enc useResource:b->fxq_hist usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    for (int i = 0; i < 5; i++)
        if (b->sf[i]) [enc useResource:b->sf[i] usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->floral) [enc useResource:b->floral usage:MTLResourceUsageRead];
    if (b->sq) [enc useResource:b->sq usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->sq_n) [enc useResource:b->sq_n usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->sv_slot) [enc useResource:b->sv_slot usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->sv_geo) [enc useResource:b->sv_geo usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->aa_cache) [enc useResource:b->aa_cache usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    id<MTLBuffer> gi[] = { b->gi_res, b->gi_surf, b->gi_tmp, b->gi_pair, b->gi_dup, b->gi_ptex };
    for (int i = 0; i < 6; i++)
        if (gi[i]) [enc useResource:gi[i] usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fi_motion)
        [enc useResource:b->fi_motion usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->taa_hin) [enc useResource:b->taa_hin usage:MTLResourceUsageWrite];
    if (b->taa_hout) [enc useResource:b->taa_hout usage:MTLResourceUsageRead];
    if (b->taa_react) [enc useResource:b->taa_react usage:MTLResourceUsageWrite];
    if (b->prev_prims) [enc useResource:b->prev_prims usage:MTLResourceUsageRead];
    if (b->prev_inst) [enc useResource:b->prev_inst usage:MTLResourceUsageRead];
    if (b->mot_buf) [enc useResource:b->mot_buf usage:MTLResourceUsageRead | MTLResourceUsageWrite];
}

// encode_fi interpolates between last frame and this one, after the chain has
// finished writing this one's output buffer.
static void encode_fi(MTLBackend *b, id<MTLCommandBuffer> cb) {
    const int w = b->fi_w, h = b->fi_h;
    id<MTLTexture> cur = b->fi_color[b->fi_cur];
    id<MTLBlitCommandEncoder> bl = [cb blitCommandEncoder];
    [bl copyFromBuffer:b->buffers[b->fi_output] sourceOffset:0 sourceBytesPerRow:w * 4
        sourceBytesPerImage:(NSUInteger)w * h * 4 sourceSize:MTLSizeMake(w, h, 1)
                 toTexture:cur destinationSlice:0 destinationLevel:0 destinationOrigin:MTLOriginMake(0, 0, 0)];
    [bl endEncoding];
    b->fi_valid = 0;
    if (b->fi_have_prev) {
        id<MTLFXFrameInterpolator> f = b->fi;
        f.colorTexture = cur;
        f.prevColorTexture = b->fi_color[b->fi_cur ^ 1];
        f.depthTexture = b->fi_depth;
        f.motionTexture = b->fi_motion;
        f.outputTexture = b->fi_out;
        f.motionVectorScaleX = 1.0f;
        f.motionVectorScaleY = 1.0f;
        f.deltaTime = b->fi_dt;
        f.nearPlane = 0.05f;   // FX_NEAR / FX_FAR in msl/scene.h
        f.farPlane = 4000.0f;
        f.fieldOfView = b->fi_fov; // camera.FOVDeg, vertical
        f.aspectRatio = (float)w / (float)h;
        f.jitterOffsetX = 0.0f;
        f.jitterOffsetY = 0.0f;
        f.depthReversed = YES;
        f.shouldResetHistory = b->fi_reset ? YES : NO;
        [f encodeToCommandBuffer:cb];
        b->fi_reset = 0;
        id<MTLBlitCommandEncoder> rb = [cb blitCommandEncoder];
        [rb copyFromTexture:b->fi_out sourceSlice:0 sourceLevel:0 sourceOrigin:MTLOriginMake(0, 0, 0)
                 sourceSize:MTLSizeMake(w, h, 1) toBuffer:b->fi_read destinationOffset:0
        destinationBytesPerRow:w * 4 destinationBytesPerImage:(NSUInteger)w * h * 4];
        [rb endEncoding];
        b->fi_valid = 1;
    }
    b->fi_have_prev = 1;
    b->fi_cur ^= 1;
}

// encode_taa resolves the finished frame through MetalFX's temporal scaler and
// writes it back over the output buffer, before the host or frame
// interpolation reads it.
static void encode_taa(MTLBackend *b, id<MTLCommandBuffer> cb) {
    const int w = b->fi_w, h = b->fi_h;
    id<MTLFXTemporalScaler> s = b->taa;
    s.colorTexture = b->taa_hin;
    s.depthTexture = b->fi_depth;
    s.motionTexture = b->fi_motion;
    s.outputTexture = b->taa_hout;
    s.exposureTexture = b->taa_exp;
    s.reactiveMaskTexture = b->taa_react;
    s.inputContentWidth = w;
    s.inputContentHeight = h;
    // MetalFX takes the offset negated (as encode_fx's fx_told). Measured in
    // motion 2026-10-13 against the flipped sign, no jitter, and flipped or
    // zeroed motion vectors: this is the closest to the settled frame.
    s.jitterOffsetX = -b->taa_j[0];
    s.jitterOffsetY = -b->taa_j[1];
    s.motionVectorScaleX = 1.0f;
    s.motionVectorScaleY = 1.0f;
    s.depthReversed = YES;
    s.reset = b->taa_reset ? YES : NO;
    [s encodeToCommandBuffer:cb];
    b->taa_reset = 0;
    // The dither and quantization write_pixel held back, on the resolved frame.
    if (b->taa_post >= 0 && b->taa_post < b->n_kernels) {
        Kernel *k = &b->kernels[b->taa_post];
        id<MTLComputeCommandEncoder> pe = [cb computeCommandEncoderWithDispatchType:MTLDispatchTypeSerial];
        make_resident(b, pe);
        bind_kernel(b, pe, k);
        [pe dispatchThreadgroups:MTLSizeMake((w + 7) / 8, (h + 7) / 8, 1)
            threadsPerThreadgroup:MTLSizeMake(k->tx, k->ty, 1)];
        [pe endEncoding];
    }
}

// encode_prev keeps this frame's prims and instance records for the next
// frame's object motion (hit_prev_pos). Last in the frame: the host rewrites
// the moved ones only after it completes.
static void copy_into(MTLBackend *b, id<MTLBlitCommandEncoder> bl, id<MTLBuffer> src, id<MTLBuffer> __strong *dst) {
    if (!src) return;
    if (!*dst || [*dst length] != [src length]) {
        if (*dst) CFRelease((__bridge CFTypeRef)*dst);
        *dst = keep([b->dev newBufferWithLength:[src length] options:MTLResourceStorageModePrivate]);
        if (!*dst) return;
    }
    [bl copyFromBuffer:src sourceOffset:0 toBuffer:*dst destinationOffset:0 size:[src length]];
}

static void encode_prev(MTLBackend *b, id<MTLCommandBuffer> cb) {
    // Nothing written since the last copy: it still holds this frame's.
    if (!b->mot_dirty && b->prev_prims) return;
    b->mot_dirty = 0;
    id<MTLBlitCommandEncoder> bl = [cb blitCommandEncoder];
    copy_into(b, bl, b->buffers[2], &b->prev_prims);
    copy_into(b, bl, b->buffers[15], &b->prev_inst);
    [bl endEncoding];
    b->mot_reset = 0;
}

// note_pass_times reads the timestamps of the frame cb just completed. Called
// only after it has, and before the next frame is encoded, so the one sample
// buffer is never written and read at once.
static void note_pass_times(MTLBackend *b, id<MTLCommandBuffer> cb) {
    b->done_n = 0;
    if (!b->pass_samples || b->pass_n == 0) return;
    NSData *d = [b->pass_samples resolveCounterRange:NSMakeRange(0, 2 * b->pass_n)];
    if (!d || d.length < sizeof(MTLCounterResultTimestamp) * 2 * b->pass_n) return;
    const MTLCounterResultTimestamp *ts = (const MTLCounterResultTimestamp *)d.bytes;
    uint64_t t0 = UINT64_MAX;
    for (int i = 0; i < 2 * b->pass_n; i++) {
        if (ts[i].timestamp != MTLCounterErrorValue && ts[i].timestamp < t0) t0 = ts[i].timestamp;
    }
    const double ms = b->pass_ns_per_tick / 1e6;
    for (int i = 0; i < b->pass_n; i++) {
        const uint64_t s = ts[2 * i].timestamp, e = ts[2 * i + 1].timestamp;
        if (s == MTLCounterErrorValue || e == MTLCounterErrorValue || e < s) continue;
        const int n = b->done_n++;
        b->done_k1[n] = b->pass_k1[i];
        b->done_k2[n] = b->pass_k2[i];
        b->done_start_ms[n] = (double)(s - t0) * ms;
        b->done_ms[n] = (double)(e - s) * ms;
    }
    b->done_gpu_start = cb.GPUStartTime;
}

static void note_gpu_time(MTLBackend *b, id<MTLCommandBuffer> cb) {
    const CFTimeInterval t = cb.GPUEndTime - cb.GPUStartTime;
    if (t > 0) b->gpu_ms = t * 1000.0;
    note_pass_times(b, cb);
}

// pass_encoder opens a compute encoder for kernel k1 (and k2, an overlapping
// partner, or -1). With pass timing on it gets a timestamp at its start and
// end; past MAX_PASSES the rest of the frame goes untimed.
static id<MTLComputeCommandEncoder> pass_encoder(MTLBackend *b, id<MTLCommandBuffer> cb,
                                                 MTLDispatchType type, int k1, int k2) {
    if (!b->pass_timing || !b->pass_samples || b->pass_n >= MAX_PASSES) {
        return [cb computeCommandEncoderWithDispatchType:type];
    }
    MTLComputePassDescriptor *d = [MTLComputePassDescriptor computePassDescriptor];
    d.dispatchType = type;
    MTLComputePassSampleBufferAttachmentDescriptor *a = d.sampleBufferAttachments[0];
    a.sampleBuffer = b->pass_samples;
    a.startOfEncoderSampleIndex = 2 * b->pass_n;
    a.endOfEncoderSampleIndex = 2 * b->pass_n + 1;
    b->pass_k1[b->pass_n] = k1;
    b->pass_k2[b->pass_n] = k2;
    b->pass_n++;
    return [cb computeCommandEncoderWithDescriptor:d];
}

int mtl_pass_timing(MTLBackend *b, int on) {
    if (!on) {
        b->pass_timing = 0;
        return 1;
    }
    if (!b->pass_samples) {
        if (![b->dev supportsCounterSampling:MTLCounterSamplingPointAtStageBoundary]) return 0;
        id<MTLCounterSet> set = nil;
        for (id<MTLCounterSet> s in b->dev.counterSets) {
            if ([s.name isEqualToString:MTLCommonCounterSetTimestamp]) set = s;
        }
        if (!set) return 0;
        MTLCounterSampleBufferDescriptor *d = [MTLCounterSampleBufferDescriptor new];
        d.counterSet = set;
        d.storageMode = MTLStorageModeShared;
        d.sampleCount = 2 * MAX_PASSES;
        NSError *e = nil;
        id<MTLCounterSampleBuffer> sb = [b->dev newCounterSampleBufferWithDescriptor:d error:&e];
        if (!sb) return 0;
        b->pass_samples = keep(sb);
        // GPU timestamps are in device ticks. Calibrate them against the wall
        // clock over a short interval rather than trusting a unit.
        MTLTimestamp c0, g0, c1, g1;
        [b->dev sampleTimestamps:&c0 gpuTimestamp:&g0];
        const CFAbsoluteTime w0 = CFAbsoluteTimeGetCurrent();
        usleep(50000);
        [b->dev sampleTimestamps:&c1 gpuTimestamp:&g1];
        const CFAbsoluteTime w1 = CFAbsoluteTimeGetCurrent();
        b->pass_ns_per_tick = g1 > g0 ? (w1 - w0) * 1e9 / (double)(g1 - g0) : 1.0;
    }
    b->pass_timing = 1;
    return 1;
}

// mtl_pass_times copies the last completed frame's pass timings: kernel
// indices (k2 is -1 unless the pass was an overlapping pair), start offsets
// from the first pass and durations, in ms. Returns how many.
int mtl_pass_times(MTLBackend *b, int *k1, int *k2, double *start_ms, double *ms, int max) {
    const int n = b->done_n < max ? b->done_n : max;
    for (int i = 0; i < n; i++) {
        k1[i] = b->done_k1[i];
        k2[i] = b->done_k2[i];
        start_ms[i] = b->done_start_ms[i];
        ms[i] = b->done_ms[i];
    }
    return n;
}

// mtl_pass_gpu_start is the last completed frame's GPU start on the host clock
// (CACurrentMediaTime's seconds), and mtl_host_now that clock now: together
// they place the passes on a timeline shared with the CPU.
double mtl_pass_gpu_start(MTLBackend *b) { return b->done_gpu_start; }
double mtl_host_now(void) {
    static mach_timebase_info_data_t tb;
    if (tb.denom == 0) mach_timebase_info(&tb);
    return (double)mach_absolute_time() * (double)tb.numer / (double)tb.denom / 1e9;
}

// enabled[i] gates kernel i for this frame, mirroring the conditionals in
// internal/webgpu's submitTrace: a scene with no glossy surfaces must not run
// the reflection filter, and a view with AA off must not classify or resolve.
// Running them anyway is not just wasted time -- a pass that writes pixels when
// the portable backend would not have run it changes the frame.
static int run_chain(MTLBackend *b, int gx, int gy, const int *enabled, int wait,
                     char *err, int errn);

static void encode_fx(MTLBackend *b, id<MTLCommandBuffer> cb) {
    id<MTLFXTemporalDenoisedScaler> s = b->fx_quarter;
    s.jitterOffsetX = b->fx_told[0];
    s.jitterOffsetY = b->fx_told[1];
    // Motion is written in low-resolution pixels, current to previous; see
    // bounce_quarter.
    s.motionVectorScaleX = 1.0f;
    s.motionVectorScaleY = 1.0f;
    s.shouldResetHistory = b->fx_reset ? YES : NO;
    s.worldToViewMatrix = b->fx_w2v;
    s.viewToClipMatrix = b->fx_v2c;
    [s encodeToCommandBuffer:cb];
    // The moving bodies' denoiser, told the same.
    id<MTLFXTemporalDenoisedScaler> m = b->fx_mov;
    if (m && b->fx_mov_live) {
        // Its history is from before the pause, if any: start over.
        const int restart = !b->fx_mov_was;
        m.jitterOffsetX = b->fx_told[0];
        m.jitterOffsetY = b->fx_told[1];
        m.motionVectorScaleX = 1.0f;
        m.motionVectorScaleY = 1.0f;
        m.shouldResetHistory = (b->fx_reset || restart) ? YES : NO;
        m.worldToViewMatrix = b->fx_w2v;
        m.viewToClipMatrix = b->fx_v2c;
        [m encodeToCommandBuffer:cb];
    }
    b->fx_mov_was = b->fx_mov_live;
    b->fx_reset = 0;
}

int mtl_frame(MTLBackend *b, int gx, int gy, const int *enabled, int wait, char *err, int errn) {
    refresh_handles(b);
    return run_chain(b, gx, gy, enabled, wait, err, errn);
}

static int run_chain(MTLBackend *b, int gx, int gy, const int *enabled, int wait,
                     char *err, int errn) {
    @autoreleasepool {
        id<MTLCommandBuffer> cb = [b->queue commandBuffer];
        id<MTLComputeCommandEncoder> enc = nil;
        b->pass_n = 0;
        for (int i = 0; i < b->n_kernels; i++) {
            if (enabled && !enabled[i]) continue;
            Kernel *k = &b->kernels[i];
            if (k->indirect >= 0) {
                if (enc) { [enc endEncoding]; enc = nil; }
                id<MTLComputeCommandEncoder> ie = pass_encoder(b, cb, MTLDispatchTypeSerial, i, -1);
                bind_kernel(b, ie, k);
                make_resident(b, ie);
                [ie dispatchThreadgroupsWithIndirectBuffer:b->buffers[k->indirect]
                                      indirectBufferOffset:0
                                     threadsPerThreadgroup:MTLSizeMake(k->tx, k->ty, 1)];
                [ie endEncoding];
                continue;
            }
            // A kernel marked overlap_next shares the GPU with the next one:
            // both go into a concurrent encoder of their own, with no barrier
            // between them. Only that pair -- the whole chain on a concurrent
            // encoder crashed in the driver's indirect-dispatch path (AGX
            // insertIndirectTGOptKernel, M2 Max) at aa_resolve.
            int j = i + 1;
            while (j < b->n_kernels && enabled && !enabled[j]) j++;
            if (k->overlap_next && j < b->n_kernels && b->kernels[j].indirect < 0) {
                if (enc) { [enc endEncoding]; enc = nil; }
                id<MTLComputeCommandEncoder> ce = pass_encoder(b, cb, MTLDispatchTypeConcurrent, i, j);
                make_resident(b, ce);
                bind_kernel(b, ce, k);
                [ce dispatchThreadgroups:MTLSizeMake(gx, gy, 1)
                    threadsPerThreadgroup:MTLSizeMake(k->tx, k->ty, 1)];
                Kernel *k2 = &b->kernels[j];
                bind_kernel(b, ce, k2);
                [ce dispatchThreadgroups:MTLSizeMake(gx, gy, 1)
                    threadsPerThreadgroup:MTLSizeMake(k2->tx, k2->ty, 1)];
                [ce endEncoding];
                // What would have followed kernel j.
                if (b->fx_active && j == b->fx_after) encode_fx(b, cb);
                i = j;
                continue;
            }
            if (!enc) {
                enc = pass_encoder(b, cb, MTLDispatchTypeSerial, i, -1);
                make_resident(b, enc);
            }
            bind_kernel(b, enc, k);
            [enc dispatchThreadgroups:MTLSizeMake(gx, gy, 1)
                threadsPerThreadgroup:MTLSizeMake(k->tx, k->ty, 1)];
            [enc memoryBarrierWithScope:MTLBarrierScopeBuffers | MTLBarrierScopeTextures];
            if (b->pass_timing && b->pass_samples) {
                // One kernel per timed encoder. Encoders in one command
                // buffer are ordered by Metal's hazard tracking, so this
                // keeps the barrier's guarantee.
                [enc endEncoding]; enc = nil;
            }
            if (b->fx_active && i == b->fx_after) {
                // MetalFX encodes into the command buffer itself, so the
                // compute encoder has to be closed around it.
                if (enc) { [enc endEncoding]; enc = nil; }
                encode_fx(b, cb);
            }
        }
        if (enc) [enc endEncoding];
        if (b->taa_on && b->taa) encode_taa(b, cb);
        if (b->gbuf_view && b->gbuf_post > 0 && b->gbuf_post < b->n_kernels) {
            // The G-buffer view, over everything else that wrote the frame.
            Kernel *k = &b->kernels[b->gbuf_post];
            id<MTLComputeCommandEncoder> ge = [cb computeCommandEncoderWithDispatchType:MTLDispatchTypeSerial];
            make_resident(b, ge);
            bind_kernel(b, ge, k);
            [ge dispatchThreadgroups:MTLSizeMake(gx, gy, 1) threadsPerThreadgroup:MTLSizeMake(k->tx, k->ty, 1)];
            [ge endEncoding];
        }
        if (b->scene) encode_prev(b, cb);
        if (b->fi_on && b->fi) encode_fi(b, cb);
        [cb commit];
        if (!wait) {
            // Pipelined: the caller collects it with mtl_wait before touching
            // any buffer this frame reads.
            b->inflight = keep(cb);
            return 1;
        }
        [cb waitUntilCompleted];
        note_gpu_time(b, cb);
        if ([cb error]) {
            set_err(err, errn, [NSString stringWithFormat:@"frame: %@", [cb error]]);
            return 0;
        }
        return 1;
    }
}

// --- bindless (pure Metal) mode -----------------------------------------------
//
// The kernels in pure.metallib take one argument buffer instead of 30 bound
// buffers. Its layout is struct Scene in msl/scene.h: binding b's GPU address
// at 8*b, then the two acceleration structures, then aa_list_len. The buffers
// themselves are the same MTLBuffers the naga path binds, allocated by
// mtl_alloc and filled by mtl_write, so both modes share every upload and the
// acceleration-structure code.

#define SCENE_BINDINGS 30
#define SCENE_GEOM_ACCEL (SCENE_BINDINGS * 8)
#define SCENE_BLOCK_ACCEL (SCENE_GEOM_ACCEL + 8)
#define SCENE_AA_LIST_LEN (SCENE_BLOCK_ACCEL + 8)
#define SCENE_FX_ON (SCENE_AA_LIST_LEN + 4)
#define SCENE_FX_TEX (SCENE_AA_LIST_LEN + 8)
#define SCENE_FX_REACTIVE 328
#define SCENE_FI_DEPTH 336
#define SCENE_FI_MOTION 344
#define SCENE_FX_PREV 352
#define SCENE_FXQ_GRAD 416
#define SCENE_FXQ_HIST 424
#define SCENE_FX_GUARD 432
#define SCENE_FXQ_STAB 436
#define SCENE_FXQ_STAB_MOVE 440
#define SCENE_FXQ_STAB_CLAMP 444
#define SCENE_FXQ_KX 448
#define SCENE_FXQ_KY 452
#define SCENE_FXQ_STAB_MCLAMP 456
#define SCENE_GI_MODE 460
#define SCENE_GI_PTRS 464
#define SCENE_GI_XF 512
#define SCENE_GI_CCAP 524
#define SCENE_GI_K 528
#define SCENE_GI_VIS 532
#define SCENE_GI_SP_C 536
#define SCENE_AA_MODE 540
#define SCENE_AA_CACHE 1200
#define SCENE_AA_FRAME 1208
#define SCENE_AA_SINCE 1212
#define SCENE_TAA_JITTER 1216
#define SCENE_TAA_ON 1224
#define SCENE_TAA_TEX 1232
#define SCENE_PREV_PRIMS 1280
#define SCENE_FXQ_PAIR 1312
#define SCENE_TAA_HOLD 1336
#define SCENE_TRAIL_AB 1344
#define SCENE_DYN 1352
#define SCENE_FOG 1472
#define DYN_PROXY_MAX 64
#define DYN_PROBE_BINS 64 // DYN_PROBE_RES^2 in msl/scene.h
#define AA_TAP_REC_BYTES 160
#define SCENE_SF 544
#define SCENE_SV_PTRS 584
#define SCENE_SV_WRITE 600
#define SCENE_SV_READ 604
#define SCENE_SV_FRAME 608
#define SCENE_SV_PX 612
#define SCENE_SV_REFRESH 616
#define SCENE_SV_DYN_N 620
#define SCENE_SV_PREV 624
#define SCENE_SV_DYN 688
// Postponed shadow rays per pixel the list has room for, on average; trace_main
// traces what does not fit itself. The office's worst view lists two.
#define SQ_RAYS_PER_PX 3
#define SQ_RAY_BYTES 32
#define SQ_LIGHT_BYTES 32
#define SQ_OWN_BYTES 80
#define SQ_FRAMES 8
// sv_slot: SV_SLOTS uint2s per pixel and set; sv_geo: one SvGeo (msl/scene.h).
// Four sets: sv_set_now/sv_set_prev in msl/shade.h.
#define SV_SLOT_BYTES (8 * 8)
#define SV_GEO_BYTES 16
// GiRes, GiSurf in msl/scene.h; GI_PAIRS float4s per texel in gi_pair, and the
// pairing textures' sizes.
#define GI_RES_BYTES 48
#define GI_SURF_BYTES 32
static const int gi_ptex_w[GI_PAIRS] = { 254, 230, 210 };
// FxqTexel in msl/scene.h.
#define FXQ_TEXEL_BYTES 48
// Per pixel: float4 sf_geo, float2 sf_pen and sf_r, ShadowFracPair sf_frac and
// sf_frac_h (msl/scene.h).
static const size_t sf_bytes[5] = { 16, 8, 8, 24, 24 };
#define SCENE_CLAY 1552
// Scene.portal_n onwards: the portal table and cell environments (mtl_portals).
#define SCENE_PORTALS 6288
// sizeof(Scene), asserted in msl/scene.h.
#define SCENE_ACCEL_ROT 7072
#define SCENE_SQ 7120
#define SCENE_FLORAL 7168
#define SCENE_BYTES 7184

// A pipeline and, if it traces, its own intersection function tables and the
// RTTables buffer that names them. Tables are valid only for the pipeline that
// made them, so every variant needs its own.
static int build_pure_pipe(MTLBackend *b, uint32_t feat_mask, const char *name, int traces,
                           id<MTLComputePipelineState> *pipe, id<MTLIntersectionFunctionTable> *gt,
                           id<MTLIntersectionFunctionTable> *bt, id<MTLBuffer> *handle,
                           char *err, int errn) {
    NSError *e = nil;
    NSString *fname = [NSString stringWithUTF8String:name];
    // FEAT_* (msl/types.h), always all set so every function sees the same:
    // Metal refuses to build a pipeline from any function that references a
    // function constant without it, and ray_color's callers all do.
    MTLFunctionConstantValues *cv = [MTLFunctionConstantValues new];
    for (int i = 0; i < PURE_FEAT_COUNT; i++) {
        bool on = (feat_mask >> i) & 1u;
        [cv setConstantValue:&on type:MTLDataTypeBool atIndex:(NSUInteger)(i + 1)];
    }
    id<MTLFunction> kf = [b->lib newFunctionWithName:fname constantValues:cv error:&e];
    if (!kf) { set_err(err, errn, [NSString stringWithFormat:@"no kernel %s: %@", name, e]); return 0; }
    // A library still carrying the software BVH has no intersection
    // functions; its tracing kernels get an empty RTTables and never read it.
    // Specialized like the kernel: they reach the same primitive dispatch.
    id<MTLFunction> pf = traces ? [b->lib newFunctionWithName:@"prim_isect" constantValues:cv error:&e] : nil;
    id<MTLFunction> bf = traces ? [b->lib newFunctionWithName:@"blocker_isect" constantValues:cv error:&e] : nil;

    MTLComputePipelineDescriptor *pd = [[MTLComputePipelineDescriptor alloc] init];
    pd.computeFunction = kf;
    if (pf && bf) {
        MTLLinkedFunctions *lf = [MTLLinkedFunctions linkedFunctions];
        lf.functions = @[pf, bf];
        pd.linkedFunctions = lf;
    }
    id<MTLComputePipelineState> ps =
        [b->dev newComputePipelineStateWithDescriptor:pd options:MTLPipelineOptionNone
                                           reflection:nil error:&e];
    if (!ps) { set_err(err, errn, [NSString stringWithFormat:@"pipeline %s: %@", name, e]); return 0; }
    *pipe = keep(ps);
    if (!traces) return 1;

    *handle = keep([b->dev newBufferWithLength:16 options:MTLResourceStorageModeShared]);
    memset([*handle contents], 0, 16);
    if (pf && bf) {
        MTLIntersectionFunctionTableDescriptor *td =
            [MTLIntersectionFunctionTableDescriptor intersectionFunctionTableDescriptor];
        td.functionCount = 1;
        *gt = keep([ps newIntersectionFunctionTableWithDescriptor:td]);
        *bt = keep([ps newIntersectionFunctionTableWithDescriptor:td]);
        id<MTLFunctionHandle> ph = [ps functionHandleWithFunction:pf];
        id<MTLFunctionHandle> bh = [ps functionHandleWithFunction:bf];
        if (!ph || !bh) { set_err(err, errn, @"intersection function not linked"); return 0; }
        [*gt setFunction:ph atIndex:0];
        [*bt setFunction:bh atIndex:0];
        // An intersection function sees only its table's buffers, so each
        // table is handed the whole scene rather than the three buffers the
        // naga path picks out.
        [*gt setBuffer:b->scene offset:0 atIndex:0];
        [*bt setBuffer:b->scene offset:0 atIndex:0];
        // struct RTTables. Tables live as long as the pipeline, so this is
        // written once, unlike the scene's acceleration structures.
        uint64_t *h = (uint64_t *)[*handle contents];
        MTLResourceID g = [*gt gpuResourceID];
        MTLResourceID bl = [*bt gpuResourceID];
        memcpy(&h[0], &g, 8);
        memcpy(&h[1], &bl, 8);
    }
    return 1;
}

static void release_pure_pipes(Kernel *k) {
    id objs[] = { k->pipe, k->geom_table, k->block_table, k->handle };
    for (size_t i = 0; i < sizeof(objs) / sizeof(objs[0]); i++)
        if (objs[i]) CFRelease((__bridge CFTypeRef)objs[i]);
    k->pipe = nil; k->geom_table = nil; k->block_table = nil; k->handle = nil;
}

int mtl_pure_set_features(MTLBackend *b, uint32_t mask) {
    pthread_mutex_lock(&b->feat_lock);
    const int same = mask == b->feat_target;
    b->feat_target = mask;
    pthread_mutex_unlock(&b->feat_lock);
    if (same) return 0;
    if (!b->feat_queue) b->feat_queue = dispatch_queue_create("raytracer.metal.specialize", DISPATCH_QUEUE_SERIAL);
    const int n = b->n_kernels;
    dispatch_async(b->feat_queue, ^{
        @autoreleasepool {
            pthread_mutex_lock(&b->feat_lock);
            const int stale = mask != b->feat_target;
            pthread_mutex_unlock(&b->feat_lock);
            if (stale) return; // a newer request is queued behind this one
            NSDate *t0 = [NSDate date];
            Kernel *built = calloc((size_t)n, sizeof(Kernel));
            char err[512] = {0};
            int ok = 1;
            for (int i = 0; i < n && ok; i++) {
                const Kernel *k = &b->kernels[i];
                if (!k->pure) continue;
                Kernel *nk = &built[i];
                ok = build_pure_pipe(b, mask, k->name, k->traces, &nk->pipe, &nk->geom_table,
                                     &nk->block_table, &nk->handle, err, sizeof(err));
            }
            if (!ok) {
                NSLog(@"metal: specialization 0x%03x failed, keeping current pipelines: %s", mask, err);
                for (int i = 0; i < n; i++) release_pure_pipes(&built[i]);
                free(built);
                return;
            }
            NSLog(@"metal: specialized pipelines 0x%03x built in %.1f s", mask, -[t0 timeIntervalSinceNow]);
            pthread_mutex_lock(&b->feat_lock);
            if (b->feat_have_ready) {
                for (int i = 0; i < n; i++) release_pure_pipes(&b->feat_ready[i]);
                free(b->feat_ready);
            }
            b->feat_ready = built;
            b->feat_ready_mask = mask;
            b->feat_have_ready = 1;
            pthread_mutex_unlock(&b->feat_lock);
        }
    });
    return 1;
}

// Blocks until every specialized build asked for has finished (gpuprof, via
// RT_SPECIALIZE_WAIT); the next frame swaps it in.
void mtl_pure_wait_features(MTLBackend *b) {
    if (b->feat_queue) dispatch_sync(b->feat_queue, ^{});
}

// apply_ready_features swaps in a finished specialized build. Render thread,
// at the start of a frame, before anything is encoded; a frame still in
// flight keeps the old pipelines alive through its command buffer.
static void apply_ready_features(MTLBackend *b) {
    pthread_mutex_lock(&b->feat_lock);
    if (!b->feat_have_ready) { pthread_mutex_unlock(&b->feat_lock); return; }
    Kernel *built = b->feat_ready;
    const uint32_t mask = b->feat_ready_mask;
    b->feat_ready = NULL;
    b->feat_have_ready = 0;
    pthread_mutex_unlock(&b->feat_lock);
    for (int i = 0; i < b->n_kernels; i++) {
        Kernel *k = &b->kernels[i];
        if (!k->pure) continue;
        release_pure_pipes(k);
        k->pipe = built[i].pipe; k->geom_table = built[i].geom_table;
        k->block_table = built[i].block_table; k->handle = built[i].handle;
    }
    free(built);
    b->feat_mask = mask;
}

void mtl_kernel_overlap_next(MTLBackend *b, int i) {
    if (i >= 0 && i < b->n_kernels) b->kernels[i].overlap_next = 1;
}

int mtl_pure_kernel(MTLBackend *b, const char *name, int tx, int ty, int indirect,
                    int traces, char *err, int errn) {
    @autoreleasepool {
        if (b->n_kernels >= MAX_KERNELS) { set_err(err, errn, @"too many kernels"); return 0; }
        if (!b->scene) {
            b->scene = keep([b->dev newBufferWithLength:SCENE_BYTES
                                                options:MTLResourceStorageModeShared]);
            memset([b->scene contents], 0, SCENE_BYTES);
        }
        Kernel *k = &b->kernels[b->n_kernels];
        memset(k, 0, sizeof(*k));
        k->tx = tx; k->ty = ty; k->indirect = indirect; k->pure = 1;
        snprintf(k->name, sizeof(k->name), "%s", name);
        k->traces = traces;
        if (!build_pure_pipe(b, b->feat_mask, name, traces, &k->pipe, &k->geom_table, &k->block_table,
                             &k->handle, err, errn))
            return 0;
        b->n_kernels++;
        return 1;
    }
}

void mtl_aa_frame(MTLBackend *b, int static_frame) { b->aa_static = static_frame; }

int mtl_pure_frame(MTLBackend *b, int gx, int gy, const int *enabled, uint32_t aa_list_len,
                   int wait, char *err, int errn) {
    @autoreleasepool {
        apply_ready_features(b);
        // Rewritten every frame: a rebuild replaces the acceleration
        // structures, and the whole thing is a few hundred bytes.
        uint8_t *sc = (uint8_t *)[b->scene contents];
        for (int i = 0; i < SCENE_BINDINGS; i++) {
            uint64_t a = b->buffers[i] ? [b->buffers[i] gpuAddress] : 0;
            memcpy(sc + 8 * i, &a, 8);
        }
        memcpy(sc + SCENE_CLAY, b->clay, CLAY_BYTES);
        memcpy(sc + SCENE_PORTALS, b->portals, PORTAL_BYTES);
        memcpy(sc + SCENE_ACCEL_ROT, b->accel_frame, sizeof(b->accel_frame));
        if (b->n_geom > 0 && b->geom[0].as) {
            MTLResourceID g = [b->geom[0].as gpuResourceID];
            memcpy(sc + SCENE_GEOM_ACCEL, &g, 8);
        }
        if (b->n_blocker > 0 && b->block[0].as) {
            MTLResourceID bl = [b->block[0].as gpuResourceID];
            memcpy(sc + SCENE_BLOCK_ACCEL, &bl, 8);
        }
        memcpy(sc + SCENE_AA_LIST_LEN, &aa_list_len, 4);
        {
            // The soft-shadow tap buffers cover the whole dispatch grid, which
            // contains every pixel_index the filter can form.
            size_t px = (size_t)gx * 8 * (size_t)gy * 8;
            if (px > b->sf_px) {
                for (int i = 0; i < 5; i++) {
                    if (b->sf[i]) CFRelease((__bridge CFTypeRef)b->sf[i]);
                    b->sf[i] = keep([b->dev newBufferWithLength:px * sf_bytes[i]
                                                       options:MTLResourceStorageModePrivate]);
                    if (!b->sf[i]) { set_err(err, errn, @"create soft-shadow tap buffers"); return 0; }
                }
                b->sf_px = px;
            }
            for (int i = 0; i < 5; i++) {
                uint64_t a = [b->sf[i] gpuAddress];
                memcpy(sc + SCENE_SF + 8 * i, &a, 8);
            }
        }
        {
            if (b->floral) {
                MTLResourceID fl = [b->floral gpuResourceID];
                memcpy(sc + SCENE_FLORAL, &fl, 8);
            }
            // Postponed shadow rays: rays, lights, own-hit records, list heads.
            const size_t px = (size_t)gx * 8 * (size_t)gy * 8;
            const size_t cap = px * SQ_RAYS_PER_PX;
            if (px != b->sq_px) {
                if (b->sq) CFRelease((__bridge CFTypeRef)b->sq);
                b->sq = keep([b->dev newBufferWithLength:cap * (SQ_RAY_BYTES + SQ_LIGHT_BYTES) + px * (SQ_OWN_BYTES + 4)
                                                 options:MTLResourceStorageModePrivate]);
                if (!b->sq_n)
                    b->sq_n = keep([b->dev newBufferWithLength:SQ_FRAMES * 4 options:MTLResourceStorageModeShared]);
                if (!b->sq || !b->sq_n) { set_err(err, errn, @"create shadow ray lists"); return 0; }
                b->sq_px = px;
            }
            uint32_t *cnt = (uint32_t *)[b->sq_n contents];
            const uint32_t slot = ++b->sq_frame % SQ_FRAMES;
            cnt[slot] = 0;
            const uint64_t base = [b->sq gpuAddress];
            const uint64_t own = base + cap * (SQ_RAY_BYTES + SQ_LIGHT_BYTES);
            const uint64_t at[5] = {base, base + cap * SQ_RAY_BYTES, [b->sq_n gpuAddress] + 4 * slot,
                                    own + px * SQ_OWN_BYTES, own};
            memcpy(sc + SCENE_SQ, at, sizeof at);
            // RT_SQ_CAP=0 traces every shadow ray in trace_main, for comparison.
            const uint32_t cap32 = getenv("RT_SQ_CAP") ? (uint32_t)atoi(getenv("RT_SQ_CAP")) : (uint32_t)cap;
            memcpy(sc + SCENE_SQ + 40, &cap32, 4);
        }
        {
            // Shadow visibility reuse. Planes span the dispatch grid, like the
            // tap buffers; a grid that changes size starts with nothing to read.
            const size_t px = (size_t)gx * 8 * (size_t)gy * 8;
            uint32_t write = 0, read = 0;
            if (b->sv_on) {
                if (px != b->sv_px) {
                    if (b->sv_slot) CFRelease((__bridge CFTypeRef)b->sv_slot);
                    if (b->sv_geo) CFRelease((__bridge CFTypeRef)b->sv_geo);
                    b->sv_slot = keep([b->dev newBufferWithLength:px * 4 * SV_SLOT_BYTES
                                                          options:MTLResourceStorageModePrivate]);
                    b->sv_geo = keep([b->dev newBufferWithLength:px * 4 * SV_GEO_BYTES
                                                         options:MTLResourceStorageModePrivate]);
                    if (!b->sv_slot || !b->sv_geo) { set_err(err, errn, @"create shadow reuse buffers"); return 0; }
                    b->sv_px = px;
                    b->sv_valid = 0;
                }
                // One bit per record (msl/shade.h sv_layer): a record is read
                // only if last frame wrote it.
                write = (uint32_t)b->sv_on;
                read = !b->sv_reset ? (uint32_t)b->sv_valid & write : 0u;
                b->sv_frame++;
            }
            b->sv_valid = (int)write;
            b->sv_reset = 0;
            uint64_t sa = b->sv_slot ? [b->sv_slot gpuAddress] : 0;
            uint64_t ga = b->sv_geo ? [b->sv_geo gpuAddress] : 0;
            uint32_t svpx = (uint32_t)b->sv_px;
            memcpy(sc + SCENE_SV_PTRS, &sa, 8);
            memcpy(sc + SCENE_SV_PTRS + 8, &ga, 8);
            memcpy(sc + SCENE_SV_WRITE, &write, 4);
            memcpy(sc + SCENE_SV_READ, &read, 4);
            memcpy(sc + SCENE_SV_FRAME, &b->sv_frame, 4);
            memcpy(sc + SCENE_SV_PX, &svpx, 4);
            memcpy(sc + SCENE_SV_REFRESH, &b->sv_refresh, 4);
            memcpy(sc + SCENE_SV_DYN_N, &b->sv_dyn_n, 4);
            memcpy(sc + SCENE_SV_PREV, b->sv_prev, sizeof(b->sv_prev));
            memcpy(sc + SCENE_SV_DYN, b->sv_dyn, sizeof(b->sv_dyn));
        }
        {
            // AA tap reuse. The cache spans the dispatch grid, as the shadow
            // reuse planes do; a new one holds nothing, so the frame it is made
            // in counts as a change.
            const size_t px = (size_t)gx * 8 * (size_t)gy * 8;
            b->aa_frame++;
            if (px != b->aa_px) {
                if (b->aa_cache) CFRelease((__bridge CFTypeRef)b->aa_cache);
                b->aa_cache = keep([b->dev newBufferWithLength:px * AA_TAP_REC_BYTES
                                                       options:MTLResourceStorageModePrivate]);
                if (!b->aa_cache) { set_err(err, errn, @"create AA tap cache"); return 0; }
                b->aa_px = px;
                b->aa_static = 0;
            }
            if (!b->aa_static) b->aa_since = b->aa_frame;
            const char *ar = getenv("RT_AA_REUSE");
            uint32_t aa_mode = (b->aa_static && !(ar && ar[0] == '0')) ? 1u : 0u;
            uint64_t ca = [b->aa_cache gpuAddress];
            // Object motion: the per-pixel buffer over the dispatch grid, and
            // last frame's records if they are this scene's.
            if (px != b->mot_px) {
                if (b->mot_buf) CFRelease((__bridge CFTypeRef)b->mot_buf);
                b->mot_buf = keep([b->dev newBufferWithLength:px * 16 options:MTLResourceStorageModePrivate]);
                b->mot_px = b->mot_buf ? px : 0;
            }
            const char *om = getenv("RT_OBJ_MV");
            uint32_t mot_ok = (!(om && om[0] == '0') && !b->mot_reset && b->prev_prims && b->buffers[2] &&
                               [b->prev_prims length] == [b->buffers[2] length] &&
                               (!b->buffers[15] || (b->prev_inst && [b->prev_inst length] == [b->buffers[15] length]))) ? 1u : 0u;
            uint64_t pp = b->prev_prims ? [b->prev_prims gpuAddress] : 0;
            uint64_t pi = b->prev_inst ? [b->prev_inst gpuAddress] : 0;
            uint64_t mb = b->mot_buf ? [b->mot_buf gpuAddress] : 0;
            memcpy(sc + SCENE_PREV_PRIMS, &pp, 8);
            memcpy(sc + SCENE_PREV_PRIMS + 8, &pi, 8);
            memcpy(sc + SCENE_PREV_PRIMS + 16, &mb, 8);
            memcpy(sc + SCENE_PREV_PRIMS + 24, &mot_ok, 4);
            uint32_t gv = (uint32_t)b->gbuf_view;
            memcpy(sc + SCENE_PREV_PRIMS + 28, &gv, 4);
            // Paired change measurement, on by default (RT_FXQ_PAIR=0: off).
            // Records every frame; the replay is live only on a frame where
            // something moved (sv_dyn): nothing else changes the light it
            // measures, and a still frame then pays only for the records.
            const char *pon = getenv("RT_FXQ_PAIR");
            uint32_t pair_on = (!(pon && pon[0] == '0') && b->fx_active && b->fxq_rep) ? 1u : 0u;
            // Skipping the replay on still frames saved 1.7 ms at the
            // atrium entrance (2026-10-15).
            uint32_t pair_live = (pair_on && b->sv_dyn_n > 0) ? 1u : 0u;
            uint64_t ra = b->fxq_rep ? [b->fxq_rep gpuAddress] : 0;
            uint64_t pa = b->fxq_pair ? [b->fxq_pair gpuAddress] : 0;
            memcpy(sc + SCENE_FXQ_PAIR, &ra, 8);
            memcpy(sc + SCENE_FXQ_PAIR + 8, &pa, 8);
            memcpy(sc + SCENE_FXQ_PAIR + 16, &pair_on, 4);
            memcpy(sc + SCENE_FXQ_PAIR + 20, &pair_live, 4);
            // Background reactivity inside the boxes moved objects swept
            // (RT_TAA_DYN_BG), off. It was 0.5 from 2026-10-14, but every
            // pixel of the box then took half its colour from the frame's
            // jittered sample, and shimmered for as long as anything moved --
            // a settling chair, a swinging door. Re-measured 2026-10-16 with
            // both block orders, it did nothing for the trail: a chair thrown
            // at 10 m/s scored RMS 1.88/1.83 against the settled frame
            // without it and 1.93/1.81 with it. Motion vectors carry it.
            const char *db = getenv("RT_TAA_DYN_BG");
            float dyn_bg = db ? (float)atof(db) : 0.0f;
            memcpy(sc + SCENE_TAA_TEX + 44, &dyn_bg, 4);
            memcpy(sc + SCENE_AA_MODE, &aa_mode, 4);
            memcpy(sc + SCENE_AA_CACHE, &ca, 8);
            memcpy(sc + SCENE_AA_FRAME, &b->aa_frame, 4);
            memcpy(sc + SCENE_AA_SINCE, &b->aa_since, 4);
        }
        uint32_t fx_on = b->fx_active ? 1u : 0u;
        memcpy(sc + SCENE_FX_ON, &fx_on, 4);
        {
            uint32_t taa_on = (b->taa_on && b->taa) ? 1u : 0u;
            memcpy(sc + SCENE_TAA_JITTER, b->taa_j, 8);
            memcpy(sc + SCENE_TAA_ON, &taa_on, 4);
            // What the jitter may change (Scene.taa_stable): by default all
            // but the glossy lobes' seed. RT_TAA_STABLE=2 also shades the pixel
            // centre where no edge crosses the pixel -- steadier on flat
            // surfaces, but a curved mirror's reflection then has no sub-pixel
            // variation and converges jagged. 0 lets it change the seed too.
            // Bit 4 (on by default: 5) traces a blurred glossy lobe from the
            // pixel centre (lobe_from_centre); RT_TAA_STABLE=1 is the old way.
            const char *st = getenv("RT_TAA_STABLE");
            uint32_t stable = st ? (uint32_t)atoi(st) : 5u;
            memcpy(sc + SCENE_TAA_ON + 4, &stable, 4);
            MTLResourceID ti = b->taa_hin ? [b->taa_hin gpuResourceID] : (MTLResourceID){0};
            MTLResourceID tr = b->taa_hout ? [b->taa_hout gpuResourceID] : (MTLResourceID){0};
            memcpy(sc + SCENE_TAA_TEX, &ti, 8);
            memcpy(sc + SCENE_TAA_TEX + 8, &tr, 8);
            MTLResourceID rr = b->taa_react ? [b->taa_react gpuResourceID] : (MTLResourceID){0};
            MTLResourceID mv = b->fi_motion ? [b->fi_motion gpuResourceID] : (MTLResourceID){0};
            memcpy(sc + SCENE_TAA_TEX + 16, &rr, 8);
            memcpy(sc + SCENE_TAA_TEX + 24, &mv, 8);
            const char *sh = getenv("RT_TAA_SHARP");
            // Motion-adaptive sharpening on by default at 0.25: with 2x
            // output it brings a moving frame to 97-100% of the still
            // frame's sharpness; 0.5 already overshoots. RT_TAA_SHARP tunes
            // it (0: off).
            float sharp = sh ? (float)atof(sh) : 0.25f;
            memcpy(sc + SCENE_TAA_TEX + 36, &sharp, 4);
            // Quantization hysteresis in steps (taa_hysteresis); RT_TAA_HYST=0 off.
            const char *hy = getenv("RT_TAA_HYST");
            float hyst = hy ? (float)atof(hy) : 0.3f;
            memcpy(sc + SCENE_TAA_TEX + 32, &hyst, 4);
            uint64_t ho = b->taa_hold ? [b->taa_hold gpuAddress] : 0;
            memcpy(sc + SCENE_TAA_HOLD, &ho, 8);
            const char *tab = getenv("RT_TRAIL_AB");
            uint32_t trail_ab = tab ? (uint32_t)atoi(tab) : 0u;
            memcpy(sc + SCENE_TRAIL_AB, &trail_ab, 4);
            uint64_t df = b->dyn_on ? [b->dyn_fade gpuAddress] : 0;
            uint64_t dp = b->dyn_on && b->dyn_proxy_n ? [b->dyn_proxy gpuAddress] : 0;
            uint32_t dn = b->dyn_on ? b->dyn_proxy_n : 0u;
            memcpy(sc + SCENE_DYN, &df, 8);
            memcpy(sc + SCENE_DYN + 8, &dp, 8);
            memcpy(sc + SCENE_DYN + 16, &dn, 4);
            uint64_t dpr = b->dyn_on && b->dyn_proxy_n ? [b->dyn_probe gpuAddress] : 0;
            memcpy(sc + SCENE_DYN + 24, &dpr, 8);
            // The moving bodies' denoiser: on, and RT_FXQ_MOV_ONLY=1 hands it
            // only the bodies (empty texels elsewhere) instead of the full
            // G-buffer.
            const char *mo = getenv("RT_FXQ_MOV_ONLY");
            const char *bh = getenv("RT_FXQ_BEHIND");
            // Only on frames where something moves: with nothing moving no
            // pixel reads it, and it costs as much as the static denoiser.
            uint32_t behind = (b->fx_mov && b->fx_active && b->fx_mov_want && !(bh && atoi(bh) == 0)) ? 1u : 0u;
            b->fx_mov_live = (int)behind;
            uint32_t mov_only = (mo && atoi(mo) != 0) ? 1u : 0u;
            memcpy(sc + SCENE_DYN + 32, &behind, 4);
            memcpy(sc + SCENE_DYN + 36, &mov_only, 4);
            id<MTLTexture> mt[9] = { b->fx_m[0], b->fx_m[1], b->fx_m[2], b->fx_m[3], b->fx_m[4], b->fx_m[5],
                                     b->fx_m[6], b->fx_m[7], b->fx_m_reactive };
            for (int i = 0; i < 9; i++) {
                MTLResourceID id = mt[i] ? [mt[i] gpuResourceID] : (MTLResourceID){0};
                memcpy(sc + SCENE_DYN + 40 + 8 * i, &id, 8);
            }
            // Bounce rays see albedo at most 1 (Scene.bounce_alb_cap).
            const char *bac = getenv("RT_BOUNCE_ALB_CAP");
            uint32_t alb_cap = (bac && atoi(bac) == 0) ? 0u : 1u;
            memcpy(sc + SCENE_DYN + 112, &alb_cap, 4);
            // Volumetric fog (mtl_fog, msl/trace.h's fog_march): the quarter-
            // resolution in-scatter buffer, and the medium's parameters.
            // RT_FOG=0 forces it off; RT_FOG_DENSITY, RT_FOG_TAU, RT_FOG_STEPS,
            // RT_FOG_VIS_EVERY and RT_FOG_TRUNC=0 are A/B overrides.
            int fog_on = b->fog_on;
            const char *fo = getenv("RT_FOG");
            if (fo && atoi(fo) == 0) fog_on = 0;
            float fog_sigma = b->fog_density;
            const char *fd = getenv("RT_FOG_DENSITY");
            if (fd) fog_sigma = (float)atof(fd);
            if (!(fog_sigma > 0.0f)) fog_on = 0;
            uint32_t fog_steps = 16u;
            const char *fst = getenv("RT_FOG_STEPS");
            if (fst) {
                int v = atoi(fst);
                if (v >= 1 && v <= 64) fog_steps = (uint32_t)v;
            }
            uint32_t fog_vis_every = 3u;
            const char *fve = getenv("RT_FOG_VIS_EVERY");
            if (fve) {
                int v = atoi(fve);
                if (v >= 1 && v <= 64) fog_vis_every = (uint32_t)v;
            }
            uint32_t fog_att = b->fog_attenuate ? 1u : 0u;
            const char *ftr = getenv("RT_FOG_TRUNC");
            if (ftr && atoi(ftr) == 0) fog_att = 0u;
            // Resolution: full-resolution pixels per fog texel, 2 (quarter
            // resolution) or 1 (every pixel).
            const char *fr = getenv("RT_FOG_RES");
            int fres_env = fr ? atoi(fr) : 2;
            if (fres_env < 1) fres_env = 1;
            if (fres_env > 2) fres_env = 2;
            b->fog_res = fres_env;
            if (fog_on) {
                const int fres = b->fog_res;
                const int fw = (gx * 8 + fres - 1) / fres, fh = (gy * 8 + fres - 1) / fres;
                const size_t need = (size_t)fw * (size_t)fh * 16u;
                if (!b->fog_tex || [b->fog_tex length] != need) {
                    if (b->fog_tex) CFRelease((__bridge CFTypeRef)b->fog_tex);
                    b->fog_tex = keep([b->dev newBufferWithLength:need
                                                        options:MTLResourceStorageModeShared]);
                    if (!b->fog_tex) { set_err(err, errn, @"create fog buffer"); return 0; }
                    b->fog_w = fw;
                    b->fog_h = fh;
                }
                const size_t hneed = (size_t)fw * (size_t)fh * 2u * 32u;
                if (!b->fog_hist || [b->fog_hist length] != hneed) {
                    if (b->fog_hist) CFRelease((__bridge CFTypeRef)b->fog_hist);
                    b->fog_hist = keep([b->dev newBufferWithLength:hneed
                                                         options:MTLResourceStorageModeShared]);
                    if (!b->fog_hist) { set_err(err, errn, @"create fog history"); return 0; }
                    memset([b->fog_hist contents], 0, hneed);
                }
            }
            uint64_t fp = (fog_on && b->fog_tex) ? [b->fog_tex gpuAddress] : 0;
            memcpy(sc + SCENE_FOG, &fp, 8);
            uint32_t fwu = (uint32_t)b->fog_w, fhu = (uint32_t)b->fog_h;
            memcpy(sc + SCENE_FOG + 8, &fwu, 4);
            memcpy(sc + SCENE_FOG + 12, &fhu, 4);
            float fog_scatter[4] = { b->fog_albedo[0] * fog_sigma, b->fog_albedo[1] * fog_sigma,
                                     b->fog_albedo[2] * fog_sigma, b->fog_g };
            memcpy(sc + SCENE_FOG + 16, fog_scatter, 16);
            memcpy(sc + SCENE_FOG + 32, &fog_sigma, 4);
            const char *ftau = getenv("RT_FOG_TAU");
            const float tau = ftau ? (float)atof(ftau) : 3.0f;
            const float fog_t_vis = tau / fmaxf(fog_sigma, 1e-6f);
            memcpy(sc + SCENE_FOG + 36, &fog_t_vis, 4);
            memcpy(sc + SCENE_FOG + 40, &fog_steps, 4);
            memcpy(sc + SCENE_FOG + 44, &fog_vis_every, 4);
            uint32_t fog_on_u = fog_on ? 1u : 0u;
            memcpy(sc + SCENE_FOG + 48, &fog_on_u, 4);
            memcpy(sc + SCENE_FOG + 52, &fog_att, 4);
            uint32_t fog_res_u = (uint32_t)(b->fog_res > 0 ? b->fog_res : 2);
            memcpy(sc + SCENE_FOG + 56, &fog_res_u, 4);
            uint32_t fog_reset_u = fog_on && b->fog_reset ? 1u : 0u;
            memcpy(sc + SCENE_FOG + 60, &fog_reset_u, 4);
            b->fog_reset = 0;
            // The fog's own frame counter (Scene.fog_frame): its jitter seed and
            // the parity of its two history sets. Not params.bounce_temporal's,
            // which only counts while the bounce is on.
            if (fog_on) {
                if (fog_reset_u) {
                    b->fog_frame = 0;
                } else {
                    b->fog_frame++;
                }
            }
            memcpy(sc + SCENE_FOG + 72, &b->fog_frame, 4);
            // How many lights the fog shadows per texel (RT_FOG_LIGHTS): the fog
            // sums only these, each with its own shadow ray. Two by default --
            // one more covers the second lamp in a room; every extra light is
            // another shadow ray per march segment (measured, office server
            // room: 1 -> 9.57 ms, 2 -> 10.1, 3 -> 10.54, 4 -> 11.10, fog off
            // 9.06).
            uint32_t fog_light_n = 2u;
            const char *fln = getenv("RT_FOG_LIGHTS");
            if (fln) {
                int v = atoi(fln);
                if (v >= 1 && v <= 4) fog_light_n = (uint32_t)v;
            }
            memcpy(sc + SCENE_FOG + 76, &fog_light_n, 4);
            uint64_t fh_p = (fog_on && b->fog_hist) ? [b->fog_hist gpuAddress] : 0;
            const char *fhis = getenv("RT_FOG_HIST");
            if (fhis && atoi(fhis) == 0) fh_p = 0;
            memcpy(sc + SCENE_FOG + 64, &fh_p, 8);
            uint32_t tsc = (uint32_t)(b->taa_scale > 0 ? b->taa_scale : 1);
            memcpy(sc + SCENE_TAA_TEX + 40, &tsc, 4);
        }
        {
            id<MTLTexture> tex[11] = { b->fx_q[0], b->fx_q[1], b->fx_q[2], b->fx_q[3], b->fx_q[4], b->fx_q[5],
                                       b->fx_q[6], b->fx_q[7], b->fx_q_reactive, b->fi_depth, b->fi_motion };
            for (int i = 0; i < 11; i++) {
                MTLResourceID id = tex[i] ? [tex[i] gpuResourceID] : (MTLResourceID){0};
                memcpy(sc + SCENE_FX_TEX + 8 * i, &id, 8);
            }
        }
        {
            // fxq_stab, on by default (2026-10-01): RT_FXQ_STAB frames
            // standing still (16; 0 turns it off), RT_FXQ_STAB_MOVE while a
            // texel moves (8), RT_FXQ_STAB_CLAMP the still clamp radius (1,
            // 3x3), and RT_FXQ_STAB_MCLAMP=1 puts the clamp back in motion,
            // where it is off by default: clamped to MetalFX's noisy 3x3,
            // history jumped every frame walking forwards (docs/metal-pure.md).
            const char *ts = getenv("RT_FXQ_STAB");
            float stab = ts ? (float)atof(ts) : 16.0f;
            if (!(stab >= 0.0f)) stab = 0.0f;
            if (!b->fxq_hist) stab = 0.0f;
            const char *tm = getenv("RT_FXQ_STAB_MOVE");
            float stab_move = tm ? (float)atof(tm) : 8.0f;
            if (!(stab_move >= 1.0f)) stab_move = 1.0f;
            memcpy(sc + SCENE_FXQ_STAB, &stab, 4);
            memcpy(sc + SCENE_FXQ_STAB_MOVE, &stab_move, 4);
            const char *cl = getenv("RT_FXQ_STAB_CLAMP");
            uint32_t clamp_r = cl ? (uint32_t)atoi(cl) : 1u;
            if (clamp_r > 3u) clamp_r = 3u;
            memcpy(sc + SCENE_FXQ_STAB_CLAMP, &clamp_r, 4);
            uint32_t kx = b->fxq_kx ? b->fxq_kx : 2u, ky = b->fxq_ky ? b->fxq_ky : 2u;
            memcpy(sc + SCENE_FXQ_KX, &kx, 4);
            memcpy(sc + SCENE_FXQ_KY, &ky, 4);
            const char *mc = getenv("RT_FXQ_STAB_MCLAMP");
            uint32_t mclamp = (mc && mc[0] == '1') ? 1u : 0u;
            memcpy(sc + SCENE_FXQ_STAB_MCLAMP, &mclamp, 4);
            // ReSTIR GI (docs/restir-gi.md): RT_GI=0..3, off by default.
            const char *gs2 = getenv("RT_GI");
            uint32_t gi_mode = gs2 ? (uint32_t)atoi(gs2) : 0u;
            if (gi_mode > 3u || !b->gi_res) gi_mode = 0u;
            memcpy(sc + SCENE_GI_MODE, &gi_mode, 4);
            id<MTLBuffer> gi[] = { b->gi_res, b->gi_surf, b->gi_tmp, b->gi_pair, b->gi_dup, b->gi_ptex };
            for (int i = 0; i < 6; i++) {
                uint64_t a = gi[i] ? [gi[i] gpuAddress] : 0;
                memcpy(sc + SCENE_GI_PTRS + 8 * i, &a, 8);
            }
            memcpy(sc + SCENE_GI_XF, b->gi_xf, sizeof(b->gi_xf));
            const char *cc = getenv("RT_GI_CCAP");
            float ccap = cc ? (float)atof(cc) : 20.0f;
            memcpy(sc + SCENE_GI_CCAP, &ccap, 4);
            const char *gk = getenv("RT_GI_K");
            uint32_t gi_k = gk ? (uint32_t)atoi(gk) : 3u;
            if (gi_k < 1u) gi_k = 1u;
            if (gi_k > GI_PAIRS) gi_k = GI_PAIRS;
            memcpy(sc + SCENE_GI_K, &gi_k, 4);
            const char *gv = getenv("RT_GI_VIS");
            uint32_t gi_vis = (gv && gv[0] == '0') ? 0u : 1u;
            memcpy(sc + SCENE_GI_VIS, &gi_vis, 4);
            const char *gsc = getenv("RT_GI_SP_C");
            float gi_sp_c = gsc ? (float)atof(gsc) : 4.0f;
            memcpy(sc + SCENE_GI_SP_C, &gi_sp_c, 4);
            uint64_t ha = b->fxq_hist ? [b->fxq_hist gpuAddress] : 0;
            memcpy(sc + SCENE_FXQ_HIST, &ha, 8);
            memcpy(sc + SCENE_FX_GUARD, &b->fx_guard, 4);
            uint64_t ga = b->fxq_grad ? [b->fxq_grad gpuAddress] : 0;
            memcpy(sc + SCENE_FXQ_GRAD, &ga, 8);
        }
        memcpy(sc + SCENE_FX_PREV, b->fx_prev, sizeof(b->fx_prev));
    }
    return run_chain(b, gx, gy, enabled, wait, err, errn);
}

int mtl_wait(MTLBackend *b, char *err, int errn) {
    if (!b->inflight) return 1;
    @autoreleasepool {
        id<MTLCommandBuffer> cb = b->inflight;
        b->inflight = nil;
        [cb waitUntilCompleted];
        note_gpu_time(b, cb);
        NSError *e = [cb error];
        int ok = e == nil;
        if (!ok) set_err(err, errn, [NSString stringWithFormat:@"frame: %@", e]);
        CFRelease((__bridge CFTypeRef)cb);
        return ok;
    }
}

// --- MetalFX ----------------------------------------------------------------------

void mtl_fxq_res(uint32_t *kx, uint32_t *ky) {
    const char *rs = getenv("RT_FXQ_RES");
    const int res = rs ? atoi(rs) : 4;
    *kx = res == 1 ? 1u : 2u;
    *ky = res == 4 ? 2u : 1u;
}

// ReSTIR PT Enhanced's pairing textures (Lin et al. 2026, Section 3.1): each
// texel links to one partner, and the partner links back. Consecutive link
// indices, shuffled by n_sigma tiled 2x2 random permutations (every other one
// offset diagonally by one, wrapping), move each index by roughly a normal
// distribution; texels with the same index are paired. Deltas past half the
// width wrap, so the texture tiles. Packed as int16 dx (low), dy (high).
static void gi_pairing_texture(uint32_t *out, int w, float sigma, uint32_t *rng) {
    const int n = w * w;
    int *link = malloc(sizeof(int) * n);
    for (int i = 0; i < n; i++) link[i] = i / 2;
    const int shuffles = (int)lroundf(sigma * sigma / 2.0f + 1.46f / sigma + 1.76f / (sigma * sigma) +
                                      0.656f / (sigma * sigma * sigma) + 0.5f);
    for (int it = 0; it < shuffles; it++) {
        const int off = it & 1;
        for (int by = 0; by < w; by += 2) {
            for (int bx = 0; bx < w; bx += 2) {
                int idx[4];
                for (int k = 0; k < 4; k++) {
                    const int x = (bx + (k & 1) + off) % w, y = (by + (k >> 1) + off) % w;
                    idx[k] = y * w + x;
                }
                for (int k = 3; k > 0; k--) {
                    *rng = *rng * 1664525u + 1013904223u;
                    const int j = (int)((*rng >> 8) % (uint32_t)(k + 1));
                    const int t = link[idx[k]]; link[idx[k]] = link[idx[j]]; link[idx[j]] = t;
                }
            }
        }
    }
    int *first = malloc(sizeof(int) * (n / 2));
    for (int i = 0; i < n / 2; i++) first[i] = -1;
    int *partner = malloc(sizeof(int) * n);
    for (int i = 0; i < n; i++) {
        const int l = link[i];
        if (first[l] < 0) { first[l] = i; } else { partner[i] = first[l]; partner[first[l]] = i; }
    }
    for (int i = 0; i < n; i++) {
        int dx = partner[i] % w - i % w, dy = partner[i] / w - i / w;
        if (dx > w / 2) dx -= w; else if (dx < -w / 2) dx += w;
        if (dy > w / 2) dy -= w; else if (dy < -w / 2) dy += w;
        out[i] = (uint32_t)(uint16_t)(int16_t)dx | ((uint32_t)(uint16_t)(int16_t)dy << 16);
    }
    free(link); free(first); free(partner);
}

// GI_PAIRS textures, concatenated, at the quarter-resolution sigma that
// matches the usual 30-pixel reuse radius: sqrt(8 / (9 pi)) * 15 ~ 8.
static void gi_pairing_textures(uint32_t *out) {
    uint32_t rng = 0x2545f491u;
    for (int i = 0; i < GI_PAIRS; i++) {
        gi_pairing_texture(out, gi_ptex_w[i], 8.0f, &rng);
        out += gi_ptex_w[i] * gi_ptex_w[i];
    }
}

int mtl_fx_init(MTLBackend *b, int w, int h, int fx_after, char *err, int errn) {
    @autoreleasepool {
        if (![MTLFXTemporalDenoisedScalerDescriptor supportsDevice:b->dev]) {
            set_err(err, errn, @"MetalFX denoised scaler unsupported on this device");
            return 0;
        }
        // Struct Scene's order: colour, depth, motion, normal, diffuse,
        // specular, roughness, output.
        const MTLPixelFormat fmt[8] = {
            MTLPixelFormatRGBA16Float, MTLPixelFormatR32Float, MTLPixelFormatRG16Float,
            MTLPixelFormatRGBA16Float, MTLPixelFormatRGBA16Float, MTLPixelFormatRGBA16Float,
            MTLPixelFormatR16Float, MTLPixelFormatRGBA16Float,
        };
        // The denoiser runs 1:1 at quarter resolution. The 2x upsample is
        // bounce_resolve's, guided by full-resolution depth and normals (see
        // bounce_quarter).
        // Plus a margin on every side, so what enters the screen already has
        // history (bounce_quarter). RT_FXQ_GUARD=<n> sets it in quarter-
        // resolution pixels; 0 turns it off.
        const char *gs = getenv("RT_FXQ_GUARD");
        b->fx_guard = gs ? (uint32_t)atoi(gs) : 16u;
        // RT_FXQ_RES: full-resolution pixels per bounce sample -- 4 (2x2
        // blocks, quarter resolution, the default), 2 (2x1) or 1 (every
        // pixel). Every kernel is dispatched over the full-resolution grid,
        // so an image as wide or tall as the screen has no room for the
        // margin: it goes, on both axes, for 2 and 1.
        mtl_fxq_res(&b->fxq_kx, &b->fxq_ky);
        if (b->fxq_kx == 1 || b->fxq_ky == 1) b->fx_guard = 0;
        const int kx = (int)b->fxq_kx, ky = (int)b->fxq_ky;
        const int qw = (w + kx - 1) / kx + 2 * (int)b->fx_guard, qh = (h + ky - 1) / ky + 2 * (int)b->fx_guard;
        MTLFXTemporalDenoisedScalerDescriptor *qd = [MTLFXTemporalDenoisedScalerDescriptor new];
        qd.inputWidth = qw; qd.inputHeight = qh;
        qd.outputWidth = qw; qd.outputHeight = qh;
        qd.colorTextureFormat = fmt[0];
        qd.depthTextureFormat = fmt[1];
        qd.motionTextureFormat = fmt[2];
        qd.normalTextureFormat = fmt[3];
        qd.diffuseAlbedoTextureFormat = fmt[4];
        qd.specularAlbedoTextureFormat = fmt[5];
        qd.roughnessTextureFormat = fmt[6];
        qd.outputTextureFormat = fmt[7];
        qd.autoExposureEnabled = YES;
        // New-to-view pixels (bounce_quarter): history MetalFX does not have.
        qd.reactiveMaskTextureEnabled = YES;
        qd.reactiveMaskTextureFormat = MTLPixelFormatR16Float;
        id<MTLFXTemporalDenoisedScaler> q = [qd newTemporalDenoisedScalerWithDevice:b->dev];
        if (!q) { set_err(err, errn, @"create MetalFX denoised scaler"); return 0; }
        b->fx_quarter = keep(q);
        q.depthReversed = YES;
        const MTLTextureUsage qneed[8] = {
            q.colorTextureUsage, q.depthTextureUsage, q.motionTextureUsage, q.normalTextureUsage,
            q.diffuseAlbedoTextureUsage, q.specularAlbedoTextureUsage, q.roughnessTextureUsage,
            q.outputTextureUsage,
        };
        for (int i = 0; i < 8; i++) {
            MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:fmt[i]
                                                                                           width:qw height:qh mipmapped:NO];
            td.storageMode = MTLStorageModePrivate;
            td.usage = qneed[i] | MTLTextureUsageShaderRead | MTLTextureUsageShaderWrite;
            b->fx_q[i] = keep([b->dev newTextureWithDescriptor:td]);
            if (!b->fx_q[i]) { set_err(err, errn, @"create MetalFX quarter texture"); return 0; }
        }
        q.colorTexture = b->fx_q[0];
        q.depthTexture = b->fx_q[1];
        q.motionTexture = b->fx_q[2];
        q.normalTexture = b->fx_q[3];
        q.diffuseAlbedoTexture = b->fx_q[4];
        q.specularAlbedoTexture = b->fx_q[5];
        q.roughnessTexture = b->fx_q[6];
        q.outputTexture = b->fx_q[7];
        MTLTextureDescriptor *rd = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatR16Float
                                                                                       width:qw height:qh mipmapped:NO];
        rd.storageMode = MTLStorageModePrivate;
        rd.usage = q.reactiveTextureUsage | MTLTextureUsageShaderRead | MTLTextureUsageShaderWrite;
        b->fx_q_reactive = keep([b->dev newTextureWithDescriptor:rd]);
        if (!b->fx_q_reactive) { set_err(err, errn, @"create MetalFX reactive texture"); return 0; }
        q.reactiveMaskTexture = b->fx_q_reactive;
        // fxq_grad: 4 float4s per 4x4 tile of on-screen samples, two sets by
        // frame parity: bounce_quarter keeps this frame's samples in one while
        // fxq_grad replays last frame's from the other, so the two can run at
        // the same time. Zero: no tile has a kept sample yet.
        const int tq = (((w + kx - 1) / kx + 3) / 4) * (((h + ky - 1) / ky + 3) / 4);
        b->fxq_grad = keep([b->dev newBufferWithLength:(NSUInteger)tq * 128 options:MTLResourceStorageModeShared]);
        if (!b->fxq_grad) { set_err(err, errn, @"create gradient buffer"); return 0; }
        memset([b->fxq_grad contents], 0, (size_t)tq * 128);
        // fxq_rep: the same record for every on-screen quarter texel, two
        // sets; fxq_pair: one (new, old) luminance pair each.
        const int nq = ((w + kx - 1) / kx) * ((h + ky - 1) / ky);
        b->fxq_rep = keep([b->dev newBufferWithLength:(NSUInteger)nq * 128 options:MTLResourceStorageModeShared]);
        b->fxq_pair = keep([b->dev newBufferWithLength:(NSUInteger)nq * 8 options:MTLResourceStorageModeShared]);
        if (!b->fxq_rep || !b->fxq_pair) { set_err(err, errn, @"create pair buffers"); return 0; }
        memset([b->fxq_rep contents], 0, (size_t)nq * 128);
        memset([b->fxq_pair contents], 0, (size_t)nq * 8);
        // The second denoiser, for the moving bodies (RT_FXQ_BEHIND=0: none,
        // and the bodies stay in fx_quarter's G-buffer).
        const char *beh = getenv("RT_FXQ_BEHIND");
        if (!(beh && atoi(beh) == 0)) {
            id<MTLFXTemporalDenoisedScaler> m = [qd newTemporalDenoisedScalerWithDevice:b->dev];
            if (!m) { set_err(err, errn, @"create moving-body denoiser"); return 0; }
            b->fx_mov = keep(m);
            m.depthReversed = YES;
            const MTLTextureUsage mneed[8] = {
                m.colorTextureUsage, m.depthTextureUsage, m.motionTextureUsage, m.normalTextureUsage,
                m.diffuseAlbedoTextureUsage, m.specularAlbedoTextureUsage, m.roughnessTextureUsage,
                m.outputTextureUsage,
            };
            for (int i = 0; i < 8; i++) {
                MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:fmt[i]
                                                                                               width:qw height:qh mipmapped:NO];
                td.storageMode = MTLStorageModePrivate;
                td.usage = mneed[i] | MTLTextureUsageShaderRead | MTLTextureUsageShaderWrite;
                b->fx_m[i] = keep([b->dev newTextureWithDescriptor:td]);
                if (!b->fx_m[i]) { set_err(err, errn, @"create moving-body denoiser texture"); return 0; }
            }
            m.colorTexture = b->fx_m[0];
            m.depthTexture = b->fx_m[1];
            m.motionTexture = b->fx_m[2];
            m.normalTexture = b->fx_m[3];
            m.diffuseAlbedoTexture = b->fx_m[4];
            m.specularAlbedoTexture = b->fx_m[5];
            m.roughnessTexture = b->fx_m[6];
            m.outputTexture = b->fx_m[7];
            MTLTextureDescriptor *mrd = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatR16Float
                                                                                            width:qw height:qh mipmapped:NO];
            mrd.storageMode = MTLStorageModePrivate;
            mrd.usage = m.reactiveTextureUsage | MTLTextureUsageShaderRead | MTLTextureUsageShaderWrite;
            b->fx_m_reactive = keep([b->dev newTextureWithDescriptor:mrd]);
            if (!b->fx_m_reactive) { set_err(err, errn, @"create moving-body reactive texture"); return 0; }
            m.reactiveMaskTexture = b->fx_m_reactive;
        }
        // fxq_stab's history: two sets of every quarter texel.
        b->fxq_hist = keep([b->dev newBufferWithLength:(NSUInteger)qw * qh * 2 * FXQ_TEXEL_BYTES
                                               options:MTLResourceStorageModeShared]);
        if (!b->fxq_hist) { set_err(err, errn, @"create stabiliser history"); return 0; }
        memset([b->fxq_hist contents], 0, (size_t)qw * qh * 2 * FXQ_TEXEL_BYTES);
        // ReSTIR GI, per quarter texel, margin included.
        {
            const size_t nt = (size_t)qw * qh;
            size_t ptex = 0;
            for (int i = 0; i < GI_PAIRS; i++) ptex += (size_t)gi_ptex_w[i] * gi_ptex_w[i];
            const size_t sz[6] = { nt * 2 * GI_RES_BYTES, nt * 2 * GI_SURF_BYTES, nt * GI_RES_BYTES,
                                   nt * GI_PAIRS * 16, nt * 4, ptex * 4 };
            id<MTLBuffer> *dst[6] = { &b->gi_res, &b->gi_surf, &b->gi_tmp, &b->gi_pair, &b->gi_dup, &b->gi_ptex };
            for (int i = 0; i < 6; i++) {
                *dst[i] = keep([b->dev newBufferWithLength:sz[i] options:MTLResourceStorageModeShared]);
                if (!*dst[i]) { set_err(err, errn, @"create ReSTIR GI buffers"); return 0; }
                memset([*dst[i] contents], 0, sz[i]);
            }
            gi_pairing_textures((uint32_t *)[b->gi_ptex contents]);
        }
        b->fx_after = fx_after;
        b->fx_reset = 1;
        return 1;
    }
}

void mtl_fx_frame(MTLBackend *b, int on, float told_x, float told_y, const float *w2v, const float *v2c,
                  const float *prev, int after, int reset) {
    memcpy(b->fx_prev, prev, sizeof(b->fx_prev));
    b->fx_after = after;
    // A fresh random flip, mirror, transpose and offset of each pairing
    // texture: a texture links pixels both ways, so a fixed one would pair the
    // same texels every frame (Lin et al. 2026, Section 3.2).
    static uint32_t gi_rng = 0x9e3779b9u;
    for (int i = 0; i < GI_PAIRS; i++) {
        gi_rng = gi_rng * 1664525u + 1013904223u;
        const uint32_t w = (uint32_t)gi_ptex_w[i];
        const uint32_t ox = (gi_rng >> 8) % w, oy = (gi_rng >> 16) % w;
        b->gi_xf[i] = ox | (oy << 12) | (((gi_rng >> 28) & 7u) << 24);
    }
    b->fx_active = on && b->fx_quarter;
    b->fx_told[0] = told_x;
    b->fx_told[1] = told_y;
    memcpy(&b->fx_w2v, w2v, sizeof(simd_float4x4));
    memcpy(&b->fx_v2c, v2c, sizeof(simd_float4x4));
    if (reset) b->fx_reset = 1;
    // Turning the quarter bounce on starts the gradient slots and fxq_stab's
    // history empty: what they hold is from before the cut, however long ago.
    // Safe here -- Render has collected any frame in flight before this.
    if (reset && on) {
        id<MTLBuffer> clear[] = { b->fxq_grad, b->fxq_hist, b->gi_res, b->gi_surf, b->gi_dup };
        for (int i = 0; i < 5; i++)
            if (clear[i]) memset([clear[i] contents], 0, [clear[i] length]);
    }
}


void mtl_sv_frame(MTLBackend *b, int on, int reset, const float *prev, uint32_t refresh,
                  const float *dyn, int ndyn) {
    b->sv_on = on;
    if (reset) b->sv_reset = 1;
    memcpy(b->sv_prev, prev, sizeof(b->sv_prev));
    b->sv_refresh = refresh > 16u ? 16u : refresh;
    if (ndyn < 0) ndyn = 0;
    if (ndyn > SV_DYN_MAX) ndyn = SV_DYN_MAX;
    b->sv_dyn_n = (uint32_t)ndyn;
    memset(b->sv_dyn, 0, sizeof(b->sv_dyn));
    if (ndyn > 0) memcpy(b->sv_dyn, dyn, (size_t)ndyn * 8 * sizeof(float));
}

// Whether anything moved this frame, which is when the moving bodies'
// denoiser runs.
void mtl_fx_mov_frame(MTLBackend *b, int moving) {
    b->fx_mov_want = moving;
}

// Moving bodies for the next frame: fade is one float per prims[] entry (n of
// them; 0 turns the whole mechanism off), proxy nproxy (prims[] index, fade
// bits) pairs. Written host-side into shared buffers, so the caller must not
// have a frame in flight (Render waits first).
// The volumetric medium's authored parameters (scene [fog]); mtl_pure_frame
// reads them per frame, with the RT_FOG* overrides applied there.
void mtl_fog(MTLBackend *b, int on, float density, const float *albedo, float g, int attenuate, int reset) {
    b->fog_on = on ? 1 : 0;
    b->fog_density = density;
    for (int i = 0; i < 3; i++) b->fog_albedo[i] = albedo ? albedo[i] : 1.0f;
    b->fog_g = g;
    b->fog_attenuate = attenuate ? 1 : 0;
    if (reset) b->fog_reset = 1;
}

void mtl_portals(MTLBackend *b, const void *data, int n) {
    if (!data || n != PORTAL_BYTES) {
        memset(b->portals, 0, PORTAL_BYTES);
        return;
    }
    memcpy(b->portals, data, PORTAL_BYTES);
}

void mtl_clay(MTLBackend *b, const void *data, int n) {
    if (!data || n != CLAY_BYTES) {
        memset(b->clay, 0, CLAY_BYTES);
        return;
    }
    memcpy(b->clay, data, CLAY_BYTES);
}

int mtl_floral(MTLBackend *b, int size, int level, const void *rgba) {
    @autoreleasepool {
        if (level == 0 && !b->floral) {
            MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatRGBA8Unorm
                                                                                          width:size height:size mipmapped:YES];
            td.usage = MTLTextureUsageShaderRead;
            b->floral = keep([b->dev newTextureWithDescriptor:td]);
        }
        if (!b->floral || level >= (int)b->floral.mipmapLevelCount) return 0;
        const NSUInteger n = MAX(size >> level, 1);
        [b->floral replaceRegion:MTLRegionMake2D(0, 0, n, n) mipmapLevel:level withBytes:rgba bytesPerRow:4 * n];
        return 1;
    }
}

int mtl_dyn_frame(MTLBackend *b, const float *fade, int n, const uint32_t *proxy, int nproxy) {
    @autoreleasepool {
        b->dyn_on = 0;
        b->dyn_proxy_n = 0;
        if (n <= 0 || !fade) return 1;
        size_t need = (size_t)n * sizeof(float);
        if (!b->dyn_fade || b->dyn_fade_cap < need) {
            if (b->dyn_fade) CFRelease((__bridge CFTypeRef)b->dyn_fade);
            b->dyn_fade = keep([b->dev newBufferWithLength:need options:MTLResourceStorageModeShared]);
            b->dyn_fade_cap = b->dyn_fade ? need : 0;
            if (!b->dyn_fade) return 0;
        }
        memcpy([b->dyn_fade contents], fade, need);
        if (!b->dyn_proxy) {
            b->dyn_proxy = keep([b->dev newBufferWithLength:DYN_PROXY_MAX * 8 options:MTLResourceStorageModeShared]);
            if (!b->dyn_proxy) return 0;
        }
        // DYN_PROBE_BINS float4 bins per proxy, accumulated by bounce_quarter
        // from zero.
        if (!b->dyn_probe) {
            b->dyn_probe = keep([b->dev newBufferWithLength:DYN_PROXY_MAX * DYN_PROBE_BINS * 16
                                                    options:MTLResourceStorageModeShared]);
            if (!b->dyn_probe) return 0;
        }
        memset([b->dyn_probe contents], 0, DYN_PROXY_MAX * DYN_PROBE_BINS * 16);
        if (nproxy > DYN_PROXY_MAX) nproxy = DYN_PROXY_MAX;
        if (nproxy > 0) memcpy([b->dyn_proxy contents], proxy, (size_t)nproxy * 8);
        b->dyn_proxy_n = nproxy > 0 ? (uint32_t)nproxy : 0u;
        b->dyn_on = 1;
        return 1;
    }
}

// --- MetalFX frame interpolation ---------------------------------------------------

int mtl_fi_init(MTLBackend *b, int w, int h, int output_binding, float fov_deg, char *err, int errn) {
    @autoreleasepool {
        if (![MTLFXFrameInterpolatorDescriptor supportsDevice:b->dev]) {
            set_err(err, errn, @"MetalFX frame interpolation unsupported on this device");
            return 0;
        }
        // The finished frame as the host sees it: RGBA8, tonemapped, dithered.
        MTLFXFrameInterpolatorDescriptor *d = [MTLFXFrameInterpolatorDescriptor new];
        d.inputWidth = w; d.inputHeight = h;
        d.outputWidth = w; d.outputHeight = h;
        d.colorTextureFormat = MTLPixelFormatRGBA8Unorm;
        d.outputTextureFormat = MTLPixelFormatRGBA8Unorm;
        d.depthTextureFormat = MTLPixelFormatR32Float;
        d.motionTextureFormat = MTLPixelFormatRG16Float;
        id<MTLFXFrameInterpolator> f = [d newFrameInterpolatorWithDevice:b->dev];
        if (!f) { set_err(err, errn, @"create MetalFX frame interpolator"); return 0; }
        b->fi = keep(f);
        struct { MTLPixelFormat fmt; MTLTextureUsage use; id<MTLTexture> *dst; } tex[] = {
            { MTLPixelFormatRGBA8Unorm, f.colorTextureUsage, &b->fi_color[0] },
            { MTLPixelFormatRGBA8Unorm, f.colorTextureUsage, &b->fi_color[1] },
            { MTLPixelFormatR32Float, f.depthTextureUsage, &b->fi_depth },
            { MTLPixelFormatRG16Float, f.motionTextureUsage, &b->fi_motion },
            { MTLPixelFormatRGBA8Unorm, f.outputTextureUsage, &b->fi_out },
        };
        for (int i = 0; i < 5; i++) {
            MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:tex[i].fmt
                                                                                           width:w height:h mipmapped:NO];
            td.storageMode = MTLStorageModePrivate;
            td.usage = tex[i].use | MTLTextureUsageShaderRead | MTLTextureUsageShaderWrite;
            *tex[i].dst = keep([b->dev newTextureWithDescriptor:td]);
            if (!*tex[i].dst) { set_err(err, errn, @"create frame interpolation texture"); return 0; }
        }
        b->fi_read = keep([b->dev newBufferWithLength:(NSUInteger)w * h * 4 options:MTLResourceStorageModeShared]);
        if (!b->fi_read) { set_err(err, errn, @"create frame interpolation readback"); return 0; }
        b->fi_output = output_binding;
        b->fi_fov = fov_deg;
        b->fi_w = w; b->fi_h = h;
        return 1;
    }
}

void mtl_fi_frame(MTLBackend *b, int on, float dt) {
    if (on && !b->fi_on) {
        // Last frame's copy is stale or missing: this frame only primes it.
        b->fi_have_prev = 0;
        b->fi_reset = 1;
    }
    b->fi_on = on && b->fi;
    b->fi_dt = dt;
}

int mtl_fi_read(MTLBackend *b, void *dst, size_t n) {
    if (!b->fi_on || !b->fi_valid || !b->fi_read) return 0;
    memcpy(dst, [b->fi_read contents], n);
    return 1;
}

// --- MetalFX AA -------------------------------------------------------------------

int mtl_taa_init(MTLBackend *b, int w, int h, int post_kernel, char *err, int errn) {
    @autoreleasepool {
        if (!b->fi_depth || !b->fi_motion) {
            set_err(err, errn, @"MetalFX AA needs frame interpolation's depth and motion");
            return 0;
        }
        if (![MTLFXTemporalScalerDescriptor supportsDevice:b->dev]) {
            set_err(err, errn, @"MetalFX temporal scaling unsupported on this device");
            return 0;
        }
        // Resolve to twice the size and let taa_post box-filter it down: the
        // history MetalFX resamples every frame in motion then lives at twice
        // the resolution, which halves the blur that resampling compounds.
        // Measured 2026-10-13 while turning and walking: 79-90% of the still
        // frame's sharpness kept at 1x, 89-94% at 2x, for +0.4 ms.
        // RT_TAA_2X=0 resolves at 1x.
        const char *t2 = getenv("RT_TAA_2X");
        b->taa_scale = (t2 && t2[0] == '0') ? 1 : 2;
        // Linear light in and out (Apple's placement: before tonemapping).
        MTLFXTemporalScalerDescriptor *d = [MTLFXTemporalScalerDescriptor new];
        d.inputWidth = w; d.inputHeight = h;
        d.outputWidth = w * b->taa_scale; d.outputHeight = h * b->taa_scale;
        d.colorTextureFormat = MTLPixelFormatRGBA16Float;
        d.outputTextureFormat = MTLPixelFormatRGBA16Float;
        d.depthTextureFormat = MTLPixelFormatR32Float;
        d.motionTextureFormat = MTLPixelFormatRG16Float;
        d.autoExposureEnabled = NO;
        d.reactiveMaskTextureEnabled = YES;
        d.reactiveMaskTextureFormat = MTLPixelFormatR16Float;
        id<MTLFXTemporalScaler> s = [d newTemporalScalerWithDevice:b->dev];
        if (!s) { set_err(err, errn, @"create MetalFX temporal scaler"); return 0; }
        b->taa = keep(s);
        b->taa_post = post_kernel;
        struct { MTLPixelFormat fmt; MTLTextureUsage use; int sc; id<MTLTexture> *dst; } tex[] = {
            { MTLPixelFormatRGBA16Float, s.colorTextureUsage, 1, &b->taa_hin },
            { MTLPixelFormatRGBA16Float, s.outputTextureUsage, b->taa_scale, &b->taa_hout },
            { MTLPixelFormatR16Float, s.reactiveTextureUsage, 1, &b->taa_react },
        };
        for (int i = 0; i < 3; i++) {
            MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:tex[i].fmt
                                                                                           width:w * tex[i].sc
                                                                                          height:h * tex[i].sc
                                                                                       mipmapped:NO];
            td.storageMode = MTLStorageModePrivate;
            td.usage = tex[i].use | MTLTextureUsageShaderRead | MTLTextureUsageShaderWrite;
            *tex[i].dst = keep([b->dev newTextureWithDescriptor:td]);
            if (!*tex[i].dst) { set_err(err, errn, @"create MetalFX AA texture"); return 0; }
        }
        MTLTextureDescriptor *ed = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatR16Float
                                                                                      width:1 height:1 mipmapped:NO];
        ed.storageMode = MTLStorageModeShared;
        ed.usage = MTLTextureUsageShaderRead;
        b->taa_exp = keep([b->dev newTextureWithDescriptor:ed]);
        if (!b->taa_exp) { set_err(err, errn, @"create MetalFX AA exposure"); return 0; }
        const __fp16 one = (__fp16)1.0f;
        [b->taa_exp replaceRegion:MTLRegionMake2D(0, 0, 1, 1) mipmapLevel:0 withBytes:&one bytesPerRow:2];
        b->taa_hold = keep([b->dev newBufferWithLength:(NSUInteger)w * h * 16 options:MTLResourceStorageModeShared]);
        if (!b->taa_hold) { set_err(err, errn, @"create MetalFX AA hold"); return 0; }
        memset([b->taa_hold contents], 0, (size_t)w * h * 16);
        return 1;
    }
}

void mtl_gbuf_view(MTLBackend *b, int kernel, int view) {
    b->gbuf_post = kernel;
    b->gbuf_view = view;
}

void mtl_taa_frame(MTLBackend *b, int on, float jx, float jy) {
    on = on && b->taa;
    if (on && !b->taa_on) b->taa_reset = 1;
    b->taa_on = on;
    b->taa_j[0] = on ? jx : 0.0f;
    b->taa_j[1] = on ? jy : 0.0f;
}

double mtl_gpu_ms(MTLBackend *b) { return b->gpu_ms; }
