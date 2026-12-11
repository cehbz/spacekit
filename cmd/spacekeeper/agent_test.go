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
// lists as a standard window, is adopted once two full reads have settled
// its kind.
func TestAgentStartsAndStops(t *testing.T) {
	b := bus.New()
	st := tempStore(t)
	out := b.Subscribe("t", TargetChanged{})
	ctx, cancel := context.WithCancel(context.Background())
	p := testPicture()
	r := &fakeReader{pic: p, windows: map[uint32]layout.LiveWindow{1: p.windows[0]}, spaces: map[uint32][]uint64{1: {100}}}
	wait := runAgent(ctx, b, st, watchOptions{interval: time.Hour},
		agentDeps{reader: r, orders: &fakeOrders{calls: make(chan string, 10)}, onMain: func(fn func()) { fn() }, send: func([]uint32) error { return nil }})
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	b.Publish(Tick{Stamp: event.Now(), N: 2})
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
// settling would: window 1, new and with no event of its own, is not
// recorded at startup, and is adopted once the second of two full reads
// settles it standard.
func TestAgentAKindSettledByTheFullReadReconcilesThatWindow(t *testing.T) {
	b := bus.New()
	st := tempStore(t)
	out := b.Subscribe("t", TargetChanged{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &fakeReader{pic: testPicture()} // its app lists window 1 as standard
	runAgent(ctx, b, st, watchOptions{interval: time.Hour},
		agentDeps{reader: r, orders: &fakeOrders{calls: make(chan string, 10)}, onMain: func(fn func()) { fn() }, send: func([]uint32) error { return nil }})
	select {
	case e := <-out.C():
		t.Fatalf("startup decided %+v before window 1's kind settled, want nothing", e.(TargetChanged).Windows)
	case <-time.After(300 * time.Millisecond):
	}
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	if ds := decisionsOf(t, out, 1); len(ds) != 1 || ds[0].Kind != arrangement.Adopt || ds[0].Seen.Binding != 1 {
		t.Fatalf("after two full reads: %+v, want window 1 adopted", ds)
	}
}

// The wired agent: an app's hide notification reaches Current and then the
// model, and the user's hide moves the app's hidden target.
func TestAgentAHideNotificationMovesTheAppsHiddenTarget(t *testing.T) {
	pending(t)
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
