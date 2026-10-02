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
#include "metal.h"

#define MAX_BUFFERS 40
#define MAX_BLAS 64
// One slot per entry in kernels.go's chain, which is now 16: main_, the three
// reflection passes, the six bounce passes, the four penumbra passes and the
// two AA passes.
#define MAX_KERNELS 32
// FEAT_* function constants in msl/types.h: terrain, water, campfire, then the
// eight primitive kinds.
#define PURE_FEAT_COUNT 11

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
    // The MetalFX-mode variant (function constant 0 set), used while
    // fx_active. Only trace_main has one.
    id<MTLComputePipelineState> pipe_fx;
    id<MTLIntersectionFunctionTable> geom_table_fx, block_table_fx;
    id<MTLBuffer> handle_fx;
    // What mtl_pure_set_features needs to rebuild a pure kernel.
    char name[48];
    int traces, fx_variant;
} Kernel;

typedef struct {
    id<MTLAccelerationStructure> as;
    id<MTLBuffer> boxes, pdata;
    int count;
} Blas;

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

    // The frame the GPU is still rendering when pipelined (mtl_wait).
    id<MTLCommandBuffer> inflight;

    // struct Scene from msl/scene.h: every binding's GPU address, then the
    // acceleration structures. Written each frame by mtl_pure_frame.
    id<MTLBuffer> scene;

    // MetalFX (pure mode only). fx_tex follows struct Scene's order: color,
    // depth, motion, normal, diffuse, specular, roughness, the output, and the
    // transparency overlay (which sits after the previous camera in Scene).
    id<MTLFXTemporalDenoisedScaler> fx_scaler;
    // Temporal AA: the plain temporal scaler on fx_tex[0..2] and [7]. The bounce
    // keeps its own filters in this mode.
    id<MTLFXTemporalScaler> fx_taa;
    // Quarter-resolution bounce (mode 5): a second denoiser, (w/2 x h/2) in,
    // (w x h) out, on its own low-resolution inputs in Scene's colour..roughness
    // order. Its output is fx_tex[7], shared with the other modes.
    id<MTLFXTemporalDenoisedScaler> fx_quarter;
    id<MTLTexture> fx_q[8];
    id<MTLTexture> fx_q_reactive;  // Scene.fx_reactive: new-to-view pixels
    uint32_t fx_guard;   // Scene.fx_guard: the quarter image's margin, per side
    id<MTLBuffer> fxq_grad; // Scene.fxq_grad: temporal gradient slots
    id<MTLBuffer> fxq_cells; // Scene.fxq_cells: the world-space cache
    id<MTLBuffer> fxq_cell;  // Scene.fxq_cell: each quarter texel's cell
    id<MTLBuffer> fxq_hist;  // Scene.fxq_hist: fxq_stab's two history sets
    id<MTLBuffer> svgf_q;    // Scene.svgf_q: SVGF's quarter-resolution gather
    uint32_t fxq_kx, fxq_ky; // Scene.fxq_kx, fxq_ky: the bounce image's block
    int fx_mode;         // Scene.fx_on's values: 1, 3, 4 or 5
    id<MTLTexture> fx_tex[9];
    int fx_active;       // this frame goes through MetalFX
    int fx_after;        // index of the kernel after which the scaler is encoded
    int fx_reset;
    float fx_jitter[2];   // what the shader jitters the primary ray by
    float fx_told[2];     // what the scaler is told; differs only in sign, when testing
    simd_float4x4 fx_w2v, fx_v2c;
    uint32_t fx_frame;
    float fx_prev[16];   // previous camera: pos, fwd, right, up as float4s

    // MetalFX frame interpolation (pure mode). Encoded at the end of every
    // frame it is on for: the finished output buffer is copied into
    // fi_color[fi_cur], the interpolator builds the frame halfway between it
    // and fi_color[fi_cur ^ 1] (last frame's copy), and the result is copied
    // into fi_read for the host.
    id<MTLFXFrameInterpolator> fi;
    id<MTLTexture> fi_color[2];
    id<MTLTexture> fi_depth, fi_motion, fi_out; // Scene.fi_depth, Scene.fi_motion
    id<MTLBuffer> fi_read;
    int fi_output;       // binding index of the frame's RGBA8 output buffer
    int fi_w, fi_h;
    int fi_cur;
    int fi_on;           // this frame is interpolated against the last
    int fi_have_prev;    // fi_color[fi_cur ^ 1] holds last frame
    int fi_reset;
    int fi_valid;        // fi_read holds the frame the last commit produces
    float fi_dt;
    double gpu_ms;       // the last completed frame's GPU time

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

