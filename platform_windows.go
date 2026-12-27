package main

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32 = syscall.NewLazyDLL("user32.dll")
	hid    = syscall.NewLazyDLL("hid.dll")
	shell  = syscall.NewLazyDLL("shell32.dll")
	kernel = syscall.NewLazyDLL("kernel32.dll")

	pRegisterClass   = user32.NewProc("RegisterClassExW")
	pCreateWindow    = user32.NewProc("CreateWindowExW")
	pDefWindowProc   = user32.NewProc("DefWindowProcW")
	pGetMessage      = user32.NewProc("GetMessageW")
	pDispatchMessage = user32.NewProc("DispatchMessageW")
	pRegisterRaw     = user32.NewProc("RegisterRawInputDevices")
	pGetRawData      = user32.NewProc("GetRawInputData")
	pGetRawInfo      = user32.NewProc("GetRawInputDeviceInfoW")
	pGetRawList      = user32.NewProc("GetRawInputDeviceList")
	pKeybdEvent      = user32.NewProc("keybd_event")
	pClipCursor      = user32.NewProc("ClipCursor")
	pGetCursorPos    = user32.NewProc("GetCursorPos")
	pShellExecute    = shell.NewProc("ShellExecuteW")
	pGetModule       = kernel.NewProc("GetModuleHandleW")
	pGetCaps         = hid.NewProc("HidP_GetCaps")
	pGetValueCaps    = hid.NewProc("HidP_GetValueCaps")
	pGetUsageValue   = hid.NewProc("HidP_GetUsageValue")
	pGetUsages       = hid.NewProc("HidP_GetUsages")
)

const (
	hidpSuccess  = 0x00110000
	pageDesktop  = 0x01
	pageDigit    = 0x0D
	usageTouchpd = 0x05
	usageX       = 0x30
	usageY       = 0x31
	usageTip     = 0x42
	usageContact = 0x51
	usageCount   = 0x54
	wmInput      = 0x00FF
	rimKeyboard  = 1
	rimHID       = 2
)

type wndClassEx struct {
	Size, Style                        uint32
	WndProc                            uintptr
	ClsExtra, WndExtra                 int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	IconSm                             uintptr
}

type rawDevice struct {
	Page, Usage uint16
	Flags       uint32
	Target      uintptr
}

type rawHeader struct {
	Type, Size uint32
	Device     uintptr
	WParam     uintptr
}

type rawListItem struct {
	Device uintptr
	Type   uint32
}

type hidCaps struct {
	Usage, UsagePage         uint16
	InputLen, OutLen, FeaLen uint16
	_                        [17]uint16
	LinkNodes                uint16
	InButton, InValue        uint16
	_                        [7]uint16
}

type valueCaps struct { // HIDP_VALUE_CAPS, 72 bytes
	Page                 uint16
	ReportID, Alias      uint8
	BitField, Link       uint16
	LinkUsage, LinkPage  uint16
	_                    [6]uint8
	BitSize, ReportCount uint16
	_                    [5]uint16
	UnitsExp, Units      uint32
	LogMin, LogMax       int32
	PhysMin, PhysMax     int32
	Usage                uint16 // UsageMin when the cap is a range
	_                    [7]uint16
}

type finger struct {
	link                   uint16
	minX, maxX, minY, maxY int32
}

type touchpad struct {
	prep    []byte
	fingers []finger
	// Pads may split one frame over several reports; only the first has the count.
	want, seen int
	frame      []Touch
}

type win struct {
	onFrame  func([]Touch)
	pads     map[uintptr]*touchpad
	buf      []uint64 // 8-byte aligned
	lastType atomic.Int64

	curMu sync.Mutex
	held  bool

	psMu sync.Mutex
	ps   io.WriteCloser

	tray *tray // nil with -monitor
}

func newPlatform() (Platform, error) {
	w := &win{pads: map[uintptr]*touchpad{}, buf: make([]uint64, 1024)}
	var n uint32
	size := unsafe.Sizeof(rawListItem{})
	pGetRawList.Call(0, uintptr(unsafe.Pointer(&n)), size)
	if n > 0 {
		list := make([]rawListItem, n)
		got, _, _ := pGetRawList.Call(uintptr(unsafe.Pointer(&list[0])), uintptr(unsafe.Pointer(&n)), size)
		if int32(got) > 0 {
			for _, d := range list[:got] {
				if d.Type == rimHID {
					if p := openPad(d.Device); p != nil {
						w.pads[d.Device] = p
					}
				}
			}
		}
	}
	if len(w.pads) == 0 {
		return nil, errors.New("no Precision Touchpad found (see the Windows section of README.md)")
	}
	return w, nil
}

