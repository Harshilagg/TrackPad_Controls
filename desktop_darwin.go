package main

import (
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/ebitengine/purego/objc"
)

// AppKit only works on the first thread, which is where main runs.
func init() { runtime.LockOSThread() }

type rect struct{ X, Y, W, H float64 }

// desktop is the menu bar item and the on-screen level display. Everything
// except ShowLevel and ModeChanged runs on the main thread.
type desktop struct {
	c      deskControls
	m      *mac
	target objc.ID // receives menu clicks and notifications

	status, state, toggle                 objc.ID
	panel, label, value, track, fill, msg objc.ID

	mu   sync.Mutex
	next levelInfo
}

const (
	hudW, hudH = 260.0, 64.0
	barX, barW = 18.0, hudW - 36
	hudTime    = 1.2 // seconds
)

func sel(name string) objc.SEL { return objc.RegisterName(name) }

func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

func nsString(s string) objc.ID { return class("NSString").Send(sel("stringWithUTF8String:"), s) }

func (m *mac) Desktop(c deskControls) desk {
	d := &desktop{c: c, m: m}
	m.desk = d
	on := func(name string, f func()) objc.MethodDef {
		return objc.MethodDef{Cmd: sel(name), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) { f() }}
	}
	cls, err := objc.RegisterClass("PadzonesDelegate", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
		on("toggle:", func() {
			if c.Mode() == "off" {
				c.SetMode("live")
			} else {
				c.SetMode("off")
			}
		}),
		on("openSettings:", func() {
			if c.OpenSettings != nil {
				c.OpenSettings()
			}
		}),
		on("quit:", c.Quit),
		on("refresh:", d.refresh),
		on("render:", d.render),
		on("hide:", func() { d.panel.Send(sel("orderOut:"), objc.ID(0)) }),
		on("wake:", func() { time.AfterFunc(2*time.Second, m.restart) }),
		{ // opening the app again while it runs
			Cmd: sel("applicationShouldHandleReopen:hasVisibleWindows:"),
			Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, _ bool) bool {
				if c.OpenSettings != nil {
					c.OpenSettings()
				}
				return false
			},
		},
	})
	if err != nil {
		panic(fmt.Sprintf("menu bar: %v", err)) // only possible if registered twice
	}
	d.target = objc.ID(cls).Send(sel("new"))
	return d
}

func (d *desktop) onMain(action string) {
	d.target.Send(sel("performSelectorOnMainThread:withObject:waitUntilDone:"), sel(action), objc.ID(0), false)
}

func (d *desktop) ModeChanged() { d.onMain("refresh:") }

func (d *desktop) ShowLevel(l levelInfo) {
	d.mu.Lock()
	d.next = l
	d.mu.Unlock()
	d.onMain("render:")
}

// run shows the menu bar item and handles events until the program exits.
func (d *desktop) run() {
	pool := class("NSAutoreleasePool").Send(sel("new"))
	app := class("NSApplication").Send(sel("sharedApplication"))
	app.Send(sel("setActivationPolicy:"), 1) // accessory: no Dock icon
	app.Send(sel("setDelegate:"), d.target)
	d.buildMenu()
	d.buildPanel()
	d.refresh()

	class("NSWorkspace").Send(sel("sharedWorkspace")).Send(sel("notificationCenter")).
		Send(sel("addObserver:selector:name:object:"), d.target, sel("wake:"), nsString("NSWorkspaceDidWakeNotification"), objc.ID(0))

	// Stop macOS from slowing us down in the background; the Mac may still sleep.
	const userInitiatedAllowingSleep = uint64(0x00EFFFFF)
	class("NSProcessInfo").Send(sel("processInfo")).
		Send(sel("beginActivityWithOptions:reason:"), userInitiatedAllowingSleep, nsString("Reading trackpad gestures")).
		Send(sel("retain"))
	pool.Send(sel("drain"))
	app.Send(sel("run"))
}

func (d *desktop) buildMenu() {
	menu := class("NSMenu").Send(sel("new"))
	menu.Send(sel("setAutoenablesItems:"), false)
	item := func(title, action string) objc.ID {
		var a objc.SEL
		if action != "" {
			a = sel(action)
		}
		i := menu.Send(sel("addItemWithTitle:action:keyEquivalent:"), nsString(title), a, nsString(""))
		i.Send(sel("setTarget:"), d.target)
		i.Send(sel("setEnabled:"), action != "")
		return i
	}
	line := func() { menu.Send(sel("addItem:"), class("NSMenuItem").Send(sel("separatorItem"))) }
	d.state = item("", "")
	d.toggle = item("", "toggle:")
	line()
	if d.c.OpenSettings != nil {
		item("Settings…", "openSettings:")
	}
	item("Quit padzones", "quit:")

	const variableLength = -1.0
	d.status = class("NSStatusBar").Send(sel("systemStatusBar")).
		Send(sel("statusItemWithLength:"), variableLength).Send(sel("retain"))
	d.status.Send(sel("setMenu:"), menu)
	button := d.status.Send(sel("button"))
	icon := class("NSImage").Send(sel("imageWithSystemSymbolName:accessibilityDescription:"), nsString("hand.draw"), nsString("padzones"))
	if icon != 0 {
		button.Send(sel("setImage:"), icon)
	} else {
		button.Send(sel("setTitle:"), nsString("pad"))
	}
}

