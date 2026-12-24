package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// Zone is a rectangle on the pad. (0,0) is bottom-left, (1,1) is top-right.
type Zone struct {
	Name        string  `json:"name"`
	X0          float64 `json:"x0"`
	Y0          float64 `json:"y0"`
	X1          float64 `json:"x1"`
	Y1          float64 `json:"y1"`
	Axis        string  `json:"axis"`        // vertical | horizontal
	Action      string  `json:"action"`      // volume | brightness | track
	Sensitivity float64 `json:"sensitivity"` // 1 = full slide is 100%
	Invert      bool    `json:"invert"`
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
	{Name: "right edge", X0: 0.95, Y0: 0, X1: 1, Y1: 1, Axis: "vertical", Action: "volume", Sensitivity: 1},
	{Name: "left edge", X0: 0, Y0: 0, X1: 0.05, Y1: 1, Axis: "vertical", Action: "brightness", Sensitivity: 1},
	{Name: "bottom edge", X0: 0, Y0: 0, X1: 1, Y1: 0.07, Axis: "horizontal", Action: "track", Sensitivity: 1},
}

func loadZones(path string) ([]Zone, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return defaultZones, nil
	}
	if err != nil {
		return nil, err
	}
	var zs []Zone
	if err := json.Unmarshal(b, &zs); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for i := range zs {
		z := &zs[i]
		if z.Sensitivity == 0 {
			z.Sensitivity = 1
		}
		switch {
		case z.X0 < 0 || z.Y0 < 0 || z.X1 > 1 || z.Y1 > 1 || z.X0 >= z.X1 || z.Y0 >= z.Y1:
			return nil, fmt.Errorf("zone %q: need 0 <= x0 < x1 <= 1 and 0 <= y0 < y1 <= 1", z.Name)
		case z.Axis != "vertical" && z.Axis != "horizontal":
			return nil, fmt.Errorf("zone %q: axis must be vertical or horizontal", z.Name)
		case z.Action != "volume" && z.Action != "brightness" && z.Action != "track":
			return nil, fmt.Errorf("zone %q: action must be volume, brightness or track", z.Name)
		case z.Sensitivity < 0:
			return nil, fmt.Errorf("zone %q: use invert instead of a negative sensitivity", z.Name)
		}
	}
	return zs, nil
}

func writeDefault(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) // never overwrite
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(defaultZones)
}
