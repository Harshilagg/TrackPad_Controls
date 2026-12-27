package main

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakePad struct {
	mu     sync.Mutex
	volume int
	holds  int
	mutes  int
	opened string // only used without the worker
}

func (f *fakePad) Run(func([]Touch)) error { return nil }
func (f *fakePad) Volume(n int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volume += n
	return nil
}
func (f *fakePad) Mic(int) error                 { return nil }
func (f *fakePad) OpenApp(name string) error     { f.opened = name; return nil }
func (f *fakePad) RunShortcut(name string) error { f.opened = name; return nil }
func (f *fakePad) ToggleMute(mic bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mutes++
	return nil
}
func (f *fakePad) Level(action string) (float64, bool) { return .5, action == "volume" }

// fakeDesk records what would be shown on screen.
type fakeDesk struct {
	shown chan levelInfo
	modes int
}

func (d *fakeDesk) ShowLevel(l levelInfo) { d.shown <- l }
func (d *fakeDesk) ModeChanged()          { d.modes++ }

func (f *fakePad) Brightness(int) error { return errors.New("no backlight") }
func (f *fakePad) Track(bool) error     { return nil }
func (f *fakePad) HoldCursor() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holds++
}
func (f *fakePad) FreeCursor()                {}
func (f *fakePad) SinceTyping() time.Duration { return time.Hour }
func (f *fakePad) get() (volume, holds int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.volume, f.holds
}

func serve(t *testing.T, mode string) (*app, *fakePad, *httptest.Server) {
	f := &fakePad{}
	a := newApp(f, filepath.Join(t.TempDir(), "z.json"), defaultConfig(), mode)
	s := httptest.NewUnstartedServer(nil)
	s.Config.Handler = a.handler(s.Listener.Addr().String())
	s.Start()
	t.Cleanup(s.Close)
	return a, f, s
}

