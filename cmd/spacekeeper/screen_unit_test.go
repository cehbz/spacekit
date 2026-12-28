package main

import (
	"bytes"
	"log"
	"os"
	"strings"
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

// An app whose Accessibility list fails is asked again each time its
// window's events settle, and its failures log one line until it lists again.
func TestScreenAnAppWhoseListFailsIsAskedAgainAndLoggedOnceUntilItLists(t *testing.T) {
	var logged bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	before := r.asks(10)
	fails := func(want int, after string) {
		t.Helper()
		line := "accessibility: A (pid 10) lists no windows: " + errCannotComplete.Error()
		if got := strings.Count(logged.String(), line); got != want {
			t.Fatalf("after %s the log:\n%s\nholds %q %d times, want %d", after, logged.String(), line, got, want)
		}
	}
	for i := 0; i < 3; i++ {
		askKind(t, b, r, out, nil, errCannotComplete)
	}
	wantAsks(t, r, 10, before+3, "three failed lists")
	fails(1, "three failed lists")
	askKind(t, b, r, out, listsNone, nil)
	askKind(t, b, r, out, nil, errCannotComplete)
	fails(2, "a list and another failure")
}

// A title read is proof of the grant: only an empty one has it read.
func TestScreenATitledReadDoesNotReadTheScreenRecordingGrant(t *testing.T) {
	r := titledReader()
	setTitle(r, 1, "one")
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	looks := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.grantReads
	}
	before := looks()
	if before == 0 {
		t.Fatal("startup did not read the grant")
	}
	for i := 0; i < 3; i++ {
		readTitled(t, b, r, out, "one")
	}
	publishAndSync(t, b, out, event.AppTitleChanged{Stamp: event.Now(), PID: 10})
	if got := looks(); got != before {
		t.Fatalf("three titled reads and a title notification read the grant %d times, want none", got-before)
	}
}

// A difference validation adopts without the Screen Recording grant keeps
// the title Current holds.
func TestScreenAnAdoptedMoveWithoutScreenRecordingKeepsTheTitle(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	setTitle(r, 1, "one")
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	r.grantScreenRecording(false)
	r.editPic(func(p *snapshot) { p.windows[0].Frame.X += 300 })
	want := r.pic.windows[0].Frame
	tickAndSync(t, b, out)
	w, _ := tickAndSync(t, b, out).window(1)
	if w.Frame != want || w.Title != "one" {
		t.Fatalf("after two full reads of the move: frame %v, title %q; want %v, one", w.Frame, w.Title, want)
	}
}
