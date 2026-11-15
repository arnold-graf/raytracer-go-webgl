package main

import (
	"fmt"
	"os"
	"strings"

	"raytracer/internal/platform"
	"raytracer/internal/session"
)

// runSyncCheck is `claytool synccheck <session>`.
func runSyncCheck(dir string) error {
	out := dir + "/synccheck"
	claps, err := session.SyncCheck(dir, out)
	if err != nil {
		return err
	}
	meta, _ := session.ReadMeta(dir)
	if meta != nil && meta.VideoMinusAudioMs != nil {
		fmt.Printf("video t=0 sits %+.1f ms after audio t=0\n", *meta.VideoMinusAudioMs)
	}
	fmt.Printf("%d claps. Per clap, the video frames around it; the hands should meet in the frame at about 0 ms (one frame is 33 ms).\n", len(claps))
	for i, c := range claps {
		fmt.Printf("\nclap %d at %.2f s  %s\n", i+1, c.AudioSec, c.Sheet)
		for _, f := range c.Frames {
			fmt.Printf("  %+7.1f ms  motion %5.1f  %s\n", f.OffsetMs, f.Motion, strings.Repeat("|", int(f.Motion)))
		}
	}
	return nil
}

func runDevices() {
	for i, n := range platform.Cameras() {
		fmt.Printf("camera %d: %s\n", i, n)
	}
	fmt.Println("microphone: the system's default input (choose it in System Settings > Sound)")
	_ = os.Stdout.Sync()
}
