package main

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
	"github.com/cehbz/spacekit/internal/store"
)

// model reconciles Current against Target and is the only writer of Target. A
// WindowQuiet reconciles that window; a DisplayQuiet reconciles every window
// against the arrangement the displays now form; the first Current reconciles
// at startup; a RestoreEnded reconciles the restore's windows; a Tick reconciles the
// windows marked dirty with no restore tried (the dirty command, undo). It
// reconciles on the event-kept Current, never on a read. It holds while nothing
// seen is the user's (locked, asleep, power-off announced), through a display
// run and while a restore runs; a reconciliation that falls inside a hold is taken
// when the hold ends. A change has a system cause within the grace period after
// displays settled, when the window reappeared and was bound this
// reconciliation, or when the window was in a restore that ended within restoreGrace;
// any other change is the user's.
//
// Only standard windows are kept (DESIGN.md, Window): after binding, a window
// with no record is reconciled only once its settled kind is standard, a window
// bound to a record marked not standard is left alone, and one bound to an
// unmarked record whose kind settled not standard has its record marked.
//
// Each managed app's hidden state is reconciled beside its windows (DESIGN.md,
// Reconcile): the apps of the windows a reconciliation keeps, the app of a
// running app whose AppChanged arrives, the apps of a restore when it ends,
// and on the tick the apps marked dirty with no restore tried. An app's hidden
// state is its windows' running app's; an app with no window in Current, or
// whose running app Current does not hold, is not compared. An app's system
// causes are its first reconciliation in a login at which it is present and
// its launch during a hold; a display change or a restore is none. A running
// app's launch is a change to its app's hidden state at the app's first
// comparison after it, which waits for the app's window. An app's failed
// restore is reported at the first comparison after the restore ends, and
// left as it is at any other. An app's termination records the windows it quit
// with, those whose bindings ended in the 2 s before, and its next launch in the
// login session is its relaunch; a fresh window within 5 minutes of a relaunch
// is scored with the carry-over ratio against the windows its app quit with
// (DESIGN.md, App, Binding).
type model struct {
	b              *bus.Bus
	sub            *bus.Subscription
	st             *store.Store
	cfg            config
	session        func() time.Time // the login session's start; tests substitute
	now            func() time.Time // a reconciliation's time; tests substitute
	pic            *snapshot
	hold           struct{ locked, asleep, poweringOff, display, restoring bool }
	pending        pendingReconcile
	restoring      []uint32     // the windows of the RestoreWanted in flight
	restoringApps  []int        // the running apps of the RestoreWanted in flight, by pid
	launched       map[int]bool // running apps launched, by pid, until compared: an arrival changes the app's hidden state
	launchedHeld   map[int]bool // running apps launched while locked, asleep or powering off, by pid, until compared
	restoredApps   map[int]bool // running apps whose restore ended, by pid, until compared: the comparison that reports a failed restore
	displaySettled time.Time
	grace          time.Duration   // after displays settle, window changes are the display change's
	lastRestore    map[uint32]bool // the windows of the restore that ended last
	ended          []endedWindow   // window-server ids ended within quitGap of the latest, for an app's termination
	restoreEnded   time.Time
	restoreGrace   time.Duration // after a restore ends, its windows' changes are the restore's
	started        bool
	logins         map[int64]*loginState // what this process knows of each login session
}

// loginState is what the model knows of a login session: when its first
// reconciliation ran, zero when another run of the agent took it, whether that
// reconciliation has yet to complete, so that a retry after a failure is still
// the login's first, and the apps with a window at it, which a restarted agent
// does not know.
type loginState struct {
	first    time.Time
	pending  bool
	present  map[arrangement.App]bool
	compared map[arrangement.App]bool // apps whose hidden state a reconciliation of this login compared
}

// loginNewWindow is the new-window score of a fresh window scored as at the
// login; any other gets the default.
const loginNewWindow = -0.3

