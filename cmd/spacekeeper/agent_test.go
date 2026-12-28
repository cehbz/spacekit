package main

import (
	"context"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
)

// The wired agent: Current reaches the model and the model reconciles, with
// every process running and stopping on cancel. Window 1, which its app
// lists as a standard window, is adopted at startup, whose read settles its
// kind.
func TestAgentStartsAndStops(t *testing.T) {
	b := bus.New()
	st := tempStore(t)
	out := b.Subscribe("t", TargetChanged{})
	ctx, cancel := context.WithCancel(context.Background())
	p := testPicture()
	r := &fakeReader{pic: p, windows: map[uint32]layout.LiveWindow{1: p.windows[0]}, spaces: map[uint32][]uint64{1: {100}}}
	wait := runAgent(ctx, b, st, watchOptions{interval: time.Hour},
		agentDeps{reader: r, orders: &fakeOrders{calls: make(chan string, 10)}, onMain: func(fn func()) { fn() }, send: func([]uint32) error { return nil }})
	decisionsOf(t, out, 1)
	cancel()
	done := make(chan struct{})
	go func() { wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("processes did not stop")
	}
}

// A kind settling triggers a reconciliation of that window, as its events
// settling would: window 1, new, on a space not shown and with no event of
// its own, is not recorded at startup, and is adopted once its space is shown
// and its kind settles standard.
func TestAgentAKindSettledWhenItsSpaceIsShownReconcilesThatWindow(t *testing.T) {
	b := bus.New()
	st := tempStore(t)
	out := b.Subscribe("t", TargetChanged{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := testPicture()
	p.winSpace[1] = 200
	r := &fakeReader{pic: p} // its app lists window 1 as standard
	runAgent(ctx, b, st, watchOptions{interval: time.Hour},
		agentDeps{reader: r, orders: &fakeOrders{calls: make(chan string, 10)}, onMain: func(fn func()) { fn() }, send: func([]uint32) error { return nil }})
	select {
	case e := <-out.C():
		t.Fatalf("startup decided %+v before window 1's kind settled, want nothing", e.(TargetChanged).Windows)
	case <-time.After(300 * time.Millisecond):
	}
	r.display = fsDisplay(200)
	b.Publish(event.SpaceSwitched{Stamp: event.Now()})
	if ds := decisionsOf(t, out, 1); len(ds) != 1 || ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 1 {
		t.Fatalf("after its space was shown: %+v, want window 1 adopted", ds)
	}
}

// The wired agent: a window that appears is asked about once its events have
// settled, not while it is being set up, when its app lists it with another
// subrole, and is then adopted. The model and the screen take its settling in
// either order: the kind it brings settles the window once more.
func TestAgentANewWindowIsAdoptedOnceItSettlesAndItsAppListsItAsStandard(t *testing.T) {
	b := bus.New()
	st := tempStore(t)
	out := b.Subscribe("t", TargetChanged{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := testPicture()
	two := twoWindows().windows[1]
	r := &fakeReader{pic: p, windows: map[uint32]layout.LiveWindow{1: p.windows[0], 2: two}, spaces: map[uint32][]uint64{1: {100}, 2: {100}},
		ax: map[int]map[uint32]string{11: {2: "AXDialog"}}}
	runAgent(ctx, b, st, watchOptions{interval: time.Hour},
		agentDeps{reader: r, orders: &fakeOrders{calls: make(chan string, 10)}, onMain: func(fn func()) { fn() }, send: func([]uint32) error { return nil }})
	decisionsOf(t, out, 1) // window 1, at startup
	b.Publish(event.WindowAttached{Stamp: event.Now(), Window: 2, Space: 100})
	time.Sleep(100 * time.Millisecond)
	for _, e := range lockAndUnlock() { // an occasion before it settles
		b.Publish(e)
	}
	time.Sleep(100 * time.Millisecond)
	r.mu.Lock()
	r.ax[11] = map[uint32]string{2: standardSubrole}
	r.mu.Unlock()
	if ds := decisionsOf(t, out, 1); len(ds) != 1 || ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 2 {
		t.Fatalf("after window 2 appeared and settled: %+v, want it adopted", ds)
	}
	if got := r.asks(11); got != 1 {
		t.Fatalf("B was asked for its Accessibility list %d times, want once", got)
	}
}

// The wired agent: an app's hide notification reaches Current and then the
// model, and the user's hide moves the app's hidden target.
func TestAgentAHideNotificationMovesTheAppsHiddenTarget(t *testing.T) {
	b := bus.New()
	st := tempStore(t)
	out := b.Subscribe("t", TargetChanged{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p := withApps(testPicture())
	r := &fakeReader{pic: p, windows: map[uint32]layout.LiveWindow{1: p.windows[0]}, spaces: map[uint32][]uint64{1: {100}}}
	runAgent(ctx, b, st, watchOptions{interval: time.Hour},
		agentDeps{reader: r, orders: &fakeOrders{calls: make(chan string, 10)}, onMain: func(fn func()) { fn() }, send: func([]uint32) error { return nil }})
	time.Sleep(300 * time.Millisecond) // startup has reconciled
	r.editPic(func(p *snapshot) { withApps(p, 10) })
	b.Publish(event.AppHidden{Stamp: event.Now(), RunningApp: running(appA, 10)})
	deadline := time.After(2 * time.Second)
	var seen []arrangement.AppDecision
	for {
		select {
		case e := <-out.C():
			for _, d := range e.(TargetChanged).Apps {
				seen = append(seen, d)
				if d.Seen.App == appA && d.Seen.Hidden {
					if d.Kind != arrangement.Adopt {
						t.Fatalf("A's hide: %+v, want it adopted", d)
					}
					if r, err := st.AppTarget(appA); err != nil || !r.Hidden {
						t.Fatalf("A's hidden target %+v, %v; want hidden", r, err)
					}
					return
				}
			}
		case <-deadline:
			t.Fatalf("no decision about A hidden; app decisions %+v", seen)
		}
	}
}