void mtl_free(MTLBackend *b) {
    if (!b) return;
    mtl_wait(b, NULL, 0);
    @autoreleasepool {
        for (int i = 0; i < MAX_BUFFERS; i++)
            if (b->buffers[i]) CFRelease((__bridge CFTypeRef)b->buffers[i]);
        for (int i = 0; i < b->n_kernels; i++) {
            Kernel *k = &b->kernels[i];
            if (k->pipe) CFRelease((__bridge CFTypeRef)k->pipe);
            if (k->geom_table) CFRelease((__bridge CFTypeRef)k->geom_table);
            if (k->block_table) CFRelease((__bridge CFTypeRef)k->block_table);
            if (k->handle) CFRelease((__bridge CFTypeRef)k->handle);
            if (k->pipe_fx) CFRelease((__bridge CFTypeRef)k->pipe_fx);
            if (k->geom_table_fx) CFRelease((__bridge CFTypeRef)k->geom_table_fx);
            if (k->block_table_fx) CFRelease((__bridge CFTypeRef)k->block_table_fx);
            if (k->handle_fx) CFRelease((__bridge CFTypeRef)k->handle_fx);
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
        if (b->fx_scaler) CFRelease((__bridge CFTypeRef)b->fx_scaler);
        if (b->fx_taa) CFRelease((__bridge CFTypeRef)b->fx_taa);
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
        if (b->fxq_grad) CFRelease((__bridge CFTypeRef)b->fxq_grad);
        if (b->fxq_cells) CFRelease((__bridge CFTypeRef)b->fxq_cells);
        if (b->fxq_cell) CFRelease((__bridge CFTypeRef)b->fxq_cell);
        if (b->fxq_hist) CFRelease((__bridge CFTypeRef)b->fxq_hist);
        if (b->svgf_q) CFRelease((__bridge CFTypeRef)b->svgf_q);
        for (int i = 0; i < 9; i++)
            if (b->fx_tex[i]) CFRelease((__bridge CFTypeRef)b->fx_tex[i]);
        if (b->lib) CFRelease((__bridge CFTypeRef)b->lib);
        if (b->queue) CFRelease((__bridge CFTypeRef)b->queue);
        if (b->dev) CFRelease((__bridge CFTypeRef)b->dev);
        free(b);
    }
}

int mtl_alloc(MTLBackend *b, int binding, size_t size) {
    if (binding < 0 || binding >= MAX_BUFFERS) return 0;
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
    return 1;
}

int mtl_zero(MTLBackend *b, int binding, size_t len) {
    if (binding < 0 || binding >= MAX_BUFFERS || !b->buffers[binding]) return 0;
    if (len > [b->buffers[binding] length]) len = [b->buffers[binding] length];
    memset([b->buffers[binding] contents], 0, len);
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
// intersection function may not read instance_id.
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
            dst->pdata = keep([b->dev newBufferWithLength:sizeof(uint32_t) * n
                                                  options:MTLResourceStorageModeShared]);
            if (!dst->boxes || !dst->pdata) return 0;
        }
        MTLAxisAlignedBoundingBox *bb = (MTLAxisAlignedBoundingBox *)[dst->boxes contents];
        uint32_t *pd = (uint32_t *)[dst->pdata contents];
        for (int i = 0; i < count; i++) {
            bb[i].min = (MTLPackedFloat3){ bounds[i*6+0], bounds[i*6+1], bounds[i*6+2] };
            bb[i].max = (MTLPackedFloat3){ bounds[i*6+3], bounds[i*6+4], bounds[i*6+5] };
            pd[i] = gidx[i];
        }
        dst->count = count;
        return 1;
    }
}