// atLogin reports whether a fresh window of app a reconciled at now is scored
// at the login's new-window score (DESIGN.md, Binding): in the login's first
// reconciliation, and for an app with no window at it, within
// store.PresentWithin of it. An agent restarted within the login has no first
// reconciliation's time, so every app gets the other score.
func (l *loginState) atLogin(a arrangement.App, now time.Time) bool {
	return l.pending || (!l.first.IsZero() && now.Sub(l.first) <= store.PresentWithin && !l.present[a])
}

// appAtLogin reports whether a comparison of app a's hidden state at now is
// its first in the login at which it is present (DESIGN.md, System cause):
// in the login's first reconciliation, or within store.PresentWithin of it,
// the first to compare the app. An agent restarted within the login has no
// first reconciliation's time, so no app's state is the login's.
func (l *loginState) appAtLogin(a arrangement.App, now time.Time) bool {
	return !l.compared[a] && (l.pending || (!l.first.IsZero() && now.Sub(l.first) <= store.PresentWithin))
}

// pendingReconcile is the reconciliations a hold deferred, per window so that
// each keeps its own cause, and the running apps whose reconciliation it
// deferred.
type pendingReconcile struct {
	cause   string          // the last held cause; "" when nothing is pending
	all     bool            // a full reconciliation is pending
	system  bool            // ... and it has a system cause
	windows map[uint32]bool // narrowed reconciliations pending: window → its change has a system cause
	apps    map[int]bool    // running apps to reconcile, by pid → its hidden state changed in Current
}

// addApps adds running apps (pid → its hidden state changed in Current) to
// the pending reconciliations; a change is not lost to a later entry without
// one.
func (p *pendingReconcile) addApps(apps map[int]bool) {
	if len(apps) == 0 {
		return
	}
	if p.apps == nil {
		p.apps = make(map[int]bool, len(apps))
	}
	for pid, changed := range apps {
		p.apps[pid] = p.apps[pid] || changed
	}
}

// quitGap is how long before an app's termination a window's end counts
// toward the app's quit: macOS ends an app's windows just before it reports
// the app's end (DESIGN.md, App).
const quitGap = 2 * time.Second

// endedWindow is a window-server id's end, from its destroy event.
type endedWindow struct {
	wid uint32
	at  time.Time
}

// newModel subscribes at once.
func newModel(b *bus.Bus, st *store.Store, cfg config) *model {
	return &model{b: b, st: st, cfg: cfg, session: loginTime, now: time.Now, grace: displayGrace, restoreGrace: restoreGrace,
		logins: map[int64]*loginState{}, launched: map[int]bool{}, launchedHeld: map[int]bool{}, restoredApps: map[int]bool{},
		sub: b.Subscribe("model", CurrentChanged{}, WindowQuiet{}, DisplayQuiet{}, DisplayBurstBegan{}, RestoreEnded{}, Tick{},
			AppChanged{}, event.AppLaunched{}, event.WindowDestroyed{}, event.AppTerminated{},
			event.SessionLocked{}, event.SessionUnlocked{}, event.ScreensSlept{}, event.ScreensWoke{},
			event.SystemSleeping{}, event.SystemWoke{}, event.PoweringOff{})}
}

// quit records the windows an app quit with (DESIGN.md, App): the
// window-server ids that ended within quitGap before its running app
// terminated, bound in this login session to windows of the app.
func (m *model) quit(e event.AppTerminated) {
	var wids []uint32
	for _, w := range m.ended {
		if !w.at.Before(e.At.Add(-quitGap)) && !w.at.After(e.At) {
			wids = append(wids, w.wid)
		}
	}
	if len(wids) == 0 {
		return
	}
	n, err := m.st.RecordQuit(e.App, m.session(), e.At, wids)
	if err != nil {
		failures.fail(failf("%s (pid %d) quit: %v", e.Name, e.PID, err))
		return
	}
	if n > 0 {
		log.Printf("%s (pid %d) quit with %d window(s)", e.Name, e.PID, n)
	}
}

