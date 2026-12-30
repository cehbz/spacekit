package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
	"github.com/cehbz/spacekit/internal/store"
)

// tempStore is a temporary store in which every app the fixtures use is
// managed.
func tempStore(t *testing.T) *store.Store {
	st := bareStore(t)
	manage(t, st, fixtureApps...)
	return st
}

// bareStore is a temporary store with no logins recorded: every app is new.
func bareStore(t *testing.T) *store.Store {
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// fixtureApps are the apps of the fixtures' windows.
var fixtureApps = []arrangement.App{
	{Name: "A"}, {Bundle: "b.app", Name: "B"}, {Name: "C"}, {Bundle: "t.app", Name: "T"},
	{Bundle: "com.google.Chrome", Name: "Google Chrome"}, {Bundle: "jp.naver.line.mac", Name: "LINE"},
}

// manage records two logins, before any the tests run, for each app: they
// are managed.
func manage(t *testing.T, st *store.Store, apps ...arrangement.App) {
	t.Helper()
	for _, day := range []int{1, 2} {
		if err := st.RecordLogin(time.Date(2026, 11, day, 7, 0, 0, 0, time.UTC), apps); err != nil {
			t.Fatal(err)
		}
	}
}

// twoWindows: window 1 on the shown space s1, window 2 on hidden s2.
func twoWindows() *snapshot {
	p := testPicture()
	p.windows = append(p.windows, layout.LiveWindow{ID: 2, OwnerPID: 11, OwnerName: "B", BundleID: "b.app", Title: "two", Frame: layout.Rect{X: 10, Y: 10, W: 200, H: 200}})
	p.winSpace[2] = 200
	p.all = append(p.all, layout.ListedWindow{ID: 2, OwnerName: "B", Title: "two"})
	return p
}

func startModelWith(t *testing.T, st *store.Store, grace time.Duration) (*bus.Bus, *bus.Subscription) {
	return startModelGraces(t, st, grace, restoreGrace)
}

func startModelGraces(t *testing.T, st *store.Store, grace, pg time.Duration) (*bus.Bus, *bus.Subscription) {
	b := bus.New()
	out := b.Subscribe("t", TargetChanged{}, RestoreWanted{})
	m := newModel(b, st, defaultConfig())
	m.grace, m.restoreGrace = grace, pg
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.run(ctx)
	return b, out
}

func startModel(t *testing.T) (*bus.Bus, *bus.Subscription) {
	return startModelWith(t, tempStore(t), displayGrace)
}

// current is p as the screen publishes it, a copy in which every window
// whose settled kind p does not give is settled standard: the fixtures'
// windows are standard windows. withKind gives a window another kind.
func current(p *snapshot) CurrentChanged {
	c := p.clone()
	for _, w := range c.windows {
		if _, given := c.kinds[w.ID]; !given {
			c.kinds[w.ID] = kindStandard
		}
	}
	return CurrentChanged{Stamp: event.Now(), Current: c}
}

// withKind gives windows wids the settled kind k in p, which current
// otherwise settles as standard.
func withKind(p *snapshot, k windowKind, wids ...uint32) *snapshot {
	if p.kinds == nil {
		p.kinds = map[uint32]windowKind{}
	}
	for _, wid := range wids {
		p.kinds[wid] = k
	}
	return p
}

// decisionsOf collects decisions from TargetChanged events until n are seen.
func decisionsOf(t *testing.T, out *bus.Subscription, n int) []arrangement.Decision {
	t.Helper()
	var ds []arrangement.Decision
	deadline := time.After(2 * time.Second)
	for len(ds) < n {
		select {
		case e := <-out.C():
			if tc, ok := e.(TargetChanged); ok {
				ds = append(ds, tc.Windows...)
			}
		case <-deadline:
			t.Fatalf("got %d of %d decisions", len(ds), n)
		}
	}
	return ds
}

// settleTitles publishes p with windows wids' titles settled, as Current
// does once two reads agree, and waits until their records in the login
// session begun at session hold those titles: a record keeps only a settled
// title.
func settleTitles(t *testing.T, b *bus.Bus, st *store.Store, session time.Time, p *snapshot, wids ...uint32) {
	t.Helper()
	want := map[uint32]string{}
	for _, l := range p.windows {
		want[l.ID] = l.Title
	}
	settled := p.clone()
	for _, wid := range wids {
		settled.settled[wid] = want[wid]
	}
	b.Publish(current(settled))
	for _, wid := range wids {
		b.Publish(WindowQuiet{Stamp: event.Now(), Window: wid})
	}
	deadline := time.Now().Add(2 * time.Second)
	for _, wid := range wids {
		for {
			win, err := st.WindowByBinding(session, wid)
			if err != nil {
				t.Fatal(err)
			}
			if win != 0 {
				r, err := st.Window(win)
				if err != nil {
					t.Fatal(err)
				}
				if r.Title == want[wid] {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("window %d's record never took its title %q", wid, want[wid])
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestModelStartupAdoptsCurrent(t *testing.T) {
	b, out := startModel(t)
	b.Publish(current(twoWindows()))
	for _, d := range decisionsOf(t, out, 2) {
		if d.Kind != arrangement.Adopt {
			t.Fatalf("startup decision %v, want adopt", d.Kind)
		}
	}
}

func TestModelWindowQuietReconcilesThatWindowOnly(t *testing.T) {
	b, out := startModel(t)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	moved := twoWindows()
	moved.windows[0].Frame.X = 400 // window 1, shown: the user's
	moved.windows[1].Frame.X = 400 // window 2 too, but nobody asked about it
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	ds := decisionsOf(t, out, 1)
	if d := ds[0]; d.Kind != arrangement.Adopt || d.Seen.Binding != 1 || d.Seen.Frame.X != 400 {
		t.Fatalf("decision %+v", d)
	}
	expectNone(t, out, 100*time.Millisecond)
}

func TestModelDisplaySettledRestoresAWindowOffTarget(t *testing.T) {
	b, out := startModel(t)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	shrunk := twoWindows()
	shrunk.windows[1].Frame = layout.Rect{X: 10, Y: 10, W: 100, H: 100}
	b.Publish(current(shrunk))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	deadline := time.After(2 * time.Second)
	for {
		select {
		case e := <-out.C():
			if pw, ok := e.(RestoreWanted); ok {
				if len(pw.Decisions) != 1 || pw.Decisions[0].Seen.Binding != 2 || !pw.Decisions[0].Resize {
					t.Fatalf("restore wanted %+v", pw.Decisions)
				}
				if pw.Current == nil || len(pw.Spaces) != 2 {
					t.Fatalf("request carries Current %v and %d spaces", pw.Current != nil, len(pw.Spaces))
				}
				return
			}
		case <-deadline:
			t.Fatal("no RestoreWanted")
		}
	}
}

func TestModelFailedRestoreLeavesTarget(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	shrunk := twoWindows()
	shrunk.windows[1].Frame = layout.Rect{X: 10, Y: 10, W: 100, H: 100}
	b.Publish(current(shrunk))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	decisionsOf(t, out, 2)                      // dirty, restore
	b.Publish(RestoreEnded{Stamp: event.Now()}) // the restore did not take: Current unchanged
	ds := decisionsOf(t, out, 1)
	if d := ds[0]; d.Kind != arrangement.Failed || d.Seen.Binding != 2 || d.Want.Frame != (layout.Rect{X: 10, Y: 10, W: 200, H: 200}) {
		t.Fatalf("after an unconfirmed restore: %+v, want a failed restore naming the target", d)
	}
	arr, err := st.Arrangement(displaySet(shrunk.spaces))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := st.Recorded(arr, loginTime())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Binding == 2 && (r.Frame != (layout.Rect{X: 10, Y: 10, W: 200, H: 200}) || !r.Dirty) {
			t.Fatalf("window 2 record %+v; want the target unchanged and still dirty", r)
		}
	}
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2}) // still off target inside the grace period: reported again, no second restore
	ds = decisionsOf(t, out, 1)
	if d := ds[0]; d.Kind != arrangement.Failed || d.Move || d.Resize {
		t.Fatalf("second settle of a failed window: %+v, want a failed restore ordering nothing", d)
	}
	expectNone(t, out, 100*time.Millisecond) // in particular no RestoreWanted
}

func TestModelWindowSettledInsideDisplayGraceIsRestored(t *testing.T) {
	b, out := startModel(t)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	moved := twoWindows()
	moved.windows[1].Frame.X = 400 // a late move by the window server or the app, hidden window 2
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	ds := decisionsOf(t, out, 2)
	if ds[0].Kind != arrangement.Dirty || ds[1].Kind != arrangement.Restore || ds[1].Seen.Binding != 2 {
		t.Fatalf("inside the grace period: %v, want dirty and restored for window 2", kindsOf(ds))
	}
}

func TestModelWindowSettledAfterDisplayGraceMovesTheTarget(t *testing.T) {
	b, out := startModelWith(t, tempStore(t), 0)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	moved := twoWindows()
	moved.windows[1].Frame.X = 400
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	ds := decisionsOf(t, out, 1)
	if ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 2 || ds[0].Seen.Frame.X != 400 {
		t.Fatalf("after the grace period: %+v, want the target to follow window 2", ds[0])
	}
}

func TestModelAgentRestartTreatsDifferencesAsTheUsers(t *testing.T) {
	st := tempStore(t)
	b1, out1 := startModelWith(t, st, displayGrace)
	b1.Publish(current(twoWindows()))
	decisionsOf(t, out1, 2)
	b1.Close()
	moved := twoWindows()
	moved.windows[1].Frame.X = 400 // hidden window 2 moved while the agent was down
	b2, out2 := startModelWith(t, st, displayGrace)
	b2.Publish(current(moved))
	ds := decisionsOf(t, out2, 1)
	if ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 2 {
		t.Fatalf("restart: %+v, want the target to follow window 2", ds[0])
	}
	expectNone(t, out2, 100*time.Millisecond)
}

// failedRestoreOfWindow2 runs a display change that shrinks hidden window 2 and
// a restore that does not take; it returns the shrunk picture. Window 2's target
// is its original 200x200 frame.
func failedRestoreOfWindow2(t *testing.T, b *bus.Bus, out *bus.Subscription) *snapshot {
	t.Helper()
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	shrunk := twoWindows()
	shrunk.windows[1].Frame = layout.Rect{X: 10, Y: 10, W: 100, H: 100}
	b.Publish(current(shrunk))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	decisionsOf(t, out, 2) // dirty, restore
	return shrunk
}

// window2Target asserts window 2's stored target is its original frame and
// it is still dirty.
func window2Target(t *testing.T, st *store.Store, p *snapshot) {
	t.Helper()
	arr, err := st.Arrangement(displaySet(p.spaces))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := st.Recorded(arr, loginTime())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Binding == 2 && (r.Frame != (layout.Rect{X: 10, Y: 10, W: 200, H: 200}) || !r.Dirty) {
			t.Fatalf("window 2 record %+v; want the target unchanged and still dirty", r)
		}
	}
}

// A user settle held by a restore does not make the restore's own window the user's
// when the hold releases.
func TestModelHeldUserSettleDuringRestoreDoesNotAdoptTheFailedRestore(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, 0)
	shrunk := failedRestoreOfWindow2(t, b, out)
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1}) // held by the restore; window 1 unchanged
	b.Publish(RestoreEnded{Stamp: event.Now()})           // the restore did not take
	ds := decisionsOf(t, out, 1)
	if d := ds[0]; len(ds) != 1 || d.Kind != arrangement.Failed || d.Seen.Binding != 2 || d.Want.Frame != (layout.Rect{X: 10, Y: 10, W: 200, H: 200}) {
		t.Fatalf("release after the restore: %+v, want only a failed restore for window 2", ds)
	}
	expectNone(t, out, 100*time.Millisecond)
	window2Target(t, st, shrunk)
}

// The settle that trails a restore's own moves is the restore's while restoreGrace runs;
// with no restore grace the same settle finds the window where the restore left it and
// decides nothing.
func TestModelTrailingSettleAfterRestoreIsTheRestores(t *testing.T) {
	for _, c := range []struct {
		name     string
		pg       time.Duration
		reported bool // the failed restore is reported again
	}{
		{"inside restore grace", time.Hour, true},
		{"no restore grace", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := tempStore(t)
			b, out := startModelGraces(t, st, 0, c.pg)
			shrunk := failedRestoreOfWindow2(t, b, out)
			b.Publish(RestoreEnded{Stamp: event.Now()})
			if d := decisionsOf(t, out, 1)[0]; d.Kind != arrangement.Failed {
				t.Fatalf("restore ended: %+v, want a failed restore", d)
			}
			b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
			if c.reported {
				d := decisionsOf(t, out, 1)[0]
				if d.Kind != arrangement.Failed || d.Seen.Binding != 2 || d.Move || d.Resize {
					t.Fatalf("trailing settle: %+v, want a failed restore ordering nothing", d)
				}
			}
			expectNone(t, out, 100*time.Millisecond) // in particular no RestoreWanted
			window2Target(t, st, shrunk)
		})
	}
}

// A failed restore does not change the window's target: a later settle that finds the
// window where the failed restore left it, such as its kind settling, is no move of the
// user's. The target follows the window once the user moves it.
func TestModelFailedRestoreKeepsTheTargetUntilTheUserMovesTheWindow(t *testing.T) {
	st := tempStore(t)
	b, out := startModelGraces(t, st, 0, 0)
	shrunk := failedRestoreOfWindow2(t, b, out)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // the restore did not take: Current unchanged
	if d := decisionsOf(t, out, 1)[0]; d.Kind != arrangement.Failed {
		t.Fatalf("restore ended: %+v, want a failed restore", d)
	}
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2}) // past every grace, the window unmoved
	expectNone(t, out, 100*time.Millisecond)
	window2Target(t, st, shrunk)

	moved := twoWindows()
	moved.windows[1].Frame = layout.Rect{X: 400, Y: 10, W: 100, H: 100}
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	if d := decisionsOf(t, out, 1)[0]; d.Kind != arrangement.Adopt || d.Seen.Binding != 2 || d.Seen.Frame.X != 400 {
		t.Fatalf("after the user moved the window: %+v, want its target to follow it", d)
	}
}

// A lock that begins during a restore and outlasts restoreGrace: the release reconciles
// each pending window by its own cause, the restore's window as the restore's and the
// user's settle as the user's.
func TestModelLockDuringRestoreOutlastingRestoreGraceKeepsTheFailedRestore(t *testing.T) {
	st := tempStore(t)
	b, out := startModelGraces(t, st, 0, 50*time.Millisecond)
	shrunk := failedRestoreOfWindow2(t, b, out)
	b.Publish(event.SessionLocked{Stamp: event.Now()})
	moved := twoWindows()
	moved.windows[1].Frame = shrunk.windows[1].Frame
	moved.windows[0].Frame.X = 400
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1}) // held
	b.Publish(RestoreEnded{Stamp: event.Now()})           // the restore did not take
	time.Sleep(150 * time.Millisecond)
	b.Publish(event.SessionUnlocked{Stamp: event.Now()})
	ds := decisionsOf(t, out, 2)
	byWindow := map[uint32]arrangement.Decision{}
	for _, d := range ds {
		byWindow[d.Seen.Binding] = d
	}
	one, two := byWindow[1], byWindow[2]
	if len(ds) != 2 || one.Kind != arrangement.Adopt || one.Seen.Frame.X != 400 ||
		two.Kind != arrangement.Failed || two.Want.Frame != (layout.Rect{X: 10, Y: 10, W: 200, H: 200}) {
		t.Fatalf("release after the lock: %+v, want adopt for window 1 and a failed restore for window 2", ds)
	}
	expectNone(t, out, 100*time.Millisecond) // in particular no RestoreWanted
	window2Target(t, st, shrunk)
}

