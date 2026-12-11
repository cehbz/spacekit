package main

import (
	"context"
	"fmt"
	"log"
	"maps"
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
	restoring      []uint32 // the windows of the RestoreWanted in flight
	displaySettled time.Time
	grace          time.Duration   // after displays settle, window changes are the display change's
	lastRestore    map[uint32]bool // the windows of the restore that ended last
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
	first   time.Time
	pending bool
	present map[store.App]bool
}

// atLogin reports whether a fresh window of app a reconciled at now is scored
// at the login's new-window score (DESIGN.md, Binding): in the login's first
// reconciliation, and for an app with no window at it, within
// store.PresentWithin of it. An agent restarted within the login has no first
// reconciliation's time, so every app gets the other score.
func (l *loginState) atLogin(a store.App, now time.Time) bool {
	return l.pending || (!l.first.IsZero() && now.Sub(l.first) <= store.PresentWithin && !l.present[a])
}

// pendingReconcile is the reconciliations a hold deferred, per window so that
// each keeps its own cause.
type pendingReconcile struct {
	cause   string          // the last held cause; "" when nothing is pending
	all     bool            // a full reconciliation is pending
	system  bool            // ... and it has a system cause
	windows map[uint32]bool // narrowed reconciliations pending: window → its change has a system cause
}

// newModel subscribes at once.
func newModel(b *bus.Bus, st *store.Store, cfg config) *model {
	return &model{b: b, st: st, cfg: cfg, session: loginTime, now: time.Now, grace: displayGrace, restoreGrace: restoreGrace,
		logins: map[int64]*loginState{},
		sub: b.Subscribe("model", CurrentChanged{}, WindowQuiet{}, DisplayQuiet{}, DisplayBurstBegan{}, RestoreEnded{}, Tick{},
			event.SessionLocked{}, event.SessionUnlocked{}, event.ScreensSlept{}, event.ScreensWoke{},
			event.SystemSleeping{}, event.SystemWoke{}, event.PoweringOff{})}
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
			m.reconcile("startup", nil, false, nil)
		}
	case WindowQuiet:
		m.reconcile("window settled", []uint32{e.Window}, time.Since(m.displaySettled) < m.grace, nil)
	case DisplayQuiet:
		m.hold.display = false
		m.displaySettled = time.Now()
		m.reconcile("display settled", nil, true, nil)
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
		ids := m.restoring
		m.restoring = nil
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
		} else if len(ids) > 0 { // nil would reconcile all
			m.reconcile("restore ended", ids, true, nil)
		}
		m.release()
	case event.SessionLocked:
		m.hold.locked = true
	case event.SessionUnlocked:
		m.hold.locked = false
		m.release()
	case event.ScreensSlept, event.SystemSleeping:
		m.reconcile(event.Name(e), nil, false, nil)
		m.hold.asleep = true
	case event.ScreensWoke, event.SystemWoke:
		m.hold.asleep = false
		m.release()
	case event.PoweringOff:
		m.reconcile(event.Name(e), nil, false, nil)
		m.hold.poweringOff = true
		log.Printf("holding reconciliations until exit")
	}
}

// reconcileMarked reconciles, as the system's, the windows in Current that are
// marked dirty with no restore tried (the dirty command, undo): the explicit
// instruction to restore them. Nothing marked, nothing reconciled; an
// unmanaged app's marked window is left alone, as every reconciliation leaves
// it. A held model skips the tick: Current may show a display set mid-change,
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
	var ids []uint32
	for _, s := range managed {
		ids = append(ids, s.Binding)
	}
	if len(ids) > 0 {
		m.reconcile("tick", ids, true, nil)
	}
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
		m.reconcile(p.cause+" (held)", nil, p.system, p.windows)
		return
	}
	ids := make([]uint32, 0, len(p.windows))
	for id := range p.windows {
		ids = append(ids, id)
	}
	m.reconcile(p.cause+" (held)", ids, false, p.windows)
}