func (m *model) run(ctx context.Context) {
	defer m.sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-m.sub.C():
			if !ok {
				return
			}
			m.handle(e)
		}
	}
}

func (m *model) handle(e event.Event) {
	switch e := e.(type) {
	case CurrentChanged:
		m.pic = e.Current
		if !m.started {
			m.started = true
			m.reconcile("startup", nil, nil, false, nil)
		}
	case WindowQuiet:
		m.reconcile("window settled", []uint32{e.Window}, nil, time.Since(m.displaySettled) < m.grace, nil)
	case AppChanged:
		m.reconcile("app changed", []uint32{}, map[int]bool{e.PID: true}, false, nil)
	case event.AppLaunched:
		// A launch is the user's change to the app's hidden state (DESIGN.md,
		// Dirty), except that no user launches an app while the session is
		// locked, asleep or powering off (DESIGN.md, System cause).
		m.launched[e.PID] = true
		if m.hold.locked || m.hold.asleep || m.hold.poweringOff {
			m.launchedHeld[e.PID] = true
		}
		if err := m.st.Relaunched(e.App, m.session(), e.At); err != nil {
			failures.fail(failf("%s (pid %d) launched: relaunch: %v", e.Name, e.PID, err))
		}
	case event.WindowDestroyed:
		keep := m.ended[:0]
		for _, w := range m.ended {
			if !w.at.Before(e.At.Add(-quitGap)) {
				keep = append(keep, w)
			}
		}
		m.ended = append(keep, endedWindow{e.Window, e.At})
	case event.AppTerminated:
		m.quit(e)
	case DisplayQuiet:
		m.hold.display = false
		m.displaySettled = time.Now()
		m.reconcile("display settled", nil, nil, true, nil)
	case Tick:
		m.reconcileMarked()
	case DisplayBurstBegan:
		m.hold.display = true
		log.Printf("display change began; reconciliations held")
	case RestoreEnded:
		// Current already carries the restore's results: the screen
		// published each before the WindowChanged the restorer read it
		// from.
		m.hold.restoring = false
		ids, pids := m.restoring, m.restoringApps
		m.restoring, m.restoringApps = nil, nil
		for _, pid := range pids {
			m.restoredApps[pid] = true
		}
		m.restoreEnded = time.Now()
		m.lastRestore = make(map[uint32]bool, len(ids))
		for _, id := range ids {
			m.lastRestore[id] = true
		}
		if m.pending.cause != "" { // the release reconciles them, as the restore's whatever the grace
			if m.pending.windows == nil {
				m.pending.windows = make(map[uint32]bool, len(ids))
			}
			for _, id := range ids {
				m.pending.windows[id] = true
			}
			m.pending.addApps(unchanged(pids))
		} else if len(ids)+len(pids) > 0 { // nil would reconcile all
			m.reconcile("restore ended", append([]uint32{}, ids...), unchanged(pids), true, nil)
		}
		m.release()
	case event.SessionLocked:
		m.hold.locked = true
	case event.SessionUnlocked:
		m.hold.locked = false
		m.release()
	case event.ScreensSlept, event.SystemSleeping:
		m.reconcile(event.Name(e), nil, nil, false, nil)
		m.hold.asleep = true
	case event.ScreensWoke, event.SystemWoke:
		m.hold.asleep = false
		m.release()
	case event.PoweringOff:
		m.reconcile(event.Name(e), nil, nil, false, nil)
		m.hold.poweringOff = true
		log.Printf("holding reconciliations until exit")
	}
}

