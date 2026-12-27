package main

import (
	"testing"
	"time"
)

// These run on real Windows without a touchpad: they check that the system
// calls are accepted, not that gestures work.
func TestMessageLoopStaysUp(t *testing.T) {
	w := &win{pads: map[uintptr]*touchpad{}, buf: make([]uint64, 1024)}
	ended := make(chan error, 1)
	go func() { ended <- w.Run(func([]Touch) {}) }()
	time.Sleep(500 * time.Millisecond)
	if err := w.Volume(1); err != nil { // sends real key events through the loop
		t.Error(err)
	}
	w.Volume(-1)
	select {
	case err := <-ended:
		t.Fatal(err)
	case <-time.After(500 * time.Millisecond):
	}
	if w.lastType.Load() != 0 {
		t.Error("our own volume keys counted as typing")
	}
}

func TestOpenAppReportsMissing(t *testing.T) {
	if (&win{}).OpenApp("no-such-app-padzones") == nil {
		t.Error("no error for a missing app")
	}
}
