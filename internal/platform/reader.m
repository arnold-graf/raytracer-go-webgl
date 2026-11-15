// reader.m -- reading a recorded video.mov back, frame by frame (for the
// audio/video sync check).

#import <AVFoundation/AVFoundation.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreVideo/CoreVideo.h>
#include <string.h>

#include "platform.h"

static void pf_rd_err(char *err, int errn, NSString *msg) {
    if (!err || errn <= 0) return;
    const char *s = [msg UTF8String];
    strncpy(err, s ? s : "unknown error", (size_t)errn - 1);
    err[errn - 1] = 0;
}

@interface PFMovieState : NSObject
@property(nonatomic, strong) AVAssetReader *reader;
@property(nonatomic, strong) AVAssetReaderTrackOutput *output;
@end
@implementation PFMovieState
@end

struct PFMovie {
    void *state;
};

PFMovie *pf_mov_open(const char *path, char *err, int errn) {
    @autoreleasepool {
        NSURL *url = [NSURL fileURLWithPath:[NSString stringWithUTF8String:path]];
        AVURLAsset *asset = [AVURLAsset URLAssetWithURL:url options:nil];
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        __block NSArray<AVAssetTrack *> *tracks = nil;
        __block NSError *le = nil;
        [asset loadTracksWithMediaType:AVMediaTypeVideo
                     completionHandler:^(NSArray<AVAssetTrack *> *t, NSError *e) {
                         tracks = t;
                         le = e;
                         dispatch_semaphore_signal(sem);
                     }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 30 * NSEC_PER_SEC));
        if (tracks.count == 0) {
            pf_rd_err(err, errn, [NSString stringWithFormat:@"no video track: %@", le.localizedDescription]);
            return NULL;
        }
        NSError *e = nil;
        AVAssetReader *r = [AVAssetReader assetReaderWithAsset:asset error:&e];
        if (!r) {
            pf_rd_err(err, errn, [NSString stringWithFormat:@"reader: %@", e.localizedDescription]);
            return NULL;
        }
        AVAssetReaderTrackOutput *o = [AVAssetReaderTrackOutput
            assetReaderTrackOutputWithTrack:tracks[0]
                             outputSettings:@{(id)kCVPixelBufferPixelFormatTypeKey : @(kCVPixelFormatType_32BGRA)}];
        o.alwaysCopiesSampleData = NO;
        if (![r canAddOutput:o]) {
            pf_rd_err(err, errn, @"reader rejected the BGRA output");
            return NULL;
        }
        [r addOutput:o];
        if (![r startReading]) {
            pf_rd_err(err, errn, [NSString stringWithFormat:@"start reading: %@", r.error.localizedDescription]);
            return NULL;
        }
        PFMovieState *st = [[PFMovieState alloc] init];
        st.reader = r;
        st.output = o;
        PFMovie *m = calloc(1, sizeof(PFMovie));
        m->state = (void *)CFBridgingRetain(st);
        return m;
    }
}

int pf_mov_next(PFMovie *m, void *dst, int cap, int *w, int *h, int64_t *pts_ns) {
    @autoreleasepool {
        PFMovieState *st = (__bridge PFMovieState *)m->state;
        CMSampleBufferRef sb = [st.output copyNextSampleBuffer];
        if (!sb) return st.reader.status == AVAssetReaderStatusFailed ? -1 : 0;
        CVImageBufferRef pb = CMSampleBufferGetImageBuffer(sb);
        if (!pb) {
            CFRelease(sb);
            return -1;
        }
        CMTime pts = CMSampleBufferGetPresentationTimeStamp(sb);
        *pts_ns = CMTimeConvertScale(pts, 1000000000, kCMTimeRoundingMethod_Default).value;
        CVPixelBufferLockBaseAddress(pb, kCVPixelBufferLock_ReadOnly);
        int fw = (int)CVPixelBufferGetWidth(pb), fh = (int)CVPixelBufferGetHeight(pb);
        size_t stride = CVPixelBufferGetBytesPerRow(pb);
        *w = fw;
        *h = fh;
        int ok = 1;
        if (cap < fw * fh * 4 || !dst) {
            ok = -2;
        } else {
            const uint8_t *src = CVPixelBufferGetBaseAddress(pb);
            for (int y = 0; y < fh; y++) memcpy((uint8_t *)dst + (size_t)y * fw * 4, src + y * stride, (size_t)fw * 4);
        }
        CVPixelBufferUnlockBaseAddress(pb, kCVPixelBufferLock_ReadOnly);
        CFRelease(sb);
        return ok;
    }
}

void pf_mov_close(PFMovie *m) {
    if (!m) return;
    @autoreleasepool {
        PFMovieState *st = (__bridge_transfer PFMovieState *)m->state;
        [st.reader cancelReading];
        st = nil;
    }
    free(m);
}
