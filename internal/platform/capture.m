// capture.m -- webcam capture and raw recording (platform.h).

#import <AVFoundation/AVFoundation.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreVideo/CoreVideo.h>
#include <string.h>

#include "platform.h"
#include "_cgo_export.h"

static void pf_set_err(char *err, int errn, NSString *msg) {
    if (!err || errn <= 0) return;
    const char *s = [msg UTF8String];
    strncpy(err, s ? s : "unknown error", (size_t)errn - 1);
    err[errn - 1] = 0;
}

static int64_t pf_cmtime_ns(CMTime t) {
    CMTime ns = CMTimeConvertScale(t, 1000000000, kCMTimeRoundingMethod_Default);
    return ns.value;
}

int64_t pf_host_now_ns(void) {
    return pf_cmtime_ns(CMClockGetTime(CMClockGetHostTimeClock()));
}

int pf_authorize(int media, int timeout_s) {
    AVMediaType type = media == 0 ? AVMediaTypeVideo : AVMediaTypeAudio;
    AVAuthorizationStatus st = [AVCaptureDevice authorizationStatusForMediaType:type];
    if (st == AVAuthorizationStatusAuthorized) return 1;
    if (st == AVAuthorizationStatusDenied || st == AVAuthorizationStatusRestricted) return 0;
    dispatch_semaphore_t sem = dispatch_semaphore_create(0);
    __block int granted = 0;
    [AVCaptureDevice requestAccessForMediaType:type completionHandler:^(BOOL ok) {
        granted = ok ? 1 : 0;
        dispatch_semaphore_signal(sem);
    }];
    long r = dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)timeout_s * NSEC_PER_SEC));
    if (r != 0) return -1;
    return granted;
}

static NSArray<AVCaptureDevice *> *pf_cameras(void) {
    AVCaptureDeviceDiscoverySession *ds = [AVCaptureDeviceDiscoverySession
        discoverySessionWithDeviceTypes:@[ AVCaptureDeviceTypeBuiltInWideAngleCamera, AVCaptureDeviceTypeExternal,
                                           AVCaptureDeviceTypeContinuityCamera ]
                              mediaType:AVMediaTypeVideo
                               position:AVCaptureDevicePositionUnspecified];
    return ds.devices;
}

int pf_cam_list(char *out, int n) {
    NSMutableString *s = [NSMutableString string];
    for (AVCaptureDevice *d in pf_cameras()) {
        [s appendFormat:@"%@\n", d.localizedName];
    }
    pf_set_err(out, n, s);
    return (int)pf_cameras().count;
}

@interface PFCamDelegate : NSObject <AVCaptureVideoDataOutputSampleBufferDelegate>
@property(nonatomic) uintptr_t handle;
@property(nonatomic, strong) AVCaptureSession *session;
@property(nonatomic, strong) AVCaptureDevice *device;
@property(nonatomic, strong) dispatch_queue_t queue;
@property(nonatomic) double lockAfter;
@property(nonatomic) int64_t firstNs;
@property(nonatomic, copy) NSString *lockNote;
// Recording, touched only on queue.
@property(nonatomic, strong) AVAssetWriter *writer;
@property(nonatomic, strong) AVAssetWriterInput *input;
@property(nonatomic) BOOL started;
@property(nonatomic) int64_t recFirstNs;
@property(nonatomic) int64_t recFrames;
@property(nonatomic) int64_t recDropped;
@end

@implementation PFCamDelegate

- (void)lockExposure {
    AVCaptureDevice *d = self.device;
    NSError *e = nil;
    if (![d lockForConfiguration:&e]) {
        self.lockNote = [NSString stringWithFormat:@"lock failed: %@", e.localizedDescription];
        return;
    }
    NSMutableArray *done = [NSMutableArray array];
    if ([d isExposureModeSupported:AVCaptureExposureModeLocked]) {
        d.exposureMode = AVCaptureExposureModeLocked;
        [done addObject:@"exposure"];
    }
    if ([d isWhiteBalanceModeSupported:AVCaptureWhiteBalanceModeLocked]) {
        d.whiteBalanceMode = AVCaptureWhiteBalanceModeLocked;
        [done addObject:@"white balance"];
    }
    [d unlockForConfiguration];
    self.lockNote = done.count ? [NSString stringWithFormat:@"locked %@", [done componentsJoinedByString:@" and "]]
                               : @"device supports neither exposure nor white balance locking";
}

