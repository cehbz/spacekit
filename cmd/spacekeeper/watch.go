package main

// Timing and the helpers the processes share; the agent itself is agent.go.

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/layout"
)

// Timing. A display wake produces two hotplug out/in cycles over ~6s and
// WindowServer's own window-return attempts give up ~7s after the first, so
// displaySettle after the last callback lands after macOS has finished.
// Chrome keeps restoring windows for up to 16 s after the last hotplug "in",
// so window changes within displayGrace of the settle are the display
// change's.
const (
	displaySettle = 10 * time.Second
	displayGrace  = 20 * time.Second
	// windowSettle debounces window-server window events: a drag reports a
	// move per frame, with gaps inside a stroke under 300 ms.
	windowSettle = 500 * time.Millisecond
	// restoreGrace: a restore's windows stay the restore's this long after it ends; the
	// settler's 500 ms debounce lands a restore's last window settle after
	// RestoreEnded, and a step waits up to stepTimeout for confirmation.
	restoreGrace = 2 * time.Second
	// retention is how long history is kept.
	retention = 90 * 24 * time.Hour
	// pruneEvery is the number of ticks between prunes (one-minute ticks).
	pruneEvery      = 1440
	streamRetention = 7 * 24 * time.Hour // how long the raw event stream is kept
)

// stepTimeout bounds each awaited step of a restore.
const stepTimeout = 2 * time.Second

type watchOptions struct {
	interval time.Duration
	config   config
}

// bindings are the window-server ids of the windows a look saw.
func bindings(seen []arrangement.Seen) []uint32 {
	out := make([]uint32, len(seen))
	for i, s := range seen {
		out[i] = s.Binding
	}
	return out
}

// displaySet is the arrangement key for the displays present: their UUIDs,
// sorted and comma-joined.
func displaySet(spaces []layout.SavedSpace) string {
	seen := map[string]bool{}
	var ids []string
	for _, sp := range spaces {
		if !seen[sp.DisplayUUID] {
			seen[sp.DisplayUUID] = true
			ids = append(ids, sp.DisplayUUID)
		}
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// seenWindows are the snapshot's windows a reconciliation sees: each on a user
// desktop at its frame, and each titled window fullscreen on a display. An
// untitled fullscreen window (a transition's transient, Chrome's toolbar
// strip) could never be bound, so it is not seen and never recorded; nor is
// a window in transit between spaces.
func seenWindows(s *snapshot) []arrangement.Seen {
	out := make([]arrangement.Seen, 0, len(s.windows))
	for _, l := range s.windows {
		var p arrangement.Placement
		if sp, placed := s.winSpace[l.ID]; placed {
			p = arrangement.Placement{Space: s.idToKey[sp], Frame: l.Frame}
		} else if d, fs := s.fsWindow[l.ID]; fs && l.Title != "" {
			p = arrangement.FullscreenOn(d)
		} else {
			continue
		}
		out = append(out, arrangement.Seen{
			Binding: l.ID,
			Bundle:  l.BundleID, Name: l.OwnerName, PID: l.OwnerPID,
			Title:     l.Title,
			Placement: p,
		})
	}
	return out
}

// placementText is a placement as the logs and inspect show it: the space
// key's first eight characters and the frame, or fullscreen@ and the
// display's first eight.
func placementText(p arrangement.Placement) string {
	if p.Fullscreen != "" {
		return fmt.Sprintf("fullscreen@%.8s", p.Fullscreen)
	}
	return fmt.Sprintf("%.8s %.0f,%.0f %.0fx%.0f", p.Space, p.Frame.X, p.Frame.Y, p.Frame.W, p.Frame.H)
}

// logAppDecisions writes one line per reconciliation that decided about an
// app's hidden state, naming each app dirty or restored once, and a failure
// per failed restore of an app.
func logAppDecisions(cause string, ds []arrangement.AppDecision) {
	if len(ds) == 0 {
		return
	}
	counts := map[arrangement.Kind]int{}
	var touched []string
	named := map[arrangement.App]bool{}
	for _, d := range ds {
		counts[d.Kind]++
		switch d.Kind {
		case arrangement.Dirty, arrangement.Restore:
			if !named[d.Seen.App] {
				named[d.Seen.App] = true
				touched = append(touched, d.Seen.Name)
			}
		case arrangement.Failed:
			failures.fail(failf("restore failed: %s %s; target %s", d.Seen.Name, hiddenWord(d.Seen.Hidden), hiddenWord(d.Want)))
		}
	}
	line := fmt.Sprintf("reconcile (%s): apps adopted %d, dirty %d, restored %d, clean %d, failed %d", cause,
		counts[arrangement.Adopt], counts[arrangement.Dirty], counts[arrangement.Restore], counts[arrangement.Clean], counts[arrangement.Failed])
	if len(touched) > 0 {
		line += ": " + strings.Join(touched, "; ")
	}
	log.Print(line)
}

// logDecisions writes one line per reconciliation that did something, and one line
// per failed restore. A reconciliation that marked records counts them unkept.
func logDecisions(cause string, ds []arrangement.Decision) {
	var adopted, dirty, restored, clean, failed, unkept int
	title := func(s arrangement.Seen) string {
		if len(s.Title) > 24 {
			return s.Title[:24]
		}
		return s.Title
	}
	name := func(s arrangement.Seen) string { return s.Name + " | " + title(s) }
	var touched []string
	named := map[uint32]bool{}
	touch := func(s arrangement.Seen) {
		if !named[s.Binding] {
			named[s.Binding] = true
			touched = append(touched, name(s))
		}
	}
	for _, d := range ds {
		switch d.Kind {
		case arrangement.Adopt:
			adopted++
		case arrangement.Dirty:
			dirty++
			touch(d.Seen)
		case arrangement.Clean:
			clean++
		case arrangement.Restore:
			if _, ok := d.Progress(); ok {
				restored++
				touch(d.Seen)
			}
		case arrangement.Failed:
			failed++
			failures.fail(titledFailure("restore failed: "+d.Seen.Name+" | ", title(d.Seen),
				fmt.Sprintf(" at %s; target %s", placementText(d.Seen.Placement), placementText(d.Want))))
		case arrangement.Unkept:
			unkept++
			touch(d.Seen)
		}
	}
	if adopted+dirty+restored+clean+failed+unkept == 0 {
		return
	}
	line := fmt.Sprintf("reconcile (%s): adopted %d, dirty %d, restored %d, clean %d, failed %d", cause, adopted, dirty, restored, clean, failed)
	if unkept > 0 {
		line += fmt.Sprintf(", unkept %d", unkept)
	}
	if len(touched) > 0 {
		line += ": " + strings.Join(touched, "; ")
	}
	log.Print(line)
}
