// C surface for the Metal backend. See metal.m, and renderer.go for the caller.
#ifndef RT_METAL_H
#define RT_METAL_H

#include <stddef.h>
#include <stdint.h>

typedef struct MTLBackend MTLBackend;

// The library is the embedded pure.metallib; see genpure.sh.
MTLBackend *mtl_new(const void *lib, size_t lib_len, char *err, int errn);
void mtl_free(MTLBackend *b);
int mtl_supported(void);

// Buffers are keyed by binding (struct Scene in msl/scene.h) and allocated once. mtl_write copies a
// frame's bytes in; bindings the frame does not touch keep what they had,
// which is what makes a static scene cost nothing to re-upload.
int mtl_alloc(MTLBackend *b, int binding, size_t size);
int mtl_write(MTLBackend *b, int binding, const void *data, size_t len);
// mtl_write_at copies len bytes to byte offset off of a binding: a partial
// update of a buffer the rest of which keeps what it had.
int mtl_write_at(MTLBackend *b, int binding, size_t off, const void *data, size_t len);
int mtl_zero(MTLBackend *b, int binding, size_t len);
int mtl_read(MTLBackend *b, int binding, void *dst, size_t len);

// Acceleration structures: one for the geometry, one for the shadow blockers.
// mtl_accel_blas hands over one structure's boxes, mtl_accel_build builds both.
int mtl_accel_blas(MTLBackend *b, int blocker, const float *bounds,
                   const uint32_t *gidx, int count);
// Moving bodies for the next frame (Scene.dyn_fade, dyn_proxy); n = 0 turns
// them off.
int mtl_dyn_frame(MTLBackend *b, const float *fade, int n, const uint32_t *proxy, int nproxy);
// The haze this frame, off when on is 0: the media of every level and then of
// every [[fog_box]] (Scene.fog_air), the boxes (Scene.fog_box), last frame's camera
// (Scene.fog_prev), what haze is seen through (Scene.fog_gate; ngate -1: the camera
// stands in it), how far the volume reaches, and whether its history is invalid.
void mtl_fog(MTLBackend *b, int on, const float *air, const float *boxes, int nbox, const float *gates, int ngate, const float *prev, float far_t, int reset);
// The clay face (msl/clay_decl.h ClayFace, 368 bytes), copied into the scene
// buffer from the next frame on. NULL, or any other size, turns it off.
void mtl_clay(MTLBackend *b, const void *data, int n);
// One mip level of the floral wallpaper's tile, whose level 0 is size x size
// RGBA8. Level 0 first: it makes the texture.
int mtl_floral(MTLBackend *b, int size, int level, const void *rgba);
// The pictures from files (internal/texture/image.go): makes room for count
// slices, size x size sRGB; then one slice's pixels; then their mip levels.
int mtl_images(MTLBackend *b, int size, int count);
void mtl_image(MTLBackend *b, int slice, const void *rgba);
void mtl_images_done(MTLBackend *b);
void mtl_portals(MTLBackend *b, const void *data, int n);
// moving: something in view moved this frame, for the moving bodies' denoiser.
// light: something moved that changes the light, for fxq_pairs.
void mtl_fx_mov_frame(MTLBackend *b, int moving, int light);
int mtl_accel_build(MTLBackend *b, char *err, int errn);
// mtl_accel_move re-bounds one box (6 floats); mtl_accel_update then refits
// both structures, keeping their topology, or, with rebuild set, replaces them
// by freshly built ones. Neither waits for the GPU.
void mtl_accel_move(MTLBackend *b, int blocker, int at, const float *box);
// (bit 0 of which: the geometry, bit 1: the blockers; a rebuild does both)
int mtl_accel_update(MTLBackend *b, int rebuild, int which, char *err, int errn);
// The rotation the structures are built in, as 3 rows world -> structure; NULL
// for the world's own frame.
void mtl_accel_frame(MTLBackend *b, const float *rows9);

// Kernels are added once, in dispatch order. They take the scene argument
// buffer (msl/scene.h) at index 0 and, when traces is set, their RTTables at 1.
int mtl_pure_kernel(MTLBackend *b, const char *name, int tx, int ty, int indirect,
                    int traces, char *err, int errn);
// A frame starts with mtl_frame_begin, before anything is written for it. With
// staging, the frame before may still be rendering: the writes are then made by
// the GPU, in order, and mtl_settle waits for that frame and turns staging off
// (for what cannot be staged: new buffers, a rebuild). wait=0 submits without
// waiting; mtl_wait collects the oldest submitted frame, whose picture
// mtl_read_frame then copies out. At most two may be pending.
void mtl_frame_begin(MTLBackend *b, int staging);
void mtl_settle(MTLBackend *b);
int mtl_pending(MTLBackend *b);
// mtl_output names the binding that holds the finished picture, and its size.
void mtl_output(MTLBackend *b, int binding, size_t len);
int mtl_read_frame(MTLBackend *b, void *dst, size_t len);
int mtl_pure_frame(MTLBackend *b, int gx, int gy, const int *enabled, uint32_t aa_list_len,
                   int wait, char *err, int errn);
