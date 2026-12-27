package main

import (
	"errors"
	"fmt"
	"log"
	"math"
	"os/exec"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"os"
	"strings"
)

// mtTouch mirrors the undocumented MultitouchSupport contact struct (96 bytes).
type mtTouch struct {
	Frame      int32
	_          int32
	Timestamp  float64
	ID         int32
	State      int32 // 4 = touch down, 5 = touching; others are hover or lift
	FingerID   int32
	HandID     int32
	X, Y       float32 // normalized, origin bottom-left
	VX, VY     float32
	Size       float32
	_          int32
	Angle      float32
	Major      float32
	Minor      float32
	AbsX, AbsY float32
	AbsVX      float32
	AbsVY      float32
	_          [2]int32
	Density    float32
}

type point struct{ X, Y float64 }

type propAddr struct{ Selector, Scope, Element uint32 }

func fourCC(s string) uint32 {
	return uint32(s[0])<<24 | uint32(s[1])<<16 | uint32(s[2])<<8 | uint32(s[3])
}

var (
	mtDeviceCreateList func() uintptr
	mtRegister         func(dev, cb uintptr)
	mtStart            func(dev uintptr, mode int32) int32
	mtUnregister       func(dev, cb uintptr)
	mtStop             func(dev uintptr) int32
	mtDimensions       func(dev uintptr, w, h *int32) int32
	cfArrayGetCount    func(uintptr) int
	cfArrayGetValue    func(uintptr, int) uintptr
	cfRelease          func(uintptr)

	audioGet func(obj uint32, a *propAddr, qs uint32, q uintptr, size *uint32, data unsafe.Pointer) int32
	audioSet func(obj uint32, a *propAddr, qs uint32, q uintptr, size uint32, data unsafe.Pointer) int32

	cgMainDisplay   func() uint32
	dsGetBrightness func(display uint32, v *float32) int32
	dsSetBrightness func(display uint32, v float32) int32
	cgEventCreate   func(uintptr) uintptr
	cgEventLocation func(uintptr) point
	cgWarp          func(point) int32
	cgAssociate     func(int32) int32
	cgSecondsSince  func(state int32, eventType uint32) float64
)

type mac struct {
	mu   sync.Mutex
	held bool
	at   point

	before  map[audioDevice]float32 // levels to restore, for devices with no mute switch
	desk    *desktop                // menu bar and on-screen level, nil if unused
	frames  uintptr                 // touch callback
	onFrame func([]Touch)
	devices []uintptr
}