// A restore that ends inside a hold with nothing else pending reconciles only the
// restore's windows when the hold ends.
func TestModelRestoreEndedHeldWithNothingPendingReconcilesOnlyTheRestoresWindows(t *testing.T) {
	b, out := startModelWith(t, tempStore(t), 0)
	shrunk := failedRestoreOfWindow2(t, b, out)
	b.Publish(event.SessionLocked{Stamp: event.Now()})
	moved := twoWindows()
	moved.windows[1].Frame = shrunk.windows[1].Frame
	moved.windows[0].Frame.X = 400 // nothing settles window 1
	b.Publish(current(moved))
	b.Publish(RestoreEnded{Stamp: event.Now()}) // held; the restore did not take
	b.Publish(event.SessionUnlocked{Stamp: event.Now()})
	ds := decisionsOf(t, out, 1)
	if len(ds) != 1 || ds[0].Kind != arrangement.Failed || ds[0].Seen.Binding != 2 {
		t.Fatalf("release after the lock: %+v, want only a failed restore for window 2", ds)
	}
	expectNone(t, out, 100*time.Millisecond)
}

// A display change held by sleep stays the system's when a user settle is
// held after it.
func TestModelHeldSystemReconcileSurvivesALaterHeldUserSettle(t *testing.T) {
	b, out := startModelWith(t, tempStore(t), 0)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	b.Publish(event.ScreensSlept{Stamp: event.Now()})
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	shrunk := twoWindows()
	shrunk.windows[1].Frame = layout.Rect{X: 10, Y: 10, W: 100, H: 100}
	b.Publish(current(shrunk))
	b.Publish(DisplayQuiet{Stamp: event.Now()}) // held by sleep
	moved := twoWindows()
	moved.windows[1].Frame = shrunk.windows[1].Frame
	moved.windows[0].Frame.X = 400
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1}) // held by sleep
	b.Publish(event.ScreensWoke{Stamp: event.Now()})
	tc := expectEvent(t, out, TargetChanged{}, 2*time.Second).(TargetChanged)
	var two []arrangement.Kind
	for _, d := range tc.Windows {
		if d.Seen.Binding == 2 {
			two = append(two, d.Kind)
		}
	}
	if len(two) != 2 || two[0] != arrangement.Dirty || two[1] != arrangement.Restore {
		t.Fatalf("release after sleep: %+v, want dirty and restored for window 2", tc.Windows)
	}
}

func kindsOf(ds []arrangement.Decision) []arrangement.Kind {
	out := make([]arrangement.Kind, len(ds))
	for i, d := range ds {
		out[i] = d.Kind
	}
	return out
}

// A login session: the same windows under new ids, in a fresh login session
// the store has no bindings for. Window 2 comes back as 12 with its title, at
// the wrong frame and space; window 1 as 11 with its frame, on the wrong
// space; 13 is new.
// A reappearance is a system cause: the bound windows are restored.
func TestModelLoginBindsByEvidenceAndRestores(t *testing.T) {
	st := tempStore(t)
	b := bus.New()
	out := b.Subscribe("t", TargetChanged{}, RestoreWanted{})
	m := newModel(b, st, defaultConfig())
	m.session = func() time.Time { return time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC) }
	m.now = (&testClock{at: m.session().Add(time.Minute)}).now
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.run(ctx)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	settleTitles(t, b, st, m.session(), twoWindows(), 1, 2)
	cancel()

	m2 := newModel(b, st, defaultConfig())
	m2.session = func() time.Time { return time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC) }
	m2.now = (&testClock{at: m2.session().Add(time.Minute)}).now
	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	go m2.run(ctx2)
	after := twoWindows()
	after.windows[0] = layout.LiveWindow{ID: 11, OwnerPID: 20, OwnerName: "A", Title: "renamed", Frame: layout.Rect{X: 0, Y: 0, W: 100, H: 100}}
	after.windows[1] = layout.LiveWindow{ID: 12, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "two", Frame: layout.Rect{X: 300, Y: 300, W: 50, H: 50}}
	after.windows = append(after.windows, layout.LiveWindow{ID: 13, OwnerPID: 22, OwnerName: "C", Title: "new", Frame: layout.Rect{X: 5, Y: 5, W: 60, H: 60}})
	after.winSpace = map[uint32]uint64{11: 200, 12: 100, 13: 100} // 11 keeps its frame but is on the wrong space
	after.all = []layout.ListedWindow{{ID: 11, OwnerName: "A"}, {ID: 12, OwnerName: "B"}, {ID: 13, OwnerName: "C"}}
	b.Publish(current(launchedAt(after, m2.session().Add(30*time.Second))))
	kinds := map[uint32][]arrangement.Kind{}
	var restore *RestoreWanted
	deadline := time.After(2 * time.Second)
	for restore == nil {
		select {
		case e := <-out.C():
			switch e := e.(type) {
			case TargetChanged:
				for _, d := range e.Windows {
					kinds[d.Seen.Binding] = append(kinds[d.Seen.Binding], d.Kind)
				}
			case RestoreWanted:
				p := e
				restore = &p
			}
		case <-deadline:
			t.Fatalf("no RestoreWanted; decisions %v", kinds)
		}
	}
	if ks := kinds[13]; len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("unknown window 13 %v, want adopt", ks)
	}
	for _, wid := range []uint32{11, 12} { // binding marks them dirty: the reconciliation restores them
		if ks := kinds[wid]; len(ks) != 1 || ks[0] != arrangement.Restore {
			t.Fatalf("bound window %d %v, want restore", wid, ks)
		}
	}
	wanted := map[uint32]bool{}
	for _, d := range restore.Decisions {
		wanted[d.Seen.Binding] = true
	}
	if !wanted[12] || !wanted[11] || wanted[13] {
		t.Fatalf("restore wanted for %v; want 11 (frame evidence) and 12 (title evidence)", wanted)
	}
	for _, d := range restore.Decisions {
		switch d.Seen.Binding {
		case 12:
			if !d.Resize || !d.Move {
				t.Fatalf("window 12: %+v, want move and resize", d)
			}
		case 11:
			if !d.Move || d.Resize {
				t.Fatalf("window 11: %+v, want move only", d)
			}
		}
	}
}

// A display run holds reconciliations, and the reconciliation when displays settle restores
// a shown window the window server moved, which a reconciliation with no system
// cause would adopt.
func TestModelDisplayRunHoldsThenRestoresShownWindow(t *testing.T) {
	b, out := startModel(t)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	moved := twoWindows()
	moved.windows[0].Frame.X = 400 // window 1, on the shown space
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	expectNone(t, out, 100*time.Millisecond) // held by the display run
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	tc := expectEvent(t, out, TargetChanged{}, 2*time.Second).(TargetChanged)
	if ks := kindsOf(tc.Windows); len(ks) != 2 || ks[0] != arrangement.Dirty || ks[1] != arrangement.Restore || tc.Windows[1].Seen.Binding != 1 {
		t.Fatalf("after a display run: %+v, want dirty and restored for window 1", tc.Windows)
	}
	pw := expectEvent(t, out, RestoreWanted{}, 2*time.Second).(RestoreWanted)
	if len(pw.Decisions) != 1 || pw.Decisions[0].Seen.Binding != 1 {
		t.Fatalf("restore wanted %+v, want window 1", pw.Decisions)
	}
}

// A cause deferred before the first Current is not reconciled later.
func TestModelStartupDropsEarlierCause(t *testing.T) {
	b, out := startModel(t)
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1}) // no Current yet: held
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	moved := twoWindows()
	moved.windows[0].Frame.X = 400
	b.Publish(current(moved))
	b.Publish(RestoreEnded{Stamp: event.Now()}) // nothing was restored: no reconciliation, only a release
	expectNone(t, out, 100*time.Millisecond)
}

// restartModel runs a model on st for the login session begun at that day of
// November 2026, on its own bus, with the default config.
func restartModel(t *testing.T, st *store.Store, day int) (*bus.Bus, *bus.Subscription) {
	return restartModelWith(t, st, day, defaultConfig())
}

// restartModelWith is restartModel with the config cfg.
func restartModelWith(t *testing.T, st *store.Store, day int, cfg config) (*bus.Bus, *bus.Subscription) {
	return restartModelAt(t, st, day, cfg, time.Now)
}

// restartModelAt is restartModelWith with reconciliations timed by now.
func restartModelAt(t *testing.T, st *store.Store, day int, cfg config, now func() time.Time) (*bus.Bus, *bus.Subscription) {
	b := bus.New()
	out := b.Subscribe("t", TargetChanged{}, RestoreWanted{})
	m := newModel(b, st, cfg)
	m.session = func() time.Time { return time.Date(2026, 11, day, 7, 0, 0, 0, time.UTC) }
	m.now = now
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.run(ctx)
	return b, out
}

// A settled window binds by the evidence of every unclaimed window: a rival of
// the same app and title makes the binding ambiguous.
func TestModelWindowQuietBindsAgainstRivals(t *testing.T) {
	for _, c := range []struct {
		name  string
		rival bool
		want  arrangement.Kind
	}{
		{"rival present", true, arrangement.Adopt},
		{"no rival", false, arrangement.Restore},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := tempStore(t)
			b1, out1 := restartModel(t, st, 7)
			b1.Publish(current(twoWindows())) // records window 2: B | two on s2
			decisionsOf(t, out1, 2)
			settleTitles(t, b1, st, time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC), twoWindows(), 2)

			b, out := restartModel(t, st, 8)
			empty := testPicture()
			empty.windows, empty.winSpace, empty.all = nil, map[uint32]uint64{}, nil
			b.Publish(current(empty))
			after := testPicture()
			after.windows = []layout.LiveWindow{{ID: 12, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "two", Frame: layout.Rect{X: 300, Y: 300, W: 200, H: 200}}}
			after.winSpace = map[uint32]uint64{12: 100}
			after.all = []layout.ListedWindow{{ID: 12, OwnerName: "B"}}
			if c.rival {
				after.windows = append(after.windows, layout.LiveWindow{ID: 14, OwnerPID: 22, OwnerName: "B", BundleID: "b.app", Title: "two", Frame: layout.Rect{X: 300, Y: 300, W: 200, H: 200}})
				after.winSpace[14] = 100
				after.all = append(after.all, layout.ListedWindow{ID: 14, OwnerName: "B"})
			}
			b.Publish(current(after))
			b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
			ds := decisionsOf(t, out, 1)
			if len(ds) != 1 || ds[0].Seen.Binding != 12 || ds[0].Kind != c.want {
				t.Fatalf("decisions %+v, want %v for window 12", ds, c.want)
			}
		})
	}
}

// A window bound in a reconciliation that runs for another window is
// reconciled in it: off its target, it is restored there, not left for the
// minute tick.
func TestModelAWindowBoundInAnotherWindowsReconciliationIsRestoredInIt(t *testing.T) {
	st := tempStore(t)
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(twoWindows())) // records window 1: A | one on s1, window 2: B | two on s2
	decisionsOf(t, out1, 2)
	settleTitles(t, b1, st, time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC), twoWindows(), 1, 2)

	b, out := restartModel(t, st, 8)
	empty := testPicture()
	empty.windows, empty.winSpace, empty.all = nil, map[uint32]uint64{}, nil
	b.Publish(current(empty))
	after := testPicture()
	after.windows = []layout.LiveWindow{
		{ID: 12, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "two", Frame: layout.Rect{X: 300, Y: 300, W: 200, H: 200}},
		{ID: 11, OwnerPID: 20, OwnerName: "A", Title: "one", Frame: layout.Rect{X: 0, Y: 0, W: 100, H: 100}},
	}
	after.winSpace = map[uint32]uint64{11: 100, 12: 100}
	after.all = []layout.ListedWindow{{ID: 12, OwnerName: "B"}, {ID: 11, OwnerName: "A"}}
	b.Publish(current(after))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 11})
	ds := decisionsOf(t, out, 1)
	for _, d := range ds {
		if d.Seen.Binding == 12 && d.Kind == arrangement.Restore {
			return
		}
	}
	t.Fatalf("decisions %+v, want window 12 restored in window 11's reconciliation", ds)
}

// Settled displays with every window at its target reconcile nothing; the
// display hold has ended, so a later settle is reconciled.
func TestModelDisplaySettledWithEverythingInPlaceReconcilesNothing(t *testing.T) {
	b, out := startModel(t)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	expectNone(t, out, 200*time.Millisecond)
	moved := twoWindows()
	moved.windows[0].Frame.X = 400
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	if ds := decisionsOf(t, out, 1); ds[0].Seen.Binding != 1 {
		t.Fatalf("after displays settled: %+v, want window 1 reconciled", ds[0])
	}
}

// dualPicture is testPicture with a second display D2 showing space s9, and
// window 2 (Chrome "autobrr") on it.
func dualPicture() *snapshot {
	p := testPicture()
	p.spaces = append(p.spaces, layout.SavedSpace{UUID: "s9", DisplayUUID: "D2"})
	p.displays = append(p.displays, layout.CurrentDisplay{UUID: "D2", Spaces: []layout.CurrentSpace{{ID: 900, UUID: "s9"}}})
	p.idToKey[900] = "s9"
	p.current[900] = true
	p.currentOf["D2"] = 900
	p.windows = append(p.windows, layout.LiveWindow{ID: 2, OwnerPID: 11, OwnerName: "Google Chrome", BundleID: "com.google.Chrome", Title: "autobrr", Frame: dualFrame})
	p.winSpace[2] = 900
	p.all = append(p.all, layout.ListedWindow{ID: 2, OwnerName: "Google Chrome", Title: "autobrr"})
	return p
}

var (
	dualFrame   = layout.Rect{X: 1300, Y: 30, W: 1200, H: 1400}
	laptopFrame = layout.Rect{X: 100, Y: 60, W: 900, H: 700}
)

func chromeWindow(wid uint32, f layout.Rect) layout.LiveWindow {
	return layout.LiveWindow{ID: wid, OwnerPID: 30, OwnerName: "Google Chrome", BundleID: "com.google.Chrome", Title: "autobrr", Frame: f}
}

func mustArr(t *testing.T, st *store.Store, set string) int64 {
	t.Helper()
	arr, err := st.Arrangement(set)
	if err != nil {
		t.Fatal(err)
	}
	return arr
}

// Login session 1 with two displays adopts Chrome on D2. Login session 2 on
// the laptop alone restores Chrome under a new id at the laptop's default
// frame: it binds to its record (the same window row) and takes a laptop
// placement. D2 returning then restores it at the recorded dual frame.
func TestModelLaptopLoginBindsDualOnlyRecordAndDualReturnRestoresIt(t *testing.T) {
	st := tempStore(t)
	b := bus.New()
	out := b.Subscribe("t", TargetChanged{}, RestoreWanted{})
	m := newModel(b, st, defaultConfig())
	m.session = func() time.Time { return time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC) }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.run(ctx)
	b.Publish(current(dualPicture()))
	decisionsOf(t, out, 2) // startup adopts windows 1 and 2
	settleTitles(t, b, st, m.session(), dualPicture(), 2)
	cancel()
	var chrome int64
	rs, err := st.Recorded(mustArr(t, st, "D1,D2"), m.session())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Binding == 2 {
			chrome = r.Window
		}
	}
	if chrome == 0 {
		t.Fatal("Chrome has no record after login session 1")
	}

	m2 := newModel(b, st, defaultConfig())
	m2.session = func() time.Time { return time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC) }
	ctx2, cancel2 := context.WithCancel(context.Background())
	t.Cleanup(cancel2)
	go m2.run(ctx2)
	air := testPicture() // D1 only
	air.windows = append(air.windows, chromeWindow(22, laptopFrame))
	air.winSpace[22] = 100
	air.all = append(air.all, layout.ListedWindow{ID: 22, OwnerName: "Google Chrome", Title: "autobrr"})
	b.Publish(current(air))
	ds := decisionsOf(t, out, 1)
	var bound bool
	for _, d := range ds {
		if d.Seen.Binding == 22 {
			bound = d.Kind == arrangement.Adopt && d.Window == chrome
		}
	}
	if !bound {
		t.Fatalf("laptop login session: decisions %+v; want Chrome adopted onto window %d", ds, chrome)
	}
	rs, _ = st.Recorded(mustArr(t, st, "D1"), m2.session())
	var placed bool
	for _, r := range rs {
		if r.Binding == 22 {
			placed = r.Window == chrome && r.Placed && r.Space == "s1" && r.Frame == laptopFrame
		}
	}
	if !placed {
		t.Fatalf("laptop records %+v; want Chrome's row placed at the laptop frame on s1", rs)
	}

	// D2 returns: Chrome is back on s9 but still at the laptop frame.
	dual := dualPicture()
	dual.windows[1] = chromeWindow(22, laptopFrame)
	delete(dual.winSpace, 2)
	dual.winSpace[22] = 900
	dual.all = []layout.ListedWindow{{ID: 1, OwnerName: "A", Title: "one"}, {ID: 22, OwnerName: "Google Chrome", Title: "autobrr"}}
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(current(dual))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	deadline := time.After(2 * time.Second)
	for {
		select {
		case e := <-out.C():
			if p, ok := e.(RestoreWanted); ok {
				for _, d := range p.Decisions {
					if d.Seen.Binding == 22 && d.Window == chrome && d.Want.Space == "s9" && d.Want.Frame == dualFrame {
						return
					}
				}
				t.Fatalf("RestoreWanted %+v; want Chrome restore at its dual frame", p.Decisions)
			}
		case <-deadline:
			t.Fatal("no RestoreWanted after D2 returned")
		}
	}
}

