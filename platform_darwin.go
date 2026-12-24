package main

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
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
	cfArrayGetCount    func(uintptr) int
	cfArrayGetValue    func(uintptr, int) uintptr
	cfRelease          func(uintptr)

	audioGet func(obj uint32, a *propAddr, qs uint32, q uintptr, size *uint32, data unsafe.Pointer) int32
	audioSet func(obj uint32, a *propAddr, qs uint32, q uintptr, size uint32, data unsafe.Pointer) int32

	cgMainDisplay    func() uint32
	dsGetBrightness  func(display uint32, v *float32) int32
	dsSetBrightness  func(display uint32, v float32) int32
	cgEventCreate    func(uintptr) uintptr
	cgEventLocation  func(uintptr) point
	cgWarp           func(point) int32
	cgAssociate      func(int32) int32
	cgEventPost      func(tap uint32, ev uintptr)
	cgSecondsSince   func(state int32, eventType uint32) float64
	axProcessTrusted func() bool
)

type mac struct {
	mu   sync.Mutex
	held bool
	at   point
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
	open(fw + "AudioToolbox.framework/AudioToolbox") // provides the virtual main volume
	open(fw + "AppKit.framework/AppKit")

	reg := purego.RegisterLibFunc
	reg(&mtDeviceCreateList, mt, "MTDeviceCreateList")
	reg(&mtRegister, mt, "MTRegisterContactFrameCallback")
	reg(&mtStart, mt, "MTDeviceStart")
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
	reg(&cgEventPost, cg, "CGEventPost")
	reg(&cgSecondsSince, cg, "CGEventSourceSecondsSinceLastEventType")
	reg(&axProcessTrusted, cg, "AXIsProcessTrusted")
	return &mac{}, nil
}

func (m *mac) Run(onFrame func([]Touch)) error {
	if !axProcessTrusted() {
		fmt.Println("note: track skipping needs System Settings > Privacy & Security > Accessibility > your terminal app")
	}
	cb := purego.NewCallback(func(dev uintptr, data unsafe.Pointer, n int32, ts float64, frame int32) int32 {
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
	list := mtDeviceCreateList() // kept for the life of the process
	if list == 0 || cfArrayGetCount(list) == 0 {
		return errors.New("no trackpad found")
	}
	for i := 0; i < cfArrayGetCount(list); i++ {
		d := cfArrayGetValue(list, i)
		mtRegister(d, cb)
		mtStart(d, 0)
	}
	select {}
}

func clamp(v float32) float32 { return float32(math.Max(0, math.Min(1, float64(v)))) }

func (m *mac) Volume(steps int) error {
	var dev uint32
	size := uint32(4)
	a := propAddr{fourCC("dOut"), fourCC("glob"), 0}
	if e := audioGet(1, &a, 0, 0, &size, unsafe.Pointer(&dev)); e != 0 {
		return fmt.Errorf("no output device (%d)", e)
	}
	var v float32
	size = 4
	a = propAddr{fourCC("vmvc"), fourCC("outp"), 0}
	if e := audioGet(dev, &a, 0, 0, &size, unsafe.Pointer(&v)); e != 0 {
		return fmt.Errorf("this output has no software volume (%d)", e)
	}
	v = clamp(v + 0.02*float32(steps))
	if e := audioSet(dev, &a, 0, 0, 4, unsafe.Pointer(&v)); e != 0 {
		return fmt.Errorf("could not set volume (%d)", e)
	}
	return nil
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

// Track sends the same system event as the keyboard's media keys.
func (m *mac) Track(next bool) error {
	if !axProcessTrusted() {
		return errors.New("allow your terminal app under Privacy & Security > Accessibility")
	}
	key := 18 // NX_KEYTYPE_PREVIOUS
	if next {
		key = 17 // NX_KEYTYPE_NEXT
	}
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	defer pool.Send(objc.RegisterName("drain"))
	sel := objc.RegisterName("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:")
	for _, state := range []int{0xA, 0xB} { // down, up
		ev := objc.Send[objc.ID](objc.ID(objc.GetClass("NSEvent")), sel,
			uint(14), point{}, uint(state<<8), float64(0), int(0), uintptr(0), int16(8), key<<16|state<<8, int(-1))
		if ev == 0 {
			return errors.New("could not create media key event")
		}
		cgEventPost(0, uintptr(ev.Send(objc.RegisterName("CGEvent"))))
	}
	return nil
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
