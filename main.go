// padzones turns areas of a laptop trackpad into volume, brightness and track controls.
package main

import (
	"flag"
	"fmt"
	"log"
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
	Track(next bool) error
	HoldCursor()
	FreeCursor()
	SinceTyping() time.Duration
}

type job struct {
	action string
	steps  int
}

// worker runs actions off the touch thread. If the OS is slow it merges the
// backlog into one bigger step, so a slide never lags behind the finger.
func worker(p Platform, jobs <-chan job) {
	for j := range jobs {
		var held *job
	merge:
		for j.action != "track" {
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
		run(p, j)
		if held != nil {
			run(p, *held)
		}
	}
}

func run(p Platform, j job) {
	if j.steps == 0 {
		return
	}
	var err error
	switch j.action {
	case "volume":
		err = p.Volume(j.steps)
	case "brightness":
		err = p.Brightness(j.steps)
	case "track":
		err = p.Track(j.steps > 0)
	}
	if err != nil {
		log.Printf("%s: %v", j.action, err)
	}
}

func main() {
	cfg := flag.String("config", "padzones.json", "zones file (built-in defaults if missing)")
	initCfg := flag.Bool("init", false, "write the default zones file, then exit")
	monitor := flag.Bool("monitor", false, "only print finger positions")
	dry := flag.Bool("dry-run", false, "detect gestures and print them, change nothing")
	flag.Parse()
	log.SetFlags(log.Ltime)

	if *initCfg {
		if err := writeDefault(*cfg); err != nil {
			log.Fatal(err)
		}
		fmt.Println("wrote", *cfg)
		return
	}
	zones, err := loadZones(*cfg)
	if err != nil {
		log.Fatal(err)
	}
	p, err := newPlatform()
	if err != nil {
		log.Fatal(err)
	}

	jobs := make(chan job, 256)
	go worker(p, jobs)
	h := Hooks{
		HoldCursor: p.HoldCursor, FreeCursor: p.FreeCursor, SinceTyping: p.SinceTyping,
		Fire: func(z Zone, n int) {
			select {
			case jobs <- job{z.Action, n}:
			default: // never block the touch thread
			}
		},
	}
	if *dry {
		h.HoldCursor, h.FreeCursor = func() {}, func() {}
		h.Fire = func(z Zone, n int) { log.Printf("%-12s %-10s %+d", z.Name, z.Action, n) }
	}
	onFrame := NewEngine(zones, h).Frame
	if *monitor {
		onFrame = func(ts []Touch) {
			for _, t := range ts {
				fmt.Printf("finger %-4d x=%.3f y=%.3f\n", t.ID, t.X, t.Y)
			}
		}
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		p.FreeCursor()
		os.Exit(0)
	}()

	log.Printf("%d zones loaded, Ctrl+C to quit", len(zones))
	if err := p.Run(onFrame); err != nil {
		p.FreeCursor()
		log.Fatal(err)
	}
}