// openPad returns nil if the device is not a precision touchpad.
func openPad(dev uintptr) *touchpad {
	const preparsed = 0x20000005
	var size uint32
	pGetRawInfo.Call(dev, preparsed, 0, uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return nil
	}
	p := &touchpad{prep: make([]byte, size)}
	if r, _, _ := pGetRawInfo.Call(dev, preparsed, uintptr(unsafe.Pointer(&p.prep[0])), uintptr(unsafe.Pointer(&size))); int32(r) <= 0 {
		return nil
	}
	pd := uintptr(unsafe.Pointer(&p.prep[0]))
	var c hidCaps
	if r, _, _ := pGetCaps.Call(pd, uintptr(unsafe.Pointer(&c))); uint32(r) != hidpSuccess ||
		c.UsagePage != pageDigit || c.Usage != usageTouchpd || c.InValue == 0 {
		return nil
	}
	caps, n := make([]valueCaps, c.InValue), c.InValue
	if r, _, _ := pGetValueCaps.Call(0, uintptr(unsafe.Pointer(&caps[0])), uintptr(unsafe.Pointer(&n)), pd); uint32(r) != hidpSuccess {
		return nil
	}
	byLink := map[uint16]*finger{}
	var order []uint16
	for _, v := range caps[:n] {
		if v.Page != pageDesktop || (v.Usage != usageX && v.Usage != usageY) || v.LogMax <= v.LogMin {
			continue
		}
		f := byLink[v.Link]
		if f == nil {
			f = &finger{link: v.Link}
			byLink[v.Link] = f
			order = append(order, v.Link)
		}
		if v.Usage == usageX {
			f.minX, f.maxX = v.LogMin, v.LogMax
		} else {
			f.minY, f.maxY = v.LogMin, v.LogMax
		}
	}
	for _, l := range order {
		if f := byLink[l]; f.maxX > f.minX && f.maxY > f.minY {
			p.fingers = append(p.fingers, *f)
		}
	}
	if len(p.fingers) == 0 {
		return nil
	}
	return p
}

func (p *touchpad) value(page, link, usage uint16, rep []byte) (uint32, bool) {
	var v uint32
	r, _, _ := pGetUsageValue.Call(0, uintptr(page), uintptr(link), uintptr(usage), uintptr(unsafe.Pointer(&v)),
		uintptr(unsafe.Pointer(&p.prep[0])), uintptr(unsafe.Pointer(&rep[0])), uintptr(len(rep)))
	return v, uint32(r) == hidpSuccess
}

func (p *touchpad) tip(link uint16, rep []byte) bool {
	var us [16]uint16
	n := uint32(len(us))
	r, _, _ := pGetUsages.Call(0, pageDigit, uintptr(link), uintptr(unsafe.Pointer(&us[0])), uintptr(unsafe.Pointer(&n)),
		uintptr(unsafe.Pointer(&p.prep[0])), uintptr(unsafe.Pointer(&rep[0])), uintptr(len(rep)))
	if uint32(r) != hidpSuccess {
		return false
	}
	for _, u := range us[:n] {
		if u == usageTip {
			return true
		}
	}
	return false
}

func (p *touchpad) report(rep []byte, emit func([]Touch)) {
	count, ok := p.value(pageDigit, 0, usageCount, rep)
	if !ok {
		return
	}
	if count > 0 {
		p.want, p.seen, p.frame = int(count), 0, nil
	}
	for _, f := range p.fingers {
		if p.seen >= p.want {
			break
		}
		p.seen++
		if !p.tip(f.link, rep) {
			continue
		}
		id, _ := p.value(pageDigit, f.link, usageContact, rep)
		x, okX := p.value(pageDesktop, f.link, usageX, rep)
		y, okY := p.value(pageDesktop, f.link, usageY, rep)
		if okX && okY {
			p.frame = append(p.frame, Touch{int(id),
				float64(int32(x)-f.minX) / float64(f.maxX-f.minX),
				1 - float64(int32(y)-f.minY)/float64(f.maxY-f.minY)}) // HID y points down
		}
	}
	if p.seen >= p.want {
		emit(p.frame)
		p.want, p.seen, p.frame = 0, 0, nil
	}
}