- (void)captureOutput:(AVCaptureOutput *)output
    didOutputSampleBuffer:(CMSampleBufferRef)sb
           fromConnection:(AVCaptureConnection *)connection {
    CMTime pts = CMSampleBufferGetPresentationTimeStamp(sb);
    CMTime host = CMSyncConvertTime(pts, self.session.synchronizationClock, CMClockGetHostTimeClock());
    int64_t ns = pf_cmtime_ns(host);
    if (self.firstNs == 0) {
        self.firstNs = ns;
        if (self.lockAfter > 0) {
            dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (int64_t)(self.lockAfter * NSEC_PER_SEC)), self.queue,
                           ^{ [self lockExposure]; });
        }
    }
    if (self.writer) {
        if (!self.started) {
            [self.writer startSessionAtSourceTime:pts];
            self.started = YES;
            self.recFirstNs = ns;
        }
        if (self.input.readyForMoreMediaData && [self.input appendSampleBuffer:sb]) {
            self.recFrames++;
        } else {
            self.recDropped++;
        }
    }
    CVImageBufferRef pb = CMSampleBufferGetImageBuffer(sb);
    if (!pb) return;
    CVPixelBufferLockBaseAddress(pb, kCVPixelBufferLock_ReadOnly);
    goCameraFrame(self.handle, CVPixelBufferGetBaseAddress(pb), (int)CVPixelBufferGetWidth(pb),
                  (int)CVPixelBufferGetHeight(pb), (int)CVPixelBufferGetBytesPerRow(pb), ns);
    CVPixelBufferUnlockBaseAddress(pb, kCVPixelBufferLock_ReadOnly);
}

@end

struct PFCamera {
    void *delegate; // PFCamDelegate, retained via CFBridgingRetain
};

static PFCamDelegate *pf_del(PFCamera *c) { return (__bridge PFCamDelegate *)c->delegate; }

PFCamera *pf_cam_open(int index, int width, int height, int fps, double lock_after_s, uintptr_t handle,
                      char *err, int errn) {
    @autoreleasepool {
        NSArray<AVCaptureDevice *> *devs = pf_cameras();
        if (devs.count == 0) {
            pf_set_err(err, errn, @"no camera found");
            return NULL;
        }
        if (index < 0 || index >= (int)devs.count) {
            pf_set_err(err, errn, [NSString stringWithFormat:@"camera %d out of range (%lu found)", index,
                                                             (unsigned long)devs.count]);
            return NULL;
        }
        AVCaptureDevice *dev = devs[(NSUInteger)index];
        AVCaptureSession *s = [[AVCaptureSession alloc] init];
        [s beginConfiguration];
        NSError *e = nil;
        AVCaptureDeviceInput *in = [AVCaptureDeviceInput deviceInputWithDevice:dev error:&e];
        if (!in || ![s canAddInput:in]) {
            pf_set_err(err, errn, [NSString stringWithFormat:@"camera input: %@", e.localizedDescription]);
            return NULL;
        }
        [s addInput:in];
        // The format closest to width x height that reaches fps.
        AVCaptureDeviceFormat *best = nil;
        int64_t bestCost = INT64_MAX;
        for (AVCaptureDeviceFormat *f in dev.formats) {
            CMVideoDimensions dim = CMVideoFormatDescriptionGetDimensions(f.formatDescription);
            BOOL rateOK = NO;
            for (AVFrameRateRange *r in f.videoSupportedFrameRateRanges) {
                if (r.minFrameRate <= fps + 0.01 && r.maxFrameRate >= fps - 0.01) rateOK = YES;
            }
            if (!rateOK) continue;
            int64_t cost = llabs((int64_t)dim.width - width) + llabs((int64_t)dim.height - height);
            if (cost < bestCost) {
                bestCost = cost;
                best = f;
            }
        }
        if ([dev lockForConfiguration:&e]) {
            if (best) dev.activeFormat = best;
            if (best) {
                dev.activeVideoMinFrameDuration = CMTimeMake(1, fps);
                dev.activeVideoMaxFrameDuration = CMTimeMake(1, fps);
            }
            [dev unlockForConfiguration];
        }
        AVCaptureVideoDataOutput *out = [[AVCaptureVideoDataOutput alloc] init];
        out.videoSettings = @{
            (id)kCVPixelBufferPixelFormatTypeKey : @(kCVPixelFormatType_32BGRA),
            (id)kCVPixelBufferWidthKey : @(width),
            (id)kCVPixelBufferHeightKey : @(height),
        };
        // Late frames are dropped, never queued: tracking wants the newest.
        out.alwaysDiscardsLateVideoFrames = YES;
        PFCamDelegate *d = [[PFCamDelegate alloc] init];
        d.handle = handle;
        d.session = s;
        d.device = dev;
        d.lockAfter = lock_after_s;
        d.lockNote = lock_after_s > 0 ? @"not locked yet" : @"locking off";
        d.queue = dispatch_queue_create("clayface.camera", DISPATCH_QUEUE_SERIAL);
        [out setSampleBufferDelegate:d queue:d.queue];
        if (![s canAddOutput:out]) {
            pf_set_err(err, errn, @"cannot add video output");
            return NULL;
        }
        [s addOutput:out];
        [s commitConfiguration];
        [s startRunning];
        if (!s.running) {
            pf_set_err(err, errn, @"capture session did not start (camera permission?)");
            return NULL;
        }
        PFCamera *c = calloc(1, sizeof(PFCamera));
        c->delegate = (void *)CFBridgingRetain(d);
        return c;
    }
}