// A settled display change is a fresh cause: a window whose restore failed is restored
// again.
func TestModelDisplaySettledRetriesAFailedRestore(t *testing.T) {
	b, out := startModel(t)
	failedRestoreOfWindow2(t, b, out)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // the restore did not take
	if d := decisionsOf(t, out, 1)[0]; d.Kind != arrangement.Failed {
		t.Fatalf("restore ended: %+v, want a failed restore", d)
	}
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(DisplayQuiet{Stamp: event.Now()}) // Current unchanged: window 2 still off target
	tc := expectEvent(t, out, TargetChanged{}, 2*time.Second).(TargetChanged)
	if len(tc.Windows) != 1 || tc.Windows[0].Kind != arrangement.Restore || tc.Windows[0].Seen.Binding != 2 || !tc.Windows[0].Resize {
		t.Fatalf("display settled after a failed restore: %+v, want a restore resizing window 2", tc.Windows)
	}
	pw := expectEvent(t, out, RestoreWanted{}, 2*time.Second).(RestoreWanted)
	if len(pw.Decisions) != 1 || pw.Decisions[0].Seen.Binding != 2 {
		t.Fatalf("restore wanted %+v, want window 2", pw.Decisions)
	}
}

// The dirty command marks windows dirty with no restore tried; the next tick restores
// them back whatever moved them.
func TestModelTickRestoresWindowsMarkedByTheDirtyCommand(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	moved := twoWindows()
	moved.windows[1].Frame.X = 400 // hidden window 2, off target
	b.Publish(current(moved))
	if _, err := st.MarkAllDirty(mustArr(t, st, displaySet(moved.spaces)), loginTime(), time.Now(), "dirty", []uint32{2}); err != nil {
		t.Fatal(err)
	}
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	tc := expectEvent(t, out, TargetChanged{}, 2*time.Second).(TargetChanged)
	if len(tc.Windows) != 1 || tc.Windows[0].Kind != arrangement.Restore || tc.Windows[0].Seen.Binding != 2 || !tc.Windows[0].Resize {
		t.Fatalf("tick after the dirty command: %+v, want a restore of window 2 only", tc.Windows)
	}
	pw := expectEvent(t, out, RestoreWanted{}, 2*time.Second).(RestoreWanted)
	if len(pw.Decisions) != 1 || pw.Decisions[0].Seen.Binding != 2 {
		t.Fatalf("restore wanted %+v, want window 2", pw.Decisions)
	}
}

// oneSpace is twoWindows after s2 was destroyed: D1 shows only s1, and
// window 2 sits on s1 at frame f.
func oneSpace(f layout.Rect) *snapshot {
	p := twoWindows()
	p.spaces = p.spaces[:1]
	p.displays = []layout.CurrentDisplay{{UUID: "D1", Spaces: []layout.CurrentSpace{{ID: 100, UUID: "s1"}}}}
	delete(p.idToKey, 200)
	p.winSpace[2] = 100
	p.windows[1].Frame = f
	return p
}

// A restore whose target space is gone can order nothing: it is a failed restore,
// the mark records the attempt so the tick stops reconciling it, and a user
// move of the window adopts it.
func TestModelRestoreOntoAGoneSpaceIsAFailedRestore(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows())) // window 2's target is s2
	decisionsOf(t, out, 2)
	gone := oneSpace(layout.Rect{X: 10, Y: 10, W: 200, H: 200})
	b.Publish(current(gone))
	if _, err := st.MarkAllDirty(mustArr(t, st, displaySet(gone.spaces)), loginTime(), time.Now(), "dirty", []uint32{2}); err != nil {
		t.Fatal(err)
	}
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	tc := expectEvent(t, out, TargetChanged{}, 2*time.Second).(TargetChanged)
	if len(tc.Windows) != 1 || tc.Windows[0].Kind != arrangement.Failed || tc.Windows[0].Seen.Binding != 2 || tc.Windows[0].Want.Space != "s2" {
		t.Fatalf("tick with window 2's space gone: %+v, want a failed restore naming s2", tc.Windows)
	}
	expectNone(t, out, 100*time.Millisecond) // in particular no RestoreWanted
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectNone(t, out, 200*time.Millisecond) // the attempt is recorded: nothing left for the tick
	b.Publish(current(oneSpace(layout.Rect{X: 400, Y: 10, W: 200, H: 200})))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	ds := decisionsOf(t, out, 1)
	if len(ds) != 1 || ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 2 || ds[0].Seen.Frame.X != 400 {
		t.Fatalf("user move after the failed restore: %+v, want the target to follow window 2", ds)
	}
}

// A tick inside a display run reads nothing from the store: the display set
// seen mid-run is not recorded as an arrangement. Arrangement ids are
// sequential, so a probe created after the tick is the next id after a probe
// created before it only when the tick added no row.
func TestModelTickDuringAHoldRecordsNoArrangement(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	before := mustArr(t, st, "probe before")
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(current(dualPicture())) // mid-run: D2 has appeared
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectNone(t, out, 200*time.Millisecond)
	if after := mustArr(t, st, "probe after"); after != before+1 {
		t.Fatalf("probe arrangements %d then %d: the held tick recorded an arrangement", before, after)
	}
}

// tidalFrame is the frame a fullscreen window keeps from before fullscreen.
var tidalFrame = layout.Rect{X: 100, Y: 283, W: 1470, H: 923}

// withFullscreen adds window wid, titled title, to p fullscreen on D1, in
// the fullscreen space 300, which D1 does not show.
func withFullscreen(p *snapshot, wid uint32, title string) *snapshot {
	p.fsSpace[300] = "D1"
	p.fsWindow[wid] = "D1"
	p.fsSpaceOf[wid] = 300
	p.windows = append(p.windows, layout.LiveWindow{ID: wid, OwnerPID: 12, OwnerName: "T", BundleID: "t.app", Title: title, Frame: tidalFrame})
	p.all = append(p.all, layout.ListedWindow{ID: wid, OwnerName: "T", Title: title})
	return p
}

// withNormal adds window wid, titled title, to p on s1 (100) at tidalFrame.
func withNormal(p *snapshot, wid uint32, title string) *snapshot {
	p.winSpace[wid] = 100
	p.windows = append(p.windows, layout.LiveWindow{ID: wid, OwnerPID: 12, OwnerName: "T", BundleID: "t.app", Title: title, Frame: tidalFrame})
	p.all = append(p.all, layout.ListedWindow{ID: wid, OwnerName: "T", Title: title})
	return p
}

// fullscreenLogin runs login session 1 (Nov 7) on st with window 3,
// "three", fullscreen on D1, then login session 2 (Nov 8) on the same store,
// publishing after as its first Current. It returns login session 2's bus
// and subscription.
func fullscreenLogin(t *testing.T, st *store.Store, after *snapshot) (*bus.Bus, *bus.Subscription) {
	t.Helper()
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(withFullscreen(twoWindows(), 3, "three")))
	decisionsOf(t, out1, 3)
	settleTitles(t, b1, st, time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC), withFullscreen(twoWindows(), 3, "three"), 3)
	b1.Close()
	b2, out2 := restartModel(t, st, 8)
	b2.Publish(current(after))
	return b2, out2
}

// reconcileOf collects the decisions about window wid from the next reconciliation that
// has any, and a RestoreWanted published within 200 ms of them; restore is nil when
// none came.
func reconcileOf(t *testing.T, out *bus.Subscription, wid uint32) (ds []arrangement.Decision, restore *RestoreWanted) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	var settle <-chan time.Time
	for {
		select {
		case e := <-out.C():
			switch e := e.(type) {
			case TargetChanged:
				for _, d := range e.Windows {
					if d.Seen.Binding == wid {
						ds = append(ds, d)
					}
				}
				if len(ds) > 0 && settle == nil {
					settle = time.After(200 * time.Millisecond)
				}
			case RestoreWanted:
				p := e
				restore = &p
			}
		case <-settle:
			return ds, restore
		case <-deadline:
			t.Fatalf("no decision about window %d", wid)
			return nil, nil
		}
	}
}

// Entering fullscreen by hand is the user's: the target becomes fullscreen
// on the window's display. Leaving it by hand makes the target the space and
// frame the window lands on.
func TestModelUserEnteringAndLeavingFullscreenMovesTheTarget(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	entered := twoWindows()
	delete(entered.winSpace, 1)
	entered.fsSpace[300] = "D1"
	entered.fsWindow[1] = "D1"
	b.Publish(current(entered))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	ds := decisionsOf(t, out, 1)
	if d := ds[0]; d.Kind != arrangement.Adopt || d.Seen.Placement != arrangement.FullscreenOn("D1") {
		t.Fatalf("entering fullscreen: %+v, want the target to become fullscreen on D1", d)
	}
	landed := arrangement.Placement{Space: "s1", Frame: layout.Rect{X: 40, Y: 40, W: 100, H: 100}}
	left := twoWindows()
	left.windows[0].Frame = landed.Frame
	b.Publish(current(left))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	ds = decisionsOf(t, out, 1)
	if d := ds[0]; d.Kind != arrangement.Adopt || d.Seen.Placement != landed {
		t.Fatalf("leaving fullscreen: %+v, want the target to follow to s1", d)
	}
	rs, err := st.Recorded(mustArr(t, st, displaySet(left.spaces)), loginTime())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rs {
		if r.Binding == 1 {
			found = true
			if r.Placement != landed {
				t.Fatalf("window 1 target %+v, want %+v", r.Placement, landed)
			}
		}
	}
	if !found {
		t.Fatalf("no record for binding 1")
	}
}

// A window fullscreen on D1 that comes back fullscreen on D1 in a later
// login session binds to its record on its title alone and is clean: nothing
// is restored.
func TestModelReappearedFullscreenWindowBindsByTitleAndIsClean(t *testing.T) {
	st := tempStore(t)
	_, out := fullscreenLogin(t, st, withFullscreen(twoWindows(), 13, "three"))
	ds, restore := reconcileOf(t, out, 13)
	if len(ds) != 1 || ds[0].Kind != arrangement.Clean || restore != nil {
		t.Fatalf("window 13: %v, restore wanted %v; want clean and no restore", kindsOf(ds), restore != nil)
	}
	was, err := st.WindowByBinding(time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC), 3)
	if err != nil {
		t.Fatal(err)
	}
	now, err := st.WindowByBinding(time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC), 13)
	if err != nil || was == 0 || now != was {
		t.Fatalf("window 13 bound to record %d (%v), want window 3's record %d", now, err, was)
	}
}

// A window that is fullscreen while its target is a space and frame is restored:
// the restore takes it out of fullscreen first (user decision 2026-11-21).
func TestModelFullscreenWindowOffTargetIsRestored(t *testing.T) {
	b, out := startModel(t)
	b.Publish(current(withNormal(twoWindows(), 3, "three")))
	decisionsOf(t, out, 3)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(current(withFullscreen(twoWindows(), 3, "three")))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	ds, restore := reconcileOf(t, out, 3)
	if ks := kindsOf(ds); len(ks) != 2 || ks[0] != arrangement.Dirty || ks[1] != arrangement.Restore || restore == nil {
		t.Fatalf("window 3: %v, restore wanted %v; want dirty, restore and a restore wanted", ks, restore != nil)
	}
	if d := restore.Decisions[0]; len(restore.Decisions) != 1 || !d.Move || d.Seen.Fullscreen != "D1" {
		t.Fatalf("restore wanted %+v, want the fullscreen window 3 moved", restore.Decisions)
	}
}

// In a later login session a window whose target is fullscreen on D1 comes
// back as a normal window: bound by title, it is restored, unless D1 shows a
// fullscreen space, where nothing can be staged: then it is a failed restore.
func TestModelFullscreenTargetIsRestoredOntoADisplayShowingAUserSpace(t *testing.T) {
	for _, c := range []struct {
		name  string
		shown uint64
		want  arrangement.Kind
	}{
		{"D1 shows a user space", 100, arrangement.Restore},
		{"D1 shows another fullscreen space", 400, arrangement.Failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			after := withNormal(twoWindows(), 13, "three")
			after.fsSpace[400] = "D1"
			after.currentOf["D1"] = c.shown
			after.current = map[uint64]bool{c.shown: true}
			_, out := fullscreenLogin(t, tempStore(t), after)
			ds, restore := reconcileOf(t, out, 13)
			if len(ds) != 1 || ds[0].Kind != c.want || ds[0].Want != arrangement.FullscreenOn("D1") {
				t.Fatalf("window 13: %+v, want %v toward fullscreen on D1", ds, c.want)
			}
			if wantRestore := c.want == arrangement.Restore; (restore != nil) != wantRestore {
				t.Fatalf("restore wanted %v, want %v", restore != nil, wantRestore)
			}
			if restore != nil && (len(restore.Decisions) != 1 || !restore.Decisions[0].Move || restore.Decisions[0].Want != arrangement.FullscreenOn("D1")) {
				t.Fatalf("restore wanted %+v, want window 13 moved to fullscreen on D1", restore.Decisions)
			}
		})
	}
}