func (w *win) input(h uintptr) {
	const ridInput = 0x10000003
	hs := unsafe.Sizeof(rawHeader{})
	var size uint32
	pGetRawData.Call(h, ridInput, 0, uintptr(unsafe.Pointer(&size)), hs)
	if size == 0 {
		return
	}
	if int(size) > len(w.buf)*8 {
		w.buf = make([]uint64, size/8+1)
	}
	r, _, _ := pGetRawData.Call(h, ridInput, uintptr(unsafe.Pointer(&w.buf[0])), uintptr(unsafe.Pointer(&size)), hs)
	if int32(r) <= 0 {
		return
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(&w.buf[0])), int(size))
	hdr := (*rawHeader)(unsafe.Pointer(&b[0]))
	if hdr.Type == rimKeyboard { // only WHEN a key was pressed, never which one
		if hdr.Device != 0 { // keys sent by programs, such as our volume keys, have no device
			w.lastType.Store(time.Now().UnixNano())
		}
		return
	}
	pad, known := w.pads[hdr.Device]
	if hdr.Type == rimHID && !known { // the pad can come back as a new device after sleep
		pad = openPad(hdr.Device)
		w.pads[hdr.Device] = pad
	}
	if hdr.Type != rimHID || pad == nil || len(b) < int(hs)+8 {
		return
	}
	body := b[hs:]
	each, count := int(*(*uint32)(unsafe.Pointer(&body[0]))), int(*(*uint32)(unsafe.Pointer(&body[4])))
	for data := body[8:]; count > 0 && each > 0 && len(data) >= each; count-- {
		pad.report(data[:each], w.onFrame)
		data = data[each:]
	}
}

func (w *win) Run(onFrame func([]Touch)) error {
	runtime.LockOSThread() // a window belongs to the thread that made it
	w.onFrame = onFrame
	inst, _, _ := pGetModule.Call(0)
	name, _ := syscall.UTF16PtrFromString("padzones")
	wc := wndClassEx{Instance: inst, ClassName: name,
		WndProc: syscall.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
			if uint32(msg) == wmInput {
				w.input(lp)
			} else if w.tray != nil && w.tray.message(hwnd, uint32(msg), lp) {
				return 0
			}
			r, _, _ := pDefWindowProc.Call(hwnd, msg, wp, lp)
			return r
		})}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return fmt.Errorf("RegisterClassEx: %w", err)
	}
	if pSetDPIContext.Find() == nil {
		systemAware := ^uintptr(1) // DPI_AWARENESS_CONTEXT_SYSTEM_AWARE (-2)
		pSetDPIContext.Call(systemAware)
	}
	// Never shown. Not a message-only window, because those miss TaskbarCreated.
	const popup, toolWindow = 0x80000000, 0x80
	hwnd, _, err := pCreateWindow.Call(toolWindow, uintptr(unsafe.Pointer(name)), 0, popup, 0, 0, 0, 0, 0, 0, inst, 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowEx: %w", err)
	}
	const inputSink = 0x100 // receive input while other apps are focused
	devs := []rawDevice{{pageDigit, usageTouchpd, inputSink, hwnd}, {pageDesktop, 0x06, inputSink, hwnd}}
	if r, _, err := pRegisterRaw.Call(uintptr(unsafe.Pointer(&devs[0])), uintptr(len(devs)), unsafe.Sizeof(devs[0])); r == 0 {
		return fmt.Errorf("RegisterRawInputDevices: %w", err)
	}
	if w.tray != nil {
		w.tray.start(hwnd, inst, name)
	}
	var msg [8]uint64 // larger than MSG
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
		if int32(r) <= 0 {
			return errors.New("message loop ended")
		}
		pDispatchMessage.Call(uintptr(unsafe.Pointer(&msg[0])))
	}
}

