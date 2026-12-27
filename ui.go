package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

//go:embed ui.html
var page []byte

// Extras a Platform may offer the UI. All are optional.
type (
	leveler interface {
		Level(action string) (float64, bool)
	} // current volume or brightness, 0..1
	muter interface {
		Muted(action string) (on, ok bool)
	} // is volume or mic muted
	aspecter interface{ Aspect() float64 } // pad width / height, 0 if unknown
)

// desk is a menu bar item and on-screen level display. Its methods may be
// called from any goroutine.
type desk interface {
	ShowLevel(l levelInfo)
	ModeChanged()
}

type deskControls struct {
	Mode         func() string
	SetMode      func(string)
	OpenSettings func() // nil if there is no settings window
	Quit         func()
}

type deskPlatform interface{ Desktop(deskControls) desk }

type levelInfo struct {
	Label string
	Level float64 // below 0 if unknown
	Muted bool
	Note  string // shown instead of the level: an error, or what was opened
}

// app joins the engine, the action queue and the UI.
type app struct {
	p      Platform
	path   string
	engine *Engine
	jobs   chan job
	aspect float64
	desk   desk // nil if the platform has none

	saveMu sync.Mutex // one settings change at a time

	mu      sync.Mutex
	conf    Config
	mode    string // live | test (detect only) | off
	touches []Touch
	active  int
	clients map[*client]struct{}
}

// client is one open settings window. Only the newest frame matters, so frames
// are a wake-up signal; actions are queued.
type client struct {
	wake    chan struct{}
	actions chan any
}

type actionMsg struct {
	Action string `json:"action"`
	Steps  int    `json:"steps"`
	Target string `json:"target,omitempty"`
	Test   bool   `json:"test"`
	Error  string `json:"error,omitempty"`
}

func newApp(p Platform, path string, c Config, mode string) *app {
	a := &app{p: p, path: path, conf: c, mode: mode, active: -1, aspect: padAspect,
		jobs: make(chan job, 256), clients: map[*client]struct{}{}}
	if x, ok := p.(aspecter); ok {
		if v := x.Aspect(); v > 0 {
			a.aspect = v
		}
	}
	a.engine = NewEngine(c, Hooks{
		Fire: a.fire, Tap: a.tap, FreeCursor: p.FreeCursor, SinceTyping: p.SinceTyping,
		HoldCursor: func() {
			if c, mode := a.settings(); mode == "live" && c.FreezePointer {
				p.HoldCursor()
			}
		},
	})
	go worker(p, a.jobs, func(j job, err error) {
		m := actionMsg{Action: j.action, Steps: j.steps, Target: j.target}
		if err != nil {
			m.Error = err.Error()
		}
		a.publish(m)
		a.showLevel(j, err)
	})
	return a
}

func (a *app) settings() (Config, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conf, a.mode
}

func (a *app) setMode(mode string) {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	c, _ := a.settings()
	a.apply(c, mode)
	if a.desk != nil {
		a.desk.ModeChanged()
	}
}

func (a *app) muted(action string) bool {
	if m, ok := a.p.(muter); ok {
		on, _ := m.Muted(action)
		return on
	}
	return false
}

func (a *app) showLevel(j job, err error) {
	action := j.action
	c, _ := a.settings()
	if a.desk == nil || !c.ShowLevels {
		return
	}
	switch action {
	case "mute":
		action = "volume"
	case "mic-mute":
		action = "mic"
	}
	l := levelInfo{Label: map[string]string{"volume": "Volume", "brightness": "Brightness", "mic": "Microphone", "open": "Open", "shortcut": "Shortcut"}[action],
		Level: -1, Muted: a.muted(action)}
	if l.Label == "" {
		return
	}
	if v, ok := a.p.(leveler); ok {
		if n, ok := v.Level(action); ok {
			l.Level = n
		}
	}
	if err != nil {
		l.Note = err.Error()
	} else if action == "open" || action == "shortcut" {
		l.Note = j.target
	}
	a.desk.ShowLevel(l)
}

func (a *app) fire(z Zone, n int) { a.do(z, job{action: z.Action, steps: n}) }
func (a *app) tap(z Zone)         { a.do(z, job{action: z.DoubleTap, steps: 1, target: z.Target}) }

func (a *app) do(z Zone, j job) {
	if _, mode := a.settings(); mode != "live" {
		log.Printf("%-12s %-10s %+d", z.Name, j.action, j.steps)
		a.publish(actionMsg{Action: j.action, Steps: j.steps, Target: j.target, Test: true})
		return
	}
	select {
	case a.jobs <- j:
	default: // never block the touch thread
	}
}

