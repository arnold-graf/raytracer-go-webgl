// audio.m -- microphone capture through AVAudioEngine (platform.h).

#import <AVFoundation/AVFoundation.h>
#import <CoreMedia/CoreMedia.h>
#include <string.h>

#include "platform.h"
#include "_cgo_export.h"

static void pf_mic_err(char *err, int errn, NSString *msg) {
    if (!err || errn <= 0) return;
    const char *s = [msg UTF8String];
    strncpy(err, s ? s : "unknown error", (size_t)errn - 1);
    err[errn - 1] = 0;
}

// The format every buffer reaches Go in.
static const double PF_MIC_RATE = 48000.0;
static const AVAudioFrameCount PF_MIC_FRAMES = 1024;

@interface PFMicState : NSObject
@property(nonatomic, strong) AVAudioEngine *engine;
@property(nonatomic, strong) AVAudioConverter *conv;
@property(nonatomic, strong) AVAudioFormat *target;
@property(nonatomic) double nativeRate;
@property(nonatomic) int nativeChannels;
@end
@implementation PFMicState
@end

struct PFMic {
    void *state; // PFMicState, retained via CFBridgingRetain
};

PFMic *pf_mic_open(uintptr_t handle, char *err, int errn) {
    @autoreleasepool {
        PFMicState *st = [[PFMicState alloc] init];
        st.engine = [[AVAudioEngine alloc] init];
        AVAudioInputNode *node = st.engine.inputNode;
        AVAudioFormat *native = [node outputFormatForBus:0];
        if (native.sampleRate <= 0 || native.channelCount == 0) {
            pf_mic_err(err, errn, @"no audio input (microphone permission?)");
            return NULL;
        }
        st.nativeRate = native.sampleRate;
        st.nativeChannels = (int)native.channelCount;
        st.target = [[AVAudioFormat alloc] initWithCommonFormat:AVAudioPCMFormatFloat32
                                                     sampleRate:PF_MIC_RATE
                                                       channels:1
                                                    interleaved:NO];
        if (![native isEqual:st.target]) {
            st.conv = [[AVAudioConverter alloc] initFromFormat:native toFormat:st.target];
            if (!st.conv) {
                pf_mic_err(err, errn, @"cannot convert the input format to 48 kHz mono");
                return NULL;
            }
            st.conv.downmix = YES;
        }
        // Frames per tap buffer in the native rate, about PF_MIC_FRAMES at 48 kHz.
        AVAudioFrameCount tapFrames = (AVAudioFrameCount)(PF_MIC_FRAMES * native.sampleRate / PF_MIC_RATE);
        PFMicState *__weak weak = st;
        [node installTapOnBus:0
                   bufferSize:tapFrames
                       format:native
                        block:^(AVAudioPCMBuffer *buf, AVAudioTime *when) {
                            PFMicState *s = weak;
                            if (!s) return;
                            int64_t ns = 0;
                            if (when.hostTimeValid) {
                                CMTime t = CMClockMakeHostTimeFromSystemUnits(when.hostTime);
                                ns = CMTimeConvertScale(t, 1000000000, kCMTimeRoundingMethod_Default).value;
                            }
                            AVAudioPCMBuffer *out = buf;
                            if (s.conv) {
                                AVAudioFrameCount cap =
                                    (AVAudioFrameCount)(buf.frameLength * PF_MIC_RATE / buf.format.sampleRate) + 64;
                                out = [[AVAudioPCMBuffer alloc] initWithPCMFormat:s.target frameCapacity:cap];
                                __block BOOL fed = NO;
                                NSError *ce = nil;
                                [s.conv convertToBuffer:out
                                                  error:&ce
                                     withInputFromBlock:^AVAudioBuffer *(AVAudioPacketCount n,
                                                                         AVAudioConverterInputStatus *status) {
                                         if (fed) {
                                             *status = AVAudioConverterInputStatus_NoDataNow;
                                             return nil;
                                         }
                                         fed = YES;
                                         *status = AVAudioConverterInputStatus_HaveData;
                                         return buf;
                                     }];
                            }
                            if (out.frameLength == 0) return;
                            goMicBuffer(handle, out.floatChannelData[0], (int)out.frameLength, ns);
                        }];
        [st.engine prepare];
        NSError *e = nil;
        if (![st.engine startAndReturnError:&e]) {
            [node removeTapOnBus:0];
            pf_mic_err(err, errn, [NSString stringWithFormat:@"start audio engine: %@", e.localizedDescription]);
            return NULL;
        }
        PFMic *m = calloc(1, sizeof(PFMic));
        m->state = (void *)CFBridgingRetain(st);
        return m;
    }
}

void pf_mic_info(PFMic *m, double *native_rate, int *native_channels) {
    PFMicState *st = (__bridge PFMicState *)m->state;
    *native_rate = st.nativeRate;
    *native_channels = st.nativeChannels;
}

void pf_mic_close(PFMic *m) {
    if (!m) return;
    @autoreleasepool {
        PFMicState *st = (__bridge_transfer PFMicState *)m->state;
        [st.engine.inputNode removeTapOnBus:0];
        [st.engine stop];
        st = nil;
    }
    free(m);
}