func tapKey(vk uintptr) {
	const extended, up = 1, 2
	pKeybdEvent.Call(vk, 0, extended, 0)
	pKeybdEvent.Call(vk, 0, extended|up, 0)
}

// Volume uses the volume keys: each press is 2% and shows Windows' own overlay.
func (w *win) Volume(steps int) error {
	vk := uintptr(0xAF)
	if steps < 0 {
		vk, steps = 0xAE, -steps
	}
	for ; steps > 0; steps-- {
		tapKey(vk)
	}
	return nil
}

func (w *win) ToggleMute(mic bool) error {
	if mic {
		return toggleMicMute()
	}
	tapKey(0xAD)
	return nil
}

// OpenApp finds names the way the Start menu's Run box does, such as notepad.
func (w *win) OpenApp(name string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	file, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	const showNormal = 1
	r, _, _ := pShellExecute.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), 0, 0, showNormal)
	if r <= 32 {
		return fmt.Errorf("could not open %s (%d)", name, r)
	}
	return nil
}

func (w *win) RunShortcut(string) error { return errors.New("Shortcuts are only on a Mac") }

func (w *win) Track(next bool) error {
	if next {
		tapKey(0xB0)
	} else {
		tapKey(0xB1)
	}
	return nil
}

// Brightness is only exposed through WMI, so keep one hidden PowerShell open
// and feed it step counts; starting one per step would take far too long.
const brightnessScript = `
$get = Get-CimInstance -Namespace root/WMI -ClassName WmiMonitorBrightness | Select-Object -First 1
$set = Get-CimInstance -Namespace root/WMI -ClassName WmiMonitorBrightnessMethods | Select-Object -First 1
if (-not $get -or -not $set) { exit 1 }
$sw = [Diagnostics.Stopwatch]::StartNew(); $v = [int]$get.CurrentBrightness
while ($null -ne ($l = [Console]::In.ReadLine())) {
  if ($sw.ElapsedMilliseconds -gt 1000) {
    $v = [int](Get-CimInstance -Namespace root/WMI -ClassName WmiMonitorBrightness | Select-Object -First 1).CurrentBrightness
  }
  $v = [Math]::Max(0, [Math]::Min(100, $v + 2 * [int]$l))
  Invoke-CimMethod -InputObject $set -MethodName WmiSetBrightness -Arguments @{Timeout=[uint32]0; Brightness=[byte]$v} | Out-Null
  $sw.Restart()
}`

func (w *win) Brightness(steps int) error {
	w.psMu.Lock()
	defer w.psMu.Unlock()
	if w.ps == nil {
		c := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", brightnessScript)
		c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
		in, err := c.StdinPipe()
		if err != nil {
			return err
		}
		if err := c.Start(); err != nil {
			return err
		}
		go c.Wait()
		w.ps = in
	}
	if _, err := fmt.Fprintln(w.ps, steps); err != nil {
		w.ps.Close()
		w.ps = nil
		return errors.New("this display does not support WMI brightness")
	}
	return nil
}

func (w *win) HoldCursor() {
	w.curMu.Lock()
	defer w.curMu.Unlock()
	if w.held {
		return
	}
	var p struct{ X, Y int32 }
	if r, _, _ := pGetCursorPos.Call(uintptr(unsafe.Pointer(&p))); r == 0 {
		return
	}
	box := struct{ L, T, R, B int32 }{p.X, p.Y, p.X + 1, p.Y + 1}
	pClipCursor.Call(uintptr(unsafe.Pointer(&box)))
	w.held = true
}

func (w *win) FreeCursor() {
	w.curMu.Lock()
	defer w.curMu.Unlock()
	if w.held {
		pClipCursor.Call(0)
		w.held = false
	}
}

func (w *win) SinceTyping() time.Duration { return time.Since(time.Unix(0, w.lastType.Load())) }

// Fail to compile if these drift from the Windows SDK layouts (64-bit).
var (
	_ [64]byte = [unsafe.Sizeof(hidCaps{})]byte{}
	_ [72]byte = [unsafe.Sizeof(valueCaps{})]byte{}
	_ [24]byte = [unsafe.Sizeof(rawHeader{})]byte{}
	_ [80]byte = [unsafe.Sizeof(wndClassEx{})]byte{}
)