// xf12 is object->world, three rows of four. MTLPackedFloat4x3 is four columns
// of three, so this transposes; getting it backwards places every instance at
// the inverse of where it belongs.
int mtl_accel_instance(MTLBackend *b, const float *xf12, uint32_t blas) {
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
    d->mask = 0xFFFFFFFF;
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
    g.primitiveDataStride = sizeof(uint32_t);
    g.primitiveDataElementSize = sizeof(uint32_t);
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
        // Bounce-only MetalFX (mode 4) builds its G-buffer in fx_bounce_in and
        // runs the ordinary trace_main; only the modes that reconstruct the
        // whole frame need the jittered, G-buffer-writing variant.
        int fx = b->fx_active && b->fx_mode != 4 && b->fx_mode != 5 && k->pipe_fx;
        if (fx) [enc setComputePipelineState:k->pipe_fx];
        [enc setBuffer:b->scene offset:0 atIndex:0];
        id<MTLBuffer> h = fx ? k->handle_fx : k->handle;
        if (h) [enc setBuffer:h offset:0 atIndex:1];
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
        if (b->kernels[i].geom_table_fx) [enc useResource:b->kernels[i].geom_table_fx usage:MTLResourceUsageRead];
        if (b->kernels[i].block_table_fx) [enc useResource:b->kernels[i].block_table_fx usage:MTLResourceUsageRead];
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
    for (int i = 0; i < 9; i++)
        if (b->fx_tex[i])
            [enc useResource:b->fx_tex[i] usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fx_q_reactive)
        [enc useResource:b->fx_q_reactive usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    for (int i = 0; i < 8; i++)
        if (b->fx_q[i])
            [enc useResource:b->fx_q[i] usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fi_depth)
        [enc useResource:b->fi_depth usage:MTLResourceUsageWrite];
    if (b->fxq_grad)
        [enc useResource:b->fxq_grad usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fxq_cells)
        [enc useResource:b->fxq_cells usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fxq_cell)
        [enc useResource:b->fxq_cell usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fxq_hist)
        [enc useResource:b->fxq_hist usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->svgf_q)
        [enc useResource:b->svgf_q usage:MTLResourceUsageRead | MTLResourceUsageWrite];
    if (b->fi_motion)
        [enc useResource:b->fi_motion usage:MTLResourceUsageWrite];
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
        f.fieldOfView = 60.0f; // the packer's: tan(30 deg) half-height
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

static void note_gpu_time(MTLBackend *b, id<MTLCommandBuffer> cb) {
    const CFTimeInterval t = cb.GPUEndTime - cb.GPUStartTime;
    if (t > 0) b->gpu_ms = t * 1000.0;
}

// enabled[i] gates kernel i for this frame, mirroring the conditionals in
// internal/webgpu's submitTrace: a scene with no glossy surfaces must not run
// the reflection filter, and a view with AA off must not classify or resolve.
// Running them anyway is not just wasted time -- a pass that writes pixels when
// the portable backend would not have run it changes the frame.
static int run_chain(MTLBackend *b, int gx, int gy, const int *enabled, int wait,
                     char *err, int errn);

static void encode_fx(MTLBackend *b, id<MTLCommandBuffer> cb) {
    if (b->fx_mode == 3) {
        id<MTLFXTemporalScaler> t = b->fx_taa;
        t.jitterOffsetX = b->fx_told[0];
        t.jitterOffsetY = b->fx_told[1];
        t.motionVectorScaleX = 1.0f;
        t.motionVectorScaleY = 1.0f;
        t.reset = b->fx_reset ? YES : NO;
        [t encodeToCommandBuffer:cb];
        b->fx_reset = 0;
        return;
    }
    id<MTLFXTemporalDenoisedScaler> s = b->fx_mode == 5 ? b->fx_quarter : b->fx_scaler;
    s.jitterOffsetX = b->fx_told[0];
    s.jitterOffsetY = b->fx_told[1];
    // Motion is written in pixels, current to previous; see fx_gbuffer.
    s.motionVectorScaleX = 1.0f;
    s.motionVectorScaleY = 1.0f;
    s.shouldResetHistory = b->fx_reset ? YES : NO;
    s.worldToViewMatrix = b->fx_w2v;
    s.viewToClipMatrix = b->fx_v2c;
    [s encodeToCommandBuffer:cb];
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
        for (int i = 0; i < b->n_kernels; i++) {
            if (enabled && !enabled[i]) continue;
            Kernel *k = &b->kernels[i];
            if (k->indirect >= 0) {
                if (enc) { [enc endEncoding]; enc = nil; }
                id<MTLComputeCommandEncoder> ie = [cb computeCommandEncoder];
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
                id<MTLComputeCommandEncoder> ce =
                    [cb computeCommandEncoderWithDispatchType:MTLDispatchTypeConcurrent];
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
                if (b->fx_active && j == b->fx_after && !getenv("RT_FX_BYPASS")) encode_fx(b, cb);
                i = j;
                continue;
            }
            if (!enc) { enc = [cb computeCommandEncoder]; make_resident(b, enc); }
            bind_kernel(b, enc, k);
            [enc dispatchThreadgroups:MTLSizeMake(gx, gy, 1)
                threadsPerThreadgroup:MTLSizeMake(k->tx, k->ty, 1)];
            [enc memoryBarrierWithScope:MTLBarrierScopeBuffers | MTLBarrierScopeTextures];
            if (b->fx_active && i == b->fx_after && !getenv("RT_FX_BYPASS")) {
                // MetalFX encodes into the command buffer itself, so the
                // compute encoder has to be closed around it.
                [enc endEncoding]; enc = nil;
                encode_fx(b, cb);
            }
        }
        if (enc) [enc endEncoding];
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
#define SCENE_FX_JITTER (SCENE_AA_LIST_LEN + 8)
#define SCENE_FX_TEX (SCENE_AA_LIST_LEN + 16)
// sizeof(Scene), asserted in msl/scene.h.
#define SCENE_FX_FRAME 336
#define SCENE_FX_PREV 352
#define SCENE_FX_OVERLAY 416
#define SCENE_FX_REACTIVE 424
#define SCENE_FI_DEPTH 432
#define SCENE_FI_MOTION 440
#define SCENE_FXQ_CACHE 448
#define SCENE_FX_GUARD 452
#define SCENE_FXQ_GRAD 456
#define SCENE_FXQ_CELLS 464
#define SCENE_FXQ_CELL 472
#define SCENE_FXQ_DETAIL 480
#define SCENE_FXQ_STATS 484
#define SCENE_FXQ_SEED_N 488
#define SCENE_FXQ_LIFE 492
// FxqCell in msl/scene.h, and the cache's size in cells (FXQ_CACHE_SIZE). The
// buffer holds one more, the census slot (Scene.fxq_stats).
#define FXQ_CELL_BYTES 80
#define FXQ_CACHE_CELLS (1u << 17)
#define SCENE_FXQ_HIST 496
#define SCENE_FXQ_STAB 504
#define SCENE_FXQ_STAB_MOVE 508
// FxqTexel in msl/scene.h.
#define FXQ_TEXEL_BYTES 48
#define SCENE_FXQ_STAB_CLAMP 512
#define SCENE_FXQ_KX 516
#define SCENE_FXQ_KY 520
#define SCENE_FXQ_STAB_MCLAMP 524
#define SCENE_SVGF_GRAD 528
#define SCENE_SVGF_GUARD 532
#define SCENE_SVGF_QUARTER 536
#define SCENE_SVGF_Q_LEN 540
#define SCENE_SVGF_Q 544
#define SCENE_BYTES 560

// A pipeline and, if it traces, its own intersection function tables and the
// RTTables buffer that names them. Tables are valid only for the pipeline that
// made them, so every variant needs its own.
static int build_pure_pipe(MTLBackend *b, uint32_t feat_mask, const char *name, int traces, int fx_mode,
                           id<MTLComputePipelineState> *pipe, id<MTLIntersectionFunctionTable> *gt,
                           id<MTLIntersectionFunctionTable> *bt, id<MTLBuffer> *handle,
                           char *err, int errn) {
    NSError *e = nil;
    NSString *fname = [NSString stringWithUTF8String:name];
    // FX_MODE_SET in msl/scene.h. Unset, the constant compiles the MetalFX code
    // out of the ordinary pipeline entirely. Every kernel is specialized, even
    // with nothing set: Metal refuses to build a pipeline from any function
    // that references a function constant without it, and ray_color's callers
    // all do.
    MTLFunctionConstantValues *cv = [MTLFunctionConstantValues new];
    if (fx_mode) {
        bool yes = true;
        [cv setConstantValue:&yes type:MTLDataTypeBool atIndex:0];
    }
    // FEAT_* (msl/types.h), always all set so every function sees the same.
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
    id objs[] = { k->pipe, k->geom_table, k->block_table, k->handle,
                  k->pipe_fx, k->geom_table_fx, k->block_table_fx, k->handle_fx };
    for (size_t i = 0; i < sizeof(objs) / sizeof(objs[0]); i++)
        if (objs[i]) CFRelease((__bridge CFTypeRef)objs[i]);
    k->pipe = nil; k->geom_table = nil; k->block_table = nil; k->handle = nil;
    k->pipe_fx = nil; k->geom_table_fx = nil; k->block_table_fx = nil; k->handle_fx = nil;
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
                ok = build_pure_pipe(b, mask, k->name, k->traces, 0, &nk->pipe, &nk->geom_table,
                                     &nk->block_table, &nk->handle, err, sizeof(err)) &&
                     (!k->fx_variant ||
                      build_pure_pipe(b, mask, k->name, k->traces, 1, &nk->pipe_fx, &nk->geom_table_fx,
                                      &nk->block_table_fx, &nk->handle_fx, err, sizeof(err)));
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
        k->pipe_fx = built[i].pipe_fx; k->geom_table_fx = built[i].geom_table_fx;
        k->block_table_fx = built[i].block_table_fx; k->handle_fx = built[i].handle_fx;
    }
    free(built);
    b->feat_mask = mask;
}

void mtl_kernel_overlap_next(MTLBackend *b, int i) {
    if (i >= 0 && i < b->n_kernels) b->kernels[i].overlap_next = 1;
}

int mtl_pure_kernel(MTLBackend *b, const char *name, int tx, int ty, int indirect,
                    int traces, int fx_variant, char *err, int errn) {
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
        k->traces = traces; k->fx_variant = fx_variant;
        if (!build_pure_pipe(b, b->feat_mask, name, traces, 0, &k->pipe, &k->geom_table, &k->block_table,
                             &k->handle, err, errn))
            return 0;
        if (fx_variant &&
            !build_pure_pipe(b, b->feat_mask, name, traces, 1, &k->pipe_fx, &k->geom_table_fx,
                             &k->block_table_fx, &k->handle_fx, err, errn))
            return 0;
        b->n_kernels++;
        return 1;
    }
}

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
        if (b->geom_tlas) {
            MTLResourceID g = [b->geom_tlas gpuResourceID];
            memcpy(sc + SCENE_GEOM_ACCEL, &g, 8);
        }
        if (b->block_tlas) {
            MTLResourceID bl = [b->block_tlas gpuResourceID];
            memcpy(sc + SCENE_BLOCK_ACCEL, &bl, 8);
        }
        memcpy(sc + SCENE_AA_LIST_LEN, &aa_list_len, 4);
        uint32_t fx_on = b->fx_active ? (getenv("RT_FX_BYPASS") ? 2u : (uint32_t)b->fx_mode) : 0u;
        float jit[2] = { fx_on ? b->fx_jitter[0] : 0.0f, fx_on ? b->fx_jitter[1] : 0.0f };
        memcpy(sc + SCENE_FX_ON, &fx_on, 4);
        memcpy(sc + SCENE_FX_JITTER, jit, 8);
        for (int i = 0; i < 8; i++) {
            // Mode 5 points the input and output slots at the quarter-resolution
            // set, so bounce_quarter writes the low-resolution G-buffer, and
            // bounce_resolve reads the denoised result, through the same fields.
            id<MTLTexture> t = (b->fx_mode == 5 && i < 8) ? b->fx_q[i] : b->fx_tex[i];
            MTLResourceID id = t ? [t gpuResourceID] : (MTLResourceID){0};
            memcpy(sc + SCENE_FX_TEX + 8 * i, &id, 8);
        }
        {
            MTLResourceID id = b->fx_tex[8] ? [b->fx_tex[8] gpuResourceID] : (MTLResourceID){0};
            memcpy(sc + SCENE_FX_OVERLAY, &id, 8);
            MTLResourceID rid = b->fx_q_reactive ? [b->fx_q_reactive gpuResourceID] : (MTLResourceID){0};
            memcpy(sc + SCENE_FX_REACTIVE, &rid, 8);
            MTLResourceID did = b->fi_depth ? [b->fi_depth gpuResourceID] : (MTLResourceID){0};
            memcpy(sc + SCENE_FI_DEPTH, &did, 8);
            MTLResourceID mid = b->fi_motion ? [b->fi_motion gpuResourceID] : (MTLResourceID){0};
            memcpy(sc + SCENE_FI_MOTION, &mid, 8);
        }
        {
            // Quarter-resolution bounce's world-space cache (fxq_cache_*):
            // opt-in with RT_FXQ_CACHE=1. MetalFX alone is the default.
            const char *cs = getenv("RT_FXQ_CACHE");
            float on = (cs && cs[0] == '1') ? 1.0f : 0.0f;
            memcpy(sc + SCENE_FXQ_CACHE, &on, 4);
            const char *ds = getenv("RT_FXQ_DETAIL");
            float detail = ds ? (float)atof(ds) : 0.5f;
            memcpy(sc + SCENE_FXQ_DETAIL, &detail, 4);
            const char *ss = getenv("RT_FXQ_STATS");
            uint32_t stats = (ss && ss[0] && ss[0] != '0') ? 1u : 0u;
            memcpy(sc + SCENE_FXQ_STATS, &stats, 4);
            const char *es = getenv("RT_FXQ_SEED");
            float seed_n = es ? (float)atof(es) : 0.0f;
            if (!(seed_n >= 0.0f)) seed_n = 0.0f;
            memcpy(sc + SCENE_FXQ_SEED_N, &seed_n, 4);
            const char *ls = getenv("RT_FXQ_LIFE");
            uint32_t life = ls ? (uint32_t)atoi(ls) : 60u;
            if (life < 1u) life = 1u;
            memcpy(sc + SCENE_FXQ_LIFE, &life, 4);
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
            // SVGF's temporal gradients, guard band and quarter gather: on
            // by default, RT_SVGF_*=0 turns each off. The host enables the
            // matching kernels (renderer.go).
            const char *sg = getenv("RT_SVGF_GRAD");
            uint32_t svgf_grad = (!(sg && sg[0] == '0') && b->fxq_grad) ? 1u : 0u;
            memcpy(sc + SCENE_SVGF_GRAD, &svgf_grad, 4);
            const char *sgb = getenv("RT_SVGF_GUARD");
            uint32_t svgf_guard = (!(sgb && sgb[0] == '0') && b->fxq_hist && b->fx_guard > 0) ? 1u : 0u;
            memcpy(sc + SCENE_SVGF_GUARD, &svgf_guard, 4);
            const char *sq = getenv("RT_SVGF_QUARTER");
            // 1 (default) gathers each block's top-left pixel, 2 rotates
            // through the block by frame.
            uint32_t svgf_quarter = 0u;
            if (b->svgf_q) svgf_quarter = (sq && sq[0] == '2') ? 2u : (sq && sq[0] == '0') ? 0u : 1u;
            memcpy(sc + SCENE_SVGF_QUARTER, &svgf_quarter, 4);
            // What a frame of SVGF's quarter gather adds to the history
            // length (RT_SVGF_Q_LEN, 0.5): the same window in frames as
            // half-rate full SVGF, which halved the still noise.
            const char *ql = getenv("RT_SVGF_Q_LEN");
            float q_len = ql ? (float)atof(ql) : 0.5f;
            if (!(q_len > 0.0f)) q_len = 0.5f;
            memcpy(sc + SCENE_SVGF_Q_LEN, &q_len, 4);
            uint64_t qa = b->svgf_q ? [b->svgf_q gpuAddress] : 0;
            memcpy(sc + SCENE_SVGF_Q, &qa, 8);
            uint64_t ha = b->fxq_hist ? [b->fxq_hist gpuAddress] : 0;
            memcpy(sc + SCENE_FXQ_HIST, &ha, 8);
            uint64_t ca = b->fxq_cells ? [b->fxq_cells gpuAddress] : 0;
            memcpy(sc + SCENE_FXQ_CELLS, &ca, 8);
            uint64_t ci = b->fxq_cell ? [b->fxq_cell gpuAddress] : 0;
            memcpy(sc + SCENE_FXQ_CELL, &ci, 8);
            memcpy(sc + SCENE_FX_GUARD, &b->fx_guard, 4);
            uint64_t ga = b->fxq_grad ? [b->fxq_grad gpuAddress] : 0;
            memcpy(sc + SCENE_FXQ_GRAD, &ga, 8);
        }
        memcpy(sc + SCENE_FX_FRAME, &b->fx_frame, 4);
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

// Debug census of the quarter-resolution bounce's world-space cache
// (RT_FXQ_STATS). out[0] cells in use, out[1] cells with a non-finite mean or
// MetalFX average, out[2] cells at the last probe of their chain (a full chain
// fails inserts), out[3] the longest probe distance, out[4] non-finite
// gradient floats, out[5] cells at FXQ_CACHE_MAX_N samples. From the census
// slot, summed since the last call and then cleared: out[6] shown samples
// tallied, out[7] their summed cache coverage, out[8] summed coverage times
// maturity, out[9] summed coverage times young share, out[10] cells created,
// out[11] failed inserts. Reads the shared buffers directly, so only call it
// with no frame in flight.
// The cache's cells, census slot excluded, for RT_FXQ_DUMP: its contents and
// size in bytes (0 without the cache). Only with no frame in flight.
const void *mtl_fxq_cells(MTLBackend *b, size_t *n) {
    *n = b->fxq_cells ? (size_t)FXQ_CACHE_CELLS * FXQ_CELL_BYTES : 0;
    return b->fxq_cells ? [b->fxq_cells contents] : NULL;
}

void mtl_fxq_stats(MTLBackend *b, double *out) {
    for (int i = 0; i < 12; i++) out[i] = 0;
    if (!b->fxq_cells) return;
    uint8_t *base = (uint8_t *)[b->fxq_cells contents];
    for (uint32_t s = 0; s < FXQ_CACHE_CELLS; s++) {
        const uint8_t *c = base + (size_t)s * FXQ_CELL_BYTES;
        uint32_t key;
        memcpy(&key, c, 4);
        if (key == 0) continue;
        out[0]++;
        float v[7]; // mean_r..n, cur_r..cur_b: FxqCell's floats from byte 44
        memcpy(v, c + 44, sizeof v);
        for (int k = 0; k < 7; k++) {
            if (!isfinite(v[k])) { out[1]++; break; }
        }
        if (v[3] >= 512.0f) out[5]++;
        const uint32_t d = (s - key) & (FXQ_CACHE_CELLS - 1u);
        if (d == 7) out[2]++;
        if ((double)d > out[3]) out[3] = d;
    }
    out[3] += 1;
    if (b->fxq_grad) {
        const float *g = (const float *)[b->fxq_grad contents];
        const size_t nf = [b->fxq_grad length] / sizeof(float);
        for (size_t i = 0; i < nf; i++) {
            if (!isfinite(g[i])) out[4]++;
        }
    }
    // The census slot: FxqCell's acc_r, acc_g, acc_b at 8, acc_n at 20, fx_n
    // at 36, chg at 40.
    uint8_t *st = base + (size_t)FXQ_CACHE_CELLS * FXQ_CELL_BYTES;
    float f[3];
    uint32_t u;
    memcpy(f, st + 8, sizeof f);
    memcpy(&u, st + 20, 4); out[6] = u;
    out[7] = f[0]; out[8] = f[1]; out[9] = f[2];
    memcpy(&u, st + 36, 4); out[10] = u;
    memcpy(&u, st + 40, 4); out[11] = u;
    memset(st, 0, FXQ_CELL_BYTES);
}

// --- MetalFX ----------------------------------------------------------------------

void mtl_fxq_res(uint32_t *kx, uint32_t *ky) {
    const char *rs = getenv("RT_FXQ_RES");
    const int res = rs ? atoi(rs) : 4;
    *kx = res == 1 ? 1u : 2u;
    *ky = res == 4 ? 2u : 1u;
}

int mtl_fx_init(MTLBackend *b, int w, int h, int fx_after, char *err, int errn) {
    @autoreleasepool {
        if (![MTLFXTemporalDenoisedScalerDescriptor supportsDevice:b->dev]) {
            set_err(err, errn, @"MetalFX denoised scaler unsupported on this device");
            return 0;
        }
        const MTLPixelFormat fmt[9] = {
            MTLPixelFormatRGBA16Float, MTLPixelFormatR32Float, MTLPixelFormatRG16Float,
            MTLPixelFormatRGBA16Float, MTLPixelFormatRGBA16Float, MTLPixelFormatRGBA16Float,
            MTLPixelFormatR16Float, MTLPixelFormatRGBA16Float, MTLPixelFormatRGBA16Float,
        };
        MTLFXTemporalDenoisedScalerDescriptor *d = [MTLFXTemporalDenoisedScalerDescriptor new];
        d.inputWidth = w; d.inputHeight = h;
        // 1:1. Upscaling is a separate decision (metal-transition.md).
        d.outputWidth = w; d.outputHeight = h;
        d.colorTextureFormat = fmt[0];
        d.depthTextureFormat = fmt[1];
        d.motionTextureFormat = fmt[2];
        d.normalTextureFormat = fmt[3];
        d.diffuseAlbedoTextureFormat = fmt[4];
        d.specularAlbedoTextureFormat = fmt[5];
        d.roughnessTextureFormat = fmt[6];
        d.outputTextureFormat = fmt[7];
        // Glass reflections: deterministic, and a second surface the one-slot
        // G-buffer cannot describe, so they bypass the denoiser.
        d.transparencyOverlayTextureEnabled = YES;
        d.transparencyOverlayTextureFormat = fmt[8];
        // Linear radiance straight from the tracer, tonemapped afterwards.
        // RT_FX_EXPOSURE=<v> replaces auto exposure with a fixed value (a
        // diagnostic for the energy the denoiser loses; see metal-pure.md).
        const char *fixed_exposure = getenv("RT_FX_EXPOSURE");
        d.autoExposureEnabled = fixed_exposure ? NO : YES;
        id<MTLFXTemporalDenoisedScaler> s = [d newTemporalDenoisedScalerWithDevice:b->dev];
        if (!s) { set_err(err, errn, @"create MetalFX denoised scaler"); return 0; }
        b->fx_scaler = keep(s);
        s.depthReversed = YES;

        // Temporal AA: the plain temporal scaler, no denoiser, on the same colour,
        // depth, motion and output textures. Created before them so they can be
        // made with the usage both scalers ask for.
        MTLFXTemporalScalerDescriptor *tsd = [MTLFXTemporalScalerDescriptor new];
        tsd.inputWidth = w; tsd.inputHeight = h;
        tsd.outputWidth = w; tsd.outputHeight = h;
        tsd.colorTextureFormat = fmt[0];
        tsd.depthTextureFormat = fmt[1];
        tsd.motionTextureFormat = fmt[2];
        tsd.outputTextureFormat = fmt[7];
        tsd.autoExposureEnabled = fixed_exposure ? NO : YES;
        id<MTLFXTemporalScaler> taa = [MTLFXTemporalScalerDescriptor supportsDevice:b->dev]
            ? [tsd newTemporalScalerWithDevice:b->dev] : nil;
        if (taa) {
            b->fx_taa = keep(taa);
            taa.depthReversed = YES;
        }
        MTLTextureUsage taa_need[9] = {0};
        if (taa) {
            taa_need[0] = taa.colorTextureUsage;
            taa_need[1] = taa.depthTextureUsage;
            taa_need[2] = taa.motionTextureUsage;
            taa_need[7] = taa.outputTextureUsage;
        }

        // Quarter-resolution bounce: the same denoiser, 1:1 at quarter
        // resolution. The 2x upsample is bounce_resolve's, guided by
        // full-resolution depth and normals (see bounce_quarter). No overlay --
        // it only ever sees the bounce.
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
        qd.autoExposureEnabled = fixed_exposure ? NO : YES;
        // New-to-view pixels (bounce_quarter): history MetalFX does not have.
        qd.reactiveMaskTextureEnabled = YES;
        qd.reactiveMaskTextureFormat = MTLPixelFormatR16Float;
        id<MTLFXTemporalDenoisedScaler> q = [qd newTemporalDenoisedScalerWithDevice:b->dev];
        if (q) {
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
            // fxq_grad: 4 float4s per 4x4 tile of on-screen samples.
            {
                const int tq = (((w + kx - 1) / kx + 3) / 4) * (((h + ky - 1) / ky + 3) / 4);
                // Two sets, by frame parity: bounce_quarter keeps this
                // frame's samples in one while fxq_grad replays last frame's
                // from the other, so the two can run at the same time.
                b->fxq_grad = keep([b->dev newBufferWithLength:(NSUInteger)tq * 128
                                                       options:MTLResourceStorageModeShared]);
                if (!b->fxq_grad) { set_err(err, errn, @"create gradient buffer"); return 0; }
                // Zero: no tile has a kept sample yet.
                memset([b->fxq_grad contents], 0, (size_t)tq * 128);
                // The world-space cache, empty (key 0), and a cell index per
                // quarter texel, margin included.
                b->fxq_cells = keep([b->dev newBufferWithLength:(NSUInteger)(FXQ_CACHE_CELLS + 1) * FXQ_CELL_BYTES
                                                        options:MTLResourceStorageModeShared]);
                b->fxq_cell = keep([b->dev newBufferWithLength:(NSUInteger)qw * qh * 8
                                                       options:MTLResourceStorageModeShared]);
                if (!b->fxq_cells || !b->fxq_cell) { set_err(err, errn, @"create cache buffers"); return 0; }
                // fxq_stab's history: two sets of every quarter texel.
                b->fxq_hist = keep([b->dev newBufferWithLength:(NSUInteger)qw * qh * 2 * FXQ_TEXEL_BYTES
                                                       options:MTLResourceStorageModeShared]);
                if (!b->fxq_hist) { set_err(err, errn, @"create stabiliser history"); return 0; }
                memset([b->fxq_hist contents], 0, (size_t)qw * qh * 2 * FXQ_TEXEL_BYTES);
                // SVGF's quarter-resolution gather, one float4 per texel.
                b->svgf_q = keep([b->dev newBufferWithLength:(NSUInteger)qw * qh * 16
                                                     options:MTLResourceStorageModePrivate]);
                if (!b->svgf_q) { set_err(err, errn, @"create SVGF quarter buffer"); return 0; }
                memset([b->fxq_cells contents], 0, (size_t)(FXQ_CACHE_CELLS + 1) * FXQ_CELL_BYTES);
                memset([b->fxq_cell contents], 0xff, (size_t)qw * qh * 8);
            }
            if (!b->fx_q_reactive) { set_err(err, errn, @"create MetalFX reactive texture"); return 0; }
            q.reactiveMaskTexture = b->fx_q_reactive;
        }

        const MTLTextureUsage need[9] = {
            s.colorTextureUsage, s.depthTextureUsage, s.motionTextureUsage, s.normalTextureUsage,
            s.diffuseAlbedoTextureUsage, s.specularAlbedoTextureUsage, s.roughnessTextureUsage,
            s.outputTextureUsage, s.transparencyOverlayTextureUsage,
        };
        for (int i = 0; i < 9; i++) {
            MTLTextureDescriptor *td = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:fmt[i]
                                                                                           width:w height:h mipmapped:NO];
            td.storageMode = MTLStorageModePrivate;
            td.usage = need[i] | taa_need[i] | MTLTextureUsageShaderRead | MTLTextureUsageShaderWrite;
            b->fx_tex[i] = keep([b->dev newTextureWithDescriptor:td]);
            if (!b->fx_tex[i]) { set_err(err, errn, @"create MetalFX texture"); return 0; }
        }
        s.colorTexture = b->fx_tex[0];
        s.depthTexture = b->fx_tex[1];
        s.motionTexture = b->fx_tex[2];
        s.normalTexture = b->fx_tex[3];
        s.diffuseAlbedoTexture = b->fx_tex[4];
        s.specularAlbedoTexture = b->fx_tex[5];
        s.roughnessTexture = b->fx_tex[6];
        s.outputTexture = b->fx_tex[7];
        if (fixed_exposure) {
            MTLTextureDescriptor *ed = [MTLTextureDescriptor texture2DDescriptorWithPixelFormat:MTLPixelFormatR16Float
                                                                                          width:1 height:1 mipmapped:NO];
            ed.storageMode = MTLStorageModeShared;
            ed.usage = MTLTextureUsageShaderRead;
            id<MTLTexture> et = [b->dev newTextureWithDescriptor:ed];
            __fp16 v = (__fp16)atof(fixed_exposure);
            [et replaceRegion:MTLRegionMake2D(0, 0, 1, 1) mipmapLevel:0 withBytes:&v bytesPerRow:2];
            s.exposureTexture = keep(et);
            if (taa) taa.exposureTexture = et;
        }
        s.transparencyOverlayTexture = b->fx_tex[8];
        if (taa) {
            taa.colorTexture = b->fx_tex[0];
            taa.depthTexture = b->fx_tex[1];
            taa.motionTexture = b->fx_tex[2];
            taa.outputTexture = b->fx_tex[7];
        }
        if (q) {
            if (fixed_exposure) q.exposureTexture = s.exposureTexture;
        }
        b->fx_after = fx_after;
        b->fx_reset = 1;
        return 1;
    }
}