// A fullscreen restore the window never confirms is a failed restore once: the
// target stays fullscreen on D1 and the window stays dirty.
func TestModelFailedFullscreenRestoreKeepsTheTarget(t *testing.T) {
	st := tempStore(t)
	b, out := fullscreenLogin(t, st, withNormal(twoWindows(), 13, "three"))
	if _, restore := reconcileOf(t, out, 13); restore == nil {
		t.Fatal("no restore wanted for window 13")
	}
	b.Publish(RestoreEnded{Stamp: event.Now()}) // no attach: Current unchanged
	ds, restore := reconcileOf(t, out, 13)
	if len(ds) != 1 || ds[0].Kind != arrangement.Failed || ds[0].Want != arrangement.FullscreenOn("D1") || restore != nil {
		t.Fatalf("after the restore: %+v, restore wanted %v; want one failed restore toward fullscreen on D1", ds, restore != nil)
	}
	expectNone(t, out, 100*time.Millisecond)
	rs, err := st.Recorded(mustArr(t, st, displaySet(twoWindows().spaces)), time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rs {
		if r.Binding == 13 {
			found = true
			if r.Placement != arrangement.FullscreenOn("D1") || !r.Dirty {
				t.Fatalf("window 13 record %+v, want fullscreen on D1 and still dirty", r)
			}
		}
	}
	if !found {
		t.Fatalf("no record for binding 13")
	}
}

// lineWindow is a LINE window wid titled title at f.
func lineWindow(wid uint32, title string, f layout.Rect) layout.LiveWindow {
	return layout.LiveWindow{ID: wid, OwnerPID: 40, OwnerName: "LINE", BundleID: "jp.naver.line.mac", Title: title, Frame: f}
}

// withLine adds w to p on s1 (100).
func withLine(p *snapshot, w layout.LiveWindow) *snapshot {
	p.winSpace[w.ID] = 100
	p.windows = append(p.windows, w)
	p.all = append(p.all, layout.ListedWindow{ID: w.ID, OwnerName: w.OwnerName, Title: w.Title})
	return p
}

// A restore attempt belongs to the binding it was tried on. In a later login
// session LINE's main window comes back under a new id off its target, binds
// to its record, is restored, and the restore fails. It closes and appears again under
// another new id, off its target: it binds to the same record and is restored,
// whatever the earlier binding's restore did.
func TestModelAWindowNewlyBoundIsRestoredWhateverAnEarlierBindingTried(t *testing.T) {
	st := tempStore(t)
	main := layout.Rect{X: 500, Y: 100, W: 400, H: 600}
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(withLine(testPicture(), lineWindow(2, "LINE", main))))
	decisionsOf(t, out1, 2) // adopts window 1 and LINE
	settleTitles(t, b1, st, time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC), withLine(testPicture(), lineWindow(2, "LINE", main)), 2)
	b1.Close()

	b, out := restartModel(t, st, 8)
	first := withLine(testPicture(), lineWindow(12, "LINE", layout.Rect{X: 300, Y: 300, W: 400, H: 600}))
	b.Publish(current(first))
	if ds, restore := reconcileOf(t, out, 12); len(ds) == 0 || ds[len(ds)-1].Kind != arrangement.Restore || restore == nil {
		t.Fatalf("window 12: %v, restore wanted %v; want it bound and restored", kindsOf(ds), restore != nil)
	}
	b.Publish(RestoreEnded{Stamp: event.Now()}) // the restore did not take: Current unchanged
	if ds, _ := reconcileOf(t, out, 12); len(ds) != 1 || ds[0].Kind != arrangement.Failed {
		t.Fatalf("after window 12's restore: %v, want a failed restore", kindsOf(ds))
	}

	after := withLine(testPicture(), lineWindow(22, "LINE", layout.Rect{X: 700, Y: 200, W: 400, H: 600}))
	b.Publish(current(after)) // window 12 is gone from the window list
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 22})
	ds, restore := reconcileOf(t, out, 22)
	restoreOrdered := false
	for _, d := range ds {
		if d.Kind == arrangement.Failed {
			t.Fatalf("window 22: %v, want a restore, not a failed restore carried over from window 12's binding", kindsOf(ds))
		}
		restoreOrdered = restoreOrdered || d.Kind == arrangement.Restore
	}
	if restore != nil {
		for _, d := range restore.Decisions {
			restoreOrdered = restoreOrdered || (d.Seen.Binding == 22 && d.Want.Frame == main)
		}
	}
	if !restoreOrdered {
		t.Fatalf("window 22: %v, restore wanted %v; want a restore to the main window's target", kindsOf(ds), restore != nil)
	}
}

// relogged is twoWindows in a later login session: window 1 back as 11 and
// window 2 as 12, each at its frame but on the other's space.
func relogged() *snapshot {
	p := twoWindows()
	p.windows[0].ID, p.windows[1].ID = 11, 12
	p.winSpace = map[uint32]uint64{11: 200, 12: 100}
	p.all = []layout.ListedWindow{{ID: 11, OwnerName: "A", Title: "one"}, {ID: 12, OwnerName: "B", Title: "two"}}
	return p
}

// untilRestore collects the decisions per window until a RestoreWanted arrives.
func untilRestore(t *testing.T, out *bus.Subscription) (map[uint32][]arrangement.Kind, RestoreWanted) {
	t.Helper()
	kinds := map[uint32][]arrangement.Kind{}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case e := <-out.C():
			switch e := e.(type) {
			case TargetChanged:
				for _, d := range e.Windows {
					kinds[d.Seen.Binding] = append(kinds[d.Seen.Binding], d.Kind)
				}
			case RestoreWanted:
				return kinds, e
			}
		case <-deadline:
			t.Fatalf("no RestoreWanted; decisions %v", kinds)
		}
	}
}

// recordedWindows is how many windows the store holds.
func recordedWindows(t *testing.T, st *store.Store) int {
	t.Helper()
	stored, err := st.Stored(mustArr(t, st, "D1"))
	if err != nil {
		t.Fatal(err)
	}
	return len(stored)
}

// A new app's window is not adopted at the first login's first reconciliation: no
// record and no decision.
func TestModelNewAppsWindowIsNotAdopted(t *testing.T) {
	st := bareStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows()))
	expectNone(t, out, 300*time.Millisecond)
	if n := recordedWindows(t, st); n != 0 {
		t.Fatalf("%d windows recorded, want none", n)
	}
}

// An app present at two logins' first reconciliations is managed from the second:
// its window is adopted at the second login, and bound and restored at the third.
func TestModelAppPresentAtTwoLoginsIsManagedFromTheSecond(t *testing.T) {
	st := bareStore(t)
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(twoWindows()))
	expectNone(t, out1, 300*time.Millisecond)
	b1.Close()

	b2, out2 := restartModel(t, st, 8)
	b2.Publish(current(twoWindows()))
	for _, d := range decisionsOf(t, out2, 2) {
		if d.Kind != arrangement.Adopt {
			t.Fatalf("second login: %v for window %d, want adopt", d.Kind, d.Seen.Binding)
		}
	}
	settleTitles(t, b2, st, time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC), twoWindows(), 1, 2)
	b2.Close()

	b3, out3 := restartModel(t, st, 9)
	b3.Publish(current(relogged()))
	kinds, restore := untilRestore(t, out3)
	wanted := map[uint32]bool{}
	for _, d := range restore.Decisions {
		wanted[d.Seen.Binding] = true
	}
	for _, wid := range []uint32{11, 12} {
		if ks := kinds[wid]; len(ks) != 1 || ks[0] != arrangement.Restore || !wanted[wid] {
			t.Fatalf("third login, window %d: %v, restore wanted %v; want bound and restored", wid, ks, wanted[wid])
		}
	}
}

// lateLogin is D1 with no windows, then B's window wid alone at its frame
// on space sp (100 is s1, 200 is s2): an app opened at login after the
// agent's first reconciliation.
func lateLogin(wid uint32, sp uint64) (empty, late *snapshot) {
	empty = testPicture()
	empty.windows, empty.winSpace, empty.all = nil, map[uint32]uint64{}, nil
	late = testPicture()
	late.windows = []layout.LiveWindow{{ID: wid, OwnerPID: 11, OwnerName: "B", BundleID: "b.app", Title: "two", Frame: layout.Rect{X: 10, Y: 10, W: 200, H: 200}}}
	late.winSpace = map[uint32]uint64{wid: sp}
	late.all = []layout.ListedWindow{{ID: wid, OwnerName: "B", Title: "two"}}
	return empty, late
}

// An app whose window first appears in a later reconciliation, within 5 minutes of
// the login's first reconciliation, is present at that login: after two such logins
// its window is adopted at the second and bound and restored at the third.
func TestModelAppOpenedSoonAfterLoginIsPresentAtIt(t *testing.T) {
	st := bareStore(t)
	empty, late := lateLogin(2, 200)
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(empty))
	b1.Publish(current(late))
	b1.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	expectNone(t, out1, 300*time.Millisecond) // first login: B is not managed yet
	b1.Close()

	b2, out2 := restartModel(t, st, 8)
	b2.Publish(current(empty))
	b2.Publish(current(late))
	b2.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	if ds := decisionsOf(t, out2, 1); len(ds) != 1 || ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 2 {
		t.Fatalf("second login: %+v, want B's window 2 adopted", ds)
	}
	settleTitles(t, b2, st, time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC), late, 2)
	b2.Close()

	_, back := lateLogin(12, 100) // its frame, on the other space
	b3, out3 := restartModel(t, st, 9)
	b3.Publish(current(empty))
	b3.Publish(current(back))
	b3.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	kinds, restore := untilRestore(t, out3)
	wanted := false
	for _, d := range restore.Decisions {
		wanted = wanted || d.Seen.Binding == 12
	}
	if ks := kinds[12]; len(ks) != 1 || ks[0] != arrangement.Restore || !wanted {
		t.Fatalf("third login, window 12: %v, restore wanted %v; want bound and restored", ks, wanted)
	}
}

// testClock is a reconciliation clock a test moves forward.
type testClock struct {
	mu    sync.Mutex
	at    time.Time
	reads int
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	return c.at
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// waitRead waits until a reconciliation has read the clock.
func (c *testClock) waitRead(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c.mu.Lock()
		n := c.reads
		c.mu.Unlock()
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no reconciliation read the clock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An app whose window first appears more than 5 minutes after the login's
// first reconciliation is not present at that login: after two such logins, its
// window is still not adopted at the third.
func TestModelAppOpenedLateAfterLoginIsNotPresentAtIt(t *testing.T) {
	st := bareStore(t)
	for i, day := range []int{7, 8, 9} {
		clock := &testClock{at: time.Date(2026, 11, day, 7, 1, 0, 0, time.UTC)}
		wid := uint32(2 + 10*i)
		empty, late := lateLogin(wid, 200)
		b, out := restartModelAt(t, st, day, defaultConfig(), clock.now)
		b.Publish(current(empty))
		clock.waitRead(t) // the login's first reconciliation has run
		clock.advance(6 * time.Minute)
		b.Publish(current(late))
		b.Publish(WindowQuiet{Stamp: event.Now(), Window: wid})
		expectNone(t, out, 300*time.Millisecond)
		b.Close()
	}
}

// An agent restart within a login session is not a login: the app's window,
// seen at two startups of one login session, is managed only at the next.
func TestModelAgentRestartIsNotALogin(t *testing.T) {
	st := bareStore(t)
	for i := 0; i < 2; i++ {
		b, out := restartModel(t, st, 7)
		b.Publish(current(twoWindows()))
		expectNone(t, out, 300*time.Millisecond)
		b.Close()
	}
	b, out := restartModel(t, st, 8)
	b.Publish(current(twoWindows()))
	for _, d := range decisionsOf(t, out, 2) {
		if d.Kind != arrangement.Adopt {
			t.Fatalf("second login: %v for window %d, want adopt", d.Kind, d.Seen.Binding)
		}
	}
}

// An app on the config's unmanaged list, by bundle id or, without one, by
// name, stays unmanaged after two logins; an unlisted app is managed.
func TestModelListedAppStaysUnmanaged(t *testing.T) {
	st := bareStore(t)
	cfg := defaultConfig()
	cfg.Unmanaged = []string{"b.app", "A"}
	pic := func() *snapshot {
		p := twoWindows()
		p.windows = append(p.windows, layout.LiveWindow{ID: 3, OwnerPID: 12, OwnerName: "C", Title: "three", Frame: layout.Rect{X: 5, Y: 5, W: 60, H: 60}})
		p.winSpace[3] = 100
		p.all = append(p.all, layout.ListedWindow{ID: 3, OwnerName: "C", Title: "three"})
		return p
	}
	b1, out1 := restartModelWith(t, st, 7, cfg)
	b1.Publish(current(pic()))
	expectNone(t, out1, 300*time.Millisecond)
	b1.Close()
	b, out := restartModelWith(t, st, 8, cfg)
	b.Publish(current(pic()))
	ds := decisionsOf(t, out, 1)
	if len(ds) != 1 || ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 3 {
		t.Fatalf("second login: %+v, want only C's window 3 adopted", ds)
	}
	expectNone(t, out, 300*time.Millisecond)
}

// Listing a managed app stops managing its windows: after a restart with it
// listed, a display change that displaces its window does not restore it.
func TestModelListingAnAppStopsRestoringItsWindows(t *testing.T) {
	st := tempStore(t)
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(twoWindows()))
	decisionsOf(t, out1, 2)
	b1.Close()
	cfg := defaultConfig()
	cfg.Unmanaged = []string{"b.app"}
	b, out := restartModelWith(t, st, 7, cfg)
	b.Publish(current(twoWindows()))
	expectNone(t, out, 200*time.Millisecond) // everything at its target
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	displaced := twoWindows()
	displaced.windows[0].Frame.X = 400                                     // A's window 1, managed
	displaced.windows[1].Frame = layout.Rect{X: 10, Y: 10, W: 100, H: 100} // B's window 2, now listed
	b.Publish(current(displaced))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	kinds, restore := untilRestore(t, out)
	if ks := kinds[2]; len(ks) != 0 {
		t.Fatalf("listed B's window 2: %v, want no decision", ks)
	}
	for _, d := range restore.Decisions {
		if d.Seen.Binding == 2 {
			t.Fatalf("restore wanted for listed B's window 2: %+v", restore.Decisions)
		}
	}
	if ks := kinds[1]; len(ks) != 2 || ks[0] != arrangement.Dirty || ks[1] != arrangement.Restore {
		t.Fatalf("managed A's window 1: %v, want dirty and restored", ks)
	}
}

// retitle publishes twoWindows with window 1 read as asRead and settled on
// settled ("" for none), and its settle.
func retitle(b *bus.Bus, asRead, settled string) {
	p := twoWindows()
	p.windows[0].Title, p.all[0].Title = asRead, asRead
	if settled != "" {
		p.settled = map[uint32]string{1: settled}
	}
	b.Publish(current(p))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
}

// recordTitle is the title of the record bound to wid in this login session.
func recordTitle(t *testing.T, st *store.Store, wid uint32) string {
	t.Helper()
	return titleIn(t, st, loginTime(), wid)
}

// titleIn is the title of the record bound to wid in the login session begun
// at session.
func titleIn(t *testing.T, st *store.Store, session time.Time, wid uint32) string {
	t.Helper()
	win, err := st.WindowByBinding(session, wid)
	if err != nil || win == 0 {
		t.Fatalf("no record bound to %d: %v", wid, err)
	}
	r, err := st.Window(win)
	if err != nil {
		t.Fatal(err)
	}
	return r.Title
}

// awaitTitle waits until title reports want.
func awaitTitle(t *testing.T, title func() string, want, after string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for title() != want {
		if time.Now().After(deadline) {
			t.Fatalf("after %s the record's title is %q, want %q", after, title(), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The record's title is the settled title Current publishes for its window,
// never the title as read: reads Current hasn't settled leave it.
func TestModelRecordTitleIsTheSettledTitleInCurrent(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	start := twoWindows()
	start.settled = map[uint32]string{1: "one", 2: "two"}
	b.Publish(current(start))
	decisionsOf(t, out, 2)
	title := func() string { return recordTitle(t, st, 1) }
	awaitTitle(t, title, "one", "startup settled on one")
	retitle(b, "A", "one")
	retitle(b, "B", "one")
	time.Sleep(300 * time.Millisecond)
	if got := title(); got != "one" {
		t.Fatalf("after reads A, B with one still settled the record's title is %q, want one", got)
	}
	retitle(b, "B", "B")
	awaitTitle(t, title, "B", "Current settled on B")
	retitle(b, "C", "B")
	time.Sleep(300 * time.Millisecond)
	if got := title(); got != "B" {
		t.Fatalf("after a read of C with B settled the record's title is %q, want B", got)
	}
}

// A new window's record has no title until Current settles one: a window
// adopted on its first read is recorded untitled.
func TestModelNewWindowsRecordHasNoTitleUntilCurrentSettlesOne(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows())) // read once: nothing settled
	decisionsOf(t, out, 2)
	if got := recordTitle(t, st, 1); got != "" {
		t.Fatalf("the new record's title is %q with nothing settled, want empty", got)
	}
	retitle(b, "one", "one")
	awaitTitle(t, func() string { return recordTitle(t, st, 1) }, "one", "Current settled on one")
}

// A title Current settles for a window the reconciliation is not reconciling still
// reaches that window's record at that reconciliation: titles are refreshed for every
// window, not only the reconciled ones.
func TestModelSettledTitleReachesTheRecordOfAWindowNotReconciled(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	start := twoWindows()
	start.settled = map[uint32]string{1: "one", 2: "two"}
	b.Publish(current(start))
	decisionsOf(t, out, 2)
	awaitTitle(t, func() string { return recordTitle(t, st, 2) }, "two", "startup settled on two")
	renamed := twoWindows()
	renamed.windows[1].Title, renamed.all[1].Title = "zwei", "zwei"
	renamed.settled = map[uint32]string{1: "one", 2: "zwei"}
	b.Publish(current(renamed))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1}) // reconciles window 1 only
	awaitTitle(t, func() string { return recordTitle(t, st, 2) }, "zwei", "Current settled window 2 on zwei during window 1's reconciliation")
}

// Binding compares a fresh window's title as read, settled or not, and the
// record keeps its settled title: a window back in a later login session,
// read once as "(3) two", binds to the record titled two on that title, and
// the record stays two.
func TestModelBindingComparesTheTitleAsRead(t *testing.T) {
	st := tempStore(t)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	_, first := lateLogin(2, 200)
	first.settled = map[uint32]string{2: "two"}
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(first))
	decisionsOf(t, out1, 1)
	awaitTitle(t, func() string { return titleIn(t, st, day(7), 2) }, "two", "Current settled on two")
	b1.Close()

	empty, back := lateLogin(12, 200)
	back.windows[0].Title, back.all[0].Title = "(3) two", "(3) two"
	back.windows[0].Frame = layout.Rect{X: 700, Y: 400, W: 200, H: 200} // its size, far from its target: the title decides
	b, out := restartModel(t, st, 8)
	b.Publish(current(empty))
	b.Publish(current(back))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	reconcileOf(t, out, 12)
	was, _ := st.WindowByBinding(day(7), 2)
	if now, _ := st.WindowByBinding(day(8), 12); was == 0 || now != was {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", now, was)
	}
	if got := titleIn(t, st, day(8), 12); got != "two" {
		t.Fatalf("the bound record's title is %q, want its settled title two kept", got)
	}
}