int pf_cam_record_start(PFCamera *c, const char *path, char *err, int errn) {
    @autoreleasepool {
        PFCamDelegate *d = pf_del(c);
        NSURL *url = [NSURL fileURLWithPath:[NSString stringWithUTF8String:path]];
        NSError *e = nil;
        AVAssetWriter *w = [[AVAssetWriter alloc] initWithURL:url fileType:AVFileTypeQuickTimeMovie error:&e];
        if (!w) {
            pf_set_err(err, errn, [NSString stringWithFormat:@"video writer: %@", e.localizedDescription]);
            return 0;
        }
        CMVideoDimensions dim = CMVideoFormatDescriptionGetDimensions(d.device.activeFormat.formatDescription);
        AVCaptureVideoDataOutput *out = (AVCaptureVideoDataOutput *)d.session.outputs.firstObject;
        NSNumber *ow = out.videoSettings[(id)kCVPixelBufferWidthKey];
        NSNumber *oh = out.videoSettings[(id)kCVPixelBufferHeightKey];
        NSDictionary *settings = @{
            AVVideoCodecKey : AVVideoCodecTypeH264,
            AVVideoWidthKey : ow ?: @(dim.width),
            AVVideoHeightKey : oh ?: @(dim.height),
            AVVideoCompressionPropertiesKey : @{AVVideoAverageBitRateKey : @(12000000)},
        };
        AVAssetWriterInput *in = [AVAssetWriterInput assetWriterInputWithMediaType:AVMediaTypeVideo
                                                                    outputSettings:settings];
        in.expectsMediaDataInRealTime = YES;
        if (![w canAddInput:in]) {
            pf_set_err(err, errn, @"video writer rejected the H.264 input");
            return 0;
        }
        [w addInput:in];
        if (![w startWriting]) {
            pf_set_err(err, errn, [NSString stringWithFormat:@"start writing: %@", w.error.localizedDescription]);
            return 0;
        }
        dispatch_sync(d.queue, ^{
            d.started = NO;
            d.recFirstNs = 0;
            d.recFrames = 0;
            d.recDropped = 0;
            d.input = in;
            d.writer = w;
        });
        return 1;
    }
}

int pf_cam_record_stop(PFCamera *c, int64_t *first_ns, int64_t *frames, int64_t *dropped, char *err, int errn) {
    @autoreleasepool {
        PFCamDelegate *d = pf_del(c);
        __block AVAssetWriter *w = nil;
        __block AVAssetWriterInput *in = nil;
        dispatch_sync(d.queue, ^{
            w = d.writer;
            in = d.input;
            d.writer = nil;
            d.input = nil;
            *first_ns = d.recFirstNs;
            *frames = d.recFrames;
            *dropped = d.recDropped;
        });
        if (!w) {
            pf_set_err(err, errn, @"not recording");
            return 0;
        }
        if (*frames == 0) {
            [w cancelWriting];
            pf_set_err(err, errn, @"no video frames were recorded");
            return 0;
        }
        [in markAsFinished];
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        [w finishWritingWithCompletionHandler:^{ dispatch_semaphore_signal(sem); }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 30 * NSEC_PER_SEC));
        if (w.status != AVAssetWriterStatusCompleted) {
            pf_set_err(err, errn, [NSString stringWithFormat:@"finish writing: %@", w.error.localizedDescription]);
            return 0;
        }
        return 1;
    }
}

void pf_cam_info(PFCamera *c, char *name, int namen, char *lock, int lockn) {
    @autoreleasepool {
        PFCamDelegate *d = pf_del(c);
        pf_set_err(name, namen, d.device.localizedName);
        __block NSString *note = nil;
        dispatch_sync(d.queue, ^{ note = d.lockNote; });
        pf_set_err(lock, lockn, note ?: @"");
    }
}

void pf_cam_close(PFCamera *c) {
    if (!c) return;
    @autoreleasepool {
        PFCamDelegate *d = (__bridge_transfer PFCamDelegate *)c->delegate;
        [d.session stopRunning];
        // Drain the queue so no callback runs after Go frees its side.
        dispatch_sync(d.queue, ^{});
        d = nil;
    }
    free(c);
}
