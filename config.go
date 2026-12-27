package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// Zone is a rectangle on the pad. (0,0) is bottom-left, (1,1) is top-right.
type Zone struct {
	Name        string  `json:"name"`
	X0          float64 `json:"x0"`
	Y0          float64 `json:"y0"`
	X1          float64 `json:"x1"`
	Y1          float64 `json:"y1"`
	Axis        string  `json:"axis"`        // vertical | horizontal
	Action      string  `json:"action"`      // volume | brightness | mic | track
	Sensitivity float64 `json:"sensitivity"` // 1 = full slide is 100%
	Invert      bool    `json:"invert"`
	Disabled    bool    `json:"disabled,omitempty"`
	DoubleTap   string  `json:"doubleTap,omitempty"` // mute | mic-mute | open | shortcut, empty for nothing
	Target      string  `json:"target,omitempty"`    // what open or shortcut acts on

	index int // position in the config, set by the engine
}

func (z Zone) contains(x, y float64) bool {
	return x >= z.X0 && x <= z.X1 && y >= z.Y0 && y <= z.Y1
}

func (z Zone) along(t Touch) float64 {
	if z.Axis == "horizontal" {
		return t.X
	}
	return t.Y
}

var defaultZones = []Zone{
	{Name: "right edge", X0: 0.95, Y0: 0, X1: 1, Y1: 1, Axis: "vertical", Action: "volume", Sensitivity: 1, DoubleTap: "mute"},
	{Name: "left edge", X0: 0, Y0: 0, X1: 0.05, Y1: 1, Axis: "vertical", Action: "brightness", Sensitivity: 1},
}

// Windows has no microphone support yet, so do not offer an area that cannot work.
const hasMic = runtime.GOOS != "windows"

func init() {
	if hasMic {
		defaultZones = append(defaultZones, Zone{Name: "top edge", X0: 0, Y0: 0.93, X1: 1, Y1: 1,
			Axis: "horizontal", Action: "mic", Sensitivity: 1, DoubleTap: "mic-mute"})
	}
}

// Config is everything the settings UI can change.
type Config struct {
	TypingGuardMS int    `json:"typingGuardMs"` // ignore touches this soon after a key press
	FreezePointer bool   `json:"freezePointer"` // hold the cursor still during a slide
	ShowLevels    bool   `json:"showLevels"`    // on-screen level during a slide, where supported
	Zones         []Zone `json:"zones"`
}

func defaultConfig() Config {
	return Config{TypingGuardMS: 400, FreezePointer: true, ShowLevels: true, Zones: append([]Zone{}, defaultZones...)}
}

func loadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return defaultConfig(), nil
	}
	if err != nil {
		return Config{}, err
	}
	c, err := parseConfig(b)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// parseConfig also accepts the original format, a bare list of zones.
// Settings missing from the file keep their defaults.
func parseConfig(b []byte) (Config, error) {
	c := defaultConfig()
	c.Zones = nil
	var err error
	if t := bytes.TrimSpace(b); len(t) > 0 && t[0] == '[' {
		err = json.Unmarshal(b, &c.Zones)
	} else {
		err = json.Unmarshal(b, &c)
		if c.Zones == nil {
			c.Zones = defaultConfig().Zones
		}
	}
	if err != nil {
		return Config{}, err
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	if c.TypingGuardMS < 0 || c.TypingGuardMS > 5000 {
		return errors.New("typingGuardMs must be between 0 and 5000")
	}
	for i := range c.Zones {
		z := &c.Zones[i]
		if z.Sensitivity == 0 {
			z.Sensitivity = 1
		}
		switch {
		case z.X0 < 0 || z.Y0 < 0 || z.X1 > 1 || z.Y1 > 1 || z.X0 >= z.X1 || z.Y0 >= z.Y1:
			return fmt.Errorf("zone %q: need 0 <= x0 < x1 <= 1 and 0 <= y0 < y1 <= 1", z.Name)
		case z.Axis != "vertical" && z.Axis != "horizontal":
			return fmt.Errorf("zone %q: axis must be vertical or horizontal", z.Name)
		case z.Action != "volume" && z.Action != "brightness" && z.Action != "mic" && z.Action != "track":
			return fmt.Errorf("zone %q: action must be volume, brightness, mic or track", z.Name)
		case z.DoubleTap != "" && z.DoubleTap != "mute" && z.DoubleTap != "mic-mute" && z.DoubleTap != "open" && z.DoubleTap != "shortcut":
			return fmt.Errorf("zone %q: doubleTap must be mute, mic-mute, open or shortcut", z.Name)
		case len(z.Target) > 500:
			return fmt.Errorf("zone %q: target is too long", z.Name)
		case z.Sensitivity < 0:
			return fmt.Errorf("zone %q: use invert instead of a negative sensitivity", z.Name)
		}
	}
	return nil
}

func encodeConfig(w io.Writer, c Config) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(c)
}

// userConfigPath is the per-user settings file. Older versions kept it in the
// folder padzones was started from; such a file is copied over once.
func userConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "padzones", "padzones.json")
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if b, err := os.ReadFile("padzones.json"); err == nil {
		c, err := parseConfig(b)
		if err != nil {
			return "", fmt.Errorf("padzones.json: %w", err)
		}
		return path, saveConfig(path, c)
	}
	return path, nil
}

func writeDefault(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) // never overwrite
	if err != nil {
		return err
	}
	defer f.Close()
	return encodeConfig(f, defaultConfig())
}

// saveConfig replaces the file in one step, so a crash cannot leave half of it.
func saveConfig(path string, c Config) error {
	var b bytes.Buffer
	if err := encodeConfig(&b, c); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