// reconcileMarked reconciles, as the system's, the windows in Current that are
// marked dirty with no restore tried (the dirty command, undo), and the
// running apps that own the windows of the apps so marked: the explicit
// instruction to restore them. Nothing marked, nothing reconciled; an
// unmanaged app's marked window or app is left alone, as every reconciliation
// leaves it. A held model skips the tick: Current may show a display set mid-change,
// and the reconciliation that ends the hold restores marked windows anyway.
func (m *model) reconcileMarked() {
	if m.held() {
		return
	}
	arr, err := m.st.Arrangement(displaySet(m.pic.spaces))
	if err != nil {
		failures.fail(failf("reconcile (tick) failed: %v", err))
		return
	}
	marked, err := m.st.DirtyUntried(arr, m.session())
	if err != nil {
		failures.fail(failf("reconcile (tick) failed: %v", err))
		return
	}
	isMarked := make(map[uint32]bool, len(marked))
	for _, id := range marked {
		isMarked[id] = true
	}
	var seen []arrangement.Seen
	for _, s := range seenWindows(m.pic) {
		if isMarked[s.Binding] {
			seen = append(seen, s)
		}
	}
	managed, err := m.managedOnly(seen)
	if err != nil {
		failures.fail(failf("reconcile (tick) failed: %v", err))
		return
	}
	ids := []uint32{}
	for _, s := range managed {
		ids = append(ids, s.Binding)
	}
	apps, err := m.st.DirtyUntriedApps()
	if err != nil {
		failures.fail(failf("reconcile (tick) failed: %v", err))
		return
	}
	dirtyApp := make(map[arrangement.App]bool, len(apps))
	for _, a := range apps {
		dirtyApp[a] = true
	}
	var pids []int
	for _, s := range seenWindows(m.pic) {
		if dirtyApp[s.App] && !slices.Contains(pids, s.PID) {
			pids = append(pids, s.PID)
		}
	}
	if len(ids)+len(pids) > 0 {
		m.reconcile("tick", ids, unchanged(pids), true, nil)
	}
}

// unchanged names running apps to reconcile whose hidden state no change in
// Current is behind: a restore's, or the tick's.
func unchanged(pids []int) map[int]bool {
	out := make(map[int]bool, len(pids))
	for _, pid := range pids {
		out[pid] = false
	}
	return out
}

func (m *model) held() bool {
	h := m.hold
	return m.pic == nil || h.locked || h.asleep || h.poweringOff || h.display || h.restoring
}

// release takes the reconciliations a hold deferred, each window with its own
// cause.
func (m *model) release() {
	if m.pending.cause == "" || m.held() {
		return
	}
	p := m.pending
	m.pending = pendingReconcile{}
	if p.all {
		m.reconcile(p.cause+" (held)", nil, p.apps, p.system, p.windows)
		return
	}
	ids := make([]uint32, 0, len(p.windows))
	for id := range p.windows {
		ids = append(ids, id)
	}
	m.reconcile(p.cause+" (held)", ids, p.apps, false, p.windows)
}