// undo doesn't undo a binding: after undoing the change that bound a window,
// the window keeps its binding.
func TestModelUndoKeepsABinding(t *testing.T) {
	st := tempStore(t)
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(twoWindows()))
	decisionsOf(t, out1, 2)
	settleTitles(t, b1, st, time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC), twoWindows(), 1, 2)
	b1.Close()
	b, out := restartModel(t, st, 8)
	back := twoWindows()
	back.windows[0].ID, back.windows[1].ID = 11, 12
	back.winSpace = map[uint32]uint64{11: 100, 12: 200}
	back.all = []layout.ListedWindow{{ID: 11, OwnerName: "A", Title: "one"}, {ID: 12, OwnerName: "B", Title: "two"}}
	b.Publish(current(back))
	decisionsOf(t, out, 2) // bound at their targets: clean
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	was, _ := st.WindowByBinding(day(7), 2)
	if now, _ := st.WindowByBinding(day(8), 12); was == 0 || now != was {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", now, was)
	}
	entries, err := st.Journal(20)
	if err != nil {
		t.Fatal(err)
	}
	var bind int64
	for _, e := range entries {
		for _, ev := range e.Events {
			if ev.Kind == "bound" {
				bind = e.ID
			}
		}
	}
	if bind == 0 {
		t.Fatalf("no binding change in the journal: %+v", entries)
	}
	if _, _, err := st.Undo(bind, time.Now()); err != nil {
		t.Fatal(err)
	}
	if now, _ := st.WindowByBinding(day(8), 12); now != was {
		t.Fatalf("after undoing change %d window 12 is bound to record %d, want %d", bind, now, was)
	}
}

// A fresh window first read with a loading title, whose reconciliation is
// held, binds on its full title when the hold releases: the reconciliation
// takes the Current the validation read published during the hold. Read
// with the loading title, at its size and space but far from its target, it
// would be a new window.
func TestModelHeldFreshWindowBindsOnTheFullTitleReadDuringTheHold(t *testing.T) {
	st := tempStore(t)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	_, first := lateLogin(2, 200)
	first.settled = map[uint32]string{2: "two"}
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(first))
	decisionsOf(t, out1, 1)
	awaitTitle(t, func() string { return titleIn(t, st, day(7), 2) }, "two", "Current settled on two")
	b1.Close()

	empty, loading := lateLogin(12, 200)
	loading.windows[0].Title, loading.all[0].Title = "Loading…", "Loading…"
	loading.windows[0].Frame = layout.Rect{X: 700, Y: 400, W: 200, H: 200} // its size, far from its target
	full := loading.clone()
	full.windows[0].Title, full.all[0].Title = "two", "two" // the validation read: the title as read, not settled
	b, out := restartModel(t, st, 8)
	b.Publish(current(empty)) // the login's first reconciliation
	b.Publish(event.SessionLocked{Stamp: event.Now()})
	b.Publish(current(loading))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	b.Publish(current(full))
	expectNone(t, out, 200*time.Millisecond) // held
	b.Publish(event.SessionUnlocked{Stamp: event.Now()})
	reconcileOf(t, out, 12)
	was, _ := st.WindowByBinding(day(7), 2)
	if now, _ := st.WindowByBinding(day(8), 12); was == 0 || now != was {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", now, was)
	}
}

// A window bound while its title is unsettled leaves its record's title as
// it was: window 2 comes back at its target read once as "Loading…", binds on
// its frame, and its record stays two.
func TestModelWindowBoundWithAnUnsettledTitleLeavesTheRecordsTitle(t *testing.T) {
	st := tempStore(t)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	_, first := lateLogin(2, 200)
	first.settled = map[uint32]string{2: "two"}
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(first))
	decisionsOf(t, out1, 1)
	awaitTitle(t, func() string { return titleIn(t, st, day(7), 2) }, "two", "Current settled on two")
	b1.Close()

	_, back := lateLogin(12, 200) // at its target
	back.windows[0].Title, back.all[0].Title = "Loading…", "Loading…"
	b, out := restartModel(t, st, 8)
	b.Publish(current(back))
	reconcileOf(t, out, 12)
	was, _ := st.WindowByBinding(day(7), 2)
	if now, _ := st.WindowByBinding(day(8), 12); was == 0 || now != was {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", now, was)
	}
	if got := titleIn(t, st, day(8), 12); got != "two" {
		t.Fatalf("the bound record's title is %q, want two kept while Loading… is unsettled", got)
	}
}

// The first run of an agent in a login session whose bindings predate any
// record of the apps present at it (an agent deployed mid-login) is not the
// login's first reconciliation: a fresh window that would bind only while
// its record is expected is a new window, and no app is recorded present at
// the login.
func TestModelFirstRunInALoginWithEarlierBindingsIsNotALogin(t *testing.T) {
	st := tempStore(t)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(twoWindows()))
	decisionsOf(t, out1, 2)
	settleTitles(t, b1, st, day(7), twoWindows(), 1, 2)
	b1.Close()

	// An earlier agent's run in login session 8 bound window 1 and recorded
	// no app's presence.
	arr := mustArr(t, st, "D1")
	one, _ := st.WindowByBinding(day(7), 1)
	a := twoWindows().windows[0]
	seen := arrangement.Seen{Binding: 1, Name: a.OwnerName, PID: a.OwnerPID, Title: a.Title,
		Placement: arrangement.Placement{Space: "s1", Frame: a.Frame}}
	if err := st.Bind(arr, day(8), day(8).Add(time.Minute), "startup", []store.Bound{{Window: one, Seen: seen}}); err != nil {
		t.Fatal(err)
	}
	before, err := st.AppRecords()
	if err != nil {
		t.Fatal(err)
	}

	// Window 2 back as 12: its size and space, far from its target, under a
	// title it never had. It would bind were its record expected, and is a
	// new window otherwise.
	p := twoWindows()
	p.windows[1] = layout.LiveWindow{ID: 12, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "Loading…", Frame: layout.Rect{X: 700, Y: 400, W: 200, H: 200}}
	p.winSpace = map[uint32]uint64{1: 100, 12: 200}
	p.all = []layout.ListedWindow{{ID: 1, OwnerName: "A", Title: "one"}, {ID: 12, OwnerName: "B", Title: "Loading…"}}
	b, out := restartModel(t, st, 8)
	b.Publish(current(launchedAt(p, day(8).Add(30*time.Second))))
	ds, _ := reconcileOf(t, out, 12)
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 12: %v, want adopted as a new window", ks)
	}
	if was, now := mustWindow(t, st, day(7), 2), mustWindow(t, st, day(8), 12); now == was {
		t.Fatalf("window 12 bound to window 2's record %d, want a new window", was)
	}
	after, err := st.AppRecords()
	if err != nil {
		t.Fatal(err)
	}
	logins := map[arrangement.App]int{}
	for _, c := range before {
		logins[c.App] = c.Logins
	}
	for _, c := range after {
		if c.Logins != logins[c.App] {
			t.Fatalf("%s present at %d logins, was %d: the agent's first run recorded a login", c.Name, c.Logins, logins[c.App])
		}
	}
}

// mustWindow is the record bound to wid in the login session begun at session.
func mustWindow(t *testing.T, st *store.Store, session time.Time, wid uint32) int64 {
	t.Helper()
	win, err := st.WindowByBinding(session, wid)
	if err != nil || win == 0 {
		t.Fatalf("no record bound to %d: %v", wid, err)
	}
	return win
}

// recordedTwo is a store in which B's window 2, titled two, was recorded at
// the login of day 7 with its target at its frame on s2.
func recordedTwo(t *testing.T) *store.Store {
	t.Helper()
	st := tempStore(t)
	_, first := lateLogin(2, 200)
	first.settled = map[uint32]string{2: "two"}
	b, out := restartModelAt(t, st, 7, defaultConfig(), (&testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)}).now)
	b.Publish(current(first))
	decisionsOf(t, out, 1)
	awaitTitle(t, func() string { return titleIn(t, st, time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC), 2) }, "two", "Current settled on two")
	b.Close()
	return st
}

// bAtLogin is B's process of the login of day 8, launched before the login's
// first reconciliation.
var bAtLogin = arrangement.AppSeen{RunningApp: arrangement.RunningApp{App: appB, PID: 21, Launched: time.Date(2026, 11, 8, 7, 0, 50, 0, time.UTC)}}

// withoutB starts the login of day 8 on clock: its first reconciliation sees
// A's window 1 alone, and B, running, has no window at it.
func withoutB(t *testing.T, st *store.Store, clock *testClock) (*bus.Bus, *bus.Subscription) {
	t.Helper()
	b, out := restartModelAt(t, st, 8, defaultConfig(), clock.now)
	b.Publish(current(holding(testPicture(), bAtLogin)))
	decisionsOf(t, out, 1) // A's window 1, adopted
	return b, out
}

// loadingTwo is A's window 1 with B's window 2 back as 12, at its frame on
// s1 and read with a loading title, as Discord's main window arrives: with no
// title evidence it binds while its record is expected and is a new window
// otherwise.
func loadingTwo() *snapshot {
	p := holding(testPicture(), bAtLogin)
	p.windows = append(p.windows, layout.LiveWindow{ID: 12, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "Loading…", Frame: layout.Rect{X: 10, Y: 10, W: 200, H: 200}})
	p.winSpace[12] = 100
	p.all = append(p.all, layout.ListedWindow{ID: 12, OwnerName: "B", Title: "Loading…"})
	return p
}

// A window of an app with no window at the login's first reconciliation,
// arriving within 5 minutes of it, is still expected: window 2 back as 12 two
// minutes later, at its frame on another space with a loading title, is bound
// to its record and restored home.
func TestModelWindowOfAnAppAbsentAtTheLoginBindsWithinFiveMinutes(t *testing.T) {
	st := recordedTwo(t)
	clock := &testClock{at: time.Date(2026, 11, 8, 7, 1, 0, 0, time.UTC)}
	b, out := withoutB(t, st, clock)
	clock.advance(2 * time.Minute)
	b.Publish(current(loadingTwo()))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	ds, restore := reconcileOf(t, out, 12)
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12 two minutes after the login's first reconciliation: %v, want bound and restored", ks)
	}
	if restore == nil || len(restore.Decisions) != 1 || restore.Decisions[0].Seen.Binding != 12 {
		t.Fatalf("restore wanted %+v, want window 12", restore)
	}
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	if was, now := mustWindow(t, st, day(7), 2), mustWindow(t, st, day(8), 12); now != was {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", now, was)
	}
}

// A window of an app with no window at the login's first reconciliation,
// arriving more than 5 minutes after it, is no longer expected: window 2's
// loading window 12, six minutes later, is a new window, adopted where it is.
func TestModelWindowOfAnAppAbsentAtTheLoginIsNewAfterFiveMinutes(t *testing.T) {
	st := recordedTwo(t)
	clock := &testClock{at: time.Date(2026, 11, 8, 7, 1, 0, 0, time.UTC)}
	b, out := withoutB(t, st, clock)
	clock.advance(6 * time.Minute)
	b.Publish(current(loadingTwo()))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	ds, _ := reconcileOf(t, out, 12)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	if was, now := mustWindow(t, st, day(7), 2), mustWindow(t, st, day(8), 12); now == was {
		t.Fatalf("window 12 six minutes after the login's first reconciliation bound to window 2's record %d, want a new window", was)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 12: %v, want adopted where it is", ks)
	}
}

// A new window at the place of a window its app closed well before its last
// ones is not taken for it, within 5 minutes of a login too, as a browser's
// popup is not: B closed window 3 an hour before the login session's end, and
// at the next login B's untitled window 13, two minutes later and 20 points
// off window 3's size at its place, is a new window, adopted where it is.
func TestModelNewWindowOfAnAppPresentAtTheLoginIsNewWithinFiveMinutes(t *testing.T) {
	st := tempStore(t)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	_, first := lateLogin(2, 200)
	first.windows = append(first.windows, layout.LiveWindow{ID: 3, OwnerPID: 11, OwnerName: "B", BundleID: "b.app", Title: "three", Frame: layout.Rect{X: 400, Y: 300, W: 300, H: 250}})
	first.winSpace[3] = 100
	first.all = append(first.all, layout.ListedWindow{ID: 3, OwnerName: "B", Title: "three"})
	clock7 := &testClock{at: day(7).Add(time.Minute)}
	b1, out1 := restartModelAt(t, st, 7, defaultConfig(), clock7.now)
	b1.Publish(current(first))
	decisionsOf(t, out1, 2)
	settleTitles(t, b1, st, day(7), first, 2, 3)
	_, only2 := lateLogin(2, 200)
	b1.Publish(current(only2))
	b1.Publish(event.WindowDestroyed{Stamp: stampAt(clock7, 0), Window: 3})
	clock7.advance(time.Hour)
	moved := only2.clone()
	moved.windows[0].Frame.X = 50 // the user moves window 2
	b1.Publish(current(moved))
	b1.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	decisionsOf(t, out1, 1)
	b1.Close()

	// The login of day 8: B's window 2 is back as 12 at its target.
	back := testPicture()
	back.windows = append(back.windows, layout.LiveWindow{ID: 12, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "two", Frame: layout.Rect{X: 50, Y: 10, W: 200, H: 200}})
	back.winSpace[12] = 200
	back.all = append(back.all, layout.ListedWindow{ID: 12, OwnerName: "B", Title: "two"})
	holding(back, bAtLogin)
	clock := &testClock{at: time.Date(2026, 11, 8, 7, 1, 0, 0, time.UTC)}
	b, out := restartModelAt(t, st, 8, defaultConfig(), clock.now)
	b.Publish(current(back))
	reconcileOf(t, out, 12)
	if was, now := mustWindow(t, st, day(7), 2), mustWindow(t, st, day(8), 12); now != was {
		t.Fatalf("window 12 at the login bound to record %d, want window 2's record %d", now, was)
	}

	clock.advance(2 * time.Minute)
	popup := back.clone()
	popup.windows = append(popup.windows, layout.LiveWindow{ID: 13, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Frame: layout.Rect{X: 400, Y: 300, W: 320, H: 250}})
	popup.winSpace[13] = 100
	popup.all = append(popup.all, layout.ListedWindow{ID: 13, OwnerName: "B"})
	b.Publish(current(popup))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 13})
	ds, _ := reconcileOf(t, out, 13)
	if was, now := mustWindow(t, st, day(7), 3), mustWindow(t, st, day(8), 13); now == was {
		t.Fatalf("window 13 bound to window 3's record %d, want a new window", was)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 13: %v, want adopted where it is", ks)
	}
}

