package main

import (
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// These run on real Windows without a touchpad: they check that the system
// calls are accepted, not that gestures work.
func TestMessageLoopStaysUp(t *testing.T) {
	w := &win{pads: map[uintptr]*touchpad{}, buf: make([]uint64, 1024)}
	var mode atomic.Value
	mode.Store("live")
	quit := make(chan struct{}, 1)
	d := w.Desktop(deskControls{Mode: func() string { return mode.Load().(string) }, SetMode: func(m string) { mode.Store(m) },
		Quit: func() { quit <- struct{}{} }})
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

	tr := w.tray
	if tr.window.Load() == 0 || tr.panel == 0 || tr.iconOn == 0 || tr.iconOff == 0 || tr.fontUI == 0 || tr.fontBold == 0 {
		t.Fatalf("tray is incomplete: %+v", tr)
	}
	visible := func() bool {
		r, _, _ := user32.NewProc("IsWindowVisible").Call(tr.panel)
		return r != 0
	}
	d.ShowLevel(levelInfo{Label: "Microphone", Level: .5})
	if os.Getenv("PADZONES_SCREENSHOT") != "" { // PowerShell is slow to start
		go func() {
			for range 10 {
				time.Sleep(500 * time.Millisecond)
				d.ShowLevel(levelInfo{Label: "Microphone", Level: .5})
			}
		}()
	}
	time.Sleep(300 * time.Millisecond)
	if !visible() {
		t.Error("the level display did not appear")
	}
	if file := os.Getenv("PADZONES_SCREENSHOT"); file != "" {
		out, err := exec.Command("powershell", "-NoProfile", "-Command", `Add-Type -AssemblyName System.Drawing, System.Windows.Forms
$b = [Windows.Forms.SystemInformation]::VirtualScreen
$i = New-Object Drawing.Bitmap $b.Width, $b.Height
[Drawing.Graphics]::FromImage($i).CopyFromScreen($b.Location, [Drawing.Point]::Empty, $b.Size)
$i.Save($env:PADZONES_SCREENSHOT)`).CombinedOutput()
		t.Logf("screenshot: %v %s", err, out)
	}
	if os.Getenv("PADZONES_SCREENSHOT") != "" {
		time.Sleep(5 * time.Second)
	}
	time.Sleep((panelTimeMS + 500) * time.Millisecond)
	if visible() {
		t.Error("the level display did not go away")
	}
	mode.Store("off")
	d.ModeChanged()
	tr.post(wmClose)
	select {
	case <-quit:
	case <-time.After(2 * time.Second):
		t.Error("closing did not quit")
	}
	tr.Close()
}

func TestOpenAppReportsMissing(t *testing.T) {
	if (&win{}).OpenApp("no-such-app-padzones") == nil {
		t.Error("no error for a missing app")
	}
}

// Puts everything back. Skipped where Windows has no microphone.
func TestMicrophone(t *testing.T) {
	w := &win{}
	before, ok := w.Level("mic")
	if !ok {
		if err := w.Mic(1); err == nil || err.Error() != "no microphone found" {
			t.Errorf("unhelpful error without a microphone: %v", err)
		}
		t.Skip("no microphone")
	}
	step := 5
	if before > .5 {
		step = -5
	}
	if err := w.Mic(step); err != nil {
		t.Fatal(err)
	}
	after, _ := w.Level("mic")
	if d := after - before - float64(step)*.02; d > .02 || d < -.02 {
		t.Errorf("level went from %.2f to %.2f", before, after)
	}
	w.Mic(-step)
	was, _ := w.Muted("mic")
	if err := w.ToggleMute(true); err != nil {
		t.Fatal(err)
	}
	if now, _ := w.Muted("mic"); now == was {
		t.Error("mute did not change")
	}
	w.ToggleMute(true)
}
