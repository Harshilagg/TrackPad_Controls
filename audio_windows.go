package main

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"syscall"
	"unsafe"
)

// Volume and mute readings, and microphone control, through Windows' Core
// Audio COM objects. Nothing here opens an audio stream, so nothing is recorded.

var (
	ole32           = syscall.NewLazyDLL("ole32.dll")
	pCoCreate       = ole32.NewProc("CoCreateInstance")
	pCoIncrementMTA = ole32.NewProc("CoIncrementMTAUsage")
	startCOM        sync.Once

	clsidDeviceEnumerator = syscall.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidDeviceEnumerator   = syscall.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidEndpointVolume     = syscall.GUID{Data1: 0x5CDF2C82, Data2: 0x841E, Data3: 0x4546, Data4: [8]byte{0x97, 0x22, 0x0C, 0xF7, 0x40, 0x78, 0x22, 0x9A}}
)

const (
	flowOutput, flowInput = 0, 1
	roleDefault, roleCall = 0, 2 // Windows can use another microphone for calls
	clsctxAll             = 23

	// Positions in the COM method tables, from mmdeviceapi.h and endpointvolume.h.
	comRelease          = 2
	enumeratorGetDevice = 4
	deviceActivate      = 3
	volumeSetLevel      = 7
	volumeGetLevel      = 9
	volumeSetMute       = 14
	volumeGetMute       = 15

	hrNotFound = 0x80070490
)

type hresult uint32

func (h hresult) Error() string { return fmt.Sprintf("Windows audio error 0x%08X", uint32(h)) }

func check(r uintptr) error {
	if int32(r) < 0 {
		return hresult(r)
	}
	return nil
}

// comObject is any COM object: its first field points to its method table.
type comObject struct{ methods *[16]uintptr }

//go:uintptrescapes
func (c *comObject) call(method int, args ...uintptr) error {
	r, _, _ := syscall.SyscallN(c.methods[method], append([]uintptr{uintptr(unsafe.Pointer(c))}, args...)...)
	return check(r)
}

func (c *comObject) level() (float32, error) {
	var v float32
	err := c.call(volumeGetLevel, uintptr(unsafe.Pointer(&v)))
	return v, err
}

// setLevel relies on Go also loading the first arguments into the floating
// point registers, which it does on 64-bit Intel and AMD.
func (c *comObject) setLevel(v float32) error {
	return c.call(volumeSetLevel, uintptr(math.Float32bits(v)), 0)
}

func (c *comObject) muted() (bool, error) {
	var on int32
	err := c.call(volumeGetMute, uintptr(unsafe.Pointer(&on)))
	return on != 0, err
}

func (c *comObject) setMuted(on bool) error {
	var v uintptr
	if on {
		v = 1
	}
	return c.call(volumeSetMute, v, 0)
}

// withAudio looks the device up each time, so it follows headsets being plugged in.
func withAudio(flow, role uintptr, f func(*comObject) error) error {
	startCOM.Do(func() { // lets every thread use COM until we exit
		var cookie uintptr
		pCoIncrementMTA.Call(uintptr(unsafe.Pointer(&cookie)))
	})
	var devices, device, volume *comObject
	r, _, _ := pCoCreate.Call(uintptr(unsafe.Pointer(&clsidDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidDeviceEnumerator)), uintptr(unsafe.Pointer(&devices)))
	if err := check(r); err != nil {
		return err
	}
	defer devices.call(comRelease)
	if err := devices.call(enumeratorGetDevice, flow, role, uintptr(unsafe.Pointer(&device))); err != nil {
		if err == hresult(hrNotFound) {
			if flow == flowInput {
				return errors.New("no microphone found")
			}
			return errors.New("no speakers found")
		}
		return err
	}
	defer device.call(comRelease)
	if err := device.call(deviceActivate, uintptr(unsafe.Pointer(&iidEndpointVolume)), clsctxAll, 0,
		uintptr(unsafe.Pointer(&volume))); err != nil {
		return err
	}
	defer volume.call(comRelease)
	return f(volume)
}

// Mic never unmutes by itself, so a stray slide cannot open the microphone.
func (w *win) Mic(steps int) error {
	return withAudio(flowInput, roleDefault, func(m *comObject) error {
		v, err := m.level()
		if err != nil {
			return err
		}
		return m.setLevel(max(0, min(1, v+float32(steps)*.02)))
	})
}

// micMuted is true only if both the normal and the call microphone are muted.
func micMuted() (bool, error) {
	all := true
	for _, role := range []uintptr{roleDefault, roleCall} {
		if err := withAudio(flowInput, role, func(m *comObject) error {
			on, err := m.muted()
			all = all && on
			return err
		}); err != nil {
			return false, err
		}
	}
	return all, nil
}

func toggleMicMute() error {
	on, err := micMuted()
	if err != nil {
		return err
	}
	for _, role := range []uintptr{roleDefault, roleCall} {
		if err := withAudio(flowInput, role, func(m *comObject) error { return m.setMuted(!on) }); err != nil {
			return err
		}
	}
	return nil
}

// Level is for the settings window. Brightness is not read on Windows.
func (w *win) Level(action string) (float64, bool) {
	flow := uintptr(flowOutput)
	switch action {
	case "volume":
	case "mic":
		flow = flowInput
	default:
		return 0, false
	}
	var v float32
	err := withAudio(flow, roleDefault, func(d *comObject) (err error) {
		v, err = d.level()
		return err
	})
	return float64(v), err == nil
}

func (w *win) Muted(action string) (on, ok bool) {
	var err error
	switch action {
	case "volume":
		err = withAudio(flowOutput, roleDefault, func(d *comObject) (err error) {
			on, err = d.muted()
			return err
		})
	case "mic":
		on, err = micMuted()
	default:
		return false, false
	}
	return on, err == nil
}