// reconcile compares Current's windows (when ids are given, only those and the
// windows it binds) with Target,
// and the hidden state of the apps of the windows it keeps and of the running
// apps given (pid → its hidden state changed in Current behind this
// reconciliation) with their hidden targets, and applies the outcome; only nil
// compares every window. system says the change behind this reconciliation is
// the system's (display change, restore); also names windows whose change is the
// system's; a window bound during it, or in a restore that ended within restoreGrace,
// is the system's in any case. A full reconciliation with a system cause is a
// display settle, live or released from a hold: a fresh cause, so a window
// whose restore failed is restored again. A held reconciliation is recorded per window,
// and a system cause is not made the user's by a later held one.
func (m *model) reconcile(cause string, only []uint32, apps map[int]bool, system bool, also map[uint32]bool) {
	if m.held() {
		m.pending.cause = cause
		m.pending.addApps(apps)
		if only == nil {
			m.pending.all = true
			m.pending.system = m.pending.system || system
			return
		}
		if m.pending.windows == nil {
			m.pending.windows = make(map[uint32]bool, len(only))
		}
		for _, id := range only {
			m.pending.windows[id] = m.pending.windows[id] || system
		}
		return
	}
	if only == nil {
		// A full reconciliation covers any deferred cause, keeping the
		// deferred running apps' changes.
		m.pending.addApps(apps)
		apps = m.pending.apps
		m.pending = pendingReconcile{}
	}
	all := seenWindows(m.pic)
	session, now := m.session(), m.now()
	fail := func(err error) { failures.fail(failf("reconcile (%s) failed: %v", cause, err)) }
	login, err := m.recordLogin(session, now, all)
	if err != nil {
		fail(err)
		return
	}
	if all, err = m.managedOnly(all); err != nil {
		fail(err)
		return
	}
	arr, err := m.st.Arrangement(displaySet(m.pic.spaces))
	if err != nil {
		fail(err)
		return
	}
	if err := m.st.SetSpaces(arr, m.pic.spaces); err != nil {
		fail(err)
		return
	}
	recorded, err := m.st.Recorded(arr, session)
	if err != nil {
		fail(err)
		return
	}
	// Binding weighs every unclaimed window, so a rival outside a narrowed
	// reconciliation still makes the evidence ambiguous.
	recorded, bound, err := m.rebind(arr, session, now, cause, login, recorded, all)
	if err != nil {
		fail(err)
		return
	}
	seen := all
	if only != nil {
		// A window bound here is compared here, whichever windows the
		// reconciliation runs for (DESIGN.md, Reconcile).
		want := maps.Clone(bound)
		if want == nil {
			want = make(map[uint32]bool, len(only))
		}
		for _, id := range only {
			want[id] = true
		}
		seen = nil
		for _, s := range all {
			if want[s.Binding] {
				seen = append(seen, s)
			}
		}
	}
	seen, marks := m.byKind(seen, recorded)
	restoreRecent := time.Since(m.restoreEnded) < m.restoreGrace
	sys := make(map[uint32]bool, len(seen))
	for _, s := range seen {
		if system || bound[s.Binding] || also[s.Binding] || (restoreRecent && m.lastRestore[s.Binding]) {
			sys[s.Binding] = true
		}
	}
	look := arrangement.Look{Arr: arr, Session: session, At: now, Cause: cause, Windows: seen, System: sys, Retry: only == nil && system,
		Apps: m.appsOf(cause, all, seen, apps), AppSystem: map[int]bool{}, AppChanged: map[int]bool{}, AppRestoreEnded: map[int]bool{}}
	maps.Copy(look.AppChanged, apps)
	appRecorded := make([]arrangement.AppRecorded, 0, len(look.Apps))
	for _, a := range look.Apps {
		r, err := m.st.AppTarget(a.App)
		if err != nil {
			fail(fmt.Errorf("hidden target of %s: %w", a.Name, err))
			return
		}
		appRecorded = append(appRecorded, r)
		if m.launchedHeld[a.PID] || login.appAtLogin(a.App, now) {
			look.AppSystem[a.PID] = true
		}
		if m.launched[a.PID] {
			look.AppChanged[a.PID] = true
		}
		if m.restoredApps[a.PID] {
			look.AppRestoreEnded[a.PID] = true
		}
	}
	ch := look.Reconcile(recorded)
	ch.Windows = append(marks, ch.Windows...)
	ch.Apps = look.ReconcileApps(appRecorded)
	saved, err := m.st.Spaces(arr)
	if err != nil {
		fail(err)
		return
	}
	resolved := layout.ResolveSpaces(saved, m.pic.displays)
	ch.FailUnorderable(func(d arrangement.Decision) bool { return m.orderable(d, resolved) })
	restores, appRestores := ch.Restores()
	// A title reaches the store only settled; binding and the published
	// decisions keep the title as read.
	settled := ch
	settled.Windows = m.settledDecisions(ch.Windows)
	if err := m.st.Record(settled); err != nil {
		fail(err)
		return
	}
	m.logins[session.Unix()].pending = false
	if login.compared == nil {
		login.compared = map[arrangement.App]bool{}
	}
	for _, a := range look.Apps {
		login.compared[a.App] = true
		delete(m.launched, a.PID)
		delete(m.launchedHeld, a.PID)
		delete(m.restoredApps, a.PID)
	}
	// Every window's settled title, not only the reconciled ones': a title
	// settled by a validation read has no event of its own to reconcile it.
	if err := m.st.RefreshTitles(session, m.settledSeen(all)); err != nil {
		failures.fail(failf("reconcile (%s): titles: %v", cause, err))
	}
	if len(ch.Windows)+len(ch.Apps) > 0 {
		m.b.Publish(TargetChanged{Stamp: event.Now(), Change: ch})
	}
	logDecisions(cause, ch.Windows)
	logAppDecisions(cause, ch.Apps)
	if len(restores)+len(appRestores) > 0 {
		m.hold.restoring = true
		m.restoring = m.restoring[:0]
		for _, d := range restores {
			m.restoring = append(m.restoring, d.Seen.Binding)
		}
		m.restoringApps = m.restoringApps[:0]
		for _, d := range appRestores {
			m.restoringApps = append(m.restoringApps, d.Seen.PID)
		}
		m.b.Publish(RestoreWanted{Stamp: event.Now(), Arr: arr, Current: m.pic.clone(), Spaces: saved, Decisions: restores, Apps: appRestores, AppWindows: m.appWindows(recorded)})
	}
}

