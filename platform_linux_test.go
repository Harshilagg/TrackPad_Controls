package main

import (
	"math"
	"testing"
)

func TestDecoder(t *testing.T) {
	d := newDecoder(absInfo{Min: 0, Max: 1000}, absInfo{Min: 0, Max: 500})
	feed := func(evs ...[3]int) (f []Touch) {
		for _, e := range evs {
			if g, ok := d.event(uint16(e[0]), uint16(e[1]), int32(e[2])); ok {
				f = g
			}
		}
		return
	}
	f := feed([3]int{3, absTracking, 7}, [3]int{3, absX, 980}, [3]int{3, absY, 100}, [3]int{0, 0, 0})
	if len(f) != 1 || f[0].ID != 7 || math.Abs(f[0].X-.98) > 1e-9 || math.Abs(f[0].Y-.8) > 1e-9 {
		t.Fatalf("one finger: %v", f)
	}
	f = feed([3]int{3, absSlot, 1}, [3]int{3, absTracking, 8}, [3]int{3, absX, 500}, [3]int{3, absY, 250}, [3]int{0, 0, 0})
	if len(f) != 2 {
		t.Fatalf("two fingers: %v", f)
	}
	f = feed([3]int{3, absTracking, -1}, [3]int{3, absSlot, 0}, [3]int{3, absTracking, -1}, [3]int{0, 0, 0})
	if len(f) != 0 {
		t.Fatalf("lifted: %v", f)
	}
}
