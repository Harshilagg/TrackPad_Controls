package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	evSyn, evKey, evAbs = 0, 1, 3
	absSlot             = 0x2f
	absX, absY          = 0x35, 0x36
	absTracking         = 0x39
	btnToolFinger       = 0x145
	keyA                = 30
	eventSize           = 24 // struct input_event on 64-bit kernels
)

type linux struct {
	pad      *os.File
	x, y     absInfo
	lastType atomic.Int64
}

type absInfo struct{ Value, Min, Max, Fuzz, Flat, Res int32 }

func ioctlRead(f *os.File, nr, size uintptr, p unsafe.Pointer) error {
	req := uintptr(2)<<30 | size<<16 | uintptr('E')<<8 | nr
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(p)); e != 0 {
		return e
	}
	return nil
}

func hasBit(b []byte, n int) bool { return b[n/8]&(1<<(n%8)) != 0 }

func newPlatform() (Platform, error) {
	if strconv.IntSize != 64 {
		return nil, errors.New("64-bit Linux only")
	}
	l := &linux{}
	paths, _ := filepath.Glob("/dev/input/event*")
	denied := false
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			denied = denied || os.IsPermission(err)
			continue
		}
		keys, abs, props := make([]byte, 96), make([]byte, 8), make([]byte, 4)
		ioctlRead(f, 0x20+evKey, 96, unsafe.Pointer(&keys[0]))
		ioctlRead(f, 0x20+evAbs, 8, unsafe.Pointer(&abs[0]))
		ioctlRead(f, 0x09, 4, unsafe.Pointer(&props[0]))
		switch {
		case l.pad == nil && hasBit(props, 0) && hasBit(keys, btnToolFinger) && hasBit(abs, absX) && hasBit(abs, absSlot):
			if ioctlRead(f, 0x40+absX, 24, unsafe.Pointer(&l.x)) == nil &&
				ioctlRead(f, 0x40+absY, 24, unsafe.Pointer(&l.y)) == nil && l.x.Max > l.x.Min && l.y.Max > l.y.Min {
				l.pad = f
				continue
			}
		case hasBit(keys, keyA):
			go l.watchKeyboard(f)
			continue
		}
		f.Close()
	}
	if l.pad == nil {
		if denied {
			return nil, errors.New("cannot read /dev/input: see the Linux section of README.md")
		}
		return nil, errors.New("no multitouch trackpad found")
	}
	return l, nil
}

// watchKeyboard only records WHEN a key was pressed, never which one.
func (l *linux) watchKeyboard(f *os.File) {
	buf := make([]byte, eventSize*64)
	for {
		n, err := f.Read(buf)
		if err != nil {
			return
		}
		for b := buf[:n]; len(b) >= eventSize; b = b[eventSize:] {
			if binary.LittleEndian.Uint16(b[16:]) == evKey {
				l.lastType.Store(time.Now().UnixNano())
			}
		}
	}
}

type slot struct {
	id   int32
	x, y int32
}

// decoder turns the kernel's multitouch protocol B into frames.
type decoder struct {
	x, y  absInfo
	slots map[int32]*slot
	cur   int32
}

func newDecoder(x, y absInfo) *decoder {
	return &decoder{x: x, y: y, slots: map[int32]*slot{}}
}

func (d *decoder) event(typ, code uint16, val int32) (frame []Touch, ready bool) {
	if typ == evAbs {
		s := d.slots[d.cur]
		if s == nil {
			s = &slot{id: -1}
			d.slots[d.cur] = s
		}
		switch code {
		case absSlot:
			d.cur = val
		case absTracking:
			s.id = val
		case absX:
			s.x = val
		case absY:
			s.y = val
		}
	}
	if typ != evSyn || code != 0 {
		return nil, false
	}
	for _, s := range d.slots {
		if s.id >= 0 {
			frame = append(frame, Touch{int(s.id),
				float64(s.x-d.x.Min) / float64(d.x.Max-d.x.Min),
				1 - float64(s.y-d.y.Min)/float64(d.y.Max-d.y.Min)}) // kernel y points down
		}
	}
	sort.Slice(frame, func(i, j int) bool { return frame[i].ID < frame[j].ID })
	return frame, true
}

