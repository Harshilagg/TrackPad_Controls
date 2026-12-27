package main

import (
	"math"
	"sync"
	"time"
)

// Touch is one finger. X and Y run 0..1 with (0,0) at the BOTTOM-LEFT of the
// pad on every OS; each platform file converts to this.
type Touch struct {
	ID   int
	X, Y float64
}

const (
	padAspect = 1.6                    // typical pad width / height
	slop      = 0.03                   // travel (in pad heights) before we decide what a touch is
	tapMax    = 250 * time.Millisecond // longest touch that counts as a tap
	tapGap    = 400 * time.Millisecond // longest time from one tap to the next
)

type phase int

const (
	idle     phase = iota
	deciding       // one finger landed in a zone, not enough travel yet
	active         // we own this gesture
	ignored        // normal pointer use; wait until every finger lifts
)

// Hooks are the engine's only contact with the outside, so it can be tested
// without a trackpad.
type Hooks struct {
	Fire        func(z Zone, steps int) // steps is signed
	Tap         func(z Zone)            // double-tap in a zone that has one
	HoldCursor  func()                  // called on every frame of an active gesture
	FreeCursor  func()
	SinceTyping func() time.Duration
}

type Engine struct {
	mu     sync.Mutex
	zones  []Zone
	guard  time.Duration
	off    bool
	h      Hooks
	phase  phase
	id     int
	cand   []Zone
	zone   Zone
	x0, y0 float64
	last   float64
	acc    float64
	fired  bool

	now     func() time.Time
	landed  time.Time
	tapped  time.Time // when the first tap of a possible double-tap ended
	tapZone int
}

func NewEngine(c Config, h Hooks) *Engine {
	e := &Engine{h: h, now: time.Now}
	e.Configure(c, true)
	return e
}

// Configure swaps settings while running. It cancels any gesture in progress,
// and the finger must lift before a new one can start.
func (e *Engine) Configure(c Config, on bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.phase != idle {
		e.stop(ignored)
	}
	e.zones = append([]Zone{}, c.Zones...)
	for i := range e.zones {
		e.zones[i].index = i
	}
	e.guard, e.off = time.Duration(c.TypingGuardMS)*time.Millisecond, !on
}

// Active returns the index of the zone being used, or -1.
func (e *Engine) Active() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.phase != active {
		return -1
	}
	return e.zone.index
}

// Frame takes every finger currently on the pad. An empty slice means lifted.
func (e *Engine) Frame(ts []Touch) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(ts) == 0 {
		if e.phase == deciding {
			e.tap()
		}
		e.stop(idle)
		return
	}
	if len(ts) > 1 { // scroll, pinch, or a palm plus a finger
		e.stop(ignored)
		return
	}
	t := ts[0]
	if e.phase != idle && e.phase != ignored && t.ID != e.id {
		e.stop(ignored)
		return
	}

	switch e.phase {
	case idle:
		e.land(t)
	case deciding:
		e.decide(t)
	case active:
		e.h.HoldCursor()
		e.track(t)
	}
}

// tap runs when a finger lifts without having moved.
func (e *Engine) tap() {
	now, last := e.now(), e.tapped
	e.tapped = time.Time{}
	if now.Sub(e.landed) > tapMax {
		return
	}
	for _, z := range e.cand {
		if z.DoubleTap == "" {
			continue
		}
		if e.tapZone == z.index && e.landed.Sub(last) <= tapGap {
			e.h.Tap(z)
		} else {
			e.tapped, e.tapZone = now, z.index
		}
		return
	}
}

func (e *Engine) stop(next phase) {
	if next == ignored {
		e.tapped = time.Time{}
	}
	if e.phase == active {
		e.h.FreeCursor()
	}
	e.phase = next
}

func (e *Engine) land(t Touch) {
	e.cand = e.cand[:0]
	for _, z := range e.zones {
		if !z.Disabled && z.contains(t.X, t.Y) {
			e.cand = append(e.cand, z)
		}
	}
	if e.off || len(e.cand) == 0 || e.h.SinceTyping() < e.guard {
		e.stop(ignored)
		return
	}
	e.landed = e.now()
	e.phase, e.id, e.x0, e.y0 = deciding, t.ID, t.X, t.Y
}

func (e *Engine) decide(t Touch) {
	dx, dy := math.Abs(t.X-e.x0)*padAspect, math.Abs(t.Y-e.y0)
	if math.Max(dx, dy) < slop {
		return
	}
	axis := "vertical"
	if dx > dy {
		axis = "horizontal"
	}
	// Direction settles corners, where two zones overlap.
	for _, z := range e.cand {
		if z.Axis == axis {
			e.zone, e.phase, e.tapped = z, active, time.Time{}
			e.last, e.acc, e.fired = z.along(t), 0, false
			e.h.HoldCursor()
			return
		}
	}
	e.phase = ignored
}

func (e *Engine) track(t Touch) {
	p := e.zone.along(t)
	d := (p - e.last) * e.zone.Sensitivity
	e.last = p
	if e.zone.Invert {
		d = -d
	}
	e.acc += d

	if e.zone.Action == "track" { // one skip per swipe
		if !e.fired && math.Abs(e.acc) >= 0.15 {
			e.fired = true
			e.h.Fire(e.zone, int(math.Copysign(1, e.acc)))
		}
		return
	}
	const step = 0.02 // 1 step = 2%, so a full-length slide = 100%
	if n := int(e.acc / step); n != 0 {
		e.acc -= float64(n) * step
		e.h.Fire(e.zone, n)
	}
}
