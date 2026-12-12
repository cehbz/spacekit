package main

import (
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
	"github.com/cehbz/spacekit/internal/store"
)

// The relaunch tests (DESIGN.md, App and Binding): an app's windows carry
// over its relaunch in the same login session. B's windows are recorded on s2
// at the login of day 7; ten minutes on, past the login's 5 minutes, B quits
// and relaunches, and its windows come back on s1 at their frames, titled
// as iTerm's are at launch, with the host name: frame and recency alone
// score below a new window's margin, and the carry-over ratio lifts them
// above it.

var (
	bTwo   = layout.Rect{X: 10, Y: 10, W: 200, H: 200}
	bThree = layout.Rect{X: 400, Y: 300, W: 300, H: 250}
)

// stampAt is an event stamped at the clock's time, without counting a read.
func stampAt(c *testClock, after time.Duration) event.Stamp {
	c.mu.Lock()
	defer c.mu.Unlock()
	return event.Stamp{At: c.at.Add(after)}
}

// day7 is the login session of day 7, at 07:00 UTC.
var day7 = time.Date(2026, 11, 7, 7, 0, 0, 0, time.UTC)

// withB is testPicture with B's windows as pid, each on space sp at its
// frame with its title.
func withB(pid int, sp uint64, ws ...layout.LiveWindow) *snapshot {
	p := testPicture()
	for _, w := range ws {
		w.OwnerPID, w.OwnerName, w.BundleID = pid, "B", "b.app"
		p.windows = append(p.windows, w)
		p.winSpace[w.ID] = sp
		p.all = append(p.all, layout.ListedWindow{ID: w.ID, OwnerName: "B", Title: w.Title})
	}
	return p
}

// bLogin runs the login of day 7 on clock with B's windows ws as pid 11 on
// s2, their titles settled, and moves the clock ten minutes on; it returns
// the model's bus and output and B's records, by window id.
func bLogin(t *testing.T, st *store.Store, clock *testClock, ws ...layout.LiveWindow) (*bus.Bus, *bus.Subscription, map[uint32]int64) {
	t.Helper()
	b, out := restartModelAt(t, st, 7, defaultConfig(), clock.now)
	p := withB(11, 200, ws...)
	p.settled = map[uint32]string{}
	for _, w := range ws {
		p.settled[w.ID] = w.Title
	}
	b.Publish(current(p))
	decisionsOf(t, out, 1+len(ws))
	recs := map[uint32]int64{}
	for _, w := range ws {
		awaitTitle(t, func() string { return titleIn(t, st, day7, w.ID) }, w.Title, "Current settled it")
		recs[w.ID] = mustWindow(t, st, day7, w.ID)
	}
	clock.advance(10 * time.Minute)
	return b, out, recs
}

// quitB ends B's windows wids, each gap before B (pid) reports its
// termination, as macOS does when an app quits.
func quitB(b *bus.Bus, clock *testClock, pid int, gap time.Duration, wids ...uint32) {
	b.Publish(current(testPicture()))
	for _, wid := range wids {
		b.Publish(event.WindowDestroyed{Stamp: stampAt(clock, -gap), Window: wid})
	}
	b.Publish(event.AppTerminated{Stamp: stampAt(clock, 0), RunningApp: running(appB, pid)})
}

// launchAt publishes B's launch as pid.
func launchAt(b *bus.Bus, clock *testClock, pid int) {
	b.Publish(event.AppLaunched{Stamp: stampAt(clock, 0), RunningApp: running(appB, pid)})
}

// backOnS1 publishes B's windows ws as pid on s1, titled with the host name,
// and their settles.
func backOnS1(b *bus.Bus, pid int, ws ...layout.LiveWindow) {
	for i := range ws {
		ws[i].Title = "Charless-MacBook-Air"
	}
	b.Publish(current(withB(pid, 100, ws...)))
	for _, w := range ws {
		b.Publish(WindowQuiet{Stamp: event.Now(), Window: w.ID})
	}
}

// boundTo reports the record window wid is bound to in the login of day 7,
// 0 for none yet.
func boundTo(t *testing.T, st *store.Store, wid uint32) int64 {
	t.Helper()
	win, err := st.WindowByBinding(day7, wid)
	if err != nil {
		t.Fatal(err)
	}
	return win
}