// An agent restarted within 5 minutes of the login's first reconciliation
// still expects the windows: window 2's loading window 12, arriving after the
// restart and two minutes after the login's first reconciliation, is bound to
// its record and restored.
func TestModelAfterAnAgentRestartSoonAfterLoginAWindowOfAnAppAbsentAtTheLoginIsBound(t *testing.T) {
	pending(t)
	st := recordedTwo(t)
	clock := &testClock{at: time.Date(2026, 11, 8, 7, 1, 0, 0, time.UTC)}
	b1, _ := withoutB(t, st, clock)
	b1.Close()

	clock.advance(2 * time.Minute)
	b, out := restartModelAt(t, st, 8, defaultConfig(), clock.now)
	b.Publish(current(holding(testPicture(), bAtLogin)))
	b.Publish(current(loadingTwo()))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	ds, _ := reconcileOf(t, out, 12)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	if was, now := mustWindow(t, st, day(7), 2), mustWindow(t, st, day(8), 12); now != was {
		t.Fatalf("window 12 after the restart bound to record %d, want window 2's record %d", now, was)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// An app's splash window already open at the login's first reconciliation
// leaves its main window expected, as Discord's does: B's splash 13 is new,
// and window 2 back as 12 two minutes later, at its frame on another space
// with a loading title, is bound to its record and restored home.
func TestModelMainWindowArrivingAfterTheAppsSplashAtALoginIsBoundAndRestored(t *testing.T) {
	pending(t)
	st := recordedTwo(t)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	splash := func(p *snapshot) *snapshot {
		p.windows = append(p.windows, layout.LiveWindow{ID: 13, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "B Updater", Frame: layout.Rect{X: 600, Y: 300, W: 500, H: 500}})
		p.winSpace[13] = 100
		p.all = append(p.all, layout.ListedWindow{ID: 13, OwnerName: "B", Title: "B Updater"})
		return p
	}
	clock := &testClock{at: day(8).Add(time.Minute)}
	b, out := restartModelAt(t, st, 8, defaultConfig(), clock.now)
	b.Publish(current(splash(holding(testPicture(), bAtLogin))))
	decisionsOf(t, out, 2) // A's window 1 and the splash, adopted
	was := mustWindow(t, st, day(7), 2)
	if got := mustWindow(t, st, day(8), 13); got == was {
		t.Fatalf("the splash bound to window 2's record %d, want a new window", was)
	}
	clock.advance(2 * time.Minute)
	b.Publish(current(splash(loadingTwo())))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	ds, restore := reconcileOf(t, out, 12)
	if now := mustWindow(t, st, day(8), 12); now != was {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", now, was)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
	if restore == nil || len(restore.Decisions) != 1 || restore.Decisions[0].Seen.Binding != 12 {
		t.Fatalf("restore wanted %+v, want window 12", restore)
	}
}

// awaitMark waits until the record win is marked not standard and returns
// the change that marked it.
func awaitMark(t *testing.T, st *store.Store, win int64) int64 {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		r, err := st.Window(win)
		if err != nil {
			t.Fatal(err)
		}
		if r.UnkeptBy != 0 {
			return r.UnkeptBy
		}
		if time.Now().After(deadline) {
			t.Fatalf("record %d never marked not standard", win)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// notKept collects what the model publishes within d and fails on any
// decision about window wid but unkept, or a restore of it.
func notKept(t *testing.T, out *bus.Subscription, wid uint32, d time.Duration, after string) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case e := <-out.C():
			switch e := e.(type) {
			case TargetChanged:
				for _, dc := range e.Windows {
					if dc.Seen.Binding == wid && dc.Kind != arrangement.Unkept {
						t.Fatalf("after %s: decision %v for window %d, want it neither followed nor restored", after, dc.Kind, wid)
					}
				}
			case RestoreWanted:
				for _, dc := range e.Decisions {
					if dc.Seen.Binding == wid {
						t.Fatalf("after %s: window %d restored", after, wid)
					}
				}
			}
		case <-deadline:
			return
		}
	}
}

// markOne settles window 1 of twoWindows, bound to its record win, as not
// standard and waits for the change that marks the record. It returns that
// change.
func markOne(t *testing.T, b *bus.Bus, st *store.Store, win int64) int64 {
	t.Helper()
	b.Publish(current(withKind(twoWindows(), kindNotStandard, 1)))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	return awaitMark(t, st, win)
}

// A new window is recorded once its kind settles as standard, and not
// before: at startup windows 1 and 2, of unknown kind, get no decision and
// no record; once Current settles them standard, the reconciliation of each
// adopts it.
func TestModelANewWindowIsRecordedOnceItsKindSettlesAsStandard(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(withKind(twoWindows(), kindUnknown, 1, 2)))
	expectNone(t, out, 300*time.Millisecond)
	if n := recordedWindows(t, st); n != 0 {
		t.Fatalf("%d windows recorded before their kinds settled, want none", n)
	}
	b.Publish(current(twoWindows()))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	for _, d := range decisionsOf(t, out, 2) {
		if d.Kind != arrangement.Adopt {
			t.Fatalf("window %d settled standard: %v, want adopt", d.Seen.Binding, d.Kind)
		}
	}
	if n := recordedWindows(t, st); n != 2 {
		t.Fatalf("%d windows recorded once their kinds settled standard, want 2", n)
	}
}

// A new window that isn't standard is never recorded or restored: window 2, not
// standard, gets no decision at startup, when its events settle, or when a
// display change moves it.
func TestModelANewWindowThatIsNotStandardIsNeverRecordedOrRestored(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(withKind(twoWindows(), kindNotStandard, 2)))
	if ds := decisionsOf(t, out, 1); len(ds) != 1 || ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 1 {
		t.Fatalf("startup decisions %+v, want window 1 adopted alone", ds)
	}
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 2})
	expectNone(t, out, 200*time.Millisecond)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	shrunk := withKind(twoWindows(), kindNotStandard, 2)
	shrunk.windows[1].Frame = layout.Rect{X: 10, Y: 10, W: 100, H: 100}
	b.Publish(current(shrunk))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	expectNone(t, out, 300*time.Millisecond)
	if n := recordedWindows(t, st); n != 1 {
		t.Fatalf("%d windows recorded, want window 1 alone", n)
	}
}

// A bound window whose kind settles as not standard has its record marked by
// a change whose outcome for it is unkept. From then on a user move does not
// move its target, and a display change that displaces it does not restore it
// back.
func TestModelABoundWindowSettledAsNotStandardIsMarkedAndThenNeitherFollowedNorRestored(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	win := mustWindow(t, st, loginTime(), 1)
	change := markOne(t, b, st, win)
	entries, err := st.Journal(20)
	if err != nil {
		t.Fatal(err)
	}
	unkept := false
	for _, e := range entries {
		for _, ev := range e.Events {
			unkept = unkept || (e.ID == change && ev.Kind == "unkept" && ev.App == "A")
		}
	}
	if !unkept {
		t.Fatalf("change %d that marked window 1's record has no unkept outcome for it: %+v", change, entries)
	}

	moved := withKind(twoWindows(), kindNotStandard, 1)
	moved.windows[0].Frame.X = 400 // the user's: no display change
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	notKept(t, out, 1, 300*time.Millisecond, "a user move")
	r, err := st.Window(win)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Targets) != 1 || r.Targets[0].Frame.X != 0 {
		t.Fatalf("after a user move window 1's targets are %+v, want its target at x=0 kept", r.Targets)
	}

	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	shrunk := withKind(twoWindows(), kindNotStandard, 1)
	shrunk.windows[0].Frame = layout.Rect{X: 0, Y: 0, W: 50, H: 50}
	b.Publish(current(shrunk))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	notKept(t, out, 1, 300*time.Millisecond, "a display change")
}

// movedWhileMarked marks window 1's record as markOne does, then has the
// user move window 1 to x=400, which leaves its target at x=0. It returns
// the change that marked the record.
func movedWhileMarked(t *testing.T, b *bus.Bus, out *bus.Subscription, st *store.Store, win int64) int64 {
	t.Helper()
	change := markOne(t, b, st, win)
	moved := withKind(twoWindows(), kindNotStandard, 1)
	moved.windows[0].Frame.X = 400
	b.Publish(current(moved))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 1})
	notKept(t, out, 1, 300*time.Millisecond, "a user move of a marked window")
	return change
}

// undo of the change that marked a record clears the mark, journaled as
// undone, and marks the window dirty: the next tick restores the window, read
// as standard again, back to its target with no display change.
func TestModelUndoOfTheChangeThatMarkedARecordClearsTheMarkAndTheNextTickRestoresTheWindow(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	win := mustWindow(t, st, loginTime(), 1)
	change := movedWhileMarked(t, b, out, st, win)
	standard := twoWindows()
	standard.windows[0].Frame.X = 400
	b.Publish(current(standard)) // its kind settled standard again; no reconciliation of its own here
	if _, _, err := st.Undo(change, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r, err := st.Window(win); err != nil || r.UnkeptBy != 0 {
		t.Fatalf("after undo of change %d window 1's record is marked by %d (%v), want unmarked", change, r.UnkeptBy, err)
	}
	entries, err := st.Journal(1)
	if err != nil || len(entries) != 1 || entries[0].Cause != "undo" || len(entries[0].Events) != 1 ||
		entries[0].Events[0].Kind != "undone" || entries[0].Events[0].App != "A" {
		t.Fatalf("journal %+v (%v), want an undo change with window 1 undone", entries, err)
	}
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	_, pw := untilRestore(t, out)
	if len(pw.Decisions) != 1 || pw.Decisions[0].Seen.Binding != 1 {
		t.Fatalf("restore wanted %+v, want window 1", pw.Decisions)
	}
}

// After undo clears a mark, a window whose settled kind is still not
// standard is marked again at its next reconciliation, the tick the undo's
// dirty mark brings, by a change of its own, and is not restored.
func TestModelAfterUndoAWindowStillNotStandardIsMarkedAgainAtItsNextReconciliation(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(twoWindows()))
	decisionsOf(t, out, 2)
	win := mustWindow(t, st, loginTime(), 1)
	change := movedWhileMarked(t, b, out, st, win)
	if _, _, err := st.Undo(change, time.Now()); err != nil {
		t.Fatal(err)
	}
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	notKept(t, out, 1, 300*time.Millisecond, "the tick after the undo")
	if again := awaitMark(t, st, win); again == change {
		t.Fatalf("window 1's record marked by change %d, the undone one; want a new change", again)
	}
}

// A window that comes back in a later login binds to its record though the
// record is marked, and is not kept: not restored at its binding, and neither
// followed nor restored once its kind settles as standard. Window 2's record,
// unmarked, is bound and restored beside it.
func TestModelAFreshWindowBoundToAMarkedRecordIsNotKeptWhateverItsKind(t *testing.T) {
	st := tempStore(t)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(twoWindows()))
	decisionsOf(t, out1, 2)
	settleTitles(t, b1, st, day(7), twoWindows(), 1, 2)
	win := mustWindow(t, st, day(7), 1)
	markOne(t, b1, st, win)
	b1.Close()

	b, out := restartModel(t, st, 8)
	b.Publish(current(withKind(relogged(), kindUnknown, 11, 12))) // fresh windows: no kind settled yet
	kinds, restore := untilRestore(t, out)
	if now, _ := st.WindowByBinding(day(8), 11); now != win {
		t.Fatalf("window 11 bound to record %d, want window 1's marked record %d", now, win)
	}
	for _, k := range kinds[11] {
		if k != arrangement.Unkept {
			t.Fatalf("window 11, bound to a marked record: %v, want it neither followed nor restored", kinds[11])
		}
	}
	wanted := map[uint32]bool{}
	for _, d := range restore.Decisions {
		wanted[d.Seen.Binding] = true
	}
	if wanted[11] || !wanted[12] {
		t.Fatalf("restore wanted for %v, want 12 alone", wanted)
	}
	b.Publish(RestoreEnded{Stamp: event.Now()})
	notKept(t, out, 11, 300*time.Millisecond, "the restore of window 12")
	standard := relogged()
	standard.windows[0].Frame.X = 400
	b.Publish(current(standard)) // 11 settles standard, moved by the user
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 11})
	notKept(t, out, 11, 300*time.Millisecond, "window 11 settled standard and moved")
	if r, err := st.Window(win); err != nil || r.UnkeptBy == 0 {
		t.Fatalf("window 1's record unmarked (%v) after its window settled standard, want the mark kept", err)
	}
}

// A window of unknown kind bound to an unmarked record is kept as today: in
// a later login windows 11 and 12, no kind settled, bind to their records
// and are restored. A new window 13 beside them, also of unknown kind, is not
// recorded.
func TestModelAWindowOfUnknownKindBoundToAnUnmarkedRecordIsRestored(t *testing.T) {
	st := tempStore(t)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	b1, out1 := restartModel(t, st, 7)
	b1.Publish(current(twoWindows()))
	decisionsOf(t, out1, 2)
	settleTitles(t, b1, st, day(7), twoWindows(), 1, 2)
	b1.Close()

	b, out := restartModel(t, st, 8)
	after := relogged()
	after.windows = append(after.windows, layout.LiveWindow{ID: 13, OwnerPID: 22, OwnerName: "C", Title: "new", Frame: layout.Rect{X: 5, Y: 5, W: 60, H: 60}})
	after.winSpace[13] = 100
	after.all = append(after.all, layout.ListedWindow{ID: 13, OwnerName: "C", Title: "new"})
	b.Publish(current(withKind(after, kindUnknown, 11, 12, 13)))
	kinds, restore := untilRestore(t, out)
	wanted := map[uint32]bool{}
	for _, d := range restore.Decisions {
		wanted[d.Seen.Binding] = true
	}
	for _, wid := range []uint32{11, 12} {
		if ks := kinds[wid]; len(ks) != 1 || ks[0] != arrangement.Restore || !wanted[wid] {
			t.Fatalf("window %d of unknown kind: %v, restore wanted %v; want bound and restored", wid, ks, wanted[wid])
		}
	}
	if ks := kinds[13]; len(ks) != 0 {
		t.Fatalf("new window 13 of unknown kind: %v, want no decision", ks)
	}
	if win, err := st.WindowByBinding(day(8), 13); err != nil || win != 0 {
		t.Fatalf("new window 13 of unknown kind recorded as %d (%v), want no record", win, err)
	}
}

// A and B are the fixtures' apps: A, with no bundle id, owns window 1 and B
// window 2.
var (
	appA = arrangement.App{Name: "A"}
	appB = arrangement.App{Bundle: "b.app", Name: "B"}
)

// running is app a running as pid.
func running(a arrangement.App, pid int) arrangement.RunningApp {
	return arrangement.RunningApp{App: a, PID: pid}
}

// withApps holds in Current p the running app of each of p's windows, hidden
// for the pids given and shown otherwise.
func withApps(p *snapshot, hidden ...int) *snapshot {
	if p.apps == nil {
		p.apps = map[int]arrangement.AppSeen{}
	}
	for _, w := range p.windows {
		p.apps[w.OwnerPID] = arrangement.AppSeen{RunningApp: running(arrangement.App{Bundle: w.BundleID, Name: w.OwnerName}, w.OwnerPID)}
	}
	for _, pid := range hidden {
		a := p.apps[pid]
		a.Hidden = true
		p.apps[pid] = a
	}
	return p
}

// launchedAt is withApps with every process launched at at.
func launchedAt(p *snapshot, at time.Time) *snapshot {
	withApps(p)
	for pid, a := range p.apps {
		a.Launched = at
		p.apps[pid] = a
	}
	return p
}

// holding holds in Current p each running app given, a window's or not.
func holding(p *snapshot, apps ...arrangement.AppSeen) *snapshot {
	if p.apps == nil {
		p.apps = map[int]arrangement.AppSeen{}
	}
	for _, a := range apps {
		p.apps[a.PID] = a
	}
	return p
}

// appChanged publishes Current p and running app r's AppChanged in the hidden
// state p holds it in, as the screen does after a hide or show notification
// or the app's launch.
func appChanged(b *bus.Bus, p *snapshot, r arrangement.RunningApp) {
	b.Publish(current(p))
	b.Publish(AppChanged{Stamp: event.Now(), AppSeen: arrangement.AppSeen{RunningApp: r, Hidden: p.apps[r.PID].Hidden}})
}