func (l *linux) Run(onFrame func([]Touch)) error {
	d := newDecoder(l.x, l.y)
	buf := make([]byte, eventSize*64)
	for {
		n, err := l.pad.Read(buf)
		if err != nil {
			return fmt.Errorf("trackpad: %w", err)
		}
		for b := buf[:n]; len(b) >= eventSize; b = b[eventSize:] {
			le := binary.LittleEndian
			if f, ok := d.event(le.Uint16(b[16:]), le.Uint16(b[18:]), int32(le.Uint32(b[20:]))); ok {
				onFrame(f)
			}
		}
	}
}

func (l *linux) Volume(steps int) error {
	sign, n := "+", steps*2
	if n < 0 {
		sign, n = "-", -n
	}
	if _, err := exec.LookPath("wpctl"); err == nil { // PipeWire
		return command("wpctl", "set-volume", "-l", "1.0", "@DEFAULT_AUDIO_SINK@", fmt.Sprintf("%d%%%s", n, sign))
	}
	return command("pactl", "set-sink-volume", "@DEFAULT_SINK@", fmt.Sprintf("%s%d%%", sign, n))
}

func (l *linux) Mic(steps int) error {
	if _, err := exec.LookPath("wpctl"); err == nil {
		sign, n := "+", steps*2
		if n < 0 {
			sign, n = "-", -n
		}
		return command("wpctl", "set-volume", "-l", "1.0", "@DEFAULT_AUDIO_SOURCE@", fmt.Sprintf("%d%%%s", n, sign))
	}
	return command("pactl", "set-source-volume", "@DEFAULT_SOURCE@", fmt.Sprintf("%+d%%", steps*2))
}

func (l *linux) ToggleMute(mic bool) error {
	if _, err := exec.LookPath("wpctl"); err == nil {
		if mic {
			return command("wpctl", "set-mute", "@DEFAULT_AUDIO_SOURCE@", "toggle")
		}
		return command("wpctl", "set-mute", "@DEFAULT_AUDIO_SINK@", "toggle")
	}
	if mic {
		return command("pactl", "set-source-mute", "@DEFAULT_SOURCE@", "toggle")
	}
	return command("pactl", "set-sink-mute", "@DEFAULT_SINK@", "toggle")
}

func (l *linux) Brightness(steps int) error {
	dirs, _ := filepath.Glob("/sys/class/backlight/*")
	if len(dirs) == 0 {
		return errors.New("no backlight device")
	}
	read := func(name string) int {
		b, _ := os.ReadFile(filepath.Join(dirs[0], name))
		v, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return v
	}
	max := read("max_brightness")
	if max == 0 {
		return errors.New("cannot read max_brightness")
	}
	delta := max * steps / 50
	if delta == 0 { // panels with very few levels
		delta = 1
		if steps < 0 {
			delta = -1
		}
	}
	v := read("brightness") + delta
	if v > max {
		v = max
	}
	if v < 1 { // 0 turns some panels fully off
		v = 1
	}
	// logind lets the logged-in user do this without root.
	return command("busctl", "call", "org.freedesktop.login1", "/org/freedesktop/login1/session/auto",
		"org.freedesktop.login1.Session", "SetBrightness", "ssu", "backlight", filepath.Base(dirs[0]), strconv.Itoa(v))
}

func (l *linux) OpenApp(name string) error { return command("gtk-launch", name) }

func (l *linux) RunShortcut(string) error { return errors.New("Shortcuts are only on a Mac") }

func (l *linux) Track(next bool) error {
	if next {
		return command("playerctl", "next")
	}
	return command("playerctl", "previous")
}

// Not supported on Linux yet: Wayland does not let apps pin the cursor.
func (l *linux) HoldCursor() {}
func (l *linux) FreeCursor() {}

func (l *linux) SinceTyping() time.Duration { return time.Since(time.Unix(0, l.lastType.Load())) }

func startedAsApp() bool { return false } // there is no packaged app for Linux

func showAlert(string) {}