func (a *app) frame(ts []Touch) {
	a.engine.Frame(ts)
	active := a.engine.Active()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.touches, a.active = ts, active
	for c := range a.clients {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
}

func (a *app) publish(m any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for c := range a.clients {
		select {
		case c.actions <- m:
		default:
		}
	}
}

// apply makes new settings take effect. Callers hold saveMu. The engine is
// never called with mu held, because its hooks take mu.
func (a *app) apply(c Config, mode string) {
	a.mu.Lock()
	a.conf, a.mode = c, mode
	a.mu.Unlock()
	a.engine.Configure(c, mode != "off")
}

func (a *app) levels() map[string]float64 {
	out := map[string]float64{}
	if l, ok := a.p.(leveler); ok {
		for _, k := range []string{"volume", "brightness", "mic"} {
			if v, ok := l.Level(k); ok {
				out[k] = v
			}
		}
	}
	return out
}

// handler serves the UI. addr is the address it is bound to: checking Host and
// Origin stops websites open in the same browser from reaching it.
func (a *app) handler(addr string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		c, mode := a.settings()
		path, err := filepath.Abs(a.path)
		if err != nil {
			path = a.path
		}
		reply(w, map[string]any{"app": "padzones", "config": c, "defaults": defaultConfig(), "mode": mode,
			"overlay": a.desk != nil, "mic": hasMic, "shortcuts": runtime.GOOS == "darwin", "aspect": a.aspect, "path": path})
	})
	mux.HandleFunc("PUT /api/config", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c, err := parseConfig(b)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.saveMu.Lock()
		defer a.saveMu.Unlock()
		if err := saveConfig(a.path, c); err != nil {
			http.Error(w, "could not save: "+err.Error(), http.StatusInternalServerError)
			return
		}
		_, mode := a.settings()
		a.apply(c, mode)
		reply(w, c)
	})
	mux.HandleFunc("PUT /api/mode", func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Mode string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&m); err != nil ||
			(m.Mode != "live" && m.Mode != "test" && m.Mode != "off") {
			http.Error(w, "mode must be live, test or off", http.StatusBadRequest)
			return
		}
		a.setMode(m.Mode)
		reply(w, m)
	})
	mux.HandleFunc("GET /api/events", a.events)

	_, port, _ := net.SplitHostPort(addr)
	allowed := map[string]bool{addr: true, "localhost:" + port: true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if !allowed[r.Host] || (origin != "" && !allowed[strings.TrimPrefix(origin, "http://")]) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		mux.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// events streams finger positions, actions and levels as server-sent events.
func (a *app) events(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	c := &client{wake: make(chan struct{}, 1), actions: make(chan any, 64)}
	a.mu.Lock()
	a.clients[c] = struct{}{}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.clients, c)
		a.mu.Unlock()
	}()

	send := func(event string, v any) bool {
		b, err := json.Marshal(v)
		if err != nil {
			return false
		}
		_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		return err == nil && rc.Flush() == nil
	}
	status := func() bool {
		_, mode := a.settings()
		return send("status", map[string]any{"levels": a.levels(), "mode": mode,
			"muted": map[string]bool{"volume": a.muted("volume"), "mic": a.muted("mic")}})
	}
	if !status() {
		return
	}
	tick := time.NewTicker(time.Second) // also notices volume changed elsewhere
	defer tick.Stop()
	for ok := true; ok; {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			ok = status()
		case m := <-c.actions:
			ok = send("action", m) && status()
		case <-c.wake:
			a.mu.Lock()
			f := struct {
				Touches [][3]float64 `json:"touches"`
				Active  int          `json:"active"`
			}{make([][3]float64, 0, len(a.touches)), a.active}
			for _, t := range a.touches {
				f.Touches = append(f.Touches, [3]float64{float64(t.ID), t.X, t.Y})
			}
			a.mu.Unlock()
			ok = send("frame", f)
		}
	}
}

var errRunning = errors.New("padzones is already running")

// listen refuses to start a second copy, which would double every action.
func listen(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, errors.New("-addr must be a loopback address such as 127.0.0.1:7766")
	}
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	hc := http.Client{Timeout: time.Second}
	if res, e := hc.Get("http://" + addr + "/api/state"); e == nil {
		defer res.Body.Close()
		var s struct{ App string }
		if json.NewDecoder(res.Body).Decode(&s) == nil && s.App == "padzones" {
			return nil, errRunning
		}
	}
	return nil, fmt.Errorf("%w (choose another port with -addr)", err)
}

func openBrowser(url string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", url)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	if err := c.Start(); err != nil {
		log.Printf("open %s in your browser", url)
		return err
	}
	go c.Wait()
	return nil
}

// inAppBundle reports whether we were started as a Mac app, not from a terminal.
func inAppBundle() bool {
	exe, err := os.Executable()
	return err == nil && strings.Contains(exe, ".app/Contents/MacOS/")
}

func showAlert(text string) {
	exec.Command("osascript", "-e", "on run a", "-e", `display alert "padzones could not start" message (item 1 of a)`, "-e", "end run", text).Run()
}