int mtl_wait(MTLBackend *b, char *err, int errn);
// RT_FXQ_RES's block for the bounce image: full-resolution pixels per sample
// on each axis (1 or 2).
void mtl_fxq_res(uint32_t *kx, uint32_t *ky);
// Lets kernel i's dispatch run alongside the next one: no barrier between them.
// Only for kernels with no data dependency on each other.
void mtl_kernel_overlap_next(MTLBackend *b, int i);
// Asks for every pipeline to be rebuilt with the FEAT_* function
// constants in mask (bit i is msl/types.h's constant i + 1). The build runs in
// the background; the next mtl_pure_frame after it finishes swaps it in, and
// until then frames render with the current pipelines. Returns 1 when a build
// was started, 0 when mask was already the target.
int mtl_pure_set_features(MTLBackend *b, uint32_t mask);
void mtl_pure_wait_features(MTLBackend *b);

// The quarter-resolution MetalFX bounce. fx_after is the kernel
// index after which the denoiser is encoded (mtl_fx_frame's `after` moves it
// per frame). mtl_fx_frame sets the offset
// MetalFX is told (pixels), the column-major world->view and view->clip
// matrices and the previous camera; on=0 renders without the denoiser.
int mtl_fx_init(MTLBackend *b, int w, int h, int fx_after, char *err, int errn);
void mtl_fx_frame(MTLBackend *b, int on, float told_x, float told_y, const float *w2v, const float *v2c,
                  const float *prev, int after, int reset);

// MetalFX frame interpolation. mtl_fi_frame turns it on for the
// next frame, with the time since the last one; mtl_fi_read copies out the
// frame halfway between the last collected frame and the one before it, and
// returns 0 when there is none (off, or the first frame after turning on).
int mtl_fi_init(MTLBackend *b, int w, int h, int output_binding, float fov_deg, char *err, int errn);
void mtl_fi_frame(MTLBackend *b, int on, float dt);
int mtl_fi_read(MTLBackend *b, void *dst, size_t n);
// MetalFX AA (after mtl_fi_init: it shares fi_gbuffer's depth and
// motion). A temporal scaler at 1:1 resolves the finished frame in place.
// mtl_taa_frame arms it for the next frame with the primary rays' sub-pixel
// jitter (pixels from the centre, y down); turning it on resets its history.
int mtl_taa_init(MTLBackend *b, int w, int h, int post_kernel, char *err, int errn);
void mtl_taa_frame(MTLBackend *b, int on, float jx, float jy);
// The G-buffer debug view (View.GBufferView, 0 off): kernel draws it over the
// finished frame, after MetalFX AA's taa_post.
void mtl_gbuf_view(MTLBackend *b, int kernel, int view);
// Shadow visibility reuse (plans/shadow-visibility-reuse.md), for
// the next frame: on, reset (last frame's answers are not this scene's), the
// previous camera (pos, fwd, right, up as float4s), the refresh period in
// frames (0 never, at most 16), and up to SV_DYN_MAX boxes (min xyz, pad, max
// xyz, pad) swept by blockers that moved since the last frame.
#define SV_DYN_MAX 16
void mtl_sv_frame(MTLBackend *b, int on, int reset, const float *prev, uint32_t refresh,
                  const float *dyn, int ndyn);

// GPU time of the last completed frame, milliseconds.
double mtl_gpu_ms(MTLBackend *b);

// mtl_aa_frame tells the host whether the frame about to be submitted
// changed nothing since the last one -- camera, render settings, scene data --
// which is what lets AA taps be reused (msl/trace_decl.h AA_MODE_REUSE).
void mtl_aa_frame(MTLBackend *b, int static_frame);

// Per-pass GPU timing. mtl_pass_timing turns it on or off; on returns 0 where
// the device cannot timestamp at encoder boundaries. While on, each kernel runs
// in an encoder of its own, which costs a little. mtl_pass_times copies the
// last completed frame's passes (kernel index, overlapping partner or -1,
// start offset from the first pass and duration, ms) and returns how many.
int mtl_pass_timing(MTLBackend *b, int on);
int mtl_pass_times(MTLBackend *b, int *k1, int *k2, double *start_ms, double *ms, int max);
// The last completed frame's GPU start, and the host clock now, in seconds
// (mach_absolute_time): they place the passes on a CPU timeline.
double mtl_pass_gpu_start(MTLBackend *b);
double mtl_host_now(void);

#endif
