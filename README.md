# TrackPad Controls (padzones)

Turn areas of a laptop trackpad into controls. By default:

| Area | Gesture | Action |
| --- | --- | --- |
| Right edge | slide up / down | volume |
| Right edge | double-tap | mute or unmute sound |
| Left edge | slide up / down | brightness |
| Top edge | slide right / left | microphone level |
| Top edge | double-tap | mute or unmute microphone |

The middle of the pad works as usual.

A settings window shows your fingers live on a drawing of the trackpad and lets
you move, resize and change each area.

> **Status: early prototype.** The gesture logic and settings server have tests
> and every target compiles. On macOS, reading and setting volume and brightness
> has been tried on a real Mac; the Windows and Linux layers have not been tried
> on real hardware.

## Mac app

```sh
./build-app.sh    # makes padzones.app
open padzones.app
```

It lives in the menu bar, with no Dock icon and no terminal window: turn it on
or off, open the settings, or quit. The settings page opens by itself only the
first time. You can move `padzones.app` to Applications. A small level display
appears on screen while you slide.

## Windows app

Download `padzones-windows` from the latest run on the repository's Actions
page (needs a GitHub sign-in), extract it and double-click `padzones.exe`. It
is not signed, so Windows may warn about an unknown publisher.

It lives near the clock, with no window to keep open: click the icon to turn it
on or off, open the settings, or quit. Windows 11 may hide the icon behind the
`^` arrow; drag it out to keep it in view. The settings page opens by itself
only the first time. Double-clicking `padzones.exe` again also opens it.

## Run from a terminal

Needs [Go 1.25+](https://go.dev/dl/). No C compiler required.

```sh
go build -o padzones .     # Windows: go build -o padzones.exe .
./padzones -dry-run        # try it first: shows gestures, changes nothing
./padzones                 # use it
```

Both open the settings window in your browser at <http://127.0.0.1:7766>. You
can close it; padzones keeps running until you press Ctrl+C in the terminal.

| Flag | Effect |
| --- | --- |
| `-no-open` | do not open the browser |
| `-no-ui` | no settings window at all |
| `-addr 127.0.0.1:9000` | use another port |
| `-config FILE` | use another settings file |
| `-monitor` | only print finger positions |

## Settings window

- **On / Test / Off**: Test shows what a slide would do without doing it. This
  switch is not saved; padzones starts in On, or in Test with `-dry-run`.
- **Areas**: drag an area on the pad to move it, drag its edge to resize it, or
  type exact positions. Each has its own control, direction and sensitivity.
- Changes apply at once and are saved to `padzones/padzones.json` in your user
  settings folder (`~/Library/Application Support` on a Mac). A `padzones.json`
  from an older version, in the folder you start padzones from, is copied there
  once.

The window is served only to your own computer, and requests from other
websites are refused.

## Add your own controls

No code needed. In the settings window press **Add area**, drag it where you
want it, and set **Double-tap** to one of these:

| Double-tap | Example | Works on |
| --- | --- | --- |
| Opens app or site | `Notes`, `https://calendar.google.com` | Mac, Windows, Linux |
| Runs a Shortcut | the name of any Shortcut in Apple's Shortcuts app | Mac |

Shortcuts cover most other wishes: turn on Focus, start a timer, control smart
lights, switch dark mode. A Shortcut asks for its own permissions; padzones
needs none. For safety, only web addresses and app names can be opened, not
files or commands.

To add a new kind of control in code: add its name to `validate` in `config.go`,
a method to `Platform` in `main.go` and each `platform_*.go`, a case in `run` in
`main.go`, and an option in `ui.html`.

Ideas that are not built yet: keyboard backlight, switching sound output,
turning the display off, different areas per app, start at login.

## Settings file

You can also edit it by hand and restart; `./padzones -init` writes
one with the defaults. Each zone is a rectangle where `(0,0)` is the bottom-left
of the pad and `(1,1)` the top-right.

```json
{
  "typingGuardMs": 400,
  "freezePointer": true,
  "showLevels": true,
  "zones": [
    { "name": "right edge", "x0": 0.95, "y0": 0, "x1": 1, "y1": 1,
      "axis": "vertical", "action": "volume", "sensitivity": 1, "invert": false,
      "doubleTap": "mute" }
  ]
}
```

- `axis`: `vertical` or `horizontal`
- `action`: `volume`, `brightness` or `mic` (`track` also works on Windows and Linux)
- `doubleTap`: `mute`, `mic-mute`, `open`, `shortcut`, or leave it out
- `target`: the app, website or Shortcut for `open` and `shortcut`
- `sensitivity`: 1 means a full-length slide covers 0 to 100%
- `disabled`: `true` keeps a zone but ignores it

The older format, a bare list of zones, still loads.

Where zones overlap, the direction of the slide decides.

## Per-OS notes

**macOS.** Uses private Apple frameworks (`MultitouchSupport`,
`DisplayServices`), so a system update can break it and it cannot ship on the
App Store. It needs no Accessibility
or other privacy permission; track skipping is left out because it would. It
only changes the microphone level and never records.

**Windows 10/11.** Needs a *Precision Touchpad*. Check Settings > Bluetooth &
devices > Touchpad: it should say "Your PC has a precision touchpad". Older
Synaptics or ELAN pads with vendor drivers will not work.

Microphone level changes the default microphone; muting also mutes the one
Windows uses for calls. Neither records anything. Windows shows its own volume
display, so padzones only adds one for the microphone. The settings window
cannot show the brightness level. Every change is built and tested on Windows by
GitHub Actions, but those machines have no touchpad.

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
typing are ignored (adjustable). The app sees only *when* a key was pressed; it does not
store or log which one.

## Code

| File | Job |
| --- | --- |
| `engine.go` | gesture detection, no OS code |
| `config.go` | settings file |
| `main.go` | flags, action queue |
| `desktop_darwin.go` | Mac menu bar item and on-screen level |
| `custom.go` | opening apps and websites |
| `ui.go`, `ui.html` | settings window and its local server |
| `platform_*.go` | read touches and run actions, one per OS |

`go test ./...` runs the tests.
