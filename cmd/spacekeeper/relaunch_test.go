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

// The launch tests (DESIGN.md, App and Binding): at an app's launch the
// windows it last had open are expected back. B's windows are recorded on s2
// at the login of day 7; ten minutes on, past the login's 5 minutes, B quits
// and launches again, and its windows come back on s1 at their frames, titled
// as iTerm's are at launch, with the host name: frame and recency alone
// score below a new window's margin, and the return ratio lifts them above
// it.

var (
	bTwo   = layout.Rect{X: 10, Y: 10, W: 200, H: 200}
	bThree = layout.Rect{X: 400, Y: 300, W: 300, H: 250}
	bFour  = layout.Rect{X: 100, Y: 500, W: 700, H: 450}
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

// closeAfterEnds stops the model on b once it has taken the ends published
// before.
func closeAfterEnds(b *bus.Bus) {
	time.Sleep(100 * time.Millisecond)
	b.Close()
}

// launchAt publishes B's launch as pid.
func launchAt(b *bus.Bus, clock *testClock, pid int) {
	at := stampAt(clock, 0)
	r := running(appB, pid)
	r.Launched = at.At
	b.Publish(event.AppLaunched{Stamp: at, RunningApp: r})
}

// backOnS1 publishes B's windows ws as pid on s1, titled with the host name,
// and their settles.
func backOnS1(b *bus.Bus, pid int, ws ...layout.LiveWindow) {
	for i := range ws {
		ws[i].Title = "host.local"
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

// A window that ended more than 2 s before the app's next to end is not
// expected: of B's two windows, 3 ended 30 ms before the quit and is, and 2
// ended 3 s before and is not, so after the relaunch window 2's frame is a
// new window, adopted where it is, and window 3's binds to its record.
func TestAWindowClosedMoreThanTwoSecondsBeforeTheAppsLastIsNotExpected(t *testing.T) {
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

// A window arriving more than 5 minutes after its app's launch is no longer
// expected: of the two windows B quit with, the one back 4
// minutes after the relaunch binds to its record, and the one back at 6
// minutes is a new window, adopted where it is.
func TestAWindowIsNotExpectedMoreThanFiveMinutesAfterTheLaunch(t *testing.T) {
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

// A later launch, such as Anki's real process after its launcher, restarts
// the 5 minutes for a window still expected. Of B's two windows, the one back
// 4 minutes after the first launch binds to its record; B launches again at
// 4.5 minutes, and the other window, back 5.5 minutes after the first launch
// and 1 after the second, binds to its record too.
func TestALaterLaunchRestartsTheFiveMinutes(t *testing.T) {
	pending(t)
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
	p := withB(22, 100, layout.LiveWindow{ID: 12, Title: "host.local", Frame: bTwo})
	p.windows = append(p.windows, layout.LiveWindow{ID: 13, OwnerPID: 21, OwnerName: "B", BundleID: "b.app", Title: "host.local", Frame: bThree})
	p.winSpace[13] = 100
	p.all = append(p.all, layout.ListedWindow{ID: 13, OwnerName: "B", Title: "host.local"})
	b.Publish(current(p))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12, 5.5 minutes after the first launch and 1 after the second, bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// An app's first launch in a new login session expects the windows it last
// had open, however long after the login: B, launched six minutes after the
// login's first reconciliation, gets window 2 back.
func TestAnAppsFirstLaunchInANewLoginExpectsTheWindowsItLastHadOpen(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b1, clock, 11, 30*time.Millisecond, 2)
	closeAfterEnds(b1)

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
	if got := mustWindow(t, st, day8, 12); got != recs[2] {
		t.Fatalf("window 12 at the next login bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// The windows an app last had open outlast an agent restart between its quit
// and its relaunch: the relaunch's window, seen by the restarted agent, binds to the
// window the app ended and is restored.
func TestTheWindowsAnAppLastHadOpenOutlastAnAgentRestartBeforeTheRelaunch(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b1, clock, 11, 30*time.Millisecond, 2)
	closeAfterEnds(b1)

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
// expected: the launcher ends no window.
func TestAWindowlessLauncherBeforeTheRelaunchedWindowLeavesTheAppsWindowsExpected(t *testing.T) {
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

// Two expected windows and two windows of the app's relaunch pair by size and
// place: each fresh window binds to the record whose frame it has.
func TestTwoExpectedWindowsPairWithTheRelaunchsWindowsBySizeAndPlace(t *testing.T) {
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

// A lone window its app closed 3 s before quitting is expected, as the last
// one the app had open: its window after the relaunch binds to it and is
// restored.
func TestALoneWindowClosedBeforeItsAppQuitIsExpectedAsTheLastOneOpen(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b, clock, 11, 3*time.Second, 2)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// Windows that ended together some time before their app quit are expected:
// Chrome's twelve ended 7.44 s before its process did. B's two windows, ended
// 7.44 s before the quit, both bind after the relaunch.
func TestWindowsThatClosedTogetherBeforeTheirAppQuitAreBoundWhenItStartsAgain(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree})
	quitB(b, clock, 11, 7440*time.Millisecond, 2, 3)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo}, layout.LiveWindow{ID: 13, Frame: bThree})
	reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	if got := boundTo(t, st, 13); got != recs[3] {
		t.Fatalf("window 13 bound to record %d, want window 3's record %d", got, recs[3])
	}
}

// Windows ending in a chain, each within 2 s of the next, are all expected,
// though the first ended 2.4 s before the last, as Chrome's did.
func TestWindowsEndingInAChainAreAllExpected(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree}, layout.LiveWindow{ID: 4, Title: "notes", Frame: bFour})
	b.Publish(current(testPicture()))
	b.Publish(event.WindowDestroyed{Stamp: stampAt(clock, -2430*time.Millisecond), Window: 2})
	b.Publish(event.WindowDestroyed{Stamp: stampAt(clock, -1230*time.Millisecond), Window: 3})
	quitB(b, clock, 11, 30*time.Millisecond, 4)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo}, layout.LiveWindow{ID: 13, Frame: bThree}, layout.LiveWindow{ID: 14, Frame: bFour})
	reconcileOf(t, out, 12)
	for wid, rec := range map[uint32]uint32{12: 2, 13: 3, 14: 4} {
		if got := boundTo(t, st, wid); got != recs[rec] {
			t.Errorf("window %d bound to record %d, want window %d's record %d", wid, got, rec, recs[rec])
		}
	}
}

// An app's last window, closed while the app ran on, is expected at the next
// login, as VS Code's is: of B's two windows of one frame, 3 closed in the
// morning and 2 two hours later, B running on without a window until it quit.
// The login's one window at that frame binds to window 2's record.
func TestAnAppsLastWindowClosedWhileTheAppRanOnIsBoundAtTheNextLogin(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, layout.LiveWindow{ID: 3, Title: "debug", Frame: bTwo})
	b1.Publish(current(withB(11, 200, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})))
	b1.Publish(event.WindowDestroyed{Stamp: stampAt(clock, 0), Window: 3})
	clock.advance(2 * time.Hour)
	b1.Publish(current(testPicture()))
	b1.Publish(event.WindowDestroyed{Stamp: stampAt(clock, 0), Window: 2})
	clock.advance(2 * time.Hour)
	b1.Publish(event.AppTerminated{Stamp: stampAt(clock, 0), RunningApp: running(appB, 11)})
	closeAfterEnds(b1)

	day8 := day7.AddDate(0, 0, 1)
	b, out := restartModelAt(t, st, 8, defaultConfig(), (&testClock{at: day8.Add(time.Minute)}).now)
	b.Publish(current(launchedAt(withB(21, 100, layout.LiveWindow{ID: 12, Title: "host.local", Frame: bTwo}), day8.Add(30*time.Second))))
	reconcileOf(t, out, 12)
	if got := mustWindow(t, st, day8, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d, the last B had open", got, recs[2])
	}
}

