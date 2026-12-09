# spaceswitch

Switches Mission Control spaces with the native slide animation. No SIP changes, no private write APIs. The mouse tilt wheel (horizontal scroll click) becomes previous/next space.

macOS ignores synthetic Ctrl+Arrow shortcuts posted from ordinary session-level event sources, which is why Hammerspoon's `keyStroke` and similar approaches silently fail. spaceswitch builds the keystroke from the HID system state event source and posts it to the HID event tap (`kCGEventSourceStateHIDSystemState`, `kCGHIDEventTap`). Mission Control accepts that and performs a real switch.

Daemon mode runs an event tap on scroll events. A tilt click arrives as a single discrete horizontal-only scroll delta. The daemon consumes it and posts Ctrl+Left/Right. Vertical scrolling, continuous (trackpad and Magic Mouse) scrolling, and shift+wheel synthesized horizontal scroll all pass through untouched.

Tested on macOS 27.2.1, Apple Silicon, with a Logitech M720. The only private API use is read-only SkyLight introspection of the active space, for `status` and for the one-shot switch's wait; the switch itself is plain CGEvent posting.

## Build

```
go build -o spaceswitch ./cmd/spaceswitch
```

`make install` builds, signs and installs both binaries; see [signing.md](signing.md). The daemon needs Accessibility, and a one-shot `left` or `right` run from a terminal posts nothing unless the terminal holds it ([signing.md](signing.md#permissions)).

## Usage

```
spaceswitch left|right [-verify]   one-shot switch; waits up to 1.5 s for the active space to change, -verify reports whether it did
spaceswitch status                 print the active space ID
spaceswitch daemon [-invert]       tilt wheel -> space switch
```

## Run at login

Save as `~/Library/LaunchAgents/bz.ceh.spaceswitch.plist` (adjust the binary path), then `launchctl bootstrap gui/$UID ~/Library/LaunchAgents/bz.ceh.spaceswitch.plist`. `make install` restarts a daemon loaded under this label:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>bz.ceh.spaceswitch</string>
	<key>ProgramArguments</key>
	<array>
		<string>/Users/you/bin/spaceswitch</string>
		<string>daemon</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardErrorPath</key>
	<string>/tmp/spaceswitch.log</string>
</dict>
</plist>
```

## Caveats

- Ctrl+Arrow switches the space on the display under the pointer; a shortcut posted from a process acts the same as one typed.
- The Mission Control shortcuts "Move left/right a space" must be enabled (they are by default).
- Mapping the tilt to space switching costs you tilt-driven horizontal scrolling. Shift+wheel still scrolls horizontally.
