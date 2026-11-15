// platform.h -- clayface's AVFoundation shim: camera and microphone capture
// and the raw webcam recording. Go never holds an Objective-C object; it gets
// opaque handles and a narrow C API, and the shim calls back into Go (the
// go* functions in callbacks.go) from AVFoundation's own queues.
//
// Every timestamp is host time in nanoseconds (CMClockGetHostTimeClock), the
// one clock audio, video and tracking are aligned on.

#pragma once
#include <stdint.h>

// Authorization for AVMediaTypeVideo (media 0) or AVMediaTypeAudio (1). Asks
// when the user has not decided yet and waits up to timeout_s for the answer.
// 1 granted, 0 denied or restricted, -1 still undecided at the timeout.
int pf_authorize(int media, int timeout_s);

// Host time now, in ns.
int64_t pf_host_now_ns(void);

// The video capture devices, one localizedName per line, into out.
int pf_cam_list(char *out, int n);

typedef struct PFCamera PFCamera;

// Opens capture device index (pf_cam_list order) at width x height, fps,
// delivering BGRA frames to goCameraFrame(handle, ...) on the camera's queue.
// Exposure and white balance lock lock_after_s seconds after the first frame,
// where the device supports it (<= 0: never).
PFCamera *pf_cam_open(int index, int width, int height, int fps, double lock_after_s,
                      uintptr_t handle, char *err, int errn);
// Starts recording the raw frames as H.264 into a QuickTime file at path.
int pf_cam_record_start(PFCamera *c, const char *path, char *err, int errn);
// Finishes the recording and waits for the file to be written. Reports the
// host time of the first frame written and how many frames were written and
// dropped (the writer was not ready).
int pf_cam_record_stop(PFCamera *c, int64_t *first_ns, int64_t *frames, int64_t *dropped,
                       char *err, int errn);
// The device's name, and what exposure / white balance locking did.
void pf_cam_info(PFCamera *c, char *name, int namen, char *lock, int lockn);
void pf_cam_close(PFCamera *c);

typedef struct PFMic PFMic;

// Opens the default input device and delivers 48 kHz mono float32 buffers of
// about 1024 frames to goMicBuffer(handle, ...), each with the host time of
// its first sample.
PFMic *pf_mic_open(uintptr_t handle, char *err, int errn);
// The input device's native format, for meta.json.
void pf_mic_info(PFMic *m, double *native_rate, int *native_channels);
void pf_mic_close(PFMic *m);

typedef struct PFMovie PFMovie;

// Opens a recorded movie for reading its video frames in order.
PFMovie *pf_mov_open(const char *path, char *err, int errn);
// The next frame, BGRA, tightly packed into dst (cap bytes), with its
// presentation time in ns. 1 a frame, 0 the end, -1 an error, -2 dst too
// small (w, h say how big it has to be).
int pf_mov_next(PFMovie *m, void *dst, int cap, int *w, int *h, int64_t *pts_ns);
void pf_mov_close(PFMovie *m);
