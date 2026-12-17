// Package arrangement holds the rules of the arrangement model: what a look
// at the live session means for the recorded intent. It has no storage and
// no system calls; the store and the agent sit on either side of it.
package arrangement

import (
	"math"
	"time"

	"github.com/cehbz/spacekit/internal/layout"
)

// Tolerance is the hysteresis band, in points per edge, inside which a frame
// counts as in place: a difference inside it is neither adopted nor restored.
const Tolerance = 3.0

// Placement is where a window belongs, in one of two forms: a space and a
// frame, or fullscreen on a display. Space is a space key: the space UUID, or
// display:<uuid>/<index> for the untitled desktop. Fullscreen is the display
// UUID of the fullscreen form; Space and Frame are empty in it.
type Placement struct {
	Space      string
	Frame      layout.Rect
	Fullscreen string
}

// FullscreenOn is the fullscreen form on a display.
func FullscreenOn(display string) Placement { return Placement{Fullscreen: display} }

// InPlace reports whether q is where p is: both fullscreen on the same
// display, or both on the same space and within Tolerance on every edge.
func (p Placement) InPlace(q Placement) bool {
	if p.Fullscreen != "" || q.Fullscreen != "" {
		return p.Fullscreen == q.Fullscreen
	}
	return p.Space == q.Space && SameFrame(p.Frame, q.Frame)
}

// SameFrame reports whether two frames are within Tolerance on every edge.
func SameFrame(a, b layout.Rect) bool {
	near := func(x, y float64) bool { return math.Abs(x-y) <= Tolerance }
	return near(a.X, b.X) && near(a.Y, b.Y) && near(a.X+a.W, b.X+b.W) && near(a.Y+a.H, b.Y+b.H)
}

// Progress records whether a restore of a dirty window has been attempted, for
// the next reconciliation.
type Progress int

const (
	Untried   Progress = 0
	Attempted Progress = 2 // the window was moved, resized, or both
)

// Recorded is a window as the store knows it in the current arrangement.
type Recorded struct {
	Window  int64  // store identity
	Binding uint32 // window-server id in this login session
	Placed  bool   // has a placement in the current arrangement
	Placement
	Dirty    bool
	Progress Progress
	Left     *Placement // where its failed restore left it; nil when none failed or the place is not known
	Unkept   bool       // the record is marked not standard: the window is neither restored nor followed
}

// leftAt reports whether p is where the window's failed restore left it.
func (r Recorded) leftAt(p Placement) bool {
	return r.Dirty && r.Progress == Attempted && r.Left != nil && r.Left.InPlace(p)
}

// Seen is a window as a look found it, with its running app.
type Seen struct {
	Binding uint32
	RunningApp
	Title string
	Placement
}

// Look is one reconciliation's input: the arrangement it reconciles, the login
// session, its time and cause, the windows in Current to reconcile, and which
// of them changed for a system cause (a display change, a reappearance after a
// reboot or relaunch, a restore). A window not in System changed for the user.
// Apps are the apps to compare, each as the running app whose windows the
// reconciliation keeps; AppSystem names, by pid, those with a system cause (its
// first reconciliation in a login at which it is present, its launch during a
// hold), AppChanged those whose hidden state changed in Current behind
// this reconciliation, a running app's arrival included, and AppRestoreEnded
// those whose restore ended at this reconciliation, the one that reports a
// restore that did not take.
type Look struct {
	Arr             int64
	Session         time.Time
	At              time.Time
	Cause           string
	Windows         []Seen
	System          map[uint32]bool
	Retry           bool // a fresh system cause: a window or app whose restore was already attempted is restored again rather than reported failed
	Apps            []AppSeen
	AppSystem       map[int]bool
	AppChanged      map[int]bool
	AppRestoreEnded map[int]bool
}

type Kind int

const (
	Adopt   Kind = iota // the target follows the window (no system cause, or no target yet)
	Dirty               // a system cause moved it: the window is to be restored
	Clean               // a dirty window is at its target
	Restore             // a dirty window is off target: act where possible
	Failed              // a restore did not take; the target stays, nothing more is tried until the next cause
	Unkept              // a bound window settled as not standard: its record is marked, and it is neither restored nor followed
)

// Decision is what a look means for one window.
type Decision struct {
	Kind         Kind
	Window       int64 // 0: a window never seen before
	Seen         Seen
	Want         Placement // Restore, Failed: the target
	Move, Resize bool      // Restore: what to do at this reconciliation; a fullscreen target is one Move
}

// Reconcile compares each seen window with its record, and returns the Change
// its decisions make. A window with no record
// or no target is adopted where it is. A window at its target is clean (a
// decision only when it was dirty). A dirty window off target that no restore has
// tried yet was marked by an explicit instruction (the dirty command, undo, a
// reappearance) and is restored whatever the cause. A window off target changed for
// a system cause (in look.System) is dirty and restored, unless a restore was already
// tried, which is a failed restore: the target stays and nothing more is ordered
// until the next cause; look.Retry is that next cause, and the window is restored
// again. A window with no system cause still where its failed restore left it has
// not moved, and nothing is decided about it. Any other window off target with no
// system cause moved for the user: the target follows it. Recorded windows the look
// did not see are left alone.
func (look Look) Reconcile(recorded []Recorded) Change {
	byBinding := make(map[uint32]Recorded, len(recorded))
	for _, r := range recorded {
		byBinding[r.Binding] = r
	}
	var out []Decision
	for _, s := range look.Windows {
		r, known := byBinding[s.Binding]
		switch {
		case !known:
			out = append(out, Decision{Kind: Adopt, Seen: s})
		case !r.Placed:
			out = append(out, Decision{Kind: Adopt, Window: r.Window, Seen: s})
		case r.Placement.InPlace(s.Placement):
			if r.Dirty {
				out = append(out, Decision{Kind: Clean, Window: r.Window, Seen: s})
			}
		case r.Dirty && r.Progress == Untried:
			out = append(out, restore(r, s))
		case !look.System[s.Binding] && r.leftAt(s.Placement):
		case !look.System[s.Binding]:
			out = append(out, Decision{Kind: Adopt, Window: r.Window, Seen: s})
		case r.Dirty && r.Progress == Attempted && !look.Retry:
			out = append(out, Decision{Kind: Failed, Window: r.Window, Seen: s, Want: r.Placement})
		case r.Dirty:
			out = append(out, restore(r, s))
		default:
			out = append(out, Decision{Kind: Dirty, Window: r.Window, Seen: s}, restore(r, s))
		}
	}
	return Change{Arr: look.Arr, Session: look.Session, At: look.At, Cause: look.Cause, Windows: out}
}

// restore orders a dirty window to its target: a move, a resize or both, or for
// a fullscreen target one move, which the restorer carries out as staging the
// window to the display's shown space and setting AXFullScreen.
func restore(r Recorded, s Seen) Decision {
	d := Decision{Kind: Restore, Window: r.Window, Seen: s, Want: r.Placement}
	if r.Fullscreen != "" {
		d.Move = true
		return d
	}
	d.Move, d.Resize = s.Space != r.Space, !SameFrame(r.Frame, s.Frame)
	return d
}

// Progress is what a restore leaves for the next reconciliation: Attempted once the
// window was moved or resized. ok is false when nothing was done.
func (d Decision) Progress() (p Progress, ok bool) {
	if d.Kind == Restore && (d.Move || d.Resize) {
		return Attempted, true
	}
	return Untried, false
}