// appModel runs a model on st for the login session begun at that day of
// November 2026, on its own bus, with reconciliations timed by now.
func appModel(t *testing.T, st *store.Store, day int, cfg config, now func() time.Time) (*bus.Bus, *bus.Subscription) {
	b := bus.New()
	out := b.Subscribe("t", TargetChanged{}, RestoreWanted{})
	m := newModel(b, st, cfg)
	m.session = func() time.Time { return time.Date(2026, 11, day, 7, 0, 0, 0, time.UTC) }
	m.now = now
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.run(ctx)
	return b, out
}

// collectApps collects the app decisions of TargetChanged events, by app
// name, until n are seen.
func collectApps(t *testing.T, out *bus.Subscription, n int) map[string][]arrangement.AppDecision {
	t.Helper()
	got := map[string][]arrangement.AppDecision{}
	seen := 0
	deadline := time.After(2 * time.Second)
	for seen < n {
		select {
		case e := <-out.C():
			if tc, ok := e.(TargetChanged); ok {
				for _, d := range tc.Apps {
					got[d.Seen.Name] = append(got[d.Seen.Name], d)
					seen++
				}
			}
		case <-deadline:
			t.Fatalf("got %d of %d app decisions: %+v", seen, n, got)
		}
	}
	return got
}

// appKinds are the kinds of ds.
func appKinds(ds []arrangement.AppDecision) []arrangement.Kind {
	out := make([]arrangement.Kind, len(ds))
	for i, d := range ds {
		out[i] = d.Kind
	}
	return out
}

// isKinds reports whether ds are of kinds want, in order.
func isKinds(ds []arrangement.AppDecision, want ...arrangement.Kind) bool {
	got := appKinds(ds)
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// untilAppRestore collects the app decisions by app name until a
// RestoreWanted that carries an app arrives.
func untilAppRestore(t *testing.T, out *bus.Subscription) (map[string][]arrangement.AppDecision, RestoreWanted) {
	t.Helper()
	got := map[string][]arrangement.AppDecision{}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case e := <-out.C():
			switch e := e.(type) {
			case TargetChanged:
				for _, d := range e.Apps {
					got[d.Seen.Name] = append(got[d.Seen.Name], d)
				}
			case RestoreWanted:
				if len(e.Apps) > 0 {
					return got, e
				}
			}
		case <-deadline:
			t.Fatalf("no restore of an app; app decisions %+v", got)
		}
	}
}

// noAppChange fails if a decision about an app or a restore of an app
// arrives within d.
func noAppChange(t *testing.T, out *bus.Subscription, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case e := <-out.C():
			switch e := e.(type) {
			case TargetChanged:
				if len(e.Apps) > 0 {
					t.Fatalf("unexpected app decisions %+v", e.Apps)
				}
			case RestoreWanted:
				if len(e.Apps) > 0 {
					t.Fatalf("unexpected restore of apps %+v", e.Apps)
				}
			}
		case <-deadline:
			return
		}
	}
}

// restoresB fails unless restore carries exactly B, running as pid, to be
// restored to hidden target want.
func restoresB(t *testing.T, restore RestoreWanted, pid int, want bool) {
	t.Helper()
	if len(restore.Apps) != 1 || restore.Apps[0].Kind != arrangement.Restore || restore.Apps[0].Seen.App != appB ||
		restore.Apps[0].Seen.PID != pid || restore.Apps[0].Want != want {
		t.Fatalf("restore of apps %+v, want B (pid %d) restored to hidden %v", restore.Apps, pid, want)
	}
}

// appTargetOf is a's hidden target in st.
func appTargetOf(t *testing.T, st *store.Store, a arrangement.App) arrangement.AppRecorded {
	t.Helper()
	r, err := st.AppTarget(a)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// again is twoWindows in a later login session: A back as pid 20 with window
// 11, B as pid 21 with window 12, each where it was.
func again() *snapshot {
	p := twoWindows()
	p.windows[0].ID, p.windows[0].OwnerPID = 11, 20
	p.windows[1].ID, p.windows[1].OwnerPID = 12, 21
	p.winSpace = map[uint32]uint64{11: 100, 12: 200}
	p.all = []layout.ListedWindow{{ID: 11, OwnerName: "A", Title: "one"}, {ID: 12, OwnerName: "B", Title: "two"}}
	return p
}

// launchedB is testPicture with window wid of B, launched as pid, where
// window 2 was: s2 at 10,10 200x200.
func launchedB(pid int, wid uint32) *snapshot {
	p := testPicture()
	p.windows = append(p.windows, layout.LiveWindow{ID: wid, OwnerPID: pid, OwnerName: "B", BundleID: "b.app", Title: "two", Frame: layout.Rect{X: 10, Y: 10, W: 200, H: 200}})
	p.winSpace[wid] = 200
	p.all = append(p.all, layout.ListedWindow{ID: wid, OwnerName: "B", Title: "two"})
	return p
}

// launchB publishes B's launch as pid: the launch, B in Current with no
// window yet, then its window wid where window 2 was, and that window's
// settle.
func launchB(b *bus.Bus, pid int, wid uint32, hidden bool) {
	b.Publish(event.AppLaunched{Stamp: event.Now(), RunningApp: running(appB, pid)})
	before := holding(withApps(testPicture()), arrangement.AppSeen{RunningApp: running(appB, pid), Hidden: hidden})
	after := withApps(launchedB(pid, wid))
	if hidden {
		withApps(after, pid)
	}
	appChanged(b, before, running(appB, pid))
	b.Publish(current(after))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: wid})
}

// loginRestoreOfB records B's hidden target, hidden, at login 7, then starts
// login 8 with B reopened shown as pid 21, which restores B; it returns once
// the restore is wanted.
func loginRestoreOfB(t *testing.T, st *store.Store) (*bus.Bus, *bus.Subscription) {
	t.Helper()
	b1, out1 := appModel(t, st, 7, defaultConfig(), time.Now)
	b1.Publish(current(withApps(twoWindows(), 11)))
	collectApps(t, out1, 2)
	b1.Close()
	b, out := appModel(t, st, 8, defaultConfig(), time.Now)
	b.Publish(current(withApps(again())))
	got, restore := untilAppRestore(t, out)
	if !isKinds(got["B"], arrangement.Dirty, arrangement.Restore) {
		t.Fatalf("login 8, B reopened shown: %v, want dirty and restored", appKinds(got["B"]))
	}
	restoresB(t, restore, 21, true)
	return b, out
}

// An app with no hidden target is adopted as it is.
func TestModelStartupAdoptsEachAppsHiddenStateAsItIs(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(withApps(twoWindows(), 11)))
	got := collectApps(t, out, 2)
	if a := got["A"]; !isKinds(a, arrangement.Adopt) || a[0].Seen.Hidden {
		t.Fatalf("A at startup: %+v, want adopted shown", a)
	}
	if bb := got["B"]; !isKinds(bb, arrangement.Adopt) || !bb[0].Seen.Hidden {
		t.Fatalf("B at startup: %+v, want adopted hidden", bb)
	}
	if r := appTargetOf(t, st, appB); !r.Targeted || !r.Hidden {
		t.Fatalf("B's hidden target %+v, want hidden", r)
	}
	if r := appTargetOf(t, st, appA); !r.Targeted || r.Hidden {
		t.Fatalf("A's hidden target %+v, want shown", r)
	}
}

// A user's hide moves the app's hidden target to hidden, and a show moves it
// back; neither is restored.
func TestModelAUsersHideMovesTheAppsHiddenTargetAndAShowMovesItBack(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(withApps(twoWindows())))
	collectApps(t, out, 2)
	appChanged(b, withApps(twoWindows(), 11), running(appB, 11))
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || !bb[0].Seen.Hidden {
		t.Fatalf("after the user hid B: %+v, want B adopted hidden", bb)
	}
	if r := appTargetOf(t, st, appB); !r.Hidden {
		t.Fatalf("B's hidden target %+v after the user hid it, want hidden", r)
	}
	appChanged(b, withApps(twoWindows()), running(appB, 11))
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || bb[0].Seen.Hidden {
		t.Fatalf("after the user showed B: %+v, want B adopted shown", bb)
	}
	if r := appTargetOf(t, st, appB); r.Hidden {
		t.Fatalf("B's hidden target %+v after the user showed it, want shown", r)
	}
	noAppChange(t, out, 200*time.Millisecond)
}

// At a login an app already running at the login's first reconciliation and
// off its hidden target is restored; an app at its hidden target is left.
func TestModelAtALoginAnAppRunningAtTheFirstReconciliationIsRestoredToItsHiddenTarget(t *testing.T) {
	st := tempStore(t)
	b1, out1 := appModel(t, st, 7, defaultConfig(), time.Now)
	b1.Publish(current(withApps(twoWindows())))
	collectApps(t, out1, 2)
	appChanged(b1, withApps(twoWindows(), 11), running(appB, 11)) // the user hides B
	collectApps(t, out1, 1)
	b1.Close()
	b, out := appModel(t, st, 8, defaultConfig(), time.Now)
	b.Publish(current(withApps(again()))) // macOS reopened B shown
	got, restore := untilAppRestore(t, out)
	if !isKinds(got["B"], arrangement.Dirty, arrangement.Restore) || len(got["A"]) != 0 {
		t.Fatalf("login 8: A %v, B %v; want nothing for A and B dirty and restored", appKinds(got["A"]), appKinds(got["B"]))
	}
	restoresB(t, restore, 21, true)
}

// At a login an app opened within 5 minutes of the login's first
// reconciliation is present at it, and is restored to its hidden target at
// its first reconciliation with a window, whatever its launch did before.
func TestModelAtALoginAnAppOpenedWithinFiveMinutesOfTheFirstReconciliationIsRestoredToItsHiddenTarget(t *testing.T) {
	st := tempStore(t)
	b1, out1 := appModel(t, st, 7, defaultConfig(), time.Now)
	b1.Publish(current(withApps(twoWindows(), 11)))
	collectApps(t, out1, 2)
	b1.Close()
	clock := &testClock{at: time.Date(2026, 11, 8, 7, 1, 0, 0, time.UTC)}
	b, out := appModel(t, st, 8, defaultConfig(), clock.now)
	b.Publish(current(withApps(testPicture()))) // B not open yet
	clock.waitRead(t)
	clock.advance(time.Minute)
	launchB(b, 21, 12, false)
	got, restore := untilAppRestore(t, out)
	if !isKinds(got["B"], arrangement.Dirty, arrangement.Restore) {
		t.Fatalf("B opened a minute into login 8: %v, want dirty and restored", appKinds(got["B"]))
	}
	restoresB(t, restore, 21, true)
}

// An app the user launches after the login's 5 minutes keeps the hidden state
// it opens in, and its hidden target follows it.
func TestModelAnAppLaunchedByTheUserAfterTheLoginKeepsItsStateAndItsTargetFollows(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)}
	b, out := appModel(t, st, 7, defaultConfig(), clock.now)
	b.Publish(current(withApps(twoWindows(), 11)))
	collectApps(t, out, 2)
	b.Publish(current(withApps(testPicture()))) // B quits
	clock.advance(10 * time.Minute)
	launchB(b, 21, 12, false)
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || bb[0].Seen.Hidden || bb[0].Seen.PID != 21 {
		t.Fatalf("B launched shown by the user: %+v, want B (pid 21) adopted shown", bb)
	}
	noAppChange(t, out, 300*time.Millisecond)
	if r := appTargetOf(t, st, appB); r.Hidden {
		t.Fatalf("B's hidden target %+v, want shown", r)
	}
}

// No user launches an app while the session is locked or its screens
// asleep: an app launched then (WhatsApp relaunching itself about 10 s after
// a lock or a screen sleep) is restored to its hidden target when the hold
// ends.
func TestModelAnAppLaunchedDuringAHoldIsRestoredToItsHiddenTargetWhenTheHoldEnds(t *testing.T) {
	for _, c := range []struct {
		name       string
		begin, end event.Event
	}{
		{"locked", event.SessionLocked{Stamp: event.Now()}, event.SessionUnlocked{Stamp: event.Now()}},
		{"screens asleep", event.ScreensSlept{Stamp: event.Now()}, event.ScreensWoke{Stamp: event.Now()}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := tempStore(t)
			clock := &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)}
			b, out := appModel(t, st, 7, defaultConfig(), clock.now)
			b.Publish(current(withApps(twoWindows(), 11)))
			collectApps(t, out, 2)
			clock.advance(10 * time.Minute)
			b.Publish(c.begin)
			b.Publish(current(withApps(testPicture()))) // B quits
			launchB(b, 21, 12, false)                   // and relaunches itself, shown
			noAppChange(t, out, 300*time.Millisecond)
			b.Publish(c.end)
			got, restore := untilAppRestore(t, out)
			if !isKinds(got["B"], arrangement.Dirty, arrangement.Restore) {
				t.Fatalf("B relaunched during the hold, at its end: %v, want dirty and restored", appKinds(got["B"]))
			}
			restoresB(t, restore, 21, true)
		})
	}
}

// A restore that does not take leaves the app's hidden target, and the app
// dirty with the restore tried, which the tick does not restore again.
func TestModelAFailedAppRestoreLeavesTheHiddenTarget(t *testing.T) {
	st := tempStore(t)
	b, out := loginRestoreOfB(t, st)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // B still shown
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Failed) || !bb[0].Want {
		t.Fatalf("after a restore that did not hide B: %+v, want a failed restore naming the hidden target", bb)
	}
	if r := appTargetOf(t, st, appB); !r.Hidden || !r.Dirty || r.Progress != arrangement.Attempted {
		t.Fatalf("B's hidden target %+v, want hidden, dirty with the restore tried", r)
	}
	b.Publish(Tick{Stamp: event.Now(), N: 1}) // the tick restores only apps with no restore tried
	noAppChange(t, out, 300*time.Millisecond)
}

// The agent's own hide, reported after its restore ended, brings the app to
// its hidden target: clean, the target unmoved.
func TestModelTheAgentsOwnHideReportedAfterTheRestoreEndsCleansTheApp(t *testing.T) {
	st := tempStore(t)
	b, out := loginRestoreOfB(t, st)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // the hide's report is late
	collectApps(t, out, 1)                      // failed
	appChanged(b, withApps(again(), 21), running(appB, 21))
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Clean) {
		t.Fatalf("after the agent's hide of B was reported: %v, want clean", appKinds(bb))
	}
	if r := appTargetOf(t, st, appB); !r.Hidden || r.Dirty {
		t.Fatalf("B's hidden target %+v, want hidden and clean", r)
	}
}

// An app that shows itself after the agent hid it at a login is the user's,
// however soon after the restore: a restore is no system cause for an app,
// since the agent's own hide or show lands the app on its target.
func TestModelAnAppShowingItselfAfterTheAgentHidItAtALoginIsTheUsers(t *testing.T) {
	st := tempStore(t)
	b, out := loginRestoreOfB(t, st)
	appChanged(b, withApps(again(), 21), running(appB, 21)) // the agent's hide, during the restore
	b.Publish(RestoreEnded{Stamp: event.Now()})
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Clean) {
		t.Fatalf("after the restore hid B: %v, want clean", appKinds(bb))
	}
	appChanged(b, withApps(again()), running(appB, 21)) // B shows itself
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || bb[0].Seen.Hidden {
		t.Fatalf("after B showed itself: %+v, want B adopted shown", bb)
	}
	noAppChange(t, out, 200*time.Millisecond)
}

// An agent restart is not a login: an app's hidden state that differs from
// its target at the restart changed for the user.
func TestModelAnAgentRestartTreatsAnAppsHiddenStateDifferenceAsTheUsers(t *testing.T) {
	st := tempStore(t)
	b1, out1 := appModel(t, st, 7, defaultConfig(), time.Now)
	b1.Publish(current(withApps(twoWindows())))
	collectApps(t, out1, 2)
	b1.Close()
	b, out := appModel(t, st, 7, defaultConfig(), time.Now)
	b.Publish(current(withApps(twoWindows(), 11))) // B hidden while the agent was down
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || !bb[0].Seen.Hidden {
		t.Fatalf("restart with B hidden: %+v, want B adopted hidden", bb)
	}
	noAppChange(t, out, 200*time.Millisecond)
}

