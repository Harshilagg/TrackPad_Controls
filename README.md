# TrackPad Controls (padzones)

Turn areas of a laptop trackpad into controls. By default:

| Area | Gesture | Action |
| --- | --- | --- |
| Right edge | slide up / down | volume |
| Left edge | slide up / down | brightness |
| Bottom edge | swipe right / left | next / previous track |

The middle of the pad works as usual.

> **Status: early prototype.** The gesture logic has tests and every target
> compiles, but the macOS, Windows and Linux layers have not yet been tried on
> real hardware. Start with `-monitor`, then `-dry-run`.

## Run

Needs [Go 1.25+](https://go.dev/dl/). No C compiler required.

```sh
go build -o padzones .     # Windows: go build -o padzones.exe .
./padzones -monitor        # 1. print finger positions
./padzones -dry-run        # 2. print detected gestures, change nothing
./padzones                 # 3. use it
```

## Choose your own areas

`./padzones -init` writes `padzones.json`. Each zone is a rectangle where
`(0,0)` is the bottom-left of the pad and `(1,1)` the top-right. Use `-monitor`
to find coordinates.

```json
{ "name": "right edge", "x0": 0.95, "y0": 0, "x1": 1, "y1": 1,
  "axis": "vertical", "action": "volume", "sensitivity": 1, "invert": false }
```

- `axis`: `vertical` or `horizontal`
- `action`: `volume`, `brightness` or `track`
- `sensitivity`: 1 means a full-length slide covers 0 to 100%

Where zones overlap, the direction of the slide decides.

## Per-OS notes

**macOS.** Uses private Apple frameworks (`MultitouchSupport`,
`DisplayServices`), so a system update can break it and it cannot ship on the
App Store. Track skipping needs your terminal app enabled under System Settings
> Privacy & Security > Accessibility. No on-screen volume overlay is shown.

**Windows 10/11.** Needs a *Precision Touchpad*. Check Settings > Bluetooth &
devices > Touchpad: it should say "Your PC has a precision touchpad". Older
Synaptics or ELAN pads with vendor drivers will not work.

**Linux (64-bit).** Needs read access to `/dev/input`:

```sh
sudo usermod -aG input $USER   # then log out and back in
```

This lets *every* program you run read all input devices, including your
keyboard, so only do it on a machine where you accept that. Do not run with
`sudo`; volume belongs to your user session. Uses `wpctl` or `pactl` for volume,
`busctl` for brightness and `playerctl` for tracks. The cursor is not frozen
during a slide on Linux yet.

## Avoiding accidental triggers

A gesture starts only if a single finger **lands** inside a zone and then moves
along that zone's axis. A second finger cancels it, and touches within 400 ms of
typing are ignored. The app sees only *when* a key was pressed; it does not
store or log which one.

## Code

| File | Job |
| --- | --- |
| `engine.go` | gesture detection, no OS code |
| `config.go` | zones file |
| `main.go` | flags, action queue |
| `platform_*.go` | read touches and run actions, one per OS |

`go test ./...` runs the engine tests.
