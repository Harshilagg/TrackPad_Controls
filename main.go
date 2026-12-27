// padzones turns areas of a laptop trackpad into volume, brightness and microphone controls.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// Platform is everything an OS has to provide. See platform_*.go.
type Platform interface {
	Run(onFrame func([]Touch)) error // blocks
	Volume(steps int) error          // 1 step = 2%
	Brightness(steps int) error
	Mic(steps int) error
	ToggleMute(mic bool) error
	Track(next bool) error
	OpenApp(name string) error     // by name, not path
	RunShortcut(name string) error // Apple Shortcuts
	HoldCursor()
	FreeCursor()
	SinceTyping() time.Duration
}

type job struct {
	action string
	steps  int
	target string // for open and shortcut
}

// slides are the actions whose steps can be added together.
var slides = map[string]bool{"volume": true, "brightness": true, "mic": true}

// worker runs actions off the touch thread. If the OS is slow it merges the
// backlog into one bigger step, so a slide never lags behind the finger.
func worker(p Platform, jobs <-chan job, done func(job, error)) {
	for j := range jobs {
		var held *job
	merge:
		for slides[j.action] {
			select {
			case n := <-jobs:
				if n.action != j.action {
					held = &n
					break merge
				}
				j.steps += n.steps
			default:
				break merge
			}
		}
		run(p, j, done)
		if held != nil {
			run(p, *held, done)
		}
	}
}

func run(p Platform, j job, done func(job, error)) {
	if j.steps == 0 {
		return
	}
	var err error
	switch j.action {
	case "volume":
		err = p.Volume(j.steps)
	case "brightness":
		err = p.Brightness(j.steps)
	case "mic":
		err = p.Mic(j.steps)
	case "mute", "mic-mute":
		err = p.ToggleMute(j.action == "mic-mute")
	case "open":
		err = openTarget(p, j.target)
	case "shortcut":
		if j.target == "" {
			err = errors.New("choose a Shortcut in settings")
		} else {
			err = p.RunShortcut(j.target)
		}
	case "track":
		err = p.Track(j.steps > 0)
	}
	if err != nil {
		log.Printf("%s: %v", j.action, err)
	}
	done(j, err)
}

func main() {
	cfg := flag.String("config", "", "settings file (default: padzones/padzones.json in your user settings folder)")
	initCfg := flag.Bool("init", false, "write the default settings file, then exit")
	monitor := flag.Bool("monitor", false, "only print finger positions")
	dry := flag.Bool("dry-run", false, "detect gestures and print them, change nothing")
	noUI := flag.Bool("no-ui", false, "run without the settings window")
	noOpen := flag.Bool("no-open", false, "serve the settings window but do not open a browser")
	addr := flag.String("addr", "127.0.0.1:7766", "local address for the settings window")
	flag.Parse()
	log.SetFlags(log.Ltime)

	// Started from Finder or Explorer rather than a terminal.
	bundled := !*monitor && !*dry && !*initCfg && startedAsApp()
	fatal := func(err error) {
		if bundled { // no terminal to print to
			showAlert(err.Error())
		}
		log.Fatal(err)
	}
	if *cfg == "" {
		path, err := userConfigPath()
		if err != nil {
			fatal(err)
		}
		*cfg = path
	}

	if *initCfg {
		if err := writeDefault(*cfg); err != nil {
			log.Fatal(err)
		}
		fmt.Println("wrote", *cfg)
		return
	}
	_, statErr := os.Stat(*cfg)
	firstRun := errors.Is(statErr, fs.ErrNotExist)
	conf, err := loadConfig(*cfg)
	if err != nil {
		fatal(err)
	}

	if bundled && firstRun { // so the next start is not a first run too
		if err := saveConfig(*cfg, conf); err != nil {
			fatal(err)
		}
	}

	var ln net.Listener
	if !*noUI && !*monitor {
		if ln, err = listen(*addr); errors.Is(err, errRunning) {
			fmt.Println("padzones is already running at http://" + *addr)
			if !*noOpen {
				openBrowser("http://" + *addr)
			}
			return
		} else if err != nil {
			fatal(err)
		}
	}
	p, err := newPlatform()
	if err != nil {
		fatal(err)
	}

	mode := "live"
	if *dry {
		mode = "test"
	}
	a := newApp(p, *cfg, conf, mode)
	onFrame := a.frame
	if *monitor {
		onFrame = func(ts []Touch) {
			for _, t := range ts {
				fmt.Printf("finger %-4d x=%.3f y=%.3f\n", t.ID, t.X, t.Y)
			}
		}
	}

	quit := func() {
		p.FreeCursor()
		if d, ok := a.desk.(interface{ Close() }); ok {
			d.Close()
		}
		os.Exit(0)
	}
	url := ""
	if ln != nil {
		url = "http://" + ln.Addr().String()
	}
	if d, ok := p.(deskPlatform); ok && !*monitor {
		var open func()
		if url != "" {
			open = func() { openBrowser(url) }
		}
		a.desk = d.Desktop(deskControls{Mode: func() string { _, m := a.settings(); return m }, SetMode: a.setMode, OpenSettings: open, Quit: quit})
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		quit()
	}()

	log.Printf("%d zones loaded, Ctrl+C to quit", len(conf.Zones))
	if ln != nil {
		log.Printf("settings: %s", url)
		go func() { log.Printf("settings window stopped: %v", http.Serve(ln, a.handler(ln.Addr().String()))) }()
		// The app lives in the menu bar or taskbar, so it only opens the page the first time.
		if !*noOpen && (!bundled || firstRun) {
			openBrowser(url)
		}
	}
	if err := p.Run(onFrame); err != nil {
		p.FreeCursor()
		fatal(err)
	}
}