void mtl_fx_frame(MTLBackend *b, int on, float jx, float jy, float told_x, float told_y,
                  const float *w2v, const float *v2c, uint32_t frame, const float *prev,
                  int after, int reset) {
    b->fx_frame = frame;
    memcpy(b->fx_prev, prev, sizeof(b->fx_prev));
    // on is the mode, msl/scene.h's values: 1 the denoiser on the whole frame,
    // 3 temporal AA, 4 the denoiser on the bounce alone.
    b->fx_active = ((on == 1 || on == 4) && b->fx_scaler) || (on == 3 && b->fx_taa) ||
                   (on == 5 && b->fx_quarter);
    b->fx_mode = on;
    // Where in the chain the scaler is encoded: after fx_color for the modes
    // that reconstruct the finished frame, after fx_bounce_in for mode 4, which
    // sits where the bounce filters would have run.
    b->fx_after = after;
    b->fx_jitter[0] = jx;
    b->fx_jitter[1] = jy;
    b->fx_told[0] = told_x;
    b->fx_told[1] = told_y;
    memcpy(&b->fx_w2v, w2v, sizeof(simd_float4x4));
    memcpy(&b->fx_v2c, v2c, sizeof(simd_float4x4));
    if (reset) b->fx_reset = 1;
    // Entering quarter mode starts the world-space cache and the gradient
    // slots empty: what they hold is from before the cut, however long ago.
    // Safe here -- Render has collected any frame in flight before this.
    if (reset && on == 5) {
        if (b->fxq_cells) memset([b->fxq_cells contents], 0, [b->fxq_cells length]);
        if (b->fxq_grad) memset([b->fxq_grad contents], 0, [b->fxq_grad length]);
        if (b->fxq_hist) memset([b->fxq_hist contents], 0, [b->fxq_hist length]);
    }
}


// --- MetalFX frame interpolation ---------------------------------------------------

int mtl_fi_init(MTLBackend *b, int w, int h, int output_binding, char *err, int errn) {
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

double mtl_gpu_ms(MTLBackend *b) { return b->gpu_ms; }
