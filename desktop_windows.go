package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	gdi = syscall.NewLazyDLL("gdi32.dll")

	pNotifyIcon       = shell.NewProc("Shell_NotifyIconW")
	pIconFromResource = user32.NewProc("CreateIconFromResourceEx")
	pRegisterMessage  = user32.NewProc("RegisterWindowMessageW")
	pPostMessage      = user32.NewProc("PostMessageW")
	pCreateMenu       = user32.NewProc("CreatePopupMenu")
	pAppendMenu       = user32.NewProc("AppendMenuW")
	pTrackMenu        = user32.NewProc("TrackPopupMenu")
	pDestroyMenu      = user32.NewProc("DestroyMenu")
	pSetForeground    = user32.NewProc("SetForegroundWindow")
	pSetDPIContext    = user32.NewProc("SetProcessDpiAwarenessContext")
	pGetDPI           = user32.NewProc("GetDpiForSystem")
	pSystemParams     = user32.NewProc("SystemParametersInfoW")
	pSetWindowPos     = user32.NewProc("SetWindowPos")
	pShowWindow       = user32.NewProc("ShowWindow")
	pSetLayered       = user32.NewProc("SetLayeredWindowAttributes")
	pSetWindowRgn     = user32.NewProc("SetWindowRgn")
	pInvalidate       = user32.NewProc("InvalidateRect")
	pBeginPaint       = user32.NewProc("BeginPaint")
	pEndPaint         = user32.NewProc("EndPaint")
	pFillRect         = user32.NewProc("FillRect")
	pDrawText         = user32.NewProc("DrawTextW")
	pSetTimer         = user32.NewProc("SetTimer")
	pKillTimer        = user32.NewProc("KillTimer")
	pMessageBox       = user32.NewProc("MessageBoxW")
	pRoundRgn         = gdi.NewProc("CreateRoundRectRgn")
	pSolidBrush       = gdi.NewProc("CreateSolidBrush")
	pCreateFont       = gdi.NewProc("CreateFontW")
	pSelectObject     = gdi.NewProc("SelectObject")
	pDeleteObject     = gdi.NewProc("DeleteObject")
	pSetBkMode        = gdi.NewProc("SetBkMode")
	pSetTextColor     = gdi.NewProc("SetTextColor")
	pConsoleList      = kernel.NewProc("GetConsoleProcessList")
	pFreeConsole      = kernel.NewProc("FreeConsole")
)

const (
	wmPaint     = 0x000F
	wmClose     = 0x0010
	wmTimer     = 0x0113
	wmLeftUp    = 0x0202
	wmRightUp   = 0x0205
	wmTray      = 0x8001 // ours: the icon was clicked
	wmRender    = 0x8002 // ours: show the next level
	wmRefresh   = 0x8003 // ours: the mode changed
	panelW      = 260
	panelH      = 64
	panelTimeMS = 1200
)

type winRect struct{ L, T, R, B int32 }

type notifyIcon struct { // NOTIFYICONDATAW
	Size               uint32
	Window             uintptr
	ID, Flags, Message uint32
	Icon               uintptr
	Tip                [128]uint16
	State, StateMask   uint32
	Info               [256]uint16
	Version            uint32
	InfoTitle          [64]uint16
	InfoFlags          uint32
	GUID               syscall.GUID
	BalloonIcon        uintptr
}

// tray is the icon near the clock and the on-screen level display. Everything
// except ShowLevel, ModeChanged and Close runs on the window's thread.
type tray struct {
	c                deskControls
	window           atomic.Uintptr
	panel            uintptr
	taskbarCreated   uint32
	iconOn, iconOff  uintptr
	fontBold, fontUI uintptr
	dpi              int32

	mu   sync.Mutex
	next levelInfo
	now  levelInfo // on the window's thread only
}

func utf16(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil { // s contains a zero character
		p, _ = syscall.UTF16PtrFromString("?")
	}
	return p
}

func (w *win) Desktop(c deskControls) desk {
	w.tray = &tray{c: c}
	return w.tray
}

func (t *tray) post(msg uintptr) {
	if h := t.window.Load(); h != 0 {
		pPostMessage.Call(h, msg, 0, 0)
	}
}

func (t *tray) ModeChanged() { t.post(wmRefresh) }

func (t *tray) ShowLevel(l levelInfo) {
	if l.Note == "" && (l.Label == "Volume" || l.Level < 0 && !l.Muted) {
		return // Windows shows the volume itself, or there is nothing to show
	}
	t.mu.Lock()
	t.next = l
	t.mu.Unlock()
	t.post(wmRender)
}

// Close removes the icon, which would otherwise stay until the mouse touches it.
func (t *tray) Close() {
	if h := t.window.Load(); h != 0 {
		n := notifyIcon{Window: h, ID: 1}
		n.Size = uint32(unsafe.Sizeof(n))
		const remove = 2
		pNotifyIcon.Call(remove, uintptr(unsafe.Pointer(&n)))
	}
}