// appWindows is the windows of each running app that a move by assignment
// would take along (DESIGN.md, Restore): every window Current holds for the
// process but those known to be not standard, by their settled kind or
// their record's mark, each with its space.
func (m *model) appWindows(recorded []arrangement.Recorded) appWindows {
	unkept := map[uint32]bool{}
	for _, r := range recorded {
		unkept[r.Binding] = r.Unkept
	}
	out := appWindows{}
	for _, w := range m.pic.windows {
		if unkept[w.ID] || m.pic.settledKind(w.ID) == kindNotStandard {
			continue
		}
		if out[w.OwnerPID] == nil {
			out[w.OwnerPID] = map[uint32]uint64{}
		}
		out[w.OwnerPID][w.ID], _ = m.pic.spaceOf(w.ID)
	}
	return out
}

// appsOf is the apps a reconciliation compares (DESIGN.md, Reconcile): the
// apps of the windows it keeps (seen) and the apps of the running apps given
// by pid, each as the running app that owns its windows in all, the managed
// windows in Current, with the hidden state Current holds for it. A running
// app with no window in all names no app, so a windowless process never
// moves an app's hidden target. An app whose running app Current does not
// hold is not compared, its hidden state unknown; nor is one whose windows
// two running apps own, which is reported as a failure.
func (m *model) appsOf(cause string, all, seen []arrangement.Seen, pids map[int]bool) []arrangement.AppSeen {
	want := map[arrangement.App]bool{}
	for _, s := range seen {
		want[s.App] = true
	}
	owners := map[arrangement.App][]int{}
	var order []arrangement.App
	for _, s := range all {
		if _, given := pids[s.PID]; given {
			want[s.App] = true
		}
		if _, listed := owners[s.App]; !listed {
			order = append(order, s.App)
		}
		if !slices.Contains(owners[s.App], s.PID) {
			owners[s.App] = append(owners[s.App], s.PID)
		}
	}
	var out []arrangement.AppSeen
	for _, a := range order {
		if !want[a] {
			continue
		}
		ps := owners[a]
		if len(ps) > 1 {
			failures.fail(failf("reconcile (%s): %s has running apps %v owning its windows; its hidden state is not compared", cause, a.Name, ps))
			continue
		}
		held, ok := m.pic.apps[ps[0]]
		if !ok {
			continue
		}
		out = append(out, arrangement.AppSeen{RunningApp: arrangement.RunningApp{App: a, PID: ps[0]}, Hidden: held.Hidden})
	}
	return out
}

