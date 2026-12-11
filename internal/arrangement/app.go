package arrangement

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
	PID int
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
