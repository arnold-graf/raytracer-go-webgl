// C surface for the Metal backend. See metal.m, and renderer.go for the caller.
#ifndef RT_METAL_H
#define RT_METAL_H

#include <stddef.h>
#include <stdint.h>

typedef struct MTLBackend MTLBackend;

// The library is the embedded trace.metallib; see gen.sh.
MTLBackend *mtl_new(const void *lib, size_t lib_len, char *err, int errn);
void mtl_free(MTLBackend *b);
int mtl_supported(void);

// Buffers are keyed by WGSL binding and allocated once. mtl_write copies a
// frame's bytes in; bindings the frame does not touch keep what they had,
// which is what makes a static scene cost nothing to re-upload.
int mtl_alloc(MTLBackend *b, int binding, size_t size);
int mtl_write(MTLBackend *b, int binding, const void *data, size_t len);
int mtl_zero(MTLBackend *b, int binding, size_t len);
int mtl_read(MTLBackend *b, int binding, void *dst, size_t len);

// Acceleration structures. begin/add_blas/add_instance/build replaces
// everything; refit keeps the topology and updates bounds in place, which is
// the analogue of bvh_refit.go and is what a moving scene uses.
int mtl_accel_begin(MTLBackend *b, int n_geom, int n_blocker, int n_inst);
int mtl_accel_blas(MTLBackend *b, int blocker, int slot, const float *bounds,
                   const uint32_t *gidx, int count);
int mtl_accel_instance(MTLBackend *b, const float *xf12, uint32_t blas);
int mtl_accel_build(MTLBackend *b, char *err, int errn);
int mtl_accel_refit(MTLBackend *b, char *err, int errn);

// Kernels are added once, in dispatch order. map[i] is the WGSL binding for
// Metal argument i; indirect is the binding holding dispatch arguments, or -1.
int mtl_kernel(MTLBackend *b, const char *name, const int *map, int nmap,
               int tx, int ty, int indirect, const int *tg_bytes, int n_tg,
               int traces, int prims_b, int blockers_b, int holes_b,
               int sizes_b, int rt_handle_idx, char *err, int errn);

// Runs the whole chain once and blocks until it completes.
// enabled[i] gates kernel i for this frame; NULL runs them all.
int mtl_frame(MTLBackend *b, int gx, int gy, const int *enabled, int wait, char *err, int errn);

// Bindless mode, for pure.metallib (see msl/scene.h). Kernels take the scene
// argument buffer at index 0 and, when traces is set, their RTTables at 1.
int mtl_pure_kernel(MTLBackend *b, const char *name, int tx, int ty, int indirect,
                    int traces, int fx_variant, char *err, int errn);
// wait=0 commits without waiting (pipelining); mtl_wait collects that frame
// and must run before anything the frame reads is written again.
int mtl_pure_frame(MTLBackend *b, int gx, int gy, const int *enabled, uint32_t aa_list_len,
                   int wait, char *err, int errn);
int mtl_wait(MTLBackend *b, char *err, int errn);
// RT_FXQ_RES's block for the bounce image: full-resolution pixels per sample
// on each axis (1 or 2).
void mtl_fxq_res(uint32_t *kx, uint32_t *ky);
// Debug census of the quarter-resolution bounce cache (RT_FXQ_STATS); see metal.m.
void mtl_fxq_stats(MTLBackend *b, double *out);
const void *mtl_fxq_cells(MTLBackend *b, size_t *n);
// Lets kernel i's dispatch run alongside the next one: no barrier between them.
// Only for kernels with no data dependency on each other.
void mtl_kernel_overlap_next(MTLBackend *b, int i);
// Asks for every pure pipeline to be rebuilt with the FEAT_* function
// constants in mask (bit i is msl/types.h's constant i + 1). The build runs in
// the background; the next mtl_pure_frame after it finishes swaps it in, and
// until then frames render with the current pipelines. Returns 1 when a build
// was started, 0 when mask was already the target.
int mtl_pure_set_features(MTLBackend *b, uint32_t mask);

// MetalFX denoising at 1:1 (pure mode). fx_after is the kernel index after which
// the scaler is encoded. mtl_fx_frame sets this frame's jitter (pixels) and the
// column-major world->view and view->clip matrices; on=0 renders without it.
int mtl_fx_init(MTLBackend *b, int w, int h, int fx_after, char *err, int errn);
void mtl_fx_frame(MTLBackend *b, int on, float jx, float jy, float told_x, float told_y,
                  const float *w2v, const float *v2c, uint32_t frame, const float *prev,
                  int after, int reset);

// MetalFX frame interpolation (pure mode). mtl_fi_frame turns it on for the
// next frame, with the time since the last one; mtl_fi_read copies out the
// frame halfway between the last collected frame and the one before it, and
// returns 0 when there is none (off, or the first frame after turning on).
int mtl_fi_init(MTLBackend *b, int w, int h, int output_binding, char *err, int errn);
void mtl_fi_frame(MTLBackend *b, int on, float dt);
int mtl_fi_read(MTLBackend *b, void *dst, size_t n);
// GPU time of the last completed frame, milliseconds.
double mtl_gpu_ms(MTLBackend *b);

#endif