// orderable reports whether the restorer can carry out a restore: a fullscreen
// window's display is one Current knows, for the restore to step it to the
// window's fullscreen space and take the window out of fullscreen, and the
// target is a space that resolves in Current, or fullscreen on a display
// that shows a user space for the window to be staged to.
func (m *model) orderable(d arrangement.Decision, resolved map[string]uint64) bool {
	if d.Seen.Fullscreen != "" {
		if _, present := m.pic.currentOf[d.Seen.Fullscreen]; !present {
			return false
		}
	}
	if d.Want.Fullscreen != "" {
		shown, present := m.pic.currentOf[d.Want.Fullscreen]
		_, user := m.pic.idToKey[shown]
		return present && user
	}
	_, ok := resolved[d.Want.Space]
	return ok
}

// rebind binds every seen window no record of this login session claims to the
// record it recreates, if the evidence is unambiguous. login is what the model
// knows of the login session, which sets each fresh window's new-window score:
// the fresh windows scored as at the login and the rest are bound apart, which
// pairs them as one call would, since binding pairs each app's windows on their
// own. It returns the records and the bindings it made; the caller treats those
// windows' changes as the system's. A record is a candidate once its id is
// absent from the whole window list. A record its app quit with, within 5
// minutes of the app's relaunch, gains the carry-over ratio.
func (m *model) rebind(arr int64, session, now time.Time, cause string, login *loginState, recorded []arrangement.Recorded, seen []arrangement.Seen) ([]arrangement.Recorded, map[uint32]bool, error) {
	claimed := make(map[uint32]bool, len(recorded))
	for _, r := range recorded {
		claimed[r.Binding] = true
	}
	var fresh []arrangement.Seen
	for _, s := range seen {
		if !claimed[s.Binding] {
			fresh = append(fresh, s)
		}
	}
	if len(fresh) == 0 {
		return recorded, nil, nil
	}
	stored, err := m.st.Stored(arr)
	if err != nil {
		return nil, nil, err
	}
	quitWith, err := m.st.QuitWithRelaunchedSince(session, now.Add(-store.PresentWithin))
	if err != nil {
		return nil, nil, err
	}
	for i := range stored {
		stored[i].Expected = quitWith[stored[i].Window]
	}
	live := make(map[uint32]bool, len(m.pic.all))
	for _, l := range m.pic.all {
		live[l.ID] = true
	}
	var atLogin, other []arrangement.Seen
	for _, s := range fresh {
		if login.atLogin(s.App, now) {
			atLogin = append(atLogin, s)
		} else {
			other = append(other, s)
		}
	}
	atLoginParams := arrangement.DefaultParams()
	atLoginParams.NewWindow = loginNewWindow
	pairs := arrangement.Bind(atLogin, stored, session.Unix(), live, atLoginParams)
	maps.Copy(pairs, arrangement.Bind(other, stored, session.Unix(), live, arrangement.DefaultParams()))
	if len(pairs) == 0 {
		return recorded, nil, nil
	}
	var bs []store.Bound
	var names []string
	for _, s := range fresh {
		if win, ok := pairs[s.Binding]; ok {
			bs = append(bs, store.Bound{Window: win, Seen: m.settledTitle(s)})
			t := s.Title
			if len(t) > 24 {
				t = t[:24]
			}
			names = append(names, s.Name+" | "+t)
		}
	}
	if err := m.st.Bind(arr, session, now, cause, bs); err != nil {
		return nil, nil, err
	}
	log.Printf("%s: bound %d of %d unclaimed window(s) to their records: %s", cause, len(bs), len(fresh), strings.Join(names, "; "))
	bound := make(map[uint32]bool, len(pairs))
	for wid := range pairs {
		bound[wid] = true
	}
	rs, err := m.st.Recorded(arr, session)
	return rs, bound, err
}

