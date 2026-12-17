package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
)

// The agent's own events, derived from the window server's and the
// system's by its processes. Every one embeds event.Stamp.

// WindowQuiet: no event has named this window for the window gap.
type WindowQuiet struct {
	event.Stamp
	Window uint32
}

// DisplayBurstBegan and DisplayQuiet bracket a run of display
// reconfigurations; the model reconciles every window when it ends.
type DisplayBurstBegan struct{ event.Stamp }
type DisplayQuiet struct{ event.Stamp }

// CurrentChanged carries a fresh copy of Current after every change. It is
// not journaled; WindowChanged carries the delta.
type CurrentChanged struct {
	event.Stamp
	Current *snapshot
}

// WindowChanged is one window's new state in Current, or Gone: on Space,
// fullscreen on the display Fullscreen names, or on neither while in transit.
type WindowChanged struct {
	event.Stamp
	Window     uint32
	Space      uint64
	Fullscreen string
	Frame      layout.Rect
	Gone       bool
}

// KindSettled: a window's settled kind in Current changed, to standard or
// not standard (DESIGN.md, Current). It follows the CurrentChanged carrying
// it; the settler takes it as a change to the window.
type KindSettled struct {
	event.Stamp
	Window   uint32
	Standard bool
}

// AppChanged: a running app's hidden state in Current changed, or the running
// app arrived in Current, at its launch or by validation (DESIGN.md,
// Current). It follows the CurrentChanged carrying it.
type AppChanged struct {
	event.Stamp
	arrangement.AppSeen
}

// SpaceShown: a display now shows another space, as the space list read on
// a space event reports it.
type SpaceShown struct {
	event.Stamp
	Display string
	Space   uint64
}

// Difference is one thing validation found Current had wrong.
type Difference struct {
	event.Stamp
	Text string
}

// TargetChanged is one change to Target: a reconciliation's Change, its
// decisions about windows and about apps' hidden state.
type TargetChanged struct {
	event.Stamp
	arrangement.Change
}

// RestoreWanted asks for dirty windows and apps to be restored where they
// should be, with the Current and spaces the reconciliation ran on. Single
// holds, by pid, the single-window apps (DESIGN.md, App).
type RestoreWanted struct {
	event.Stamp
	Arr       int64
	Current   *snapshot
	Spaces    []layout.SavedSpace
	Decisions []arrangement.Decision
	Apps      []arrangement.AppDecision
	Single    map[int]bool
}

type RestoreStarted struct {
	event.Stamp
	Windows int
}

// RestoreStep is one step of a restore as it ended.
type RestoreStep struct {
	Name        string
	Took        time.Duration
	Confirmed   int
	Unconfirmed []uint32
	Unswitched  []string // displays the step's space switch did not reach
	// UnconfirmedApps are the pids of the apps the step hid or showed
	// without confirmation.
	UnconfirmedApps []int
}

type RestoreEnded struct {
	event.Stamp
	Steps     []RestoreStep
	Cancelled bool
}

func (p RestoreEnded) String() string {
	var parts []string
	for _, s := range p.Steps {
		part := fmt.Sprintf("%s %d confirmed in %s", s.Name, s.Confirmed, s.Took.Round(time.Millisecond))
		if n := len(s.Unconfirmed) + len(s.Unswitched) + len(s.UnconfirmedApps); n > 0 {
			part += fmt.Sprintf(", %d unconfirmed", n)
		}
		parts = append(parts, part)
	}
	line := "restore: " + strings.Join(parts, "; ")
	if p.Cancelled {
		line += " (cancelled)"
	}
	return line
}

// Tick is the clock, numbered from 1.
type Tick struct {
	event.Stamp
	N int
}
