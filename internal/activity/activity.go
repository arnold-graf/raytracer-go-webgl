// Package activity tells macOS that the game is doing time-critical work, so
// that App Nap, timer coalescing and the like leave it alone.
package activity

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation
#import <Foundation/Foundation.h>

static id<NSObject> activity;

static int activity_begin(void) {
	@autoreleasepool {
		if (!activity) {
			activity = [[NSProcessInfo processInfo]
				beginActivityWithOptions:NSActivityUserInitiatedAllowingIdleSystemSleep | NSActivityLatencyCritical
				                  reason:@"Rendering a game in real time"];
		}
		return activity != nil;
	}
}

static void activity_end(void) {
	@autoreleasepool {
		if (activity) [[NSProcessInfo processInfo] endActivity:activity];
		activity = nil;
	}
}
*/
import "C"

// Begin declares latency-critical work until End, and reports whether macOS
// took it. The Mac may still go to sleep when idle. A second Begin is a no-op.
// Call both from one goroutine.
func Begin() bool { return C.activity_begin() != 0 }

// End takes the declaration back.
func End() { C.activity_end() }