// reconcile compares Current's windows (only these ids when given) with Target
// and applies the outcome. system says the change behind this reconciliation is
// the system's (display change, restore); also names windows whose change is the
// system's; a window bound during it, or in a restore that ended within restoreGrace,
// is the system's in any case. A full reconciliation with a system cause is a
// display settle, live or released from a hold: a fresh cause, so a window
// whose restore failed is restored again. A held reconciliation is recorded per window,
// and a system cause is not made the user's by a later held one.
func (m *model) reconcile(cause string, only []uint32, system bool, also map[uint32]bool) {
	if m.held() {
		m.pending.cause = cause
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
		m.pending = pendingReconcile{} // a full reconciliation covers any deferred cause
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
	seen := all
	if only != nil {
		want := make(map[uint32]bool, len(only))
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
	seen, marks := m.byKind(seen, recorded)
	restoreRecent := time.Since(m.restoreEnded) < m.restoreGrace
	sys := make(map[uint32]bool, len(seen))
	for _, s := range seen {
		if system || bound[s.Binding] || also[s.Binding] || (restoreRecent && m.lastRestore[s.Binding]) {
			sys[s.Binding] = true
		}
	}
	ds := append(marks, arrangement.Reconcile(recorded, arrangement.Look{Windows: seen, System: sys, Retry: only == nil && system})...)
	saved, err := m.st.Spaces(arr)
	if err != nil {
		fail(err)
		return
	}
	resolved := layout.ResolveSpaces(saved, m.pic.displays)
	var restores []arrangement.Decision
	for i := range ds {
		d := &ds[i]
		if d.Kind != arrangement.Restore {
			continue
		}
		if !m.orderable(*d, resolved) {
			// nothing to order: a failed restore, so the mark records
			// an attempt and a user move adopts it
			d.Kind, d.Move, d.Resize = arrangement.Failed, false, false
			continue
		}
		if d.Move || d.Resize {
			restores = append(restores, *d)
		}
	}
	// A title reaches the store only settled; binding and the published
	// decisions keep the title as read.
	if err := m.st.Apply(arr, session, now, cause, m.settledDecisions(ds)); err != nil {
		fail(err)
		return
	}
	m.logins[session.Unix()].pending = false
	// Every window's settled title, not only the reconciled ones': a title
	// settled by a validation read has no event of its own to reconcile it.
	if err := m.st.RefreshTitles(session, m.settledSeen(all)); err != nil {
		failures.fail(failf("reconcile (%s): titles: %v", cause, err))
	}
	if len(ds) > 0 {
		m.b.Publish(TargetChanged{Stamp: event.Now(), Cause: cause, Decisions: ds})
	}
	logDecisions(cause, ds)
	if len(restores) > 0 {
		m.hold.restoring = true
		m.restoring = m.restoring[:0]
		for _, d := range restores {
			m.restoring = append(m.restoring, d.Seen.Binding)
		}
		m.b.Publish(RestoreWanted{Stamp: event.Now(), Arr: arr, Current: m.pic.clone(), Spaces: saved, Decisions: restores})
	}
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
// absent from the whole window list.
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
	live := make(map[uint32]bool, len(m.pic.all))
	for _, l := range m.pic.all {
		live[l.ID] = true
	}
	var atLogin, other []arrangement.Seen
	for _, s := range fresh {
		if login.atLogin(store.App{Bundle: s.Bundle, Name: s.App}, now) {
			atLogin = append(atLogin, s)
		} else {
			other = append(other, s)
		}
	}
	pairs := arrangement.Bind(atLogin, stored, session.Unix(), true, live, arrangement.DefaultParams())
	maps.Copy(pairs, arrangement.Bind(other, stored, session.Unix(), false, live, arrangement.DefaultParams()))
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
			names = append(names, s.App+" | "+t)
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
		var apps []store.App
		present := map[store.App]bool{}
		for _, s := range all {
			a := store.App{Bundle: s.Bundle, Name: s.App}
			if !present[a] {
				present[a] = true
				apps = append(apps, a)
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
	known := map[store.App]bool{}
	var out []arrangement.Seen
	for _, s := range ws {
		a := store.App{Bundle: s.Bundle, Name: s.App}
		ok, seen := known[a]
		if !seen {
			var err error
			if ok, err = m.cfg.manages(m.st, a); err != nil {
				return nil, fmt.Errorf("managed %s: %w", a.Name, err)
			}
			known[a] = ok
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