func put(t *testing.T, url, body string, hdr ...string) int {
	t.Helper()
	r, _ := http.NewRequest("PUT", url, strings.NewReader(body))
	for i := 0; i < len(hdr); i += 2 {
		if hdr[i] == "Host" {
			r.Host = hdr[i+1]
		}
		r.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func swipe(a *app) {
	for i := 0; i <= 50; i++ {
		a.frame([]Touch{{1, .98, .2 + float64(i)*.01}})
	}
	a.frame(nil)
}

func TestSettingsApplyAndSave(t *testing.T) {
	a, _, s := serve(t, "test")
	const one = `{"typingGuardMs":0,"freezePointer":false,"zones":[{"name":"a","x0":0.5,"y0":0,"x1":1,"y1":1,"axis":"vertical","action":"volume","sensitivity":2,"invert":true}]}`
	if c := put(t, s.URL+"/api/config", one, "Origin", s.URL); c != 200 {
		t.Fatalf("status %d", c)
	}
	saved, err := loadConfig(a.path)
	if err != nil || len(saved.Zones) != 1 || !saved.Zones[0].Invert || saved.FreezePointer {
		t.Fatalf("saved %+v %v", saved, err)
	}
	a.frame([]Touch{{1, .6, .2}})
	a.frame([]Touch{{1, .6, .4}})
	if a.engine.Active() != 0 {
		t.Error("new area is not live")
	}
	if c := put(t, s.URL+"/api/config", `{"zones":[{"name":"bad"}]}`); c != 400 {
		t.Errorf("bad config: status %d", c)
	}
	if again, _ := loadConfig(a.path); len(again.Zones) != 1 || again.Zones[0].Name != "a" {
		t.Error("a rejected config reached the file")
	}
}

func TestModes(t *testing.T) {
	a, f, s := serve(t, "test")
	swipe(a)
	time.Sleep(50 * time.Millisecond)
	if v, h := f.get(); v != 0 || h != 0 {
		t.Errorf("test mode changed volume %d, held cursor %d", v, h)
	}
	put(t, s.URL+"/api/mode", `{"mode":"off"}`)
	swipe(a)
	time.Sleep(50 * time.Millisecond)
	if v, _ := f.get(); v != 0 {
		t.Errorf("off changed volume %d", v)
	}
	put(t, s.URL+"/api/mode", `{"mode":"live"}`)
	swipe(a)
	for i := 0; i < 100; i++ {
		if v, _ := f.get(); v >= 22 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if v, h := f.get(); v < 22 || h == 0 {
		t.Errorf("live: volume %d, holds %d", v, h)
	}
	if c := put(t, s.URL+"/api/mode", `{"mode":"loud"}`); c != 400 {
		t.Errorf("bad mode: status %d", c)
	}
}

func TestOnScreenLevel(t *testing.T) {
	f, d := &fakePad{}, &fakeDesk{shown: make(chan levelInfo, 9)}
	a := newApp(f, filepath.Join(t.TempDir(), "z.json"), defaultConfig(), "live")
	a.desk = d
	want := func(what string, l levelInfo) {
		t.Helper()
		select {
		case got := <-d.shown:
			if got != l {
				t.Errorf("%s: showed %+v", what, got)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s: nothing shown", what)
		}
	}
	a.fire(Zone{Action: "volume"}, 3)
	want("volume", levelInfo{Label: "Volume", Level: .5})
	a.tap(Zone{DoubleTap: "mute"})
	a.tap(Zone{DoubleTap: "mute"}) // two toggles must not merge into one
	want("mute", levelInfo{Label: "Volume", Level: .5})
	want("mute", levelInfo{Label: "Volume", Level: .5})
	f.mu.Lock()
	if f.mutes != 2 {
		t.Errorf("mutes = %d", f.mutes)
	}
	f.mu.Unlock()
	a.fire(Zone{Action: "brightness"}, 1)
	want("error", levelInfo{Label: "Brightness", Level: -1, Note: "no backlight"})

	a.tap(Zone{DoubleTap: "open", Target: "Notes"})
	want("open", levelInfo{Label: "Open", Level: -1, Note: "Notes"})

	a.setMode("test")
	a.fire(Zone{Action: "volume"}, 3)
	c := defaultConfig()
	c.ShowLevels = false
	a.apply(c, "live")
	a.fire(Zone{Action: "volume"}, 3)
	time.Sleep(50 * time.Millisecond)
	if len(d.shown) != 0 || d.modes != 1 {
		t.Errorf("shown %d, mode changes %d", len(d.shown), d.modes)
	}
}

func TestOpenTarget(t *testing.T) {
	for target, ok := range map[string]bool{
		"Notes": true, " Google Chrome ": true,
		"": false, "/bin/sh": false, `C:\\Windows\\cmd.exe`: false, "../x": false, "-R": false,
		"file:///etc/passwd": false, "javascript:alert(1)": false, "ssh://host": false, "https://": false,
	} {
		f := &fakePad{}
		err := openTarget(f, target)
		if (err == nil) != ok || (f.opened != "") != ok {
			t.Errorf("%q: opened %q, %v", target, f.opened, err)
		}
	}
}

func TestOtherSitesAreRefused(t *testing.T) {
	_, _, s := serve(t, "test")
	if c := put(t, s.URL+"/api/mode", `{"mode":"live"}`, "Origin", "https://evil.example"); c != 403 {
		t.Errorf("foreign origin: status %d", c)
	}
	if c := put(t, s.URL+"/api/mode", `{"mode":"live"}`, "Host", "evil.example"); c != 403 {
		t.Errorf("rebound host: status %d", c)
	}
}

func TestEventStream(t *testing.T) {
	a, _, s := serve(t, "test")
	res, err := http.Get(s.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	defer time.AfterFunc(5*time.Second, func() { res.Body.Close() }).Stop()
	r := bufio.NewReader(res.Body)
	if l, _ := r.ReadString('\n'); l != "event: status\n" {
		t.Fatalf("first event %q", l)
	}
	// Only the newest frame is sent, so wait for each step before the next.
	until := func(want string) {
		t.Helper()
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				t.Fatalf("never saw %s: %v", want, err)
			}
			if strings.Contains(l, want) {
				return
			}
		}
	}
	a.frame([]Touch{{1, .98, .2}})
	until(`"touches":[[1,0.98,0.2]],"active":-1`)
	a.frame([]Touch{{1, .98, .3}})
	a.frame([]Touch{{1, .98, .4}})
	until(`"action":"volume"`)
	a.frame(nil)
	until(`"touches":[],"active":-1`)
}

func TestListen(t *testing.T) {
	_, _, s := serve(t, "test")
	if _, err := listen(strings.TrimPrefix(s.URL, "http://")); !errors.Is(err, errRunning) {
		t.Errorf("second copy: %v", err)
	}
	if _, err := listen("0.0.0.0:0"); err == nil {
		t.Error("listened on every interface")
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "hi") }))
	defer other.Close()
	if _, err := listen(strings.TrimPrefix(other.URL, "http://")); err == nil || errors.Is(err, errRunning) {
		t.Errorf("port used by something else: %v", err)
	}
}
