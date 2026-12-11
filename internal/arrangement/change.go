package arrangement

import "time"

// Change is one reconciliation that altered the record, or would: its
// arrangement, the login session it ran in, its time and cause, and what it
// decided per window and per app (DESIGN.md, Change). The store records it
// whole or not at all.
type Change struct {
	Arr     int64
	Session time.Time
	At      time.Time
	Cause   string
	Windows []Decision
	Apps    []AppDecision
}

// Alters reports whether recording the change alters the record: any
// decision but a window's restore that orders nothing. Every app decision
// alters it: an app's restore always orders a hide or a show, so it records
// the attempt.
func (c Change) Alters() bool {
	if len(c.Apps) > 0 {
		return true
	}
	for _, d := range c.Windows {
		if d.Kind != Restore {
			return true
		}
		if _, ok := d.Progress(); ok {
			return true
		}
	}
	return false
}

// Restores are the change's decisions a restore carries out: the windows to
// move or resize, and the apps to hide or show.
func (c Change) Restores() ([]Decision, []AppDecision) {
	var ws []Decision
	for _, d := range c.Windows {
		if d.Kind == Restore && (d.Move || d.Resize) {
			ws = append(ws, d)
		}
	}
	var apps []AppDecision
	for _, d := range c.Apps {
		if d.Kind == Restore {
			apps = append(apps, d)
		}
	}
	return ws, apps
}

// FailUnorderable makes each window restore that orderable rejects a failed
// restore: one with nothing to order (DESIGN.md, Restore), so the mark
// records an attempt and a user's move adopts it.
func (c *Change) FailUnorderable(orderable func(Decision) bool) {
	for i := range c.Windows {
		d := &c.Windows[i]
		if d.Kind == Restore && !orderable(*d) {
			d.Kind, d.Move, d.Resize = Failed, false, false
		}
	}
}
