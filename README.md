# spacekit

macOS Spaces tools: switch spaces from a mouse's tilt wheel, and keep every window on its space and at its frame after a wake or a reboot, with SIP enabled.

## What

Two programs for Mission Control spaces. `spaceswitch` turns a click of the mouse's tilt wheel into a switch to the previous or next space, with the native slide animation. `spacekeeper` runs as a launchd agent that records where each window belongs for each set of displays, its space and frame or fullscreen on a display, and restores any window the system has moved, so a wake with an external display or a reboot leaves the windows where they were; it keeps each app hidden or shown as it was left. Both run with System Integrity Protection enabled.

## Why

I wanted my mouse's tilt wheel to switch spaces with the native slide. Karabiner-Elements cannot see scroll events, and Mission Control ignores the shortcut when a tool like Hammerspoon posts it; Logi Options+ was out for its telemetry. On Apple Silicon an external display drops out briefly whenever the screens wake. macOS moves and shrinks windows when it does and Chrome often fails to bring its own back, while macOS keeps no per-window record of spaces to restore them from. Disabling SIP was not an option.

## How

Go with cgo and Objective-C against SkyLight, Accessibility and AppKit. `spaceswitch` posts Ctrl+Left or Ctrl+Right from the HID system event source to the HID event tap, which Mission Control accepts, and its daemon is an event tap on scroll events whose callback stays in C. `spacekeeper watch` is a set of processes on one typed event bus: the screen keeps the agent's picture of the session from the window server's notifications and from each app's Accessibility notice that a window's title changed, a settler waits for bursts to end, the model reconciles each window against its target, the restorer carries out restores and confirms each step from events, and a journal records everything. Reads are SkyLight introspection. A window moves to another space by assigning its app there with the private `SLSProcessAssignToSpace`, which works with SIP enabled, when none of the app's other windows is off that space, ending the assignment once it has arrived; to the space another display shows, by setting its frame; otherwise it is held, as the Dock holds a dragged window, while its display switches with that desktop's Desktop shortcut. Displays a restore switched go back without animation, by the synthetic Dock swipe InstantSpaceSwitcher posts. Frames and fullscreen go through Accessibility. Targets and their history are kept in SQLite. `make install` signs each changed binary with a stable self-signed certificate, whose key asks for the keychain password at every use, so their privacy grants survive rebuilds. Tested on macOS 27.3 on Apple Silicon. The domain model is in [DESIGN.md](DESIGN.md).

## How it differs

[yabai](https://github.com/koekeishiya/yabai) moved windows between spaces with SIP enabled from macOS 26.4 until 27.3 refused the operation it used, and its instant space switching needs SIP partly disabled for its Dock scripting addition, which breaks with most macOS releases, and it does not restore windows to spaces. [AeroSpace](https://github.com/nikitabobko/AeroSpace) replaces native Spaces with workspaces of its own. [restore-spaces](https://github.com/tplobo/restore-spaces) for Hammerspoon was the one other tool that restored windows to their spaces, and it stopped working on Sequoia; Stay and Display Maid restore frames but not spaces. [InstantSpaceSwitcher](https://github.com/jurplel/InstantSpaceSwitcher) switches spaces with a synthetic trackpad gesture and skips the animation, where spaceswitch keeps it. BetterTouchTool can map a tilt to an action but needs Logitech's software removed first. Sources and the rest of the survey are in [macos-spaces-research.md](macos-spaces-research.md).

## What it doesn't do

It doesn't tile, arrange or otherwise manage windows the way yabai or AeroSpace do: it only restores each window to where you last left it. It doesn't create, remove or reorder spaces, and it doesn't launch apps or reopen their windows. It has no settings window; the little configuration there is lives in a file. spaceswitch keeps the native slide rather than switching instantly, and a tilt mapped to switching no longer scrolls horizontally. spacekeeper moves a window whose app has windows on other spaces with the native slide, and only while that desktop's Desktop shortcut is enabled; its moves and switches go through private macOS calls that an update may remove.

## More

- spaceswitch: mechanism, usage, running at login and caveats in [docs/spaceswitch.md](docs/spaceswitch.md)
- spacekeeper: commands, the agent and the Screen Recording permission in [docs/spacekeeper.md](docs/spacekeeper.md)
- Permissions and stable signing: [docs/signing.md](docs/signing.md)
- Build: `make build`; sign and install to `~/bin`: `make install`; the spacekeeper agent: `make agent-install`, `make agent-uninstall`
- Tests: `make test`
- Research on the macOS Spaces APIs and existing tools: [macos-spaces-research.md](macos-spaces-research.md)
- Backlog: [TODO.md](TODO.md)
- License: MIT ([LICENSE](LICENSE))
