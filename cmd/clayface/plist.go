package main

// Links Info.plist into the binary's __TEXT,__info_plist section. macOS reads
// the camera and microphone usage strings from it; without them a bare binary
// is denied access silently, with no prompt.

/*
#cgo LDFLAGS: -Wl,-sectcreate,__TEXT,__info_plist,${SRCDIR}/Info.plist
*/
import "C"
