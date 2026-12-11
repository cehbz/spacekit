package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
)

// A held window's read the window list omits is no read of its title: the
// held title it keeps doesn't agree with the read before it.
func TestScreenUnlistedReadOfAHeldWindowIsNoTitleRead(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	readTitled(t, b, r, out, "A")
	r.unlisted = map[uint32]bool{1: true}
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
	if got := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current.settledTitle(1); got != "" {
		t.Fatalf("after a read of A and an unlisted read the settled title is %q, want none", got)
	}
}

// A read that restores a held window in transit is no read of its title.
func TestScreenTransitReadIsNoTitleRead(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	readTitled(t, b, r, out, "A")
	r.spaces[1] = []uint64{999} // a space Current does not know: in transit
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
	p := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if _, placed := p.winSpace[1]; placed {
		t.Fatalf("window 1 on %d, want it in transit", p.winSpace[1])
	}
	if got := p.settledTitle(1); got != "" {
		t.Fatalf("after a read of A and a transit read the settled title is %q, want none", got)
	}
}

// Validation's read takes the title as read into Current and publishes it
// when it changed, before any second read settles it; a second agreeing read
// settles it.
func TestScreenValidationTakesTheTitleAsRead(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	r.editPic(func(p *snapshot) { p.windows[0].Title = "Inbox" })
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	p := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if w, _ := p.window(1); w.Title != "Inbox" || p.settledTitle(1) != "" {
		t.Fatalf("after one full read of Inbox: title %q, settled %q; want Inbox, none", w.Title, p.settledTitle(1))
	}
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	if got := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current.settledTitle(1); got != "Inbox" {
		t.Fatalf("after two full reads of Inbox the settled title is %q, want Inbox", got)
	}
}

// countingReader counts each app's Accessibility list reads.
type countingReader struct {
	*fakeReader
	mu    sync.Mutex
	asked map[int]int
}

func (c *countingReader) axList(pid int) (map[uint32]string, error) {
	c.mu.Lock()
	c.asked[pid]++
	c.mu.Unlock()
	return c.fakeReader.axList(pid)
}

func (c *countingReader) askedOf(pid int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked[pid]
}

// An app whose Accessibility list fails is asked again at every read, and
// its failures log one line until it lists again.
func TestScreenAnAppWhoseListFailsIsAskedAtEveryReadAndLoggedOnce(t *testing.T) {
	var logged bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	fr := kindReader()
	fr.axErr = map[int]error{10: errCannotComplete}
	r := &countingReader{fakeReader: fr, asked: map[int]int{}}
	b := bus.New()
	out := b.Subscribe("t", CurrentChanged{})
	sc := newScreen(b, r, func(fn func()) { fn() })
	sc.send = func([]uint32) error { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go sc.run(ctx)
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	for i := 0; i < 3; i++ {
		b.Publish(Tick{Stamp: event.Now(), N: i + 1})
		b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // a synchronisation point: the full read is done when Current is published
		expectEvent(t, out, CurrentChanged{}, time.Second)
	}
	b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // the third full read is done when this one's Current is published
	expectEvent(t, out, CurrentChanged{}, time.Second)
	if n := r.askedOf(10); n != 3 {
		t.Fatalf("three reads after a failed list asked the app %d times, want three", n)
	}
	want := "accessibility: A (pid 10) lists no windows: " + errCannotComplete.Error()
	if lines := strings.Count(logged.String(), want); lines != 1 {
		t.Fatalf("log:\n%s\nwant one line %q, got %d", logged.String(), want, lines)
	}
}