// A window of an app's relaunch in the same login session binds to the
// window the app ended when it quit, on another space and with another
// title, and is restored to its target: iTerm's update.
func TestRelaunchedAppsWindowBindsToTheWindowItsAppEndedAndIsRestored(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b, clock, 11, 30*time.Millisecond, 2)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, restore := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
	if restore == nil || len(restore.Decisions) != 1 || restore.Decisions[0].Seen.Binding != 12 {
		t.Fatalf("restore wanted %+v, want window 12", restore)
	}
}

// A window the app closed more than 2 s before it quit is not carried over:
// of B's two windows, 3 ended 30 ms before the quit, so B quit with it, and 2 ended 3 s
// before and is not, so after the relaunch window 2's frame is a new window,
// adopted where it is, and window 3's binds to its record.
func TestAWindowClosedMoreThanTwoSecondsBeforeItsAppQuitIsNotCarriedOver(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree})
	b.Publish(current(withB(11, 200, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree})))
	b.Publish(event.WindowDestroyed{Stamp: stampAt(clock, -3*time.Second), Window: 2})
	quitB(b, clock, 11, 30*time.Millisecond, 3)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo}, layout.LiveWindow{ID: 13, Frame: bThree})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 13); got != recs[3] {
		t.Fatalf("window 13, at window 3's frame, bound to record %d, want %d", got, recs[3])
	}
	if got := boundTo(t, st, 12); got == recs[2] {
		t.Fatalf("window 12 bound to window 2's record %d, closed 3 s before the quit; want a new window", got)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 12: %v, want adopted where it is", ks)
	}
}

// A window arriving more than 5 minutes after its app's relaunch is scored
// as in any other reconciliation: of the two windows B quit with, the one back 4
// minutes after the relaunch binds to its record, and the one back at 6
// minutes is a new window, adopted where it is.
func TestAWindowMoreThanFiveMinutesAfterTheRelaunchIsNotCarriedOver(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree})
	quitB(b, clock, 11, 30*time.Millisecond, 2, 3)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(4 * time.Minute)
	backOnS1(b, 21, layout.LiveWindow{ID: 13, Frame: bThree})
	reconcileOf(t, out, 13)
	if got := boundTo(t, st, 13); got != recs[3] {
		t.Fatalf("window 13 four minutes after the relaunch bound to record %d, want window 3's record %d", got, recs[3])
	}
	b.Publish(RestoreEnded{Stamp: event.Now()}) // window 13's restore ends; reconciliations wait on it
	clock.advance(2 * time.Minute)
	backOnS1(b, 21, layout.LiveWindow{ID: 13, Frame: bThree}, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got == recs[2] {
		t.Fatalf("window 12 six minutes after the relaunch bound to window 2's record %d, want a new window", got)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 12: %v, want adopted where it is", ks)
	}
}

// The relaunch is the app's first launch after its quit: a later launch, such
// as Anki's real process after its launcher, does not restart the 5 minutes.
// Of B's two windows, the one back 4 minutes after the first launch binds to
// its record; B launches again at 4.5 minutes, and the other window, back 5.5
// minutes after the first launch and 1 after the second, is a new window.
func TestTheRelaunchIsTheFirstLaunchAfterTheQuit(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree})
	quitB(b, clock, 11, 30*time.Millisecond, 2, 3)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(4 * time.Minute)
	backOnS1(b, 21, layout.LiveWindow{ID: 13, Frame: bThree})
	reconcileOf(t, out, 13)
	if got := boundTo(t, st, 13); got != recs[3] {
		t.Fatalf("window 13 four minutes after the relaunch bound to record %d, want window 3's record %d", got, recs[3])
	}
	b.Publish(RestoreEnded{Stamp: event.Now()}) // window 13's restore ends; reconciliations wait on it
	clock.advance(30 * time.Second)
	launchAt(b, clock, 22)
	clock.advance(time.Minute)
	p := withB(22, 100, layout.LiveWindow{ID: 12, Title: "Charless-MacBook-Air", Frame: bTwo})
	p.windows = append(p.windows, layout.LiveWindow{ID: 13, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "Charless-MacBook-Air", Frame: bThree})
	p.winSpace[13] = 100
	p.all = append(p.all, layout.ListedWindow{ID: 13, OwnerName: "B", Title: "Charless-MacBook-Air"})
	b.Publish(current(p))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got == recs[2] {
		t.Fatalf("window 12, 5.5 minutes after the first launch and 1 after the second, bound to window 2's record %d, want a new window", got)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 12: %v, want adopted where it is", ks)
	}
}