// start is called on the window's thread, before its message loop.
func (t *tray) start(window, instance uintptr, className *uint16) {
	t.dpi = 96
	if pGetDPI.Find() == nil {
		if d, _, _ := pGetDPI.Call(); d != 0 {
			t.dpi = int32(d)
		}
	}
	r, _, _ := pRegisterMessage.Call(uintptr(unsafe.Pointer(utf16("TaskbarCreated"))))
	t.taskbarCreated = uint32(r)
	t.iconOn = trayIcon(color.NRGBA{0x3B, 0x9C, 0xF5, 0xFF})
	t.iconOff = trayIcon(color.NRGBA{0x8A, 0x8A, 0x8A, 0xFF})
	font := func(weight uintptr) uintptr {
		h := -t.px(15) // negative means the height of the letters
		const defaultCharset, clearType = 1, 5
		f, _, _ := pCreateFont.Call(uintptr(h), 0, 0, 0, weight, 0, 0, 0, defaultCharset, 0, 0, clearType, 0,
			uintptr(unsafe.Pointer(utf16("Segoe UI"))))
		return f
	}
	t.fontUI, t.fontBold = font(400), font(600)

	const popup = 0x80000000
	const topmost, clickThrough, toolWindow, layered, noActivate = 0x8, 0x20, 0x80, 0x80000, 0x8000000
	w, h := uintptr(t.px(panelW)), uintptr(t.px(panelH))
	t.panel, _, _ = pCreateWindow.Call(topmost|clickThrough|toolWindow|layered|noActivate,
		uintptr(unsafe.Pointer(className)), 0, popup, 0, 0, w, h, 0, 0, instance, 0)
	const useAlpha = 2
	pSetLayered.Call(t.panel, 0, 240, useAlpha)
	round := uintptr(t.px(20))
	region, _, _ := pRoundRgn.Call(0, 0, w+1, h+1, round, round)
	pSetWindowRgn.Call(t.panel, region, 0) // the window now owns the region

	t.window.Store(window)
	if !t.showIcon(true) {
		log.Print("no taskbar yet; the icon will appear when there is one")
	}
	t.ShowLevel(levelInfo{Label: "padzones is running", Level: -1, Note: "Its icon is near the clock"})
}

func (t *tray) px(n int32) int32 { return n * t.dpi / 96 }

// trayIcon draws a trackpad with its right edge filled in.
func trayIcon(c color.NRGBA) uintptr {
	const size = 32
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 4; y < 28; y++ {
		for x := 1; x < 31; x++ {
			corner := (x < 3 || x > 28) && (y < 6 || y > 25)
			border := x < 4 || x > 27 || y < 7 || y > 24
			if !corner && (border || x > 21) {
				img.SetNRGBA(x, y, c)
			}
		}
	}
	var b bytes.Buffer
	if png.Encode(&b, img) != nil {
		return 0
	}
	const isIcon, version = 1, 0x00030000
	h, _, _ := pIconFromResource.Call(uintptr(unsafe.Pointer(&b.Bytes()[0])), uintptr(b.Len()), isIcon, version, size, size, 0)
	return h
}

func (t *tray) stateText() (state, toggle string) {
	switch t.c.Mode() {
	case "test":
		return "padzones is in test mode", "Turn off"
	case "off":
		return "padzones is off", "Turn on"
	}
	return "padzones is on", "Turn off"
}

func (t *tray) showIcon(add bool) bool {
	const hasMessage, hasIcon, hasTip = 1, 2, 4
	n := notifyIcon{Window: t.window.Load(), ID: 1, Flags: hasMessage | hasIcon | hasTip, Message: wmTray, Icon: t.iconOn}
	n.Size = uint32(unsafe.Sizeof(n))
	state, _ := t.stateText()
	if t.c.Mode() == "off" {
		n.Icon = t.iconOff
	}
	tip, _ := syscall.UTF16FromString(state)
	copy(n.Tip[:], tip)
	action := uintptr(1) // change
	if add {
		action = 0
	}
	r, _, _ := pNotifyIcon.Call(action, uintptr(unsafe.Pointer(&n)))
	return r != 0
}

func (t *tray) showMenu() {
	const toggle, settings, quit = 1, 2, 3
	const grayed, separator = 0x1, 0x800
	menu, _, _ := pCreateMenu.Call()
	if menu == 0 {
		return
	}
	defer pDestroyMenu.Call(menu)
	add := func(flags, id uintptr, text string) {
		pAppendMenu.Call(menu, flags, id, uintptr(unsafe.Pointer(utf16(text))))
	}
	state, change := t.stateText()
	add(grayed, 0, state)
	add(0, toggle, change)
	add(separator, 0, "")
	if t.c.OpenSettings != nil {
		add(0, settings, "Settings...")
	}
	add(0, quit, "Quit padzones")

	h := t.window.Load()
	var p struct{ X, Y int32 }
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	pSetForeground.Call(h) // or the menu would not close when you click elsewhere
	const rightButton, above, returnChoice = 0x2, 0x20, 0x100
	choice, _, _ := pTrackMenu.Call(menu, rightButton|above|returnChoice, uintptr(p.X), uintptr(p.Y), 0, h, 0)
	pPostMessage.Call(h, 0, 0, 0)
	switch uint32(choice) {
	case toggle:
		if t.c.Mode() == "off" {
			t.c.SetMode("live")
		} else {
			t.c.SetMode("off")
		}
	case settings:
		t.c.OpenSettings()
	case quit:
		t.c.Quit()
	}
}

