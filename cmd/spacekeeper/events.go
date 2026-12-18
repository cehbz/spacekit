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
// should be, with the Current and spaces the reconciliation ran on, and the
// windows of each running app that a move by assignment would take along.
type RestoreWanted struct {
	event.Stamp
	Arr        int64
	Current    *snapshot
	Spaces     []layout.SavedSpace
	Decisions  []arrangement.Decision
	Apps       []arrangement.AppDecision
	AppWindows appWindows
}

// appWindows holds, by running app's pid, the space of each of its windows
// in Current not known to be not standard, by settled kind or record mark
// (DESIGN.md, Restore); a fullscreen window's space is its fullscreen space,
// and a window in transit's is 0.
type appWindows map[int]map[uint32]uint64

// allOn reports whether none of running app pid's windows other than wid is
// off space.
func (a appWindows) allOn(pid int, wid uint32, space uint64) bool {
	for w, sp := range a[pid] {
		if w != wid && sp != space {
			return false
		}
	}
	return true
}

// moveBy is how window wid of running app pid, on space at in Current cur,
// is moved to space to (DESIGN.md, Restore): by assigning its app when none
// of the app's other windows is off to; by its frame when to is the space
// another display shows; else held across its display's switch to to.
func (a appWindows) moveBy(cur *snapshot, pid int, wid uint32, at, to uint64) move {
	switch {
	case a.allOn(pid, wid, to):
		return byAssign
	case cur.current[to] && cur.displayOf(at) != cur.displayOf(to):
		return byFrame
	}
	return byHold
}

// move is a way a window is moved to another space.
type move int

const (
	byAssign move = iota // its running app assigned to the space
	byFrame              // its frame set on the space another display shows
	byHold               // held across its display's switch to the space
)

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