// An app's first launch in a new login session is not a relaunch: its
// window, after the login's 5 minutes, is a new window, adopted where it is.
// A quit and relaunch within that login is one: B quits with the new window,
// and the relaunch's window binds to it.
func TestAnAppsFirstLaunchInANewLoginIsNotARelaunch(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b1, clock, 11, 30*time.Millisecond, 2)
	time.Sleep(100 * time.Millisecond) // the model takes the quit before it stops
	b1.Close()

	day8 := time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC)
	clock8 := &testClock{at: day8.Add(time.Minute)}
	b, out := restartModelAt(t, st, 8, defaultConfig(), clock8.now)
	b.Publish(current(testPicture()))
	decisionsOf(t, out, 1) // A's window 1
	clock8.advance(6 * time.Minute)
	launchAt(b, clock8, 21)
	clock8.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 12)
	rec12 := mustWindow(t, st, day8, 12)
	if rec12 == recs[2] {
		t.Fatalf("window 12 at the next login bound to window 2's record %d, want a new window", rec12)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 12: %v, want adopted where it is", ks)
	}

	clock8.advance(time.Minute)
	b.Publish(current(testPicture()))
	b.Publish(event.WindowDestroyed{Stamp: stampAt(clock8, -30*time.Millisecond), Window: 12})
	b.Publish(event.AppTerminated{Stamp: stampAt(clock8, 0), RunningApp: running(appB, 21)})
	clock8.advance(3 * time.Second)
	launchAt(b, clock8, 22)
	clock8.advance(time.Second)
	p := withB(22, 200, layout.LiveWindow{ID: 14, Title: "Charless-MacBook-Air", Frame: bTwo})
	b.Publish(current(p))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 14})
	reconcileOf(t, out, 14)
	if got := mustWindow(t, st, day8, 14); got != rec12 {
		t.Fatalf("window 14, relaunched within the login, bound to record %d, want window 12's record %d", got, rec12)
	}
}

// The windows an app quit with outlast an agent restart between its quit and its
// relaunch: the relaunch's window, seen by the restarted agent, binds to the
// window the app ended and is restored.
func TestTheWindowsAnAppQuitWithOutlastAnAgentRestartBeforeTheRelaunch(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b1, clock, 11, 30*time.Millisecond, 2)
	time.Sleep(100 * time.Millisecond) // the model takes the quit before it stops
	b1.Close()

	clock.advance(3 * time.Second)
	b, out := restartModelAt(t, st, 7, defaultConfig(), clock.now)
	b.Publish(current(testPicture()))
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 after the restart bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// An app that relaunches as a windowless launcher, which quits, then the
// process that shows its window, as Anki does, still has its windows
// carried over: the launcher's quit ends no window and leaves the windows B
// quit with.
func TestAWindowlessLauncherBeforeTheRelaunchedWindowLeavesTheWindowsTheAppQuitWith(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b, clock, 11, 30*time.Millisecond, 2)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 30)
	clock.advance(10 * time.Second)
	b.Publish(event.AppTerminated{Stamp: stampAt(clock, 0), RunningApp: running(appB, 30)})
	launchAt(b, clock, 31)
	clock.advance(time.Second)
	backOnS1(b, 31, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// Two windows an app quit with and two windows of its relaunch pair by size and
// place: each fresh window binds to the record whose frame it has.
func TestTwoWindowsAnAppQuitWithPairWithTheRelaunchsWindowsBySizeAndPlace(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree})
	quitB(b, clock, 11, 30*time.Millisecond, 2, 3)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bThree}, layout.LiveWindow{ID: 13, Frame: bTwo})
	reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[3] {
		t.Fatalf("window 12, at window 3's frame, bound to record %d, want %d", got, recs[3])
	}
	if got := boundTo(t, st, 13); got != recs[2] {
		t.Fatalf("window 13, at window 2's frame, bound to record %d, want %d", got, recs[2])
	}
}

// A lone window its app closed more than 2 s before quitting is not carried
// over, with no later window end in between: its window after the relaunch
// is a new window, adopted where it is.
func TestALoneWindowClosedMoreThanTwoSecondsBeforeItsAppQuitIsNotCarriedOver(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b, clock, 11, 3*time.Second, 2)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got == recs[2] {
		t.Fatalf("window 12 bound to window 2's record %d, closed 3 s before the quit; want a new window", got)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 12: %v, want adopted where it is", ks)
	}
}
