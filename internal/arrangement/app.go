package arrangement

import "time"

// App is an owner of windows, known by its bundle id, or by its name when it
// has none (DESIGN.md, App).
type App struct{ Bundle, Name string }

// key identifies an app: its bundle id, or its name when it has none.
func (a App) key() string {
	if a.Bundle != "" {
		return "b:" + a.Bundle
	}
	return "o:" + a.Name
}

// RunningApp is one process of an app, known by its process id (DESIGN.md,
// App). A relaunched app is a new running app of the same App.
type RunningApp struct {
	App
	PID      int
	Launched time.Time // when the process started, as macOS reports it
}

// LaunchTime is a running app's Launched from the unix milliseconds the macOS
// bridges give, zero when macOS has no launch date for it (0).
func LaunchTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// AppSeen is a running app with its hidden state, as Current holds it.
type AppSeen struct {
	RunningApp
	Hidden bool
}

// AppRecorded is an app's hidden target as the store knows it, one across
// every arrangement, with its dirty mark.
type AppRecorded struct {
	App
	Targeted bool // has a hidden target
	Hidden   bool // the hidden target: hidden, or shown when false
	Dirty    bool
	Progress Progress
}

// AppDecision is what a reconciliation means for one app's hidden state:
// Adopt, Dirty, Clean, Restore or Failed, as for a window.
type AppDecision struct {
	Kind Kind
	Seen AppSeen
	Want bool // Restore, Failed: the hidden target
}

// ReconcileApps compares the hidden state of each of look's apps with its
// hidden target (DESIGN.md, Reconcile), as Reconcile does a window's place;
// recorded holds their targets, matched by app. An app with no target is
// adopted as it is. An app at its target is clean (a decision only when it
// was dirty). An app off target for a system cause is dirty and restored,
// whatever an earlier restore did. An app off target whose hidden state
// changed in Current behind this reconciliation, with no system cause,
// changed for the user, even when it is dirty with a failed restore: the
// target follows it and the mark clears. With no such change, a dirty app
// off target is restored when no restore has tried it yet or on a fresh
// cause (look.Retry); otherwise its restore failed, which is reported once,
// at the reconciliation of the restore's end (look.AppRestoreEnded), and
// any other reconciliation leaves the app as it is: the target and the mark
// stay. Any other app off target changed for the user.
func (look Look) ReconcileApps(recorded []AppRecorded) []AppDecision {
	byApp := make(map[string]AppRecorded, len(recorded))
	for _, r := range recorded {
		byApp[r.key()] = r
	}
	var out []AppDecision
	for _, s := range look.Apps {
		r, known := byApp[s.key()]
		restore := AppDecision{Kind: Restore, Seen: s, Want: r.Hidden}
		switch {
		case !known || !r.Targeted:
			out = append(out, AppDecision{Kind: Adopt, Seen: s})
		case r.Hidden == s.Hidden:
			if r.Dirty {
				out = append(out, AppDecision{Kind: Clean, Seen: s})
			}
		case look.AppSystem[s.PID]:
			out = append(out, AppDecision{Kind: Dirty, Seen: s}, restore)
		case look.AppChanged[s.PID]:
			out = append(out, AppDecision{Kind: Adopt, Seen: s})
		case r.Dirty && (r.Progress == Untried || look.Retry):
			out = append(out, restore)
		case r.Dirty && look.AppRestoreEnded[s.PID]:
			out = append(out, AppDecision{Kind: Failed, Seen: s, Want: r.Hidden})
		case r.Dirty: // its failed restore already reported
		default:
			out = append(out, AppDecision{Kind: Adopt, Seen: s})
		}
	}
	return out
}
