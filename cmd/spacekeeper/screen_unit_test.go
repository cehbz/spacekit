package main

import (
	"testing"
	"time"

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

// A read that puts a held window in transit is no read of its title.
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
