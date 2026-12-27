package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// The defaults plus a track zone, so overlapping zones stay covered.
var testZones = append(append([]Zone{}, defaultZones[:2]...),
	Zone{Name: "top edge", Y0: 0.93, X1: 1, Y1: 1, Axis: "horizontal", Action: "mic", Sensitivity: 1, DoubleTap: "mic-mute"},
	Zone{Name: "bottom edge", X1: 1, Y1: 0.07, Axis: "horizontal", Action: "track", Sensitivity: 1})

type rec struct {
	sum        map[string]int
	holds      int
	frees      int
	sinceTyped time.Duration
}

func setup(zs []Zone) (*Engine, *rec) {
	r := &rec{sum: map[string]int{}, sinceTyped: time.Hour}
	c := defaultConfig()
	c.Zones = zs
	return NewEngine(c, Hooks{
		Fire:        func(z Zone, n int) { r.sum[z.Action] += n },
		Tap:         func(z Zone) { r.sum[z.DoubleTap]++ },
		HoldCursor:  func() { r.holds++ },
		FreeCursor:  func() { r.frees++ },
		SinceTyping: func() time.Duration { return r.sinceTyped },
	}), r
}

func slide(e *Engine, x0, y0, x1, y1 float64) {
	for i := 0; i <= 100; i++ {
		f := float64(i) / 100
		e.Frame([]Touch{{1, x0 + (x1-x0)*f, y0 + (y1-y0)*f}})
	}
}

func TestSlides(t *testing.T) {
	for _, c := range []struct {
		name           string
		x0, y0, x1, y1 float64
		action         string
		min, max       int
	}{
		{"volume up", .98, .2, .98, .8, "volume", 27, 30},
		{"volume down", .98, .8, .98, .2, "volume", -30, -27},
		{"brightness up", .02, .2, .02, .8, "brightness", 27, 30},
		{"next track once", .2, .03, .9, .03, "track", 1, 1},
		{"previous track", .8, .03, .2, .03, "track", -1, -1},
		{"corner going up is volume", .98, .02, .98, .6, "volume", 25, 29},
		{"corner going left is track", .98, .02, .4, .02, "track", -1, -1},
		{"may drift off the strip", .98, .2, .85, .8, "volume", 27, 30},
	} {
		e, r := setup(testZones)
		slide(e, c.x0, c.y0, c.x1, c.y1)
		e.Frame(nil)
		if got := r.sum[c.action]; got < c.min || got > c.max || len(r.sum) != 1 {
			t.Errorf("%s: got %v", c.name, r.sum)
		}
		if r.holds == 0 || r.frees != 1 {
			t.Errorf("%s: cursor holds=%d frees=%d", c.name, r.holds, r.frees)
		}
	}
}

func TestNothingFires(t *testing.T) {
	quiet := func(name string, f func(*Engine, *rec)) {
		e, r := setup(testZones)
		f(e, r)
		if len(r.sum) != 0 || r.holds != 0 {
			t.Errorf("%s: fired %v, holds=%d", name, r.sum, r.holds)
		}
	}
	quiet("middle of pad", func(e *Engine, _ *rec) { slide(e, .5, .2, .5, .8) })
	quiet("drag from middle into edge", func(e *Engine, _ *rec) { slide(e, .5, .5, .99, .5); slide(e, .99, .5, .99, .9) })
	quiet("sideways out of edge", func(e *Engine, _ *rec) { slide(e, .98, .5, .3, .5) })
	quiet("resting thumb jitter", func(e *Engine, _ *rec) { slide(e, .5, .03, .51, .035) })
	quiet("just typed", func(e *Engine, r *rec) { r.sinceTyped = 100 * time.Millisecond; slide(e, .98, .2, .98, .8) })
	quiet("two-finger scroll, then one lifts", func(e *Engine, _ *rec) {
		e.Frame([]Touch{{1, .98, .2}})
		e.Frame([]Touch{{1, .98, .2}, {2, .85, .2}})
		slide(e, .98, .2, .98, .8)
	})
}

func TestSecondFingerCancelsAndFreesCursor(t *testing.T) {
	e, r := setup(testZones)
	slide(e, .98, .2, .98, .4)
	before := r.sum["volume"]
	e.Frame([]Touch{{1, .98, .4}, {2, .5, .5}})
	slide(e, .98, .4, .98, .9)
	if r.frees != 1 || r.sum["volume"] != before {
		t.Errorf("frees=%d volume %d -> %d", r.frees, before, r.sum["volume"])
	}
	e.Frame(nil)
	slide(e, .98, .2, .98, .4)
	if r.sum["volume"] <= before {
		t.Error("next gesture after lifting should work")
	}
}

func TestConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "z.json")
	if err := writeDefault(p); err != nil {
		t.Fatal(err)
	}
	if c, err := loadConfig(p); err != nil || !reflect.DeepEqual(c, defaultConfig()) {
		t.Fatalf("round trip: %v %v", c, err)
	}
	if writeDefault(p) == nil {
		t.Error("-init must not overwrite")
	}
	os.WriteFile(p, []byte(`[{"name":"bad","x0":0.5,"x1":0.2,"y1":1,"axis":"vertical","action":"volume"}]`), 0o644)
	if _, err := loadConfig(p); err == nil {
		t.Error("bad rectangle accepted")
	}
	// The original format was a bare list; it must keep working.
	os.WriteFile(p, []byte(`[{"name":"old","x1":0.2,"y1":1,"axis":"vertical","action":"volume"}]`), 0o644)
	c, err := loadConfig(p)
	if err != nil || len(c.Zones) != 1 || c.Zones[0].Sensitivity != 1 || c.TypingGuardMS != 400 || !c.FreezePointer {
		t.Errorf("old format: %+v %v", c, err)
	}
	c.FreezePointer, c.TypingGuardMS = false, 0
	if err := saveConfig(p, c); err != nil {
		t.Fatal(err)
	}
	if got, err := loadConfig(p); err != nil || !reflect.DeepEqual(got, c) {
		t.Errorf("saved %+v, loaded %+v %v", c, got, err)
	}
}

func TestDoubleTap(t *testing.T) {
	const right, top, bottom, middle = 0, 1, 2, 3
	at := [][2]float64{{.98, .5}, {.5, .97}, {.5, .03}, {.5, .5}}
	type tap struct{ zone, wait, hold int } // milliseconds
	for _, c := range []struct {
		name string
		taps []tap
		want string
	}{
		{"sound", []tap{{right, 0, 80}, {right, 150, 80}}, "mute"},
		{"microphone", []tap{{top, 0, 80}, {top, 150, 80}}, "mic-mute"},
		{"single", []tap{{right, 0, 80}}, ""},
		{"too slow", []tap{{right, 0, 80}, {right, 600, 80}}, ""},
		{"resting finger", []tap{{right, 0, 500}, {right, 150, 500}}, ""},
		{"two different areas", []tap{{right, 0, 80}, {top, 150, 80}}, ""},
		{"interrupted", []tap{{right, 0, 80}, {middle, 50, 80}, {right, 50, 80}}, ""},
		{"area without one", []tap{{bottom, 0, 80}, {bottom, 150, 80}}, ""},
		{"triple fires once", []tap{{right, 0, 80}, {right, 150, 80}, {right, 150, 80}}, "mute"},
	} {
		e, r := setup(testZones)
		now := time.Unix(1e9, 0)
		e.now = func() time.Time { return now }
		for _, p := range c.taps {
			now = now.Add(time.Duration(p.wait) * time.Millisecond)
			touch := []Touch{{1, at[p.zone][0], at[p.zone][1]}}
			e.Frame(touch)
			now = now.Add(time.Duration(p.hold) * time.Millisecond)
			e.Frame(touch)
			e.Frame(nil)
		}
		if (c.want == "" && len(r.sum) != 0) || (c.want != "" && (len(r.sum) != 1 || r.sum[c.want] != 1)) {
			t.Errorf("%s: got %v", c.name, r.sum)
		}
	}
}

func TestReconfigureMidGesture(t *testing.T) {
	e, r := setup(testZones)
	slide(e, .98, .2, .98, .4)
	if e.Active() != 0 {
		t.Fatalf("active zone = %d", e.Active())
	}
	before := r.sum["volume"]
	c := defaultConfig()
	c.Zones[0].Disabled = true
	e.Configure(c, true)
	slide(e, .98, .4, .98, .8)
	if r.frees != 1 || e.Active() != -1 || r.sum["volume"] != before {
		t.Errorf("gesture survived: frees=%d active=%d", r.frees, e.Active())
	}
	e.Frame(nil)
	slide(e, .98, .2, .98, .8)
	if r.sum["volume"] != before {
		t.Error("disabled zone fired")
	}
	e.Frame(nil)
	e.Configure(defaultConfig(), false)
	slide(e, .98, .2, .98, .8)
	if r.sum["volume"] != before {
		t.Error("fired while off")
	}
}