// An app relaunched while the agent was down gets its windows back: the
// restarted agent finds B's process launched since and window 2's id gone.
func TestAnAppRelaunchedWhileTheAgentWasDownGetsItsWindowsBack(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	b1.Close()

	launch := clock.now().Add(time.Minute)
	clock.advance(2 * time.Minute)
	b, out := restartModelAt(t, st, 7, defaultConfig(), clock.now)
	b.Publish(current(launchedAt(withB(21, 100, layout.LiveWindow{ID: 12, Title: "host.local", Frame: bTwo}), launch)))
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// A window still awaited stays expected when the app's updater starts, shows
// a window of its own, closes and the app starts again: window 2 binds after
// the second launch.
func TestAWindowStillAwaitedStaysExpectedThroughTheAppsUpdater(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b, clock, 11, 30*time.Millisecond, 2)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	b.Publish(current(withB(21, 100, layout.LiveWindow{ID: 9, Title: "Updating B", Frame: bFour})))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 9})
	reconcileOf(t, out, 9)
	if got := mustWindow(t, st, day7, 9); got == recs[2] {
		t.Fatalf("the updater's window bound to window 2's record %d, want a new window", got)
	}
	clock.advance(10 * time.Second)
	quitB(b, clock, 21, 30*time.Millisecond, 9)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 22)
	clock.advance(time.Second)
	backOnS1(b, 22, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// After a crash or power loss no window's end was seen, and the windows still
// open are expected at the next login: B closed window 2 an hour before the
// crash, with windows 3, of the same frame, and 4 open. The login's window at
// that frame binds to window 3's record, and the other to window 4's.
func TestAfterACrashTheWindowsStillOpenAreExpected(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	three := layout.LiveWindow{ID: 3, Title: "debug", Frame: bTwo}
	b1, out1, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, three, layout.LiveWindow{ID: 4, Title: "notes", Frame: bFour})
	b1.Publish(current(withB(11, 200, three, layout.LiveWindow{ID: 4, Title: "notes", Frame: bFour})))
	b1.Publish(event.WindowDestroyed{Stamp: stampAt(clock, 0), Window: 2})
	clock.advance(time.Hour)
	b1.Publish(current(withB(11, 200, three, layout.LiveWindow{ID: 4, Title: "notes", Frame: bThree}))) // the user moves window 4
	b1.Publish(WindowQuiet{Stamp: event.Now(), Window: 4})
	reconcileOf(t, out1, 4)
	b1.Close() // the Mac loses power

	day8 := day7.AddDate(0, 0, 1)
	b, out := restartModelAt(t, st, 8, defaultConfig(), (&testClock{at: day8.Add(time.Minute)}).now)
	b.Publish(current(launchedAt(withB(21, 100,
		layout.LiveWindow{ID: 12, Title: "host.local", Frame: bTwo}, layout.LiveWindow{ID: 14, Title: "host.local", Frame: bThree}), day8.Add(30*time.Second))))
	reconcileOf(t, out, 12)
	if got := mustWindow(t, st, day8, 12); got != recs[3] {
		t.Errorf("window 12 bound to record %d, want window 3's record %d, open at the crash", got, recs[3])
	}
	if got := mustWindow(t, st, day8, 14); got != recs[4] {
		t.Errorf("window 14 bound to record %d, want window 4's record %d", got, recs[4])
	}
}

