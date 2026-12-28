# spacekeeper

Keeps each window on its space and at its frame, and restores it after a reboot or a display reconfiguration has scattered it. SIP stays enabled.

```
go build -o spacekeeper ./cmd/spacekeeper

spacekeeper watch [-interval 1m]  run resident (the launchd agent): keep the arrangement and restore windows
spacekeeper inspect             each window with its space, the window server's frame, the frame, role and subrole its app reports via Accessibility, and hidden when its app is hidden
spacekeeper inspect [-record] [-last N] W
                                one window's record, bindings, and its decisions interleaved with the window-server events behind them;
                                W is a window id or text in an open window's app name or title (-record: a record id)
spacekeeper log [-last N] [-v]  recent changes to the arrangement and display changes; -v lists each window and app
spacekeeper log -events [-last N] [-since T]  the raw event stream; T in RFC 3339
spacekeeper undo N              revert change N from the log, the not-standard marks and apps' hidden targets it set included; the agent restores the windows and apps within a minute
spacekeeper dirty               mark every window on screen that has a target dirty, and every app of one that has a hidden target; the agent restores each within a minute
spacekeeper apps [-apply]       each app, managed or unmanaged, with its logins and records; -apply deletes the unmanaged apps' records
spacekeeper frames [-for 20s] [-every 200ms]  sample each window's drawn rect against its frame; run while switching spaces
spacekeeper place W X Y WIDTH HEIGHT  move or resize window W (needs Accessibility; for on-machine tests)
```

Flags go before positional arguments.

## The agent

`make agent-install` runs `spacekeeper watch` as a launchd agent (`bz.ceh.spacekeeper`, KeepAlive, plist in `dist/`); `make agent-uninstall` removes it, and `make install` restarts it when it is loaded.

For each set of displays the agent records where each standard window of a managed app belongs, its space and frame or fullscreen on a display; a standard window is one its app lists through Accessibility with subrole AXStandardWindow. It keeps its own picture of the session from the window server's events and validates it against a full read once a minute. When the events about a window settle, it compares the window with its target: a window the system moved, by a display change, a relaunch or a login, is restored, and one you moved takes its target with it. A window that comes back under a new window-server id is bound to its stored record by weighing its evidence, or taken as new; when an app quits and relaunches within a login, as an update does, the windows it quit with weigh more for its new windows. The rules and their timings are the Model in [DESIGN.md](../DESIGN.md#model).

- A managed app is kept hidden or shown as you left it: your hide or show becomes its target, and at a login, or when it relaunches itself while the Mac is locked or asleep, it is hidden or shown back to it, shown before its windows are restored and hidden after. An app you launch keeps the state it opens in.
- A restore that does not take is logged as `restore failed` and tried again at the next display change.
- A window going to another space whose app has a window elsewhere is held while its display switches with that desktop's Desktop shortcut (System Settings, Keyboard, Keyboard Shortcuts, Mission Control), with the native slide, and resized there. A window already on its space but off its frame, on a space its display doesn't show, whose app's other windows keep it from being staged by assignment, is resized with its display switched there without animation. When the restore ends, each display it switched is switched back without animation, each step moving the pointer to that display for about a tenth of a second and back, and the app that was in front is brought back to the front. A switch back that is not confirmed is logged as a failure, and the display is left where it is.
- Restoring a window to fullscreen, or taking one out of fullscreen, steps its display with Ctrl+Arrow; each step moves the pointer to that display for about a tenth of a second and back. macOS places a restored fullscreen space last on its display. A failed return leaves the display on the fullscreen space; switch back by hand.

Log: `~/Library/Logs/spacekeeper/watch.log`; its failure lines (a failed reconciliation, prune, read, restore or journal write, a hide or show the restore could not order, an app whose windows two of its processes own, events the agent's bus dropped for a lagging reader, a lost Accessibility grant, a missing Screen Recording grant, an app whose windows' title changes could not be watched, and the error the agent exits on) also go to the unified log at error level, subsystem `bz.ceh.spacekeeper`, with window titles private: `log show --predicate 'subsystem == "bz.ceh.spacekeeper"'`. Store: `~/.config/spacekeeper/spacekeeper.db` (SQLite), holding the targets with their history and the journal of events.

Config: `~/.config/spacekeeper/config.toml`, optional, read when the agent starts. `unmanaged` lists apps whose windows spacekeeper leaves alone (bundle ids, or names of apps without one), such as `["com.apple.finder", "com.1password.1password"]`; any other app is managed once it has had windows at two logins. `keep` (default 9, at least 1): a window last bound more than 90 days ago is deleted once its app has this many windows bound more recently. Any other key is an error, and the agent won't start.

The read side is SkyLight introspection (`SLSCopyManagedDisplaySpaces`, `SLSCopySpacesForWindows`, `SLSGetWindowBounds`), callable from any process. The write side is `SLSProcessAssignToSpace`, which moves all of a running app's windows to a space with SIP enabled and opens its later windows there until the assignment is ended, so spacekeeper uses it only when none of the app's other standard windows is off that space, and ends it as soon as the window arrives. It works on macOS 27.3, which refuses the per-window `SLSBridgedMoveWindowsToManagedSpaceOperation` that worked from 26.4 to 27.2.1. Any other window goes to the space another display shows by an Accessibility frame write, or is held with the Dock's `CoreDockSendDragWindowMessage` while its display switches to the target with the Desktop shortcut, whose key `SLSGetSymbolicHotKeyValue` reads; a switch without animation is InstantSpaceSwitcher's synthetic Dock swipe, which the Dock ignores while a window is held or a mouse button is down, and which is never posted past either end of a display's spaces, where it leaves the Dock on a black screen. All of these are private and may vanish in any update; spacekeeper resolves them at runtime and reports clearly when one is unavailable.

## Limits

A window that must be held across a switch is not moved while its desktop's Desktop shortcut is disabled; its restore is logged as failed, naming the shortcut.

Windows on all spaces, sheets and other child windows are not placed, and Split View pairs are not restored as pairs. Nor are an app's windows that Accessibility does not report as standard, such as a browser's bookmarks-bar strips or a chat window its app does not list: they stay where their app places them. A new window is recorded once its app, asked while the window is on a shown space, says it is standard; the answer holds for the window's life, so `undo` does not correct a wrong "not standard", and restarting the agent, which asks again, does. A recorded window that proves not standard has its record marked, shown by `inspect -record`, and is left alone from then on. An app is unmanaged, its windows left where it opens them, until it has had windows at two logins, and always when it is on the config file's `unmanaged` list. Missing desktops are not recreated, and a restored fullscreen space is not moved back to its old position among its display's spaces.

## Screen Recording

Window titles come from `kCGWindowName`, which needs Screen Recording permission. Without it no title is read: a window is bound without title evidence, so more windows go unbound and an app's similar windows are told apart by place alone, and a fullscreen window, known by its title, is not recorded.

macOS attributes the permission to the **responsible process**, not necessarily to the binary:

- **Under the launchd agent** (`watch`), spacekeeper is its own responsible process and TCC subject, so grant Screen Recording to spacekeeper itself. This is the path that matters for binding.
- **Run by hand from a terminal** (`inspect`, `dirty`), the responsible process is the terminal or shell, not spacekeeper, so titles are missing unless the terminal app is granted Screen Recording.

Grant under System Settings, Privacy & Security, Screen & System Audio Recording. As with Accessibility, changing the signing certificate orphans the grant: remove the stale row and re-grant.