func newPlatform() (p Platform, err error) {
	defer func() { // RegisterLibFunc panics if Apple removes a symbol
		if r := recover(); r != nil {
			err = fmt.Errorf("this macOS version is missing an API padzones needs: %v", r)
		}
	}()
	open := func(path string) uintptr {
		h, e := purego.Dlopen(path, purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if e != nil {
			panic(e)
		}
		return h
	}
	const fw, pfw = "/System/Library/Frameworks/", "/System/Library/PrivateFrameworks/"
	mt := open(pfw + "MultitouchSupport.framework/MultitouchSupport")
	ds := open(pfw + "DisplayServices.framework/DisplayServices")
	cf := open(fw + "CoreFoundation.framework/CoreFoundation")
	cg := open(fw + "ApplicationServices.framework/ApplicationServices")
	ca := open(fw + "CoreAudio.framework/CoreAudio")
	open(fw + "AppKit.framework/AppKit")
	open(fw + "AudioToolbox.framework/AudioToolbox") // provides the virtual main volume

	reg := purego.RegisterLibFunc
	reg(&mtDeviceCreateList, mt, "MTDeviceCreateList")
	reg(&mtRegister, mt, "MTRegisterContactFrameCallback")
	reg(&mtStart, mt, "MTDeviceStart")
	reg(&mtUnregister, mt, "MTUnregisterContactFrameCallback")
	reg(&mtStop, mt, "MTDeviceStop")
	reg(&mtDimensions, mt, "MTDeviceGetSensorSurfaceDimensions")
	reg(&cfArrayGetCount, cf, "CFArrayGetCount")
	reg(&cfArrayGetValue, cf, "CFArrayGetValueAtIndex")
	reg(&cfRelease, cf, "CFRelease")
	reg(&audioGet, ca, "AudioObjectGetPropertyData")
	reg(&audioSet, ca, "AudioObjectSetPropertyData")
	reg(&dsGetBrightness, ds, "DisplayServicesGetBrightness")
	reg(&dsSetBrightness, ds, "DisplayServicesSetBrightness")
	reg(&cgMainDisplay, cg, "CGMainDisplayID")
	reg(&cgEventCreate, cg, "CGEventCreate")
	reg(&cgEventLocation, cg, "CGEventGetLocation")
	reg(&cgWarp, cg, "CGWarpMouseCursorPosition")
	reg(&cgAssociate, cg, "CGAssociateMouseAndMouseCursorPosition")
	reg(&cgSecondsSince, cg, "CGEventSourceSecondsSinceLastEventType")
	return &mac{before: map[audioDevice]float32{}}, nil
}

func (m *mac) Run(onFrame func([]Touch)) error {
	m.onFrame = onFrame
	m.frames = purego.NewCallback(func(dev uintptr, data unsafe.Pointer, n int32, ts float64, frame int32) int32 {
		var out []Touch
		if data != nil && n > 0 {
			for _, t := range unsafe.Slice((*mtTouch)(data), int(n)) {
				if t.State == 4 || t.State == 5 {
					out = append(out, Touch{int(t.ID), float64(t.X), float64(t.Y)})
				}
			}
		}
		onFrame(out)
		return 0
	})
	if err := m.startDevices(); err != nil {
		return err
	}
	if m.desk != nil {
		m.desk.run()
	}
	select {}
}

func (m *mac) startDevices() error {
	list := mtDeviceCreateList() // kept: the devices belong to it
	if list == 0 || cfArrayGetCount(list) == 0 {
		return errors.New("no trackpad found")
	}
	for i := 0; i < cfArrayGetCount(list); i++ {
		d := cfArrayGetValue(list, i)
		mtRegister(d, m.frames)
		mtStart(d, 0)
		m.devices = append(m.devices, d)
	}
	return nil
}

// restart reconnects after sleep, when macOS can stop sending touches.
func (m *mac) restart() {
	for _, d := range m.devices {
		mtUnregister(d, m.frames)
		mtStop(d)
	}
	m.devices = nil
	m.onFrame(nil) // whatever was in progress is over
	if err := m.startDevices(); err != nil {
		log.Print(err)
	}
}

func clamp(v float32) float32 { return float32(math.Max(0, math.Min(1, float64(v)))) }

// audioDevice is the current sound output, or the current microphone.
type audioDevice struct{ id, scope uint32 }

func defaultDevice(mic bool) (audioDevice, error) {
	d, sel, name := audioDevice{scope: fourCC("outp")}, "dOut", "sound output"
	if mic {
		d.scope, sel, name = fourCC("inpt"), "dIn ", "microphone"
	}
	size, a := uint32(4), propAddr{fourCC(sel), fourCC("glob"), 0}
	if e := audioGet(1, &a, 0, 0, &size, unsafe.Pointer(&d.id)); e != 0 || d.id == 0 {
		return d, fmt.Errorf("no %s found", name)
	}
	return d, nil
}

func (d audioDevice) level() (v float32, err error) {
	size, a := uint32(4), propAddr{fourCC("vmvc"), d.scope, 0}
	if e := audioGet(d.id, &a, 0, 0, &size, unsafe.Pointer(&v)); e != 0 {
		return 0, fmt.Errorf("this device has no software level (%d)", e)
	}
	return v, nil
}

func (d audioDevice) setLevel(v float32) error {
	a := propAddr{fourCC("vmvc"), d.scope, 0}
	if e := audioSet(d.id, &a, 0, 0, 4, unsafe.Pointer(&v)); e != 0 {
		return fmt.Errorf("could not set the level (%d)", e)
	}
	return nil
}

// mute reads the device's own mute switch; ok is false if it has none.
func (d audioDevice) mute() (on, ok bool) {
	var v uint32
	size, a := uint32(4), propAddr{fourCC("mute"), d.scope, 0}
	e := audioGet(d.id, &a, 0, 0, &size, unsafe.Pointer(&v))
	return v != 0, e == 0
}

func (d audioDevice) setMute(on bool) bool {
	var v uint32
	if on {
		v = 1
	}
	a := propAddr{fourCC("mute"), d.scope, 0}
	return audioSet(d.id, &a, 0, 0, 4, unsafe.Pointer(&v)) == 0
}

func (m *mac) Volume(steps int) error {
	d, err := defaultDevice(false)
	if err != nil {
		return err
	}
	if on, _ := d.mute(); on && steps > 0 { // like the volume keys
		d.setMute(false)
	}
	return nudge(d, steps)
}

// Mic never unmutes by itself, so a stray slide cannot open the microphone.
func (m *mac) Mic(steps int) error {
	d, err := defaultDevice(true)
	if err != nil {
		return err
	}
	if on, _ := m.Muted("mic"); on {
		return errors.New("muted, double-tap to unmute")
	}
	return nudge(d, steps)
}

func nudge(d audioDevice, steps int) error {
	v, err := d.level()
	if err != nil {
		return err
	}
	return d.setLevel(clamp(v + 0.02*float32(steps)))
}

// ToggleMute uses the device's mute switch. Without one it sets the level to
// zero and puts the old level back afterwards.
func (m *mac) ToggleMute(mic bool) error {
	d, err := defaultDevice(mic)
	if err != nil {
		return err
	}
	if on, ok := d.mute(); ok && d.setMute(!on) {
		return nil
	}
	v, err := d.level()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old, saved := m.before[d]
	if saved && v == 0 {
		delete(m.before, d)
		return d.setLevel(old)
	}
	if v == 0 {
		return errors.New("already at zero")
	}
	m.before[d] = v
	return d.setLevel(0)
}

func (m *mac) Muted(action string) (on, ok bool) {
	if action != "volume" && action != "mic" {
		return false, false
	}
	d, err := defaultDevice(action == "mic")
	if err != nil {
		return false, false
	}
	if on, _ := d.mute(); on {
		return true, true
	}
	v, err := d.level()
	m.mu.Lock()
	defer m.mu.Unlock()
	_, saved := m.before[d]
	return saved && v == 0, err == nil
}

func (m *mac) Brightness(steps int) error {
	d := cgMainDisplay()
	var v float32
	if e := dsGetBrightness(d, &v); e != 0 {
		return fmt.Errorf("main display has no brightness control (%d)", e)
	}
	if e := dsSetBrightness(d, clamp(v+0.02*float32(steps))); e != 0 {
		return fmt.Errorf("could not set brightness (%d)", e)
	}
	return nil
}

// Level, Muted and Aspect are optional extras for the UI; see ui.go.
func (m *mac) Level(action string) (float64, bool) {
	switch action {
	case "volume", "mic":
		d, err := defaultDevice(action == "mic")
		if err != nil {
			return 0, false
		}
		v, err := d.level()
		return float64(v), err == nil
	case "brightness":
		var v float32
		e := dsGetBrightness(cgMainDisplay(), &v)
		return float64(v), e == 0
	}
	return 0, false
}

func (m *mac) Aspect() float64 {
	list := mtDeviceCreateList()
	if list == 0 {
		return 0
	}
	defer cfRelease(list)
	var w, h int32
	if cfArrayGetCount(list) == 0 || mtDimensions(cfArrayGetValue(list, 0), &w, &h) != 0 || w <= 0 || h <= 0 {
		return 0
	}
	return float64(w) / float64(h)
}

func (m *mac) OpenApp(name string) error {
	if exec.Command("open", "-a", name).Run() != nil {
		return fmt.Errorf("no app called %s", name)
	}
	return nil
}

func (m *mac) RunShortcut(name string) error {
	if exec.Command("shortcuts", "run", name).Run() != nil {
		return fmt.Errorf("%s did not run", name)
	}
	return nil
}

// Track is left out on macOS on purpose: sending media keys needs the
// Accessibility permission, which would let the terminal control the whole Mac.
func (m *mac) Track(next bool) error {
	return errors.New("track skipping is not available on macOS")
}

func (m *mac) HoldCursor() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.held {
		ev := cgEventCreate(0)
		if ev == 0 {
			return
		}
		m.at, m.held = cgEventLocation(ev), true
		cfRelease(ev)
		cgAssociate(0)
	}
	cgWarp(m.at)
}

func (m *mac) FreeCursor() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held {
		m.held = false
		cgAssociate(1)
	}
}

func (m *mac) SinceTyping() time.Duration {
	const combinedSession, keyDown = 0, 10
	return time.Duration(cgSecondsSince(combinedSession, keyDown) * float64(time.Second))
}

// Fails to compile if the struct drifts from the layout macOS uses.
var _ [96]byte = [unsafe.Sizeof(mtTouch{})]byte{}

// startedAsApp reports whether we were started as a Mac app, not from a terminal.
func startedAsApp() bool {
	exe, err := os.Executable()
	return err == nil && strings.Contains(exe, ".app/Contents/MacOS/")
}

func showAlert(text string) {
	exec.Command("osascript", "-e", "on run a", "-e", `display alert "padzones could not start" message (item 1 of a)`, "-e", "end run", text).Run()
}