func (d *desktop) refresh() {
	state, toggle, off := "padzones is on", "Turn Off", false
	switch d.c.Mode() {
	case "test":
		state = "padzones is in test mode"
	case "off":
		state, toggle, off = "padzones is off", "Turn On", true
	}
	d.state.Send(sel("setTitle:"), nsString(state))
	d.toggle.Send(sel("setTitle:"), nsString(toggle))
	d.status.Send(sel("button")).Send(sel("setAppearsDisabled:"), off)
}

func (d *desktop) buildPanel() {
	const borderless, nonactivating, buffered = 0, 1 << 7, 2
	p := class("NSPanel").Send(sel("alloc")).Send(sel("initWithContentRect:styleMask:backing:defer:"),
		rect{0, 0, hudW, hudH}, uint64(borderless|nonactivating), uint64(buffered), false)
	d.panel = p
	p.Send(sel("setLevel:"), 101) // above menus and full-screen apps
	const allSpaces, stationary, ignoresCycle, fullScreen = 1 << 0, 1 << 4, 1 << 6, 1 << 8
	p.Send(sel("setCollectionBehavior:"), uint64(allSpaces|stationary|ignoresCycle|fullScreen))
	p.Send(sel("setOpaque:"), false)
	p.Send(sel("setBackgroundColor:"), class("NSColor").Send(sel("clearColor")))
	p.Send(sel("setIgnoresMouseEvents:"), true)
	p.Send(sel("setHidesOnDeactivate:"), false)
	p.Send(sel("setReleasedWhenClosed:"), false)
	p.Send(sel("setAppearance:"), class("NSAppearance").Send(sel("appearanceNamed:"), nsString("NSAppearanceNameVibrantDark")))

	frame := func(cls string, r rect) objc.ID {
		return class(cls).Send(sel("alloc")).Send(sel("initWithFrame:"), r)
	}
	bg := frame("NSVisualEffectView", rect{0, 0, hudW, hudH})
	const hudMaterial, alwaysActive = 13, 1
	bg.Send(sel("setMaterial:"), hudMaterial)
	bg.Send(sel("setState:"), alwaysActive)
	bg.Send(sel("setWantsLayer:"), true)
	round := func(view objc.ID, r float64) {
		view.Send(sel("layer")).Send(sel("setCornerRadius:"), r)
		view.Send(sel("layer")).Send(sel("setMasksToBounds:"), true)
	}
	round(bg, 14)
	p.Send(sel("setContentView:"), bg)

	white := func(alpha float64) objc.ID {
		return class("NSColor").Send(sel("colorWithWhite:alpha:"), 1.0, alpha)
	}
	text := func(r rect, align int) objc.ID {
		t := frame("NSTextField", r)
		t.Send(sel("setEditable:"), false)
		t.Send(sel("setBezeled:"), false)
		t.Send(sel("setDrawsBackground:"), false)
		t.Send(sel("setTextColor:"), white(.95))
		t.Send(sel("setAlignment:"), align)
		t.Send(sel("setFont:"), class("NSFont").Send(sel("monospacedDigitSystemFontOfSize:weight:"), 13.0, 0.23))
		bg.Send(sel("addSubview:"), t)
		return t
	}
	const alignLeft = 0
	alignRight := 1 // the two values are swapped between Intel and Apple silicon
	if runtime.GOARCH == "arm64" {
		alignRight = 2
	}
	d.label = text(rect{barX - 2, 32, 130, 18}, alignLeft)
	d.value = text(rect{hudW - barX - 90 + 2, 32, 90, 18}, alignRight)
	d.msg = text(rect{barX - 2, 10, barW + 4, 18}, alignLeft)
	bar := func(alpha float64) objc.ID {
		v := frame("NSView", rect{barX, 17, barW, 6})
		v.Send(sel("setWantsLayer:"), true)
		v.Send(sel("layer")).Send(sel("setBackgroundColor:"), white(alpha).Send(sel("CGColor")))
		round(v, 3)
		bg.Send(sel("addSubview:"), v)
		return v
	}
	d.track, d.fill = bar(.2), bar(.95)
}

func (d *desktop) render() {
	d.mu.Lock()
	l := d.next
	d.mu.Unlock()

	value := ""
	switch {
	case l.Muted:
		value = "Muted"
	case l.Level >= 0:
		value = fmt.Sprintf("%d%%", int(math.Round(l.Level*100)))
	}
	d.label.Send(sel("setStringValue:"), nsString(l.Label))
	d.value.Send(sel("setStringValue:"), nsString(value))
	d.msg.Send(sel("setStringValue:"), nsString(l.Note))
	d.msg.Send(sel("setHidden:"), l.Note == "")
	noBar := l.Note != "" || l.Level < 0
	d.track.Send(sel("setHidden:"), noBar)
	d.fill.Send(sel("setHidden:"), noBar)
	d.fill.Send(sel("setFrame:"), rect{barX, 17, barW * math.Max(0, l.Level), 6})
	alpha := 1.0
	if l.Muted {
		alpha = .4
	}
	d.fill.Send(sel("setAlphaValue:"), alpha)

	// Bottom centre of the screen in use, clear of the Dock.
	if s := class("NSScreen").Send(sel("mainScreen")); s != 0 {
		v := objc.Send[rect](s, sel("visibleFrame"))
		d.panel.Send(sel("setFrameOrigin:"), point{v.X + (v.W-hudW)/2, v.Y + 60})
	}
	d.panel.Send(sel("orderFrontRegardless"))
	class("NSObject").Send(sel("cancelPreviousPerformRequestsWithTarget:selector:object:"), d.target, sel("hide:"), objc.ID(0))
	d.target.Send(sel("performSelector:withObject:afterDelay:"), sel("hide:"), objc.ID(0), hudTime)
}