// An unmanaged app's hidden state is never recorded or restored.
func TestModelAnUnmanagedAppsHiddenStateIsNeverRecordedOrRestored(t *testing.T) {
	st := tempStore(t)
	cfg := defaultConfig()
	cfg.Unmanaged = []string{"b.app"}
	b, out := appModel(t, st, 7, cfg, time.Now)
	b.Publish(current(withApps(twoWindows(), 11)))
	if got := collectApps(t, out, 1); len(got["A"]) != 1 || len(got["B"]) != 0 {
		t.Fatalf("startup: %+v, want A's hidden state adopted and nothing for B", got)
	}
	appChanged(b, withApps(twoWindows()), running(appB, 11))
	noAppChange(t, out, 300*time.Millisecond)
	if r := appTargetOf(t, st, appB); r.Targeted {
		t.Fatalf("listed B has hidden target %+v, want none", r)
	}
}

// Undo of the change that moved an app's hidden target reverts the target
// and marks the app dirty; the next tick restores the app.
func TestModelUndoOfAnAppsHideRevertsItsTargetAndTheTickRestoresTheApp(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(withApps(twoWindows())))
	collectApps(t, out, 2)
	appChanged(b, withApps(twoWindows(), 11), running(appB, 11)) // the user hides B
	collectApps(t, out, 1)
	j, err := st.Journal(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Undo(j[0].ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r := appTargetOf(t, st, appB); r.Hidden || !r.Dirty || r.Progress != arrangement.Untried {
		t.Fatalf("B's hidden target after undo %+v, want shown, dirty with no restore tried", r)
	}
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	got, restore := untilAppRestore(t, out)
	if !isKinds(got["B"], arrangement.Restore) {
		t.Fatalf("tick after the undo: %v, want a restore of B", appKinds(got["B"]))
	}
	restoresB(t, restore, 11, false)
}

// A display change is no system cause for an app: a hide during one is the
// user's.
func TestModelAnAppHiddenDuringADisplayChangeIsTheUsers(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(withApps(twoWindows())))
	collectApps(t, out, 2)
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	appChanged(b, withApps(twoWindows(), 11), running(appB, 11))
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || !bb[0].Seen.Hidden {
		t.Fatalf("B hidden during a display change: %+v, want B adopted hidden", bb)
	}
	noAppChange(t, out, 200*time.Millisecond)
}

// A settled display change is a fresh cause: an app whose restore failed is
// restored again, as a window is.
func TestModelADisplaySettleRetriesAFailedAppRestore(t *testing.T) {
	st := tempStore(t)
	b, out := loginRestoreOfB(t, st)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // B still shown
	collectApps(t, out, 1)                      // failed
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	got, restore := untilAppRestore(t, out)
	if !isKinds(got["B"], arrangement.Restore) {
		t.Fatalf("display settled after B's failed restore: %v, want a restore", appKinds(got["B"]))
	}
	restoresB(t, restore, 21, true)
}

// A user's show of an app after its hide failed is the user's: the hidden
// target follows it to shown and the app is clean, so a later display settle
// does not hide it. Here the user hides and shows B while a display change
// runs, so the settle compares B shown after a change to its hidden state.
func TestModelAUsersShowAfterAFailedHideMovesTheHiddenTargetToShown(t *testing.T) {
	st := tempStore(t)
	b, out := loginRestoreOfB(t, st)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // B still shown
	collectApps(t, out, 1)                      // failed
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	appChanged(b, withApps(again(), 21), running(appB, 21)) // the user hides B
	appChanged(b, withApps(again()), running(appB, 21))     // and shows it
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || bb[0].Seen.Hidden {
		t.Fatalf("B shown by the user after its failed hide: %+v, want B adopted shown", bb)
	}
	if r := appTargetOf(t, st, appB); r.Hidden || r.Dirty {
		t.Fatalf("B's hidden target %+v, want shown and clean", r)
	}
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	b.Publish(DisplayQuiet{Stamp: event.Now()})
	noAppChange(t, out, 300*time.Millisecond)
}

// A launch during a hold is a system cause whatever an earlier restore did:
// an app whose restore failed and which relaunches itself during a hold, a
// new running app, is restored again when the hold ends.
func TestModelAnAppWithAFailedRestoreRelaunchedDuringAHoldIsRestoredAgainWhenTheHoldEnds(t *testing.T) {
	st := tempStore(t)
	b, out := loginRestoreOfB(t, st)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // B still shown
	collectApps(t, out, 1)                      // failed
	b.Publish(event.SessionLocked{Stamp: event.Now()})
	gone := again() // B quits
	gone.windows = gone.windows[:1]
	gone.all = gone.all[:1]
	delete(gone.winSpace, 12)
	withApps(gone)
	b.Publish(current(gone))
	b.Publish(event.AppLaunched{Stamp: event.Now(), RunningApp: running(appB, 22)})
	appChanged(b, holding(gone, arrangement.AppSeen{RunningApp: running(appB, 22)}), running(appB, 22)) // and relaunches itself, shown
	back := again()
	back.windows[1].ID, back.windows[1].OwnerPID = 13, 22
	back.winSpace = map[uint32]uint64{11: 100, 13: 200}
	back.all[1].ID = 13
	b.Publish(current(withApps(back)))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 13})
	noAppChange(t, out, 300*time.Millisecond)
	b.Publish(event.SessionUnlocked{Stamp: event.Now()})
	got, restore := untilAppRestore(t, out)
	if !isKinds(got["B"], arrangement.Dirty, arrangement.Restore) {
		t.Fatalf("B relaunched during the hold after its failed restore, at the hold's end: %v, want dirty and restored", appKinds(got["B"]))
	}
	restoresB(t, restore, 22, true)
}

// An app has one hidden target across arrangements: at a login on another
// display set, an app off the target it took on the laptop alone is
// restored.
func TestModelAnAppsHiddenTargetHoldsAcrossArrangements(t *testing.T) {
	st := tempStore(t)
	b1, out1 := appModel(t, st, 7, defaultConfig(), time.Now)
	b1.Publish(current(withApps(twoWindows(), 11))) // the laptop alone: B hidden
	collectApps(t, out1, 2)
	b1.Close()
	dual := again() // login 8 with D2 attached, B reopened shown
	dual.spaces = append(dual.spaces, layout.SavedSpace{UUID: "s9", DisplayUUID: "D2"})
	dual.displays = append(dual.displays, layout.CurrentDisplay{UUID: "D2", Spaces: []layout.CurrentSpace{{ID: 900, UUID: "s9"}}})
	dual.idToKey[900] = "s9"
	dual.current[900] = true
	dual.currentOf["D2"] = 900
	b, out := appModel(t, st, 8, defaultConfig(), time.Now)
	b.Publish(current(withApps(dual)))
	got, restore := untilAppRestore(t, out)
	if !isKinds(got["B"], arrangement.Dirty, arrangement.Restore) {
		t.Fatalf("login 8 on D1 and D2, B shown: %v, want dirty and restored", appKinds(got["B"]))
	}
	restoresB(t, restore, 21, true)
}

// Anki's launcher: a running app with no window, a second process of an app
// whose other process owns its windows, never moves the app's hidden target,
// which Reconcile takes from the running app whose windows it keeps.
func TestModelAWindowlessRunningAppNeverMovesTheHiddenTarget(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	launcher := running(appB, 31)
	hiddenLauncher := func() *snapshot {
		return holding(withApps(twoWindows()), arrangement.AppSeen{RunningApp: launcher, Hidden: true})
	}
	b.Publish(current(hiddenLauncher()))
	if bb := collectApps(t, out, 2)["B"]; !isKinds(bb, arrangement.Adopt) || bb[0].Seen.Hidden || bb[0].Seen.PID != 11 {
		t.Fatalf("startup with B's launcher hidden: %+v, want B (pid 11) adopted shown", bb)
	}
	appChanged(b, holding(withApps(twoWindows()), arrangement.AppSeen{RunningApp: launcher}), launcher) // the launcher shown
	appChanged(b, hiddenLauncher(), launcher)                                                           // and hidden again
	noAppChange(t, out, 300*time.Millisecond)
	if r := appTargetOf(t, st, appB); !r.Targeted || r.Hidden {
		t.Fatalf("B's hidden target %+v, want shown", r)
	}
}

// An app is compared only once Current holds the running app of its windows:
// a window can be read before its app's launch reaches Current, and until
// then the app's hidden state is unknown.
func TestModelAnAppIsComparedOnlyOnceCurrentHoldsTheRunningAppOfItsWindows(t *testing.T) {
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	b.Publish(current(holding(twoWindows(), arrangement.AppSeen{RunningApp: running(appA, 10)}))) // B's launch not in Current yet
	if got := collectApps(t, out, 1); len(got["A"]) != 1 || len(got["B"]) != 0 {
		t.Fatalf("startup with B's running app unknown: %+v, want A's hidden state adopted and nothing for B", got)
	}
	noAppChange(t, out, 200*time.Millisecond)
	appChanged(b, withApps(twoWindows(), 11), running(appB, 11)) // B's launch, hidden
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || !bb[0].Seen.Hidden {
		t.Fatalf("after B's launch reached Current: %+v, want B adopted hidden", bb)
	}
}

// Two running apps of B that both own windows Reconcile keeps leave B's hidden
// state ambiguous, so the agent reports a failure naming B and both pids and
// compares nothing for B; the windows reconcile as usual and A is unaffected.
func TestModelAnAppWithTwoRunningAppsOwningKeptWindowsIsReportedAndNotCompared(t *testing.T) {
	_, u := captureFailures(t)
	st := tempStore(t)
	b, out := startModelWith(t, st, displayGrace)
	p := twoWindows()
	p.windows = append(p.windows, layout.LiveWindow{ID: 3, OwnerPID: 31, OwnerName: "B", BundleID: "b.app", Title: "three", Frame: layout.Rect{X: 20, Y: 20, W: 200, H: 200}})
	p.winSpace[3] = 200
	p.all = append(p.all, layout.ListedWindow{ID: 3, OwnerName: "B", Title: "three"})
	b.Publish(current(withApps(p)))
	if got := collectApps(t, out, 1); len(got["A"]) != 1 || len(got["B"]) != 0 {
		t.Fatalf("startup with two running apps of B owning windows: %+v, want A's hidden state adopted and nothing for B", got)
	}
	noAppChange(t, out, 300*time.Millisecond)
	var reported bool
	for _, f := range u.failures() {
		if l := f.String(); strings.Contains(l, "B") && strings.Contains(l, "11") && strings.Contains(l, "31") {
			reported = true
		}
	}
	if !reported {
		t.Fatalf("failures %+v, want one naming B and its pids 11 and 31", u.failures())
	}
	if r := appTargetOf(t, st, appB); r.Targeted {
		t.Fatalf("B's hidden target %+v, want none", r)
	}
}

// A failed restore is reported once, when the restore ends: until a fresh
// cause or a change to the app's hidden state, a later reconciliation of the
// app's windows makes no decision about it, and its hidden target and dirty
// mark stay.
func TestModelAnAppsFailedRestoreIsReportedOnceUntilAFreshCause(t *testing.T) {
	st := tempStore(t)
	b, out := loginRestoreOfB(t, st)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // B still shown
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Failed) {
		t.Fatalf("after a restore that did not hide B: %v, want a failed restore", appKinds(bb))
	}
	b.Publish(current(withApps(again())))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	noAppChange(t, out, 300*time.Millisecond)
	if r := appTargetOf(t, st, appB); !r.Hidden || !r.Dirty || r.Progress != arrangement.Attempted {
		t.Fatalf("B's hidden target %+v, want hidden, dirty with the restore tried", r)
	}
}

// A user's relaunch of an app whose restore failed is the user's change: the
// new running app, compared once it has a window, is adopted in the hidden
// state it opened in, and the app is clean.
func TestModelAUsersRelaunchOfAnAppWhoseRestoreFailedIsTheUsers(t *testing.T) {
	st := tempStore(t)
	b, out := loginRestoreOfB(t, st)
	b.Publish(RestoreEnded{Stamp: event.Now()}) // B still shown
	collectApps(t, out, 1)                      // failed
	gone := again()                             // the user quits B
	gone.windows = gone.windows[:1]
	gone.all = gone.all[:1]
	delete(gone.winSpace, 12)
	withApps(gone)
	b.Publish(current(gone))
	b.Publish(event.AppLaunched{Stamp: event.Now(), RunningApp: running(appB, 22)})
	appChanged(b, holding(gone, arrangement.AppSeen{RunningApp: running(appB, 22)}), running(appB, 22)) // and relaunches it, shown
	back := again()
	back.windows[1].ID, back.windows[1].OwnerPID = 13, 22
	back.winSpace = map[uint32]uint64{11: 100, 13: 200}
	back.all[1].ID = 13
	b.Publish(current(withApps(back)))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 13})
	if bb := collectApps(t, out, 1)["B"]; !isKinds(bb, arrangement.Adopt) || bb[0].Seen.Hidden || bb[0].Seen.PID != 22 {
		t.Fatalf("B relaunched shown by the user after its failed restore: %+v, want B (pid 22) adopted shown", bb)
	}
	if r := appTargetOf(t, st, appB); r.Hidden || r.Dirty {
		t.Fatalf("B's hidden target %+v, want shown and clean", r)
	}
}

// A restore names, for each running app, the spaces of its other windows,
// as the windows stand: an app's window known to be not standard is left
// out, and one whose kind has not settled is named. Window 2 of B (pid 11)
// is restored to s2 (200).
func TestModelARestoreNamesTheSpacesOfEachAppsOtherWindows(t *testing.T) {
	for _, c := range []struct {
		name   string
		second *windowKind // the kind of B's other window, nil when it has none
		on     uint64      // the other window's space
		others []uint64
	}{
		{"one window", nil, 0, nil},
		{"and one not standard", kindOf(kindNotStandard), 100, nil},
		{"and one of unknown kind", kindOf(kindUnknown), 100, []uint64{100}},
		{"and a second standard", kindOf(kindStandard), 100, []uint64{100}},
		{"one other window, on the target", kindOf(kindStandard), 200, []uint64{200}},
	} {
		t.Run(c.name, func(t *testing.T) {
			picture := func() *snapshot {
				p := twoWindows()
				if c.second != nil {
					p.windows = append(p.windows, layout.LiveWindow{ID: 3, OwnerPID: 11, OwnerName: "B", BundleID: "b.app", Title: "three", Frame: layout.Rect{X: 700, Y: 10, W: 300, H: 300}})
					p.winSpace[3] = c.on
					p.all = append(p.all, layout.ListedWindow{ID: 3, OwnerName: "B", Title: "three"})
					withKind(p, *c.second, 3)
				}
				return p
			}
			b, out := startModel(t)
			b.Publish(current(picture()))
			expectEvent(t, out, TargetChanged{}, 2*time.Second)
			b.Publish(DisplayBurstBegan{Stamp: event.Now()})
			moved := picture()
			moved.winSpace[2] = 100
			b.Publish(current(moved))
			b.Publish(DisplayQuiet{Stamp: event.Now()})
			for {
				select {
				case e := <-out.C():
					rw, ok := e.(RestoreWanted)
					if !ok {
						continue
					}
					if got := rw.AppWindows.others(11, 2); len(rw.Decisions) != 1 || rw.Decisions[0].Seen.Binding != 2 || !slices.Equal(got, c.others) {
						t.Fatalf("restore of %+v naming B's (11) other windows on %v, want window 2 and %v", rw.Decisions, got, c.others)
					}
					return
				case <-time.After(2 * time.Second):
					t.Fatal("no restore wanted")
				}
			}
		})
	}
}

func kindOf(k windowKind) *windowKind { return &k }

// others is the spaces of the windows of running app pid other than wid,
// in ascending order.
func (a appWindows) others(pid int, wid uint32) []uint64 {
	var out []uint64
	for w, sp := range a[pid] {
		if w != wid {
			out = append(out, sp)
		}
	}
	slices.Sort(out)
	return out
}