// message handles a window message and reports whether it did.
func (t *tray) message(window uintptr, msg uint32, lp uintptr) bool {
	if window != 0 && window == t.panel {
		switch msg {
		case wmPaint:
			t.paint()
		case wmTimer:
			pKillTimer.Call(t.panel, 1)
			pShowWindow.Call(t.panel, 0)
		default:
			return false
		}
		return true
	}
	if window != t.window.Load() {
		return false
	}
	switch {
	case msg == wmTray:
		if m := uint32(lp); m == wmLeftUp || m == wmRightUp {
			t.showMenu()
		}
	case msg == wmRender:
		t.render()
	case msg == wmRefresh:
		t.showIcon(false)
	case msg == wmClose: // asked to stop, for example by Task Manager
		t.c.Quit()
	case msg == t.taskbarCreated && msg != 0: // Explorer restarted and forgot the icon
		t.showIcon(true)
	default:
		return false
	}
	return true
}

func (t *tray) render() {
	t.mu.Lock()
	t.now = t.next
	t.mu.Unlock()
	const getWorkArea = 0x30
	var area winRect
	pSystemParams.Call(getWorkArea, 0, uintptr(unsafe.Pointer(&area)), 0)
	x := area.L + (area.R-area.L-t.px(panelW))/2
	y := area.B - t.px(panelH) - t.px(60)
	const topmost = ^uintptr(0) // HWND_TOPMOST (-1)
	const noSize, noActivate, show = 0x1, 0x10, 0x40
	pInvalidate.Call(t.panel, 0, 0)
	pSetWindowPos.Call(t.panel, topmost, uintptr(x), uintptr(y), 0, 0, noSize|noActivate|show)
	pSetTimer.Call(t.panel, 1, panelTimeMS, 0)
}

func (t *tray) paint() {
	var ps [9]uint64 // PAINTSTRUCT
	dc, _, _ := pBeginPaint.Call(t.panel, uintptr(unsafe.Pointer(&ps[0])))
	if dc == 0 {
		return
	}
	defer pEndPaint.Call(t.panel, uintptr(unsafe.Pointer(&ps[0])))
	l := t.now
	box := func(x, y, w, h int32) winRect { return winRect{t.px(x), t.px(y), t.px(x + w), t.px(y + h)} }
	fill := func(r winRect, gray uintptr) {
		b, _, _ := pSolidBrush.Call(gray * 0x010101)
		pFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), b)
		pDeleteObject.Call(b)
	}
	const singleLine, ellipsis, noPrefix, alignRight = 0x20, 0x8000, 0x800, 0x2
	text := func(s string, r winRect, font, flags uintptr) {
		pSelectObject.Call(dc, font)
		pDrawText.Call(dc, uintptr(unsafe.Pointer(utf16(s))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags|singleLine|ellipsis|noPrefix)
	}
	fill(box(0, 0, panelW, panelH), 0x24)
	const transparent = 1
	pSetBkMode.Call(dc, transparent)
	pSetTextColor.Call(dc, 0xF2F2F2)

	value := ""
	if l.Muted {
		value = "Muted"
	} else if l.Level >= 0 {
		value = fmt.Sprintf("%d%%", int(math.Round(l.Level*100)))
	}
	const left, width = 18, panelW - 36
	text(l.Label, box(left, 10, 150, 22), t.fontBold, 0)
	text(value, box(left+150, 10, width-150, 22), t.fontBold, alignRight)
	if l.Note != "" {
		text(l.Note, box(left, 32, width, 22), t.fontUI, 0)
	} else if l.Level >= 0 {
		bar := box(left, 42, width, 6)
		fill(bar, 0x50)
		bar.R = bar.L + int32(float64(bar.R-bar.L)*min(1, l.Level))
		gray := uintptr(0xF2)
		if l.Muted {
			gray = 0x80
		}
		fill(bar, gray)
	}
}

// startedAsApp reports whether we were double-clicked rather than started in a
// terminal. If so it closes the console window Windows made for us.
func startedAsApp() bool {
	if s, err := os.Stdout.Stat(); err != nil || s.Mode()&os.ModeCharDevice == 0 {
		return false // the output goes to a file or another program
	}
	var ids [2]uint32
	if n, _, _ := pConsoleList.Call(uintptr(unsafe.Pointer(&ids[0])), 2); n != 1 {
		return false // a shell shares the console
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	os.Stdout, os.Stderr = null, null
	log.SetOutput(null)
	pFreeConsole.Call()
	return true
}

func showAlert(text string) {
	const errorIcon, foreground = 0x10, 0x10000
	pMessageBox.Call(0, uintptr(unsafe.Pointer(utf16(text))), uintptr(unsafe.Pointer(utf16("padzones could not start"))), errorIcon|foreground)
}

var _ [976]byte = [unsafe.Sizeof(notifyIcon{})]byte{} // fail to compile if the layout drifts
