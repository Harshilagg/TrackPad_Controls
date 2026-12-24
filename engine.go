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
	padAspect   = 1.6                    // typical pad width / height
	slop        = 0.03                   // travel (in pad heights) before we decide what a touch is
	typingGuard = 400 * time.Millisecond // ignore touches this soon after a key press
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
	HoldCursor  func()                  // called on every frame of an active gesture
	FreeCursor  func()
	SinceTyping func() time.Duration
}

type Engine struct {
	mu     sync.Mutex
	zones  []Zone
	h      Hooks
	phase  phase
	id     int
	cand   []Zone
	zone   Zone
	x0, y0 float64
	last   float64
	acc    float64
	fired  bool
}

func NewEngine(z []Zone, h Hooks) *Engine { return &Engine{zones: z, h: h} }

// Frame takes every finger currently on the pad. An empty slice means lifted.
func (e *Engine) Frame(ts []Touch) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(ts) == 0 {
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

func (e *Engine) stop(next phase) {
	if e.phase == active {
		e.h.FreeCursor()
	}
	e.phase = next
}

func (e *Engine) land(t Touch) {
	e.cand = e.cand[:0]
	for _, z := range e.zones {
		if z.contains(t.X, t.Y) {
			e.cand = append(e.cand, z)
		}
	}
	if len(e.cand) == 0 || e.h.SinceTyping() < typingGuard {
		e.phase = ignored
		return
	}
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
			e.zone, e.phase = z, active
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