// A window stops being expected when it is bound: window 2, back as 12 and
// then closed, is not expected again, so another window at its frame within
// 5 minutes of the launch is a new window, adopted where it is.
func TestAWindowBoundSinceTheLaunchIsNoLongerExpected(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b, clock, 11, 30*time.Millisecond, 2)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo})
	reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	b.Publish(RestoreEnded{Stamp: event.Now()}) // window 12's restore ends; reconciliations wait on it
	clock.advance(time.Minute)
	b.Publish(current(testPicture()))
	b.Publish(event.WindowDestroyed{Stamp: stampAt(clock, 0), Window: 12})
	clock.advance(time.Minute)
	backOnS1(b, 21, layout.LiveWindow{ID: 13, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 13)
	if got := boundTo(t, st, 13); got == recs[2] {
		t.Fatalf("window 13 bound to record %d, already back since the launch; want a new window", got)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 13: %v, want adopted where it is", ks)
	}
}

// A launch while one of the app's windows is open brings none back: B closed
// window 3 with window 2 still open, and a second process of B launches; a
// window at window 3's frame is a new window, adopted where it is.
func TestALaunchWhileAWindowOfTheAppIsOpenExpectsNone(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	two := layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}
	b, out, recs := bLogin(t, st, clock, two, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree})
	b.Publish(current(withB(11, 200, two)))
	b.Publish(event.WindowDestroyed{Stamp: stampAt(clock, 0), Window: 3})
	clock.advance(time.Minute)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	p := withB(11, 200, two, layout.LiveWindow{ID: 13, Title: "host.local", Frame: bThree})
	p.winSpace[13] = 100
	b.Publish(current(p))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 13})
	ds, _ := reconcileOf(t, out, 13)
	if got := boundTo(t, st, 13); got == recs[3] {
		t.Fatalf("window 13 bound to window 3's record %d, want a new window", got)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 13: %v, want adopted where it is", ks)
	}
}

// The 5 minutes run from the login's first reconciliation when that is later
// than the launch: B launches with the login, the agent first reconciles ten
// minutes on, and window 2 is still expected.
func TestAWindowIsStillExpectedWhenTheLoginsFirstReconciliationComesLate(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b1, clock, 11, 30*time.Millisecond, 2)
	closeAfterEnds(b1)

	day8 := day7.AddDate(0, 0, 1)
	b, out := restartModelAt(t, st, 8, defaultConfig(), (&testClock{at: day8.Add(10 * time.Minute)}).now)
	b.Publish(current(launchedAt(withB(21, 100, layout.LiveWindow{ID: 12, Title: "host.local", Frame: bTwo}), day8.Add(30*time.Second))))
	reconcileOf(t, out, 12)
	if got := mustWindow(t, st, day8, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
}