// recordLogin records the apps present at the login session: those with a
// window seen by a reconciliation within store.PresentWithin of the login's
// first reconciliation (DESIGN.md, App). It returns what the model knows of the
// login, holding the apps with a window at its first reconciliation. An agent
// restart within a login finds what the first run recorded, so it is not a
// login, and records nothing for it, not knowing when the login's first
// reconciliation ran. A store error leaves the login undetermined, for the next
// reconciliation to try again, and the login's first reconciliation stays
// pending until a reconciliation of the login completes.
func (m *model) recordLogin(session, now time.Time, all []arrangement.Seen) (*loginState, error) {
	l, known := m.logins[session.Unix()]
	if !known {
		isFirst, err := m.st.FirstReconcileOfLogin(session)
		if err != nil {
			return nil, fmt.Errorf("login: %w", err)
		}
		l = &loginState{}
		if isFirst {
			l.first, l.pending = now, true
		}
	}
	if within := !l.first.IsZero() && now.Sub(l.first) <= store.PresentWithin; l.pending || within {
		var apps []arrangement.App
		present := map[arrangement.App]bool{}
		for _, s := range all {
			if !present[s.App] {
				present[s.App] = true
				apps = append(apps, s.App)
			}
		}
		if l.pending {
			l.present = present
		}
		if within {
			if err := m.st.RecordLogin(session, apps); err != nil {
				return nil, fmt.Errorf("login: %w", err)
			}
		}
	}
	if !known {
		m.logins[session.Unix()] = l
	}
	return l, nil
}

// managedOnly drops the windows of unmanaged apps: listed in the config
// file, or present at fewer than two logins.
func (m *model) managedOnly(ws []arrangement.Seen) ([]arrangement.Seen, error) {
	known := map[arrangement.App]bool{}
	var out []arrangement.Seen
	for _, s := range ws {
		ok, seen := known[s.App]
		if !seen {
			var err error
			if ok, err = m.cfg.manages(m.st, s.App); err != nil {
				return nil, fmt.Errorf("managed %s: %w", s.Name, err)
			}
			known[s.App] = ok
		}
		if ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// byKind sorts a reconciliation's windows by kind (DESIGN.md, Window). It
// returns the windows to reconcile against their targets, and an Unkept
// decision for each window bound to an unmarked record whose settled kind is
// not standard, which marks the record. A window bound to a marked record is
// in neither, whatever its kind; a window with no record is reconciled only
// once its settled kind is standard; a window of unknown kind bound to an
// unmarked record is reconciled as before.
func (m *model) byKind(seen []arrangement.Seen, recorded []arrangement.Recorded) ([]arrangement.Seen, []arrangement.Decision) {
	byBinding := make(map[uint32]arrangement.Recorded, len(recorded))
	for _, r := range recorded {
		byBinding[r.Binding] = r
	}
	var keep []arrangement.Seen
	var marks []arrangement.Decision
	for _, s := range seen {
		r, bound := byBinding[s.Binding]
		k := m.pic.settledKind(s.Binding)
		switch {
		case bound && r.Unkept:
		case bound && k == kindNotStandard:
			marks = append(marks, arrangement.Decision{Kind: arrangement.Unkept, Window: r.Window, Seen: s})
		case bound || k == kindStandard:
			keep = append(keep, s)
		}
	}
	return keep, marks
}

// settledTitle is s with its settled title in Current, empty while none is:
// the title a record may keep.
func (m *model) settledTitle(s arrangement.Seen) arrangement.Seen {
	s.Title = m.pic.settledTitle(s.Binding)
	return s
}

// settledSeen is seen with settled titles.
func (m *model) settledSeen(seen []arrangement.Seen) []arrangement.Seen {
	out := make([]arrangement.Seen, len(seen))
	for i, s := range seen {
		out[i] = m.settledTitle(s)
	}
	return out
}

// settledDecisions is ds with settled titles.
func (m *model) settledDecisions(ds []arrangement.Decision) []arrangement.Decision {
	out := make([]arrangement.Decision, len(ds))
	for i, d := range ds {
		d.Seen = m.settledTitle(d.Seen)
		out[i] = d
	}
	return out
}