// A window that never came back at one login is not expected at the next: of
// B's two windows only 3 returned on day 8, so on day 9 a window at window
// 2's frame is a new window, adopted where it is.
func TestAWindowThatDidNotComeBackAtOneLoginIsNotExpectedAtTheNext(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock,
		layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo}, layout.LiveWindow{ID: 3, Title: "debug", Frame: bThree})
	quitB(b1, clock, 11, 30*time.Millisecond, 2, 3)
	closeAfterEnds(b1)

	day8 := day7.AddDate(0, 0, 1)
	clock8 := &testClock{at: day8.Add(time.Minute)}
	b2, out2 := restartModelAt(t, st, 8, defaultConfig(), clock8.now)
	b2.Publish(current(launchedAt(withB(21, 200, layout.LiveWindow{ID: 13, Title: "debug", Frame: bThree}), day8.Add(30*time.Second))))
	reconcileOf(t, out2, 13)
	if got := mustWindow(t, st, day8, 13); got != recs[3] {
		t.Fatalf("window 13 bound to record %d, want window 3's record %d", got, recs[3])
	}
	clock8.advance(time.Hour)
	quitB(b2, clock8, 21, 30*time.Millisecond, 13)
	closeAfterEnds(b2)

	day9 := day7.AddDate(0, 0, 2)
	clock9 := &testClock{at: day9.Add(time.Minute)}
	b, out := restartModelAt(t, st, 9, defaultConfig(), clock9.now)
	b.Publish(current(testPicture()))
	decisionsOf(t, out, 1) // A's window 1
	clock9.advance(time.Minute)
	launchAt(b, clock9, 31)
	clock9.advance(time.Second)
	backOnS1(b, 31, layout.LiveWindow{ID: 22, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 22)
	if got := mustWindow(t, st, day9, 22); got == recs[2] {
		t.Fatalf("window 22 bound to window 2's record %d, last expected at the login before; want a new window", got)
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Adopt {
		t.Fatalf("window 22: %v, want adopted where it is", ks)
	}
}

// An app that launches as the agent starts gets its windows back: window 2
// closed while the agent was down, and B's launch is reported before the
// agent's first reconciliation.
func TestAnAppLaunchedAsTheAgentStartsGetsItsWindowsBack(t *testing.T) {
	pending(t)
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b1, _, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	b1.Close()

	clock.advance(time.Minute)
	b, out := restartModelAt(t, st, 7, defaultConfig(), clock.now)
	launchAt(b, clock, 21)
	b.Publish(current(holding(testPicture(), arrangement.AppSeen{RunningApp: arrangement.RunningApp{App: appB, PID: 21, Launched: clock.now()}})))
	clock.advance(time.Second)
	backOnS1(b, 21, layout.LiveWindow{ID: 12, Frame: bTwo})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}

// An older process of an app seen again is not a launch: B relaunches with a
// helper it started at the login still running, and Current holds the helper
// but not yet the new process when the window comes back, 6 minutes after the
// helper started and a second after the relaunch.
func TestAnOlderProcessSeenAgainIsNotALaunch(t *testing.T) {
	st := tempStore(t)
	clock := &testClock{at: day7.Add(time.Minute)}
	b, out, recs := bLogin(t, st, clock, layout.LiveWindow{ID: 2, Title: "survey", Frame: bTwo})
	quitB(b, clock, 11, 30*time.Millisecond, 2)
	clock.advance(3 * time.Second)
	launchAt(b, clock, 21)
	clock.advance(time.Second)
	helper := running(appB, 15)
	helper.Launched = day7.Add(5 * time.Minute)
	b.Publish(current(holding(withB(21, 100, layout.LiveWindow{ID: 12, Title: "host.local", Frame: bTwo}), arrangement.AppSeen{RunningApp: helper})))
	b.Publish(WindowQuiet{Stamp: event.Now(), Window: 12})
	ds, _ := reconcileOf(t, out, 12)
	if got := boundTo(t, st, 12); got != recs[2] {
		t.Fatalf("window 12 bound to record %d, want window 2's record %d", got, recs[2])
	}
	if ks := kindsOf(ds); len(ks) != 1 || ks[0] != arrangement.Restore {
		t.Fatalf("window 12: %v, want restored", ks)
	}
}
