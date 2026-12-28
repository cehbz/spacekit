package main

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
	"github.com/cehbz/spacekit/internal/skylight"
)

// fakeReader answers reads from a scripted session. The screen reads its
// picture on its own goroutine, so a test changes the picture once the
// screen runs only through setPic or editPic.
type fakeReader struct {
	mu        sync.Mutex
	pic       *snapshot
	windows   map[uint32]layout.LiveWindow
	spaces    map[uint32][]uint64
	reads     []uint32
	fullReads int
	// fullReadErrs fails that many leading full reads.
	fullReadErrs int
	windowErr    error             // window() fails with this, if set
	display      *skylight.Display // nil: the two spaces of testPicture
	// unlisted windows are omitted from the window list while their frame
	// and spaces still read, as around an attach.
	unlisted map[uint32]bool
	visible  map[string]layout.Rect // each display's visible frame
	// ax scripts each app's Accessibility list, by pid: the windows it lists
	// with their subroles. An app with no entry lists every window of it the
	// session holds as AXStandardWindow; axErr fails an app's list.
	ax    map[int]map[uint32]string
	axErr map[int]error
	// axAsked is every app, by pid, whose Accessibility list was asked for,
	// in order.
	axAsked []int
	// orderedOut windows are listed but not ordered in, as a minimized one.
	orderedOut map[uint32]bool
	// noScreenRecording: the Screen Recording grant is missing, and every
	// title reads empty.
	noScreenRecording bool
	// grantReads counts the reads of that grant.
	grantReads int
	// locked: the session is locked when the screen starts.
	locked bool
	// titleReads is the windows of each titles read, in order.
	titleReads [][]uint32
	// titleWatches is every app, by pid, whose title changes the screen
	// asked to watch, in order; titleErrs fails that many leading watches
	// of an app.
	titleWatches []int
	titleErrs    map[int]int
}

func (f *fakeReader) watchTitles(pid int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.titleWatches = append(f.titleWatches, pid)
	if f.titleErrs[pid] > 0 {
		f.titleErrs[pid]--
		return errors.New("AXError -25204")
	}
	return nil
}

func (f *fakeReader) watches() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.titleWatches)
}

// asks is how many times app pid was asked for its Accessibility list.
func (f *fakeReader) asks(pid int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.axAsked {
		if p == pid {
			n++
		}
	}
	return n
}

func (f *fakeReader) orderedIn(wid uint32) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.orderedOut[wid], nil
}

func (f *fakeReader) setOrderedOut(wids ...uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orderedOut = map[uint32]bool{}
	for _, wid := range wids {
		f.orderedOut[wid] = true
	}
}

// titles answers from the session's picture.
func (f *fakeReader) titles(wids []uint32) (map[uint32]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	read := slices.Clone(wids)
	slices.Sort(read)
	f.titleReads = append(f.titleReads, read)
	out := map[uint32]string{}
	for _, wid := range wids {
		if w, ok := f.pic.window(wid); ok {
			out[wid] = f.title(w.Title)
		}
	}
	return out, nil
}

func (f *fakeReader) titlesRead() [][]uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.titleReads)
}

// title is a title as the window server gives it: empty without the Screen
// Recording grant.
func (f *fakeReader) title(t string) string {
	if f.noScreenRecording {
		return ""
	}
	return t
}

func (f *fakeReader) screenRecording() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grantReads++
	return !f.noScreenRecording
}

func (f *fakeReader) sessionLocked() bool { return f.locked }

func (f *fakeReader) grantScreenRecording(granted bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noScreenRecording = !granted
}

func (f *fakeReader) setPic(p *snapshot) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pic = p
}

func (f *fakeReader) editPic(edit func(*snapshot)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	edit(f.pic)
}

func (f *fakeReader) readAll() (*snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fullReads++
	if f.fullReadErrs > 0 {
		f.fullReadErrs--
		return nil, errors.New("read failed")
	}
	p := f.pic.clone()
	for i := range p.windows {
		p.windows[i].Title = f.title(p.windows[i].Title)
	}
	for i := range p.all {
		p.all[i].Title = f.title(p.all[i].Title)
	}
	return p, nil
}
func (f *fakeReader) spaceList() ([]skylight.Display, error) {
	if f.display != nil {
		return []skylight.Display{*f.display}, nil
	}
	return []skylight.Display{{UUID: "D1", CurrentSpace: skylight.Space{ManagedSpaceID: 100},
		Spaces: []skylight.Space{{ManagedSpaceID: 100, UUID: "s1"}, {ManagedSpaceID: 200, UUID: "s2"}}}}, nil
}
func (f *fakeReader) visibleFrame(uuid string) (layout.Rect, error) {
	if r, ok := f.visible[uuid]; ok {
		return r, nil
	}
	return layout.Rect{}, errors.New("no screen")
}
func (f *fakeReader) axList(pid int) (map[uint32]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.axAsked = append(f.axAsked, pid)
	if err := f.axErr[pid]; err != nil {
		return nil, err
	}
	if l, ok := f.ax[pid]; ok {
		return maps.Clone(l), nil
	}
	out := map[uint32]string{}
	for _, w := range f.pic.windows {
		if w.OwnerPID == pid {
			out[w.ID] = standardSubrole
		}
	}
	for _, w := range f.windows {
		if w.OwnerPID == pid {
			out[w.ID] = standardSubrole
		}
	}
	return out, nil
}

// appHidden answers from the session's picture: a running app is hidden while
// the picture holds it hidden.
func (f *fakeReader) appHidden(pid int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pic.apps[pid].Hidden, nil
}

// standardSubrole is the subrole of a standard window.
const standardSubrole = "AXStandardWindow"

func (f *fakeReader) window(wid uint32) (layout.LiveWindow, []uint64, error) {
	f.reads = append(f.reads, wid)
	if f.windowErr != nil {
		return layout.LiveWindow{}, nil, f.windowErr
	}
	if f.unlisted[wid] {
		return layout.LiveWindow{ID: wid, Frame: f.windows[wid].Frame}, f.spaces[wid], skylight.ErrNotListed
	}
	w, ok := f.windows[wid]
	if !ok {
		return layout.LiveWindow{}, nil, skylight.ErrNotListed
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Title = f.title(w.Title)
	return w, f.spaces[wid], nil
}

// testPicture: display D1 with spaces s1 (100, shown) and s2 (200); window 1 on s1.
func testPicture() *snapshot {
	return &snapshot{
		winSpace: map[uint32]uint64{1: 100}, idToKey: map[uint64]string{100: "s1", 200: "s2"},
		current: map[uint64]bool{100: true}, currentOf: map[string]uint64{"D1": 100},
		fsSpace: map[uint64]string{}, fsWindow: map[uint32]string{}, fsSpaceOf: map[uint32]uint64{},
		spaces:   []layout.SavedSpace{{UUID: "s1", DisplayUUID: "D1"}, {UUID: "s2", DisplayUUID: "D1", Index: 1}},
		displays: []layout.CurrentDisplay{{UUID: "D1", Spaces: []layout.CurrentSpace{{ID: 100, UUID: "s1"}, {ID: 200, UUID: "s2"}}}},
		windows:  []layout.LiveWindow{{ID: 1, OwnerPID: 10, OwnerName: "A", Title: "one", Frame: layout.Rect{X: 0, Y: 0, W: 100, H: 100}}},
		all:      []layout.ListedWindow{{ID: 1, OwnerName: "A", Title: "one"}},
	}
}

func startScreen(t *testing.T, r *fakeReader, types ...event.Event) (*bus.Bus, *screen, *bus.Subscription) {
	b := bus.New()
	out := b.Subscribe("t", types...)
	sc := newScreen(b, r, func(fn func()) { fn() })
	sc.send = func([]uint32) error { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go sc.run(ctx)
	return b, sc, out
}

func TestScreenStartsFromTheSeedReadAndPublishesCopies(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	_, sc, out := startScreen(t, r, CurrentChanged{})
	e := expectEvent(t, out, CurrentChanged{}, time.Second)
	pic := e.(CurrentChanged).Current
	if len(pic.windows) != 1 || r.fullReads != 1 {
		t.Fatalf("Current has %d windows after %d full reads", len(pic.windows), r.fullReads)
	}
	pic.windows[0].Title = "mutated"
	if sc.pic.windows[0].Title != "one" { // safe: the screen is idle after publishing
		t.Fatal("published Current shares memory with the screen's")
	}
}

func TestScreenMoveReadsThatWindowOnly(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{
		1: {ID: 1, OwnerPID: 10, OwnerName: "A", Title: "one", Frame: layout.Rect{X: 50, Y: 60, W: 100, H: 100}},
	}, spaces: map[uint32][]uint64{1: {100}}}
	b, _, out := startScreen(t, r, WindowChanged{})
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
	c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged)
	if c.Window != 1 || c.Frame.X != 50 || c.Space != 100 {
		t.Fatalf("change = %+v", c)
	}
	if len(r.reads) != 1 || r.reads[0] != 1 || r.fullReads != 1 {
		t.Fatalf("reads %v, full reads %d; want one read of window 1 and the seed read", r.reads, r.fullReads)
	}
}

// drain is every event published to out until none comes for 200 ms.
func drain(out *bus.Subscription) []event.Event {
	var es []event.Event
	for {
		select {
		case e := <-out.C():
			es = append(es, e)
		case <-time.After(200 * time.Millisecond):
			return es
		}
	}
}

// titleSession is kindPicture and B's window 2: A's windows 1 and 3, B's 2.
func titleSession() *snapshot {
	p := kindPicture()
	p.windows = append(p.windows, twoWindows().windows[1])
	p.winSpace[2] = 200
	p.all = append(p.all, layout.ListedWindow{ID: 2, OwnerName: "B", Title: "two"})
	return p
}

// setTitle gives window wid title in the window server's lists.
func setTitle(r *fakeReader, wid uint32, title string) {
	r.editPic(func(p *snapshot) {
		for i := range p.windows {
			if p.windows[i].ID == wid {
				p.windows[i].Title = title
			}
		}
		for i := range p.all {
			if p.all[i].ID == wid {
				p.all[i].Title = title
			}
		}
	})
}

// An app's title notification names only the app: the titles of that app's
// windows in Current are read from the window server in one read, and Current
// and then a WindowChanged are published for each window whose title differs,
// nothing when none does. Another app's window is not read.
func TestScreenAnAppsTitleNotificationPublishesEachOfItsWindowsWhoseTitleDiffers(t *testing.T) {
	r := &fakeReader{pic: titleSession()}
	b, _, out := startScreen(t, r, CurrentChanged{}, WindowChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.AppTitleChanged{Stamp: event.Now(), PID: 10})
	expectNone(t, out, 200*time.Millisecond) // one of A's other elements
	setTitle(r, 3, "renamed")
	setTitle(r, 2, "B's")
	b.Publish(event.AppTitleChanged{Stamp: event.Now(), PID: 10})
	var c *snapshot
	var changed []uint32
	for _, e := range drain(out) {
		switch e := e.(type) {
		case CurrentChanged:
			c = e.Current
		case WindowChanged:
			changed = append(changed, e.Window)
			if c == nil {
				t.Fatalf("%+v published before the Current it describes", e)
			}
			if w, _ := c.window(e.Window); w.Title != "renamed" {
				t.Fatalf("Current published before window %d's change titles it %q, want renamed", e.Window, w.Title)
			}
		}
	}
	if !slices.Equal(changed, []uint32{3}) {
		t.Fatalf("changes of windows %v, want window 3's alone", changed)
	}
	if w, _ := c.window(2); w.Title != "two" {
		t.Fatalf("Current titles B's window %q after A's notification, want two", w.Title)
	}
	if got, want := r.titlesRead(), [][]uint32{{1, 3}, {1, 3}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("title reads %v, want one read of A's windows for each notification: %v", got, want)
	}
}

// A title notification of an app with no window in Current reads nothing;
// one of an app with a window there reads that window.
func TestScreenATitleNotificationOfAnAppWithNoWindowInCurrentReadsNothing(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, _, out := startScreen(t, r, CurrentChanged{}, WindowChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.AppTitleChanged{Stamp: event.Now(), PID: 99})
	b.Publish(event.AppTitleChanged{Stamp: event.Now(), PID: 10})
	expectNone(t, out, 200*time.Millisecond)
	if got, want := r.titlesRead(), [][]uint32{{1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("title reads %v, want one, of window 1", got)
	}
}

// The read that follows a title notification is a read of the title of each
// of the app's windows: a second one agreeing settles them.
func TestScreenATitleNotificationIsOneReadOfEachOfTheAppsTitles(t *testing.T) {
	r := &fakeReader{pic: titleSession()}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	for i, want := range []map[uint32]string{{}, {1: "one", 3: "three"}} {
		p := publishAndSync(t, b, out, event.AppTitleChanged{Stamp: event.Now(), PID: 10})
		if !maps.Equal(p.settled, want) {
			t.Fatalf("after %d read(s) of A's titles the settled titles are %v, want %v", i+1, p.settled, want)
		}
	}
}

// A title read that settles a title and finds none changed publishes Current
// alone, as the minute's full read does: no window changed.
func TestScreenATitleReadThatOnlySettlesATitlePublishesCurrentAlone(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, _, out := startScreen(t, r, CurrentChanged{}, WindowChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.AppTitleChanged{Stamp: event.Now(), PID: 10})
	expectNone(t, out, 200*time.Millisecond) // a first read of the title held
	b.Publish(event.AppTitleChanged{Stamp: event.Now(), PID: 10})
	if got := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current.settledTitle(1); got != "one" {
		t.Fatalf("after two agreeing reads the settled title is %q, want one", got)
	}
	expectNone(t, out, 200*time.Millisecond)
}

// Without the Screen Recording grant titles are unread, not empty: each read
// leaves the title Current holds and the settled one, and is no read between
// the two that settle a title.
func TestScreenWithoutScreenRecordingHeldTitlesStay(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	readTitled(t, b, r, out, "one")
	readTitled(t, b, r, out, "one")
	readTitled(t, b, r, out, "two")
	setTitle(r, 1, "two")
	r.grantScreenRecording(false)
	p := readTitled(t, b, r, out, "two")
	held := func(p *snapshot, after string) {
		t.Helper()
		if w, _ := p.window(1); w.Title != "two" || p.settledTitle(1) != "one" {
			t.Fatalf("after %s without the grant: title %q, settled %q; want two, one", after, w.Title, p.settledTitle(1))
		}
	}
	held(p, "a read following a window's event")
	held(tickAndSync(t, b, out), "the minute's full read")
	held(publishAndSync(t, b, out, event.AppTitleChanged{Stamp: event.Now(), PID: 10}), "a title notification")
	r.grantScreenRecording(true)
	if got := readTitled(t, b, r, out, "two").settledTitle(1); got != "two" {
		t.Fatalf("after reads of two before and after the grant was missing the settled title is %q, want two", got)
	}
}

// A missing Screen Recording grant is one failure at startup, and one each
// time it is found missing after having been present, not one a minute.
func TestScreenAMissingScreenRecordingGrantIsOneFailureEachTimeItIsLost(t *testing.T) {
	_, u := captureFailures(t)
	r := &fakeReader{pic: testPicture(), noScreenRecording: true}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	reported := func(want int, after string) {
		t.Helper()
		n := 0
		for _, f := range u.failures() {
			if strings.Contains(f.String(), "Screen Recording") {
				n++
			}
		}
		if n != want {
			t.Fatalf("after %s: %d failures naming Screen Recording in %v, want %d", after, n, u.failures(), want)
		}
	}
	tickAndSync(t, b, out)
	tickAndSync(t, b, out)
	reported(1, "startup and two full reads without the grant")
	r.grantScreenRecording(true)
	tickAndSync(t, b, out)
	reported(1, "the grant's return")
	r.grantScreenRecording(false)
	tickAndSync(t, b, out)
	tickAndSync(t, b, out)
	reported(2, "two full reads after the grant was lost again")
}

// The screen asks each app with a window in Current to watch its title
// changes once, a watch that failed included.
func TestScreenWatchesEachAppsTitlesOnce(t *testing.T) {
	for _, c := range []struct {
		name string
		errs int
	}{{"watched", 0}, {"failed", 1}} {
		t.Run(c.name, func(t *testing.T) {
			r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{
				1: {ID: 1, OwnerPID: 10, OwnerName: "A", Title: "one", Frame: layout.Rect{X: 50, Y: 0, W: 100, H: 100}},
			}, spaces: map[uint32][]uint64{1: {100}}, titleErrs: map[int]int{10: c.errs}}
			b, _, out := startScreen(t, r, CurrentChanged{}, WindowChanged{})
			expectEvent(t, out, CurrentChanged{}, time.Second) // startup
			b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
			expectEvent(t, out, CurrentChanged{}, time.Second)
			expectEvent(t, out, WindowChanged{}, time.Second)
			if got := r.watches(); !slices.Equal(got, []int{10}) {
				t.Fatalf("title watches %v, want pid 10 once", got)
			}
		})
	}
}

func TestScreenAttachAddsPlaceableWindow(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{
		2: {ID: 2, OwnerPID: 11, OwnerName: "B", Title: "two", Frame: layout.Rect{X: 1, Y: 1, W: 300, H: 300}},
	}, spaces: map[uint32][]uint64{2: {200}}}
	b := bus.New()
	out := b.Subscribe("t", CurrentChanged{})
	sc := newScreen(b, r, func(fn func()) { fn() })
	var sent []uint32
	sc.send = func(ids []uint32) error { sent = ids; return nil }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go sc.run(ctx)
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.WindowAttached{Stamp: event.Now(), Window: 2, Space: 200})
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if len(pic.windows) != 2 || pic.winSpace[2] != 200 {
		t.Fatalf("Current after attach: %+v", pic.windows)
	}
	if len(sent) != 2 {
		t.Fatalf("request set %v, want both windows", sent)
	}
}

func TestScreenDestroyRemoves(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, WindowChanged{})
	b.Publish(event.WindowDestroyed{Stamp: event.Now(), Window: 1})
	c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged)
	if !c.Gone || c.Window != 1 {
		t.Fatalf("change = %+v, want gone", c)
	}
	if len(sc.pic.windows) != 0 { // safe: the screen is idle after publishing
		t.Fatal("window still in Current")
	}
}

// Current goes out before the change, so whatever a consumer publishes in
// reaction to the change reaches the model after the Current it describes.
func TestScreenPublishesCurrentBeforeChange(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{
		1: {ID: 1, OwnerPID: 10, OwnerName: "A", Title: "one", Frame: layout.Rect{X: 50, Y: 60, W: 100, H: 100}},
	}, spaces: map[uint32][]uint64{1: {100}}}
	b, _, out := startScreen(t, r, WindowChanged{}, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	expectEvent(t, out, WindowChanged{}, time.Second)
}

func TestScreenSpaceEventRereadsSpaceList(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	r.display = &skylight.Display{UUID: "D1", CurrentSpace: skylight.Space{ManagedSpaceID: 200},
		Spaces: []skylight.Space{{ManagedSpaceID: 100, UUID: "s1"}, {ManagedSpaceID: 200, UUID: "s2"}}}
	b.Publish(event.SpaceSwitched{Stamp: event.Now()})
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if pic.currentOf["D1"] != 200 || !pic.current[200] || len(pic.windows) != 1 {
		t.Fatalf("currentOf %v, current %v, windows %d", pic.currentOf, pic.current, len(pic.windows))
	}
}

func TestScreenUnplaceableWindowStaysListed(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{1: {ID: 1}},
		spaces: map[uint32][]uint64{1: {100, 200}}} // sticky
	b, sc, out := startScreen(t, r, WindowChanged{})
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
	expectEvent(t, out, WindowChanged{}, time.Second)
	if len(sc.pic.windows) != 0 || len(sc.pic.all) != 1 { // safe: the screen is idle after publishing
		t.Fatalf("windows %d, all %d; want 0 and 1", len(sc.pic.windows), len(sc.pic.all))
	}
}

func TestScreenNotPlaceableKeepsAll(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windowErr: errNotPlaceable}
	b, sc, out := startScreen(t, r, WindowChanged{})
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
	expectEvent(t, out, WindowChanged{}, time.Second)
	if len(sc.pic.windows) != 0 || len(sc.pic.all) != 1 {
		t.Fatalf("windows %d, all %d; want 0 and 1", len(sc.pic.windows), len(sc.pic.all))
	}
}

func TestScreenDestroyPrunesListedOnly(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	r.pic.all = append(r.pic.all, layout.ListedWindow{ID: 7, OwnerName: "Tiny"})
	b, _, out := startScreen(t, r, WindowChanged{}, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	b.Publish(event.WindowDestroyed{Stamp: event.Now(), Window: 7})
	expectNone(t, out, 150*time.Millisecond)
	b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // a synchronisation point: Current is published
	all := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current.all
	if len(all) != 1 || all[0].ID != 1 {
		t.Fatalf("all = %+v", all)
	}
}

// A window Current does not hold leaves all when a read finds it unlisted.
func TestScreenUnlistedWindowLeavesAll(t *testing.T) {
	r := &fakeReader{pic: testPicture()} // no windows scripted: ErrNotListed
	r.pic.all = append(r.pic.all, layout.ListedWindow{ID: 7, OwnerName: "Tiny"})
	b, _, out := startScreen(t, r, WindowChanged{}, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 7})
	expectNone(t, out, 150*time.Millisecond)
	b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // a synchronisation point: Current is published
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if len(pic.windows) != 1 || len(pic.all) != 1 || pic.lists(7) {
		t.Fatalf("windows %d, all %+v; want window 1 only", len(pic.windows), pic.all)
	}
}

// The window list omits a window for up to 200 ms after it attaches; a held
// window keeps its listing and takes the attach's space and frame.
func TestScreenUnlistedAttachKeepsAHeldWindow(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{
		1: {ID: 1, Frame: layout.Rect{X: 500, Y: 0, W: 100, H: 100}},
	}, spaces: map[uint32][]uint64{1: {200}}, unlisted: map[uint32]bool{1: true}}
	b, sc, out := startScreen(t, r, WindowChanged{})
	b.Publish(event.WindowAttached{Stamp: event.Now(), Window: 1, Space: 200})
	c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged)
	if c.Gone || c.Window != 1 || c.Space != 200 || c.Frame.X != 500 {
		t.Fatalf("change = %+v, want window 1 on 200 at x=500", c)
	}
	w, held := sc.pic.window(1) // safe: the screen is idle after publishing
	if !held || w.Title != "one" || w.Frame.X != 500 || sc.pic.winSpace[1] != 200 || !sc.pic.lists(1) {
		t.Fatalf("Current window 1 = %+v held %v on %d; want it held on 200 at x=500, titled one", w, held, sc.pic.winSpace[1])
	}
}

// A detach leaves the window in transit: held, on no space, and reconciled by
// nothing.
func TestScreenDetachRestoresAWindowInTransit(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.WindowDetached{Stamp: event.Now(), Window: 1, Space: 100})
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	_, held := pic.window(1)
	_, placed := pic.winSpace[1]
	_, fs := pic.fsWindow[1]
	if !held || placed || fs || !pic.lists(1) || len(seenWindows(pic)) != 0 {
		t.Fatalf("after detach: held %v, placed %v, fullscreen %v, seen %d; want held in transit, seen by nothing",
			held, placed, fs, len(seenWindows(pic)))
	}
	if _, held := sc.pic.window(1); !held { // safe: the screen is idle after publishing
		t.Fatal("window 1 dropped from Current")
	}
}

// A fullscreen window detaches from its display's fullscreen space.
func TestScreenFullscreenDetachRestoresAWindowInTransit(t *testing.T) {
	p := testPicture()
	p.fsSpace[300] = "D1"
	p.fsWindow[3] = "D1"
	p.windows = append(p.windows, layout.LiveWindow{ID: 3, OwnerPID: 12, OwnerName: "C", Title: "three", Frame: layout.Rect{W: 1440, H: 900}})
	p.all = append(p.all, layout.ListedWindow{ID: 3, OwnerName: "C", Title: "three"})
	r := &fakeReader{pic: p}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.WindowDetached{Stamp: event.Now(), Window: 3, Space: 300})
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	_, held := pic.window(3)
	_, fs := pic.fsWindow[3]
	if !held || fs {
		t.Fatalf("after detach: held %v, fullscreen %v; want held in transit", held, fs)
	}
}

// A read in transit finds the window on no space: nothing changes.
func TestScreenReadInTransitChangesNothing(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, _, out := startScreen(t, r, CurrentChanged{}, WindowChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.WindowDetached{Stamp: event.Now(), Window: 1, Space: 100})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	expectEvent(t, out, WindowChanged{}, time.Second)
	b.Publish(event.WindowResized{Stamp: event.Now(), Window: 1}) // no window scripted: unlisted, on no space
	expectNone(t, out, 150*time.Millisecond)
	b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // a synchronisation point: Current is published
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	_, held := pic.window(1)
	_, placed := pic.winSpace[1]
	if !held || placed || !pic.lists(1) {
		t.Fatalf("after a read in transit: held %v, placed %v, listed %v; want held in transit", held, placed, pic.lists(1))
	}
}

// A window Current never held is not placed from an attach the list omits.
func TestScreenUnlistedAttachOfANewWindowPlacesNothing(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{
		2: {ID: 2, Frame: layout.Rect{X: 1, Y: 1, W: 300, H: 300}},
	}, spaces: map[uint32][]uint64{2: {200}}, unlisted: map[uint32]bool{2: true}}
	b, _, out := startScreen(t, r, WindowChanged{}, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.WindowAttached{Stamp: event.Now(), Window: 2, Space: 200})
	expectNone(t, out, 150*time.Millisecond)
	b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // a synchronisation point: Current is published
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if _, held := pic.window(2); held || len(pic.windows) != 1 {
		t.Fatalf("Current has %d windows, want window 2 left out", len(pic.windows))
	}
}

// The attach that ends a transit places the window, unlisted or not.
func TestScreenAttachAfterTransitPlacesTheWindow(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.WindowDetached{Stamp: event.Now(), Window: 1, Space: 100})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	expectEvent(t, out, WindowChanged{}, time.Second)
	r.windows = map[uint32]layout.LiveWindow{1: {ID: 1, Frame: layout.Rect{X: 500, Y: 0, W: 100, H: 100}}}
	r.spaces = map[uint32][]uint64{1: {200}}
	r.unlisted = map[uint32]bool{1: true}
	b.Publish(event.WindowAttached{Stamp: event.Now(), Window: 1, Space: 200})
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged)
	if c.Gone || c.Window != 1 || c.Space != 200 || c.Frame.X != 500 {
		t.Fatalf("change = %+v, want window 1 on 200 at x=500", c)
	}
	if pic.winSpace[1] != 200 || len(seenWindows(pic)) != 1 || sc.pic.winSpace[1] != 200 {
		t.Fatalf("Current after attach: winSpace %v, seen %d; want window 1 on 200 and seen", pic.winSpace, len(seenWindows(pic)))
	}
}

func TestScreenRetriesStartupOnTick(t *testing.T) {
	r := &fakeReader{pic: testPicture(), fullReadErrs: 1}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectNone(t, out, 100*time.Millisecond)
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectEvent(t, out, CurrentChanged{}, time.Second)
}

// A seed read taken inside Mission Control holds thumbnail frames: it is
// skipped and the tick takes the next one.
func TestScreenSeedWaitsOutTheOverview(t *testing.T) {
	thumbs := testPicture()
	thumbs.windows[0].Frame = layout.Rect{X: 40, Y: 40, W: 25, H: 25}
	thumbs.all = append(thumbs.all, layout.ListedWindow{ID: 9, OwnerName: "WindowManager", Title: "ExposeShieldWindow"})
	r := &fakeReader{pic: thumbs}
	b := bus.New()
	out := b.Subscribe("t", CurrentChanged{})
	called := make(chan struct{}, 8)
	sc := newScreen(b, r, func(fn func()) { fn(); called <- struct{}{} })
	sc.send = func([]uint32) error { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go sc.run(ctx)
	<-called // the seed's read
	expectNone(t, out, 300*time.Millisecond)
	r.setPic(testPicture())
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if len(pic.windows) != 1 || pic.windows[0].Frame.W != 100 {
		t.Fatalf("seeded %+v, want window 1 at its real frame", pic.windows)
	}
}

// shifted is testPicture with window 1 drawn 2624 points left: a read taken
// during a space slide.
func shifted() *snapshot {
	p := testPicture()
	p.windows[0].Frame.X -= 2624
	return p
}

func TestScreenValidateDoesNotReplaceCurrent(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // the seed
	r.setPic(shifted())
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	d := expectEvent(t, out, Difference{}, time.Second).(Difference)
	if !strings.Contains(d.Text, "window 1") {
		t.Fatalf("difference %q, want it to name window 1", d.Text)
	}
	expectNone(t, out, 200*time.Millisecond)
	if sc.pic.windows[0].Frame.X != 0 {
		t.Fatalf("Current window 1 at x=%v after one differing validation, want 0", sc.pic.windows[0].Frame.X)
	}
}

// settleOne gives window 1 two event reads at its seed frame titled "one",
// settling its title, then two full reads of the unchanged session and a
// space switch as a synchronisation point; it drains what they publish.
func settleOne(t *testing.T, b *bus.Bus, r *fakeReader, out *bus.Subscription) {
	t.Helper()
	r.windows = map[uint32]layout.LiveWindow{1: {ID: 1, OwnerPID: 10, OwnerName: "A", Title: "one", Frame: layout.Rect{X: 0, Y: 0, W: 100, H: 100}}}
	r.spaces = map[uint32][]uint64{1: {100}}
	for i := 0; i < 2; i++ {
		b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
		expectEvent(t, out, CurrentChanged{}, time.Second)
		expectEvent(t, out, WindowChanged{}, time.Second)
	}
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	b.Publish(event.SpaceSwitched{Stamp: event.Now()})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	for {
		select {
		case <-out.C():
		case <-time.After(200 * time.Millisecond):
			return
		}
	}
}

func TestScreenValidateAdoptsOnlyARepeatedDifference(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	settleOne(t, b, r, out) // the validations below settle nothing new
	moved := testPicture()
	moved.windows[0].Frame.X = 300
	r.setPic(moved)
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectEvent(t, out, Difference{}, time.Second)
	expectNone(t, out, 200*time.Millisecond)
	other := testPicture()
	other.windows[0].Frame.X = 600 // a different difference: still not adopted
	r.setPic(other)
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectEvent(t, out, Difference{}, time.Second)
	expectNone(t, out, 200*time.Millisecond)
	b.Publish(Tick{Stamp: event.Now(), N: 3}) // the same difference again: adopted
	expectEvent(t, out, Difference{}, time.Second)
	expectEvent(t, out, CurrentChanged{}, time.Second)
	c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged)
	if c.Window != 1 || c.Frame.X != 600 || sc.pic.windows[0].Frame.X != 600 {
		t.Fatalf("adopted %+v, Current x=%v; want window 1 at 600", c, sc.pic.windows[0].Frame.X)
	}
}

func TestScreenValidateAdoptsAMissedWindow(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	with := testPicture()
	with.windows = append(with.windows, layout.LiveWindow{ID: 2, OwnerPID: 11, OwnerName: "B", Title: "two", Frame: layout.Rect{X: 1, Y: 1, W: 300, H: 300}})
	with.winSpace[2] = 200
	with.all = append(with.all, layout.ListedWindow{ID: 2, OwnerName: "B", Title: "two"})
	r.setPic(with)
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectEvent(t, out, Difference{}, time.Second)
	expectNone(t, out, 200*time.Millisecond)
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectEvent(t, out, Difference{}, time.Second)
	expectEvent(t, out, CurrentChanged{}, time.Second)
	c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged)
	if c.Window != 2 || c.Space != 200 || len(sc.pic.windows) != 2 {
		t.Fatalf("adopted %+v, Current has %d windows; want window 2 on 200", c, len(sc.pic.windows))
	}
}

func TestScreenValidateRemovesAWindowGoneTwice(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	empty := testPicture()
	empty.windows = nil
	empty.all = nil
	delete(empty.winSpace, 1)
	r.setPic(empty)
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectEvent(t, out, Difference{}, time.Second)
	expectNone(t, out, 200*time.Millisecond)
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectEvent(t, out, Difference{}, time.Second)
	expectEvent(t, out, CurrentChanged{}, time.Second)
	c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged)
	if c.Window != 1 || !c.Gone || len(sc.pic.windows) != 0 {
		t.Fatalf("removed %+v, Current has %d windows; want window 1 gone", c, len(sc.pic.windows))
	}
}

// Mission Control held open across two validations shows the same
// thumbnail frames to both: neither is compared, so nothing is adopted.
func TestScreenValidateInsideOverviewChangesNothing(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	thumbs := testPicture()
	thumbs.windows[0].Frame = layout.Rect{X: 40, Y: 40, W: 25, H: 25}
	thumbs.all = append(thumbs.all, layout.ListedWindow{ID: 9, OwnerName: "WindowManager", Title: "ExposeShieldWindow"})
	r.setPic(thumbs)
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectNone(t, out, 200*time.Millisecond)
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectNone(t, out, 200*time.Millisecond)
	if sc.pic.windows[0].Frame.W != 100 {
		t.Fatalf("Current took the thumbnail frame %v", sc.pic.windows[0].Frame)
	}
}

// A run of the same difference breaks when a validation agrees with Current.
func TestScreenValidateRunBreaksOnAgreement(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	settleOne(t, b, r, out) // the validations below settle nothing new
	moved := testPicture()
	moved.windows[0].Frame.X = 300
	r.setPic(moved)
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectEvent(t, out, Difference{}, time.Second)
	expectNone(t, out, 200*time.Millisecond)
	r.setPic(testPicture())
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // a synchronisation point: tick 2 is done when Current is published
	expectEvent(t, out, CurrentChanged{}, time.Second)
	r.setPic(moved)
	b.Publish(Tick{Stamp: event.Now(), N: 3})
	expectEvent(t, out, Difference{}, time.Second)
	expectNone(t, out, 200*time.Millisecond)
	if sc.pic.windows[0].Frame.X != 0 {
		t.Fatalf("Current window 1 at x=%v after a broken run, want 0", sc.pic.windows[0].Frame.X)
	}
}

// Spaces follow space events: a window read on a space Current does not
// know is not adopted.
func TestScreenValidateSkipsAWindowOnAnUnknownSpace(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	settleOne(t, b, r, out) // the validations below settle nothing new
	with := testPicture()
	with.windows = append(with.windows, layout.LiveWindow{ID: 2, OwnerPID: 11, OwnerName: "B", Title: "two", Frame: layout.Rect{X: 1, Y: 1, W: 300, H: 300}})
	with.winSpace[2] = 300
	with.all = append(with.all, layout.ListedWindow{ID: 2, OwnerName: "B", Title: "two"})
	r.setPic(with)
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectEvent(t, out, Difference{}, time.Second)
	expectNone(t, out, 200*time.Millisecond)
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectEvent(t, out, Difference{}, time.Second)
	expectNone(t, out, 200*time.Millisecond)
	if len(sc.pic.windows) != 1 {
		t.Fatalf("Current has %d windows, want window 2 left out", len(sc.pic.windows))
	}
}

// A listed window that was never placeable sends no destroy event once it
// is out of the request set; two reads without it drop it from the list.
func TestScreenValidateDropsAWindowUnlistedTwice(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	r.pic.all = append(r.pic.all, layout.ListedWindow{ID: 7, OwnerName: "Tiny"})
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	settleOne(t, b, r, out) // the validations below settle nothing new
	r.setPic(testPicture())
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectNone(t, out, 200*time.Millisecond)
	if !sc.pic.lists(7) {
		t.Fatal("window 7 dropped after one read without it")
	}
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	all := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current.all
	if len(all) != 1 || all[0].ID != 1 || sc.pic.lists(7) {
		t.Fatalf("all = %+v, want window 7 dropped", all)
	}
	expectNone(t, out, 200*time.Millisecond)
}

func TestWatchedSetCaps(t *testing.T) {
	var w watched
	ids := make([]uint32, 1100)
	for i := range ids {
		ids[i] = uint32(i + 1)
	}
	w.Set(ids)
	if n := len(w.IDs()); n != watchedCap {
		t.Fatalf("IDs = %d, want %d", n, watchedCap)
	}
	if w.Overflow() != 76 {
		t.Fatalf("Overflow = %d, want 76", w.Overflow())
	}
}

// fsDisplay is D1 with s1 (100), s2 (200) and the fullscreen space 300
// appended last, showing shown.
func fsDisplay(shown uint64) *skylight.Display {
	return &skylight.Display{UUID: "D1", CurrentSpace: skylight.Space{ManagedSpaceID: shown},
		Spaces: []skylight.Space{{ManagedSpaceID: 100, UUID: "s1"}, {ManagedSpaceID: 200, UUID: "s2"}, {ManagedSpaceID: 300, Type: 4}}}
}

// Entering fullscreen: the space is created and the window attaches to it;
// the change names the display the window is fullscreen on.
func TestScreenFullscreenAttachNamesTheDisplay(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, _, out := startScreen(t, r, CurrentChanged{}, WindowChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	r.display = fsDisplay(300)
	b.Publish(event.SpaceCreated{Stamp: event.Now(), Space: 300})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	r.windows = map[uint32]layout.LiveWindow{1: {ID: 1, OwnerPID: 10, OwnerName: "A", Title: "one", Frame: layout.Rect{W: 100, H: 100}}}
	r.spaces = map[uint32][]uint64{1: {300}}
	b.Publish(event.WindowAttached{Stamp: event.Now(), Window: 1, Space: 300})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged)
	if c.Window != 1 || c.Fullscreen != "D1" || c.Space != 0 {
		t.Fatalf("change = %+v, want window 1 fullscreen on D1", c)
	}
}

// A space event after which a display shows another space says so, once.
func TestScreenSpaceSwitchPublishesTheShownSpace(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, _, out := startScreen(t, r, SpaceShown{})
	r.display = fsDisplay(300)
	b.Publish(event.SpaceSwitched{Stamp: event.Now()})
	got := expectEvent(t, out, SpaceShown{}, time.Second).(SpaceShown)
	if got.Display != "D1" || got.Space != 300 {
		t.Fatalf("shown = %+v, want D1 showing 300", got)
	}
	b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // D1 still shows 300
	expectNone(t, out, 100*time.Millisecond)
}

// Current keeps each display's spaces in Mission Control order, fullscreen
// ones included: the order Ctrl+Arrow steps through.
func TestScreenKeepsEachDisplaysSpaceOrder(t *testing.T) {
	r := &fakeReader{pic: testPicture()}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	r.display = fsDisplay(300)
	b.Publish(event.SpaceCreated{Stamp: event.Now(), Space: 300})
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if got := pic.order["D1"]; !slices.Equal(got, []uint64{100, 200, 300}) || pic.fsSpace[300] != "D1" {
		t.Fatalf("order %v, fullscreen spaces %v; want 100 200 300 with 300 fullscreen", got, pic.fsSpace)
	}
}

// The space relist fills each display's visible frame into Current.
func TestReadSpacesFillsVisibleFrames(t *testing.T) {
	vis := layout.Rect{X: 0, Y: 30, W: 2560, H: 1410}
	r := &fakeReader{pic: testPicture(), visible: map[string]layout.Rect{"D1": vis}}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.SpaceCreated{Stamp: event.Now(), Space: 300})
	pic := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if got, ok := pic.visible("D1"); !ok || got != vis {
		t.Fatalf("visible(D1) = %v, %v; want %v, true", got, ok, vis)
	}
}

// titledReader is a session with window 1 of testPicture, whose next read
// is answered by readTitled.
func titledReader() *fakeReader {
	return &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{}, spaces: map[uint32][]uint64{1: {100}}}
}

// readTitled reads window 1, at its frame, titled title: the read that
// follows one of its events. It returns the Current the read publishes.
func readTitled(t *testing.T, b *bus.Bus, r *fakeReader, out *bus.Subscription, title string) *snapshot {
	t.Helper()
	r.windows[1] = layout.LiveWindow{ID: 1, OwnerPID: 10, OwnerName: "A", Title: title, Frame: layout.Rect{X: 0, Y: 0, W: 100, H: 100}}
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
	return expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
}

// A title settles once two consecutive reads of the window agree on it; a
// read that disagrees leaves the earlier settled title.
func TestScreenTitleSettlesWhenTwoConsecutiveReadsAgree(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	readTitled(t, b, r, out, "one")
	if got := readTitled(t, b, r, out, "one").settledTitle(1); got != "one" {
		t.Fatalf("after reads one, one the settled title is %q, want one", got)
	}
	for _, title := range []string{"A", "B"} {
		if got := readTitled(t, b, r, out, title).settledTitle(1); got != "one" {
			t.Fatalf("after a read %s the settled title is %q, want one kept", title, got)
		}
	}
	if got := readTitled(t, b, r, out, "B").settledTitle(1); got != "B" {
		t.Fatalf("after reads A, B, B the settled title is %q, want B", got)
	}
}

// The minute's full read is a read of every window: one that agrees with the
// read that followed the window's last event settles its title, and Current
// is published with it.
func TestScreenValidationReadAgreeingWithTheLastReadSettlesTheTitle(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	if got := readTitled(t, b, r, out, "A").settledTitle(1); got == "A" {
		t.Fatalf("after one read of A the settled title is %q, want it not settled", got)
	}
	r.editPic(func(p *snapshot) { p.windows[0].Title = "A" }) // the full read: same space and frame, title A
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	if got := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current.settledTitle(1); got != "A" {
		t.Fatalf("after the full read agreed on A the settled title is %q, want A", got)
	}
}

// Current published again with no new read of a window settles nothing for
// it: only reads count.
func TestScreenRepublishingCurrentWithoutAReadSettlesNothing(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	readTitled(t, b, r, out, "A")
	for i := 0; i < 2; i++ {
		b.Publish(event.SpaceSwitched{Stamp: event.Now()}) // rereads the spaces, not window 1
		if got := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current.settledTitle(1); got == "A" {
			t.Fatalf("Current republished %d time(s) after one read of A: settled title %q, want it not settled", i+1, got)
		}
	}
	if got := readTitled(t, b, r, out, "A").settledTitle(1); got != "A" {
		t.Fatalf("after a second read of A the settled title is %q, want A", got)
	}
}

// An empty title never settles: two agreeing reads of no title leave the
// settled title as it was.
func TestScreenEmptyTitleNeverSettles(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	readTitled(t, b, r, out, "one")
	if got := readTitled(t, b, r, out, "one").settledTitle(1); got != "one" {
		t.Fatalf("after reads one, one the settled title is %q, want one", got)
	}
	readTitled(t, b, r, out, "")
	if got := readTitled(t, b, r, out, "").settledTitle(1); got != "one" {
		t.Fatalf("after two reads with no title the settled title is %q, want one kept", got)
	}
}

// The minute's full read of a held window whose title changed with no event
// of its own publishes Current with the title as read, and leaves the settled
// title until a second consecutive read agrees on the new one.
func TestScreenValidationReadPublishesANewTitleAsReadAndSettlesItOnlyWhenTheNextReadAgrees(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	readTitled(t, b, r, out, "one")
	if got := readTitled(t, b, r, out, "one").settledTitle(1); got != "one" {
		t.Fatalf("after reads one, one the settled title is %q, want one", got)
	}
	r.editPic(func(p *snapshot) { p.windows[0].Title, p.all[0].Title = "Inbox", "Inbox" }) // no window event
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	p := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if w, _ := p.window(1); w.Title != "Inbox" || p.settledTitle(1) != "one" {
		t.Fatalf("after the full read of Inbox: title %q, settled %q; want Inbox as read, one settled", w.Title, p.settledTitle(1))
	}
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	p = expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if w, _ := p.window(1); w.Title != "Inbox" || p.settledTitle(1) != "Inbox" {
		t.Fatalf("after a second full read of Inbox: title %q, settled %q; want Inbox, Inbox", w.Title, p.settledTitle(1))
	}
}

// A full read taken while the overview is up changes no title: it publishes
// nothing, and it is no read of the title, so the next read of the new title
// does not settle it.
func TestScreenValidationReadDuringTheOverviewChangesNoTitle(t *testing.T) {
	r := titledReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	readTitled(t, b, r, out, "one")
	readTitled(t, b, r, out, "one")
	thumbs := testPicture()
	thumbs.windows[0].Title, thumbs.all[0].Title = "Inbox", "Inbox"
	thumbs.windows[0].Frame = layout.Rect{X: 40, Y: 40, W: 25, H: 25}
	thumbs.all = append(thumbs.all, layout.ListedWindow{ID: 9, OwnerName: "WindowManager", Title: "ExposeShieldWindow"})
	r.setPic(thumbs)
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	expectNone(t, out, 200*time.Millisecond)
	inbox := testPicture()
	inbox.windows[0].Title, inbox.all[0].Title = "Inbox", "Inbox"
	r.setPic(inbox)
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	p := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if w, _ := p.window(1); w.Title != "Inbox" || p.settledTitle(1) != "one" {
		t.Fatalf("after an overview read and one full read of Inbox: title %q, settled %q; want Inbox as read, one settled", w.Title, p.settledTitle(1))
	}
}

// kindNames names a kind in a failure line.
var kindNames = map[windowKind]string{kindUnknown: "unknown", kindStandard: "standard", kindNotStandard: "not standard"}

// What A's Accessibility list can answer in the kind tests: window 1 listed
// as a standard window, window 1 listed with another subrole, only window 1's
// sibling 3 listed, and none of A's windows.
var (
	listsOneStandard = map[uint32]string{1: standardSubrole}
	listsOneFloating = map[uint32]string{1: "AXFloatingWindow"}
	listsSiblingOnly = map[uint32]string{3: standardSubrole}
	listsNone        = map[uint32]string{}
)

// kindPicture is testPicture with A's window 3, window 1's sibling, beside
// it on the shown space s1.
func kindPicture() *snapshot {
	p := testPicture()
	p.windows = append(p.windows, layout.LiveWindow{ID: 3, OwnerPID: 10, OwnerName: "A", Title: "three", Frame: layout.Rect{X: 200, Y: 0, W: 100, H: 100}})
	p.winSpace[3] = 100
	p.all = append(p.all, layout.ListedWindow{ID: 3, OwnerName: "A", Title: "three"})
	return p
}

// kindReader is a session of kindPicture whose app A lists none of its
// windows, which settles no kind at startup, until scriptAX scripts its list.
func kindReader() *fakeReader {
	p := kindPicture()
	return &fakeReader{pic: p, windows: map[uint32]layout.LiveWindow{1: p.windows[0], 3: p.windows[1]},
		spaces: map[uint32][]uint64{1: {100}, 3: {100}}, ax: map[int]map[uint32]string{10: listsNone}}
}

// scriptAX has A's Accessibility list answer lists, or fail with err when
// err is set.
func scriptAX(r *fakeReader, lists map[uint32]string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ax[10] = lists
	r.axErr = nil
	if err != nil {
		r.axErr = map[int]error{10: err}
	}
}

// publishAndSync publishes es, then a space switch that shows no other space
// as a synchronisation point, since what es bring may publish nothing; it
// returns the last Current published.
func publishAndSync(t *testing.T, b *bus.Bus, out *bus.Subscription, es ...event.Event) *snapshot {
	t.Helper()
	for _, e := range es {
		b.Publish(e)
	}
	b.Publish(event.SpaceSwitched{Stamp: event.Now()})
	c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	for _, e := range drain(out) {
		c = e.(CurrentChanged).Current
	}
	return c
}

// tickAndSync takes the minute's full read and returns Current after it.
func tickAndSync(t *testing.T, b *bus.Bus, out *bus.Subscription) *snapshot {
	t.Helper()
	return publishAndSync(t, b, out, Tick{Stamp: event.Now(), N: 1})
}

// quiet is window wid's events having settled.
func quiet(wid uint32) WindowQuiet { return WindowQuiet{Stamp: event.Now(), Window: wid} }

// lockAndUnlock is the session locked and then unlocked.
func lockAndUnlock() []event.Event {
	return []event.Event{event.SessionLocked{Stamp: event.Now()}, event.SessionUnlocked{Stamp: event.Now()}}
}

// askKind has window 1's events settle with A's Accessibility list answering
// lists, or failing with err when err is set, and returns Current after it.
func askKind(t *testing.T, b *bus.Bus, r *fakeReader, out *bus.Subscription, lists map[uint32]string, err error) *snapshot {
	t.Helper()
	scriptAX(r, lists, err)
	return publishAndSync(t, b, out, quiet(1))
}

// wantAsks fails unless app pid was asked for its Accessibility list want
// times.
func wantAsks(t *testing.T, r *fakeReader, pid, want int, after string) {
	t.Helper()
	if got := r.asks(pid); got != want {
		t.Fatalf("after %s pid %d was asked for its Accessibility list %d times, want %d", after, pid, got, want)
	}
}

// wantKind fails unless window 1's settled kind in p is want.
func wantKind(t *testing.T, p *snapshot, want windowKind, after string) {
	t.Helper()
	if got := p.settledKind(1); got != want {
		t.Fatalf("after %s window 1's settled kind is %s, want %s", after, kindNames[got], kindNames[want])
	}
}

// One answer listing a window as AXStandardWindow settles it as standard.
func TestScreenAWindowItsAppListsAsAStandardWindowReadsAsStandard(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	wantKind(t, askKind(t, b, r, out, listsOneStandard, nil), kindStandard, "one answer listing it as AXStandardWindow")
}

// One answer listing a window with another subrole settles it as not
// standard.
func TestScreenAWindowItsAppListsWithAnotherSubroleReadsAsNotStandard(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	wantKind(t, askKind(t, b, r, out, listsOneFloating, nil), kindNotStandard, "one answer listing it as AXFloatingWindow")
}

// Chrome's bookmarks-bar strips: the app lists its window on the space and
// omits the strip.
func TestScreenAWindowOmittedWhileASiblingOnItsSpaceIsListedReadsAsNotStandard(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	wantKind(t, askKind(t, b, r, out, listsSiblingOnly, nil), kindNotStandard, "one answer listing only its sibling on its space")
}

// An app that lists none of its windows on the space says nothing of the
// window, which it is asked about again.
func TestScreenAnAppListingNoneOfItsWindowsOnTheSpaceLeavesTheKindUnknown(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	askKind(t, b, r, out, listsNone, nil)
	wantKind(t, askKind(t, b, r, out, listsNone, nil), kindUnknown, "answers listing none of A's windows")
	wantKind(t, askKind(t, b, r, out, listsOneStandard, nil), kindStandard, "one answer listing it as standard after them")
}

// errCannotComplete is the Accessibility error of a hung app
// (kAXErrorCannotComplete).
var errCannotComplete = errors.New("AXError -25204")

// An Accessibility error says nothing of the window, as an app listing none
// of its windows says nothing.
func TestScreenAnAccessibilityErrorLeavesTheKindUnknown(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	askKind(t, b, r, out, nil, errCannotComplete)
	wantKind(t, askKind(t, b, r, out, nil, errCannotComplete), kindUnknown, "two failed answers")
	wantKind(t, askKind(t, b, r, out, listsOneStandard, nil), kindStandard, "one answer listing it as standard after them")
}

// The sibling that makes an omitted window not standard is one on its own
// space: an app listing only a window of it on the other display's shown
// space says nothing of the window.
func TestScreenASiblingListedOnAnotherSpaceSaysNothingOfAnOmittedWindow(t *testing.T) {
	p := testPicture() // window 1 on s1, which D1 shows; D2 shows s9 with A's window 4
	p.spaces = append(p.spaces, layout.SavedSpace{UUID: "s9", DisplayUUID: "D2"})
	p.displays = append(p.displays, layout.CurrentDisplay{UUID: "D2", Spaces: []layout.CurrentSpace{{ID: 900, UUID: "s9"}}})
	p.idToKey[900] = "s9"
	p.current[900] = true
	p.currentOf["D2"] = 900
	four := layout.LiveWindow{ID: 4, OwnerPID: 10, OwnerName: "A", Title: "four", Frame: layout.Rect{X: 1600, Y: 0, W: 300, H: 300}}
	p.windows = append(p.windows, four)
	p.winSpace[4] = 900
	p.all = append(p.all, layout.ListedWindow{ID: 4, OwnerName: "A", Title: "four"})
	r := &fakeReader{pic: p, windows: map[uint32]layout.LiveWindow{1: p.windows[0], 4: four},
		spaces: map[uint32][]uint64{1: {100}, 4: {900}}, ax: map[int]map[uint32]string{10: listsNone}}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	listsFour := map[uint32]string{4: standardSubrole}
	wantKind(t, askKind(t, b, r, out, listsFour, nil), kindUnknown, "an answer listing only A's window on the other display")
	listsBoth := map[uint32]string{1: standardSubrole, 4: standardSubrole}
	wantKind(t, askKind(t, b, r, out, listsBoth, nil), kindStandard, "an answer listing it as standard")
}

// The startup read asks each app once about its eligible windows, and one
// conclusive answer settles each: the first Current carries the kinds, and a
// KindSettled follows it for each.
func TestScreenTheStartupReadSettlesEachWindowsKind(t *testing.T) {
	r := kindReader()
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: "AXFloatingWindow"}, nil)
	_, _, out := startScreen(t, r, CurrentChanged{}, KindSettled{})
	c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if want := map[uint32]windowKind{1: kindStandard, 3: kindNotStandard}; !maps.Equal(c.kinds, want) {
		t.Fatalf("the startup Current's kinds are %v, want 1 standard and 3 not standard: %v", c.kinds, want)
	}
	settled := map[uint32]bool{}
	for _, e := range drain(out) {
		if k, ok := e.(KindSettled); ok {
			if _, twice := settled[k.Window]; twice {
				t.Fatalf("window %d's kind settled twice", k.Window)
			}
			settled[k.Window] = k.Standard
		}
	}
	if want := map[uint32]bool{1: true, 3: false}; !maps.Equal(settled, want) {
		t.Fatalf("kinds published as settled %v, want %v", settled, want)
	}
	wantAsks(t, r, 10, 1, "startup")
}

// A window's kind settling is published once, after the Current that carries
// it.
func TestScreenAKindSettlingIsPublishedOnceAfterTheCurrentThatCarriesIt(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{}, KindSettled{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	scriptAX(r, listsOneStandard, nil)
	b.Publish(quiet(1))
	b.Publish(quiet(1))
	carried, times := kindUnknown, 0
	for _, e := range drain(out) {
		switch e := e.(type) {
		case CurrentChanged:
			carried = e.Current.settledKind(1)
		case KindSettled:
			if e.Window != 1 {
				continue
			}
			times++
			if !e.Standard || carried != kindStandard {
				t.Fatalf("%+v after a Current holding window 1 %s, want both standard", e, kindNames[carried])
			}
		}
	}
	if times != 1 {
		t.Fatalf("window 1's kind published as settled %d times, want once", times)
	}
}

// A settled kind, standard or not, holds for the window's life: whatever
// happens to the window, its space, its app or the session, the app is not
// asked about it again.
func TestScreenASettledKindHoldsAndItsAppIsNotAskedAgain(t *testing.T) {
	r := kindReader()
	withApps(r.pic)
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: "AXFloatingWindow"}, nil)
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	scriptAX(r, map[uint32]string{1: "AXDialog", 3: standardSubrole}, nil)
	still := func(p *snapshot, after string) {
		t.Helper()
		wantKind(t, p, kindStandard, after)
		if got := p.settledKind(3); got != kindNotStandard {
			t.Fatalf("after %s window 3's settled kind is %s, want not standard", after, kindNames[got])
		}
		wantAsks(t, r, 10, 1, after)
	}
	still(publishAndSync(t, b, out, event.WindowMoved{Stamp: event.Now(), Window: 1}, quiet(1), quiet(3)), "their events settled")
	r.display = fsDisplay(200)
	publishAndSync(t, b, out)
	r.display = fsDisplay(100)
	still(publishAndSync(t, b, out), "their space was left and shown again")
	a := running(appA, 10)
	still(publishAndSync(t, b, out, event.AppHidden{Stamp: event.Now(), RunningApp: a}, event.AppShown{Stamp: event.Now(), RunningApp: a}), "their app was hidden and shown")
	still(publishAndSync(t, b, out, lockAndUnlock()...), "a lock and unlock")
	still(tickAndSync(t, b, out), "the minute's full read")
}

// A window's destruction forgets its kind: a window that comes under its id
// is asked about as a new one.
func TestScreenADestroyedWindowsKindIsForgotten(t *testing.T) {
	r := kindReader()
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: standardSubrole}, nil)
	b, _, out := startScreen(t, r, CurrentChanged{})
	wantKind(t, expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current, kindStandard, "startup")
	scriptAX(r, map[uint32]string{1: "AXDialog", 3: standardSubrole}, nil)
	c := publishAndSync(t, b, out, event.WindowDestroyed{Stamp: event.Now(), Window: 1}, event.WindowAttached{Stamp: event.Now(), Window: 1, Space: 100})
	wantKind(t, c, kindUnknown, "its destruction and a new window under its id")
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindNotStandard, "the new window's events settled")
	wantAsks(t, r, 10, 2, "startup and the new window")
}

// A window that leaves Current without being destroyed, read as one the
// agent doesn't place, keeps its kind when it returns.
func TestScreenAWindowThatLeavesCurrentAndReturnsKeepsItsKind(t *testing.T) {
	r := kindReader()
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: standardSubrole}, nil)
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	r.windowErr = errNotPlaceable
	if _, held := publishAndSync(t, b, out, event.WindowResized{Stamp: event.Now(), Window: 1}).window(1); held {
		t.Fatal("window 1 read as not placeable is still in Current")
	}
	r.windowErr = nil
	scriptAX(r, map[uint32]string{1: "AXDialog", 3: standardSubrole}, nil)
	c := publishAndSync(t, b, out, event.WindowResized{Stamp: event.Now(), Window: 1}, quiet(1))
	wantKind(t, c, kindStandard, "it returned to Current")
	wantAsks(t, r, 10, 1, "startup and the window's return")
}

// An app is asked about a window once the window's events have settled, not
// at each event.
func TestScreenAnAppIsAskedAboutAWindowOnceItsEventsSettle(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	scriptAX(r, listsOneStandard, nil)
	before := r.asks(10)
	moved := event.WindowMoved{Stamp: event.Now(), Window: 1}
	wantKind(t, publishAndSync(t, b, out, moved, moved, moved), kindUnknown, "three of its events")
	wantAsks(t, r, 10, before, "three of its events")
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindStandard, "its events settled")
	wantAsks(t, r, 10, before+1, "its events settled")
}

// One occasion asks an app for its list once, however many of its windows
// are of unknown kind, and each app with one.
func TestScreenAnOccasionAsksEachAppOnceForAllItsWindowsOfUnknownKind(t *testing.T) {
	p := titleSession()
	p.winSpace[2] = 100
	r := &fakeReader{pic: p, ax: map[int]map[uint32]string{10: listsNone, 11: listsNone}}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	wantAsks(t, r, 10, 1, "startup")
	wantAsks(t, r, 11, 1, "startup")
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: standardSubrole}, nil)
	c := publishAndSync(t, b, out, lockAndUnlock()...)
	if want := map[uint32]windowKind{1: kindStandard, 3: kindStandard}; !maps.Equal(c.kinds, want) {
		t.Fatalf("after an unlock the settled kinds are %v, want A's windows standard: %v", c.kinds, want)
	}
	wantAsks(t, r, 10, 2, "the unlock")
	wantAsks(t, r, 11, 2, "the unlock")
	publishAndSync(t, b, out, lockAndUnlock()...)
	wantAsks(t, r, 10, 2, "an unlock with A's kinds settled")
	wantAsks(t, r, 11, 3, "an unlock with B's kind unknown")
}

// The minute's full read asks no app for its windows, those of unknown kind
// included; it takes the rest as read.
func TestScreenTheMinutesFullReadAsksNoApp(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	scriptAX(r, listsOneStandard, nil)
	before := r.asks(10)
	setTitle(r, 1, "changed")
	tickAndSync(t, b, out)
	c := tickAndSync(t, b, out)
	wantAsks(t, r, 10, before, "two full reads")
	wantKind(t, c, kindUnknown, "two full reads")
	if w, _ := c.window(1); w.Title != "changed" {
		t.Fatalf("window 1's title after the full reads is %q, want the title as read", w.Title)
	}
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindStandard, "its events settled")
}

// Accessibility lists a window only while its space is shown: a window on
// another space is not asked about until a display shows its space.
func TestScreenAWindowOnASpaceNotShownIsAskedAboutOnceItsSpaceIsShown(t *testing.T) {
	p := testPicture()
	p.winSpace[1] = 200
	r := &fakeReader{pic: p, windows: map[uint32]layout.LiveWindow{1: p.windows[0]}, spaces: map[uint32][]uint64{1: {200}}}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindUnknown, "its events settled on a space not shown")
	wantAsks(t, r, 10, 0, "its events settled on a space not shown")
	r.display = fsDisplay(200)
	wantKind(t, publishAndSync(t, b, out), kindStandard, "its space was shown")
	wantAsks(t, r, 10, 1, "its space was shown")
}

// While the session is locked macOS refuses every app's list and the app
// logs an error: no app is asked, and the unlock asks about the windows
// still of unknown kind.
func TestScreenNoAppIsAskedWhileTheSessionIsLockedAndTheUnlockAsks(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	scriptAX(r, listsOneStandard, nil)
	before := r.asks(10)
	c := publishAndSync(t, b, out, event.SessionLocked{Stamp: event.Now()}, quiet(1), Tick{Stamp: event.Now(), N: 1})
	wantKind(t, c, kindUnknown, "its events settled while locked")
	wantAsks(t, r, 10, before, "its events settled while locked")
	wantKind(t, publishAndSync(t, b, out, event.SessionUnlocked{Stamp: event.Now()}), kindStandard, "the unlock")
	wantAsks(t, r, 10, before+1, "the unlock")
}

// A session locked when the screen starts is read as locked then: the startup
// read asks no app, and the unlock asks.
func TestScreenStartedWhileTheSessionIsLockedAsksNoAppUntilTheUnlock(t *testing.T) {
	r := &fakeReader{pic: testPicture(), locked: true} // its app lists window 1 as standard
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindUnknown, "a startup while locked")
	wantAsks(t, r, 10, 0, "a startup while locked")
	wantKind(t, publishAndSync(t, b, out, event.SessionUnlocked{Stamp: event.Now()}), kindStandard, "the unlock")
	wantAsks(t, r, 10, 1, "the unlock")
}

// Mission Control: no app is asked while it is showing, and its end asks
// about the windows still of unknown kind.
func TestScreenNoAppIsAskedWhileMissionControlIsShowingAndItsEndAsks(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	scriptAX(r, listsOneStandard, nil)
	before := r.asks(10)
	thumbs := kindPicture()
	thumbs.windows[0].Frame = layout.Rect{X: 40, Y: 40, W: 25, H: 25}
	thumbs.windows[1].Frame = layout.Rect{X: 70, Y: 40, W: 25, H: 25}
	thumbs.all = append(thumbs.all, layout.ListedWindow{ID: 9, OwnerName: "WindowManager", Title: "ExposeShieldWindow"})
	r.setPic(thumbs)
	wantKind(t, publishAndSync(t, b, out, event.OverviewShown{Stamp: event.Now()}, quiet(1)), kindUnknown, "its events settled during Mission Control")
	wantAsks(t, r, 10, before, "its events settled during Mission Control")
	r.setPic(kindPicture())
	wantKind(t, publishAndSync(t, b, out, event.OverviewEnded{Stamp: event.Now()}), kindStandard, "Mission Control's end")
	wantAsks(t, r, 10, before+1, "Mission Control's end")
}

// The minute's full read corrects whether Mission Control is showing when its
// start or its end was missed; correcting a missed end asks about the windows
// still of unknown kind, as the end itself does.
func TestScreenTheMinutesFullReadCorrectsAMissedMissionControlEvent(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	scriptAX(r, listsOneStandard, nil)
	before := r.asks(10)
	thumbs := kindPicture()
	thumbs.all = append(thumbs.all, layout.ListedWindow{ID: 9, OwnerName: "WindowManager", Title: "ExposeShieldWindow"})
	r.setPic(thumbs)
	tickAndSync(t, b, out)
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindUnknown, "a full read found Mission Control showing")
	wantAsks(t, r, 10, before, "a full read found Mission Control showing")
	r.setPic(kindPicture())
	wantKind(t, tickAndSync(t, b, out), kindStandard, "a full read found Mission Control gone")
	wantAsks(t, r, 10, before+1, "a full read found Mission Control gone")
}

// A window whose own events have not settled is still being set up, and may
// be omitted from its app's list while a sibling is listed: no occasion asks
// about it until they settle.
func TestScreenAWindowWhoseEventsHaveNotSettledIsAskedAboutOnNoOccasion(t *testing.T) {
	r := kindReader()
	withApps(r.pic)
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	before := r.asks(10)
	publishAndSync(t, b, out, event.WindowMoved{Stamp: event.Now(), Window: 1})
	scriptAX(r, listsSiblingOnly, nil)
	unasked := func(c *snapshot, after string) {
		t.Helper()
		wantKind(t, c, kindUnknown, after+", its own not settled,")
		if got := c.settledKind(3); got != kindStandard {
			t.Fatalf("after %s window 3's settled kind is %s, want standard", after, kindNames[got])
		}
		wantAsks(t, r, 10, before+1, after)
	}
	unasked(publishAndSync(t, b, out, quiet(3)), "its sibling's events settled")
	r.display = fsDisplay(200)
	publishAndSync(t, b, out)
	r.display = fsDisplay(100)
	unasked(publishAndSync(t, b, out), "its space was shown")
	a := running(appA, 10)
	unasked(publishAndSync(t, b, out, event.AppHidden{Stamp: event.Now(), RunningApp: a}, event.AppShown{Stamp: event.Now(), RunningApp: a}), "its app was shown")
	unasked(publishAndSync(t, b, out, lockAndUnlock()...), "the unlock")
	unasked(publishAndSync(t, b, out, event.OverviewShown{Stamp: event.Now()}, event.OverviewEnded{Stamp: event.Now()}), "Mission Control's end")
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: standardSubrole}, nil)
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindStandard, "its events settled")
	wantAsks(t, r, 10, before+2, "its events settled")
}

// A display change drops the open runs of window events, so its settling is
// the settling of every window whose events had not settled when it began and
// of every one that changed in it: each is asked about then, with no
// WindowQuiet, and not before.
func TestScreenADisplayChangesSettlingSettlesTheEventsItsBeginningCutShort(t *testing.T) {
	r := kindReader()
	b, _, out := startScreen(t, r, WindowChanged{}, WindowQuiet{}, DisplayBurstBegan{}, DisplayQuiet{}, KindSettled{})
	currents := b.Subscribe("currents", CurrentChanged{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go newSettler(b, 200*time.Millisecond, 300*time.Millisecond).run(ctx)
	expectEvent(t, currents, CurrentChanged{}, time.Second) // startup
	before := r.asks(10)
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: standardSubrole}, nil)
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 1})
	expectEvent(t, out, WindowChanged{}, time.Second)
	b.Publish(event.DisplayReconfigured{Stamp: event.Now()}) // window 1's run is dropped
	expectEvent(t, out, DisplayBurstBegan{}, time.Second)
	b.Publish(event.WindowMoved{Stamp: event.Now(), Window: 3}) // no run opens
	expectEvent(t, out, WindowChanged{}, time.Second)
	for _, e := range lockAndUnlock() {
		b.Publish(e)
	}
	expectEvent(t, out, DisplayQuiet{}, time.Second)
	settled := map[uint32]bool{}
	for i := 0; i < 2; i++ {
		k := expectEvent(t, out, KindSettled{}, time.Second).(KindSettled)
		settled[k.Window] = k.Standard
	}
	if want := map[uint32]bool{1: true, 3: true}; !maps.Equal(settled, want) {
		t.Fatalf("kinds settled after the display change %v, want both windows standard", settled)
	}
	wantAsks(t, r, 10, before+1, "the display change settled")
}

// Un-minimizing: the window server's shown event comes before the window is
// ordered in and its app lists it as standard again. For a window of unknown
// kind it is one of the window's events: the window is read, its change is
// published, and it is asked about once it has settled.
func TestScreenAnUnminimizedWindowIsAskedAboutOnceItsShownEventSettles(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{1: testPicture().windows[0]}, spaces: map[uint32][]uint64{1: {100}},
		ax: map[int]map[uint32]string{10: {1: "AXDialog"}}, orderedOut: map[uint32]bool{1: true}}
	b, _, out := startScreen(t, r, CurrentChanged{})
	changes := b.Subscribe("changes", WindowChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	c := publishAndSync(t, b, out, event.WindowShown{Stamp: event.Now(), Window: 1})
	if e := expectEvent(t, changes, WindowChanged{}, time.Second).(WindowChanged); e.Window != 1 || e.Gone {
		t.Fatalf("change %+v after window 1's shown event, want window 1's", e)
	}
	wantKind(t, c, kindUnknown, "its shown event")
	r.setOrderedOut()
	wantKind(t, publishAndSync(t, b, out, lockAndUnlock()...), kindUnknown, "it was ordered in, its shown event not settled")
	wantAsks(t, r, 10, 0, "its shown event")
	scriptAX(r, listsOneStandard, nil)
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindStandard, "its shown event settled")
	wantAsks(t, r, 10, 1, "its shown event settled")
}

// An app's show notification comes with its windows' shown events, before the
// windows are ordered in: each is asked about once its shown event settles.
func TestScreenAnAppsWindowOrderedInAfterItsShowNotificationIsAskedAboutOnceSettled(t *testing.T) {
	r := kindReader()
	withApps(r.pic, 10)
	r.orderedOut = map[uint32]bool{1: true, 3: true}
	scriptAX(r, map[uint32]string{1: "AXDialog", 3: "AXDialog"}, nil)
	b, _, out := startScreen(t, r, CurrentChanged{})
	changes := b.Subscribe("changes", WindowChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	r.editPic(func(p *snapshot) { withApps(p) })
	c := publishAndSync(t, b, out, event.AppShown{Stamp: event.Now(), RunningApp: running(appA, 10)},
		event.WindowShown{Stamp: event.Now(), Window: 1}, event.WindowShown{Stamp: event.Now(), Window: 3})
	for _, wid := range []uint32{1, 3} {
		if e := expectEvent(t, changes, WindowChanged{}, time.Second).(WindowChanged); e.Window != wid {
			t.Fatalf("change %+v after A's windows' shown events, want window %d's", e, wid)
		}
	}
	wantKind(t, c, kindUnknown, "A's show notification, its window not yet ordered in")
	wantAsks(t, r, 10, 0, "A's show notification")
	r.setOrderedOut()
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: standardSubrole}, nil)
	c = publishAndSync(t, b, out, quiet(1), quiet(3))
	if want := map[uint32]windowKind{1: kindStandard, 3: kindStandard}; !maps.Equal(c.kinds, want) {
		t.Fatalf("after the shown events settled the settled kinds are %v, want both standard: %v", c.kinds, want)
	}
}

// A space switch sends a shown event for every window of the space: for a
// window of settled kind, or one not in Current, it reads nothing and
// publishes nothing; for a window of unknown kind it reads that window.
func TestScreenAShownEventReadsOnlyAWindowOfUnknownKind(t *testing.T) {
	p := titleSession()
	p.winSpace[2] = 100
	r := &fakeReader{pic: p, windows: map[uint32]layout.LiveWindow{1: p.windows[0], 3: p.windows[1], 2: p.windows[2]},
		spaces: map[uint32][]uint64{1: {100}, 3: {100}, 2: {100}},
		ax:     map[int]map[uint32]string{10: {1: standardSubrole, 3: "AXDialog"}, 11: listsNone}}
	b, _, out := startScreen(t, r, WindowChanged{})
	for _, wid := range []uint32{1, 3, 99, 2} { // standard, not standard, not in Current, unknown
		b.Publish(event.WindowShown{Stamp: event.Now(), Window: wid})
	}
	if c := expectEvent(t, out, WindowChanged{}, time.Second).(WindowChanged); c.Window != 2 || c.Gone {
		t.Fatalf("change %+v, want window 2's", c)
	}
	expectNone(t, out, 200*time.Millisecond)
	if !slices.Equal(r.reads, []uint32{2}) {
		t.Fatalf("reads %v, want one of window 2", r.reads)
	}
}

// A minimized or closed window stays listed and its app lists it as AXDialog
// or omits it: a window ordered out is not asked about, at startup or later,
// until it is ordered in.
func TestScreenAWindowOrderedOutIsNotAskedAboutUntilOrderedIn(t *testing.T) {
	r := &fakeReader{pic: testPicture(), windows: map[uint32]layout.LiveWindow{1: testPicture().windows[0]}, spaces: map[uint32][]uint64{1: {100}},
		ax: map[int]map[uint32]string{10: {1: "AXDialog"}}, orderedOut: map[uint32]bool{1: true}}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	c := publishAndSync(t, b, out, append(lockAndUnlock(), quiet(1))...)
	wantKind(t, c, kindUnknown, "its events settled while minimized")
	wantAsks(t, r, 10, 0, "its events settled while minimized")
	r.setOrderedOut()
	scriptAX(r, listsOneStandard, nil)
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindStandard, "its events settled once it was back")
	wantAsks(t, r, 10, 1, "its events settled once it was back")
}

// Without the Accessibility grant settled kinds stay as they were and
// unknown ones stay unknown, and the agent reports the lost grant as one
// failure each time it is lost.
func TestScreenALostAccessibilityGrantIsOneFailureAndChangesNoKind(t *testing.T) {
	_, u := captureFailures(t)
	p := titleSession()
	p.winSpace[2] = 100
	r := &fakeReader{pic: p, ax: map[int]map[uint32]string{10: {1: standardSubrole, 3: standardSubrole}, 11: listsNone}}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	granted := func(ok bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.axErr = nil
		if !ok {
			r.axErr = map[int]error{10: errAXUntrusted, 11: errAXUntrusted}
		}
	}
	unlock := func(after string) {
		t.Helper()
		c := publishAndSync(t, b, out, lockAndUnlock()...)
		wantKind(t, c, kindStandard, after)
		if got := c.settledKind(2); got != kindUnknown {
			t.Fatalf("after %s window 2's settled kind is %s, want unknown", after, kindNames[got])
		}
	}
	granted(false)
	for i := 0; i < 3; i++ {
		unlock("an answer without the Accessibility grant")
	}
	if got := u.failures(); len(got) != 1 {
		t.Fatalf("three answers without the Accessibility grant reported %d failures %v, want one", len(got), got)
	}
	granted(true)
	unlock("the grant's return")
	granted(false)
	unlock("an answer after the grant was lost again")
	if got := u.failures(); len(got) != 2 {
		t.Fatalf("the grant lost twice reported %d failures %v, want two", len(got), got)
	}
}

// appIs fails unless e, the event that follows Current, is running app r's
// AppChanged with hidden state hidden.
func appIs(t *testing.T, e event.Event, r arrangement.RunningApp, hidden bool, after string) {
	t.Helper()
	c, ok := e.(AppChanged)
	if !ok || c.RunningApp != r || c.Hidden != hidden {
		t.Fatalf("after %s: %#v, want %+v's AppChanged with hidden %v", after, e, r, hidden)
	}
}

// launcherB is a second running app of B with no window, as Anki's launcher
// is.
var launcherB = arrangement.AppSeen{RunningApp: running(appB, 31)}

// A hide notification makes the running app hidden in Current and a show
// notification shows it again; each change is published as AppChanged after
// the Current that carries it.
func TestScreenAHideNotificationHidesTheAppInCurrentAndAShowNotificationShowsIt(t *testing.T) {
	r := &fakeReader{pic: withApps(testPicture())}
	b, _, out := startScreen(t, r, CurrentChanged{}, AppChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.AppHidden{Stamp: event.Now(), RunningApp: running(appA, 10)})
	if c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current; !c.apps[10].Hidden {
		t.Fatal("after A's hide notification Current holds A shown")
	}
	appIs(t, expectEvent(t, out, AppChanged{}, time.Second), running(appA, 10), true, "A's hide notification")
	b.Publish(event.AppShown{Stamp: event.Now(), RunningApp: running(appA, 10)})
	if c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current; c.apps[10].Hidden {
		t.Fatal("after A's show notification Current holds A hidden")
	}
	appIs(t, expectEvent(t, out, AppChanged{}, time.Second), running(appA, 10), false, "A's show notification")
}

// The seed read gives Current each running app with its hidden state, one
// with no window included.
func TestScreenStartupSeedsEachRunningAppAndItsHiddenStateFromTheRead(t *testing.T) {
	p := holding(withApps(twoWindows(), 11), launcherB)
	r := &fakeReader{pic: p}
	_, _, out := startScreen(t, r, CurrentChanged{})
	c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	want := map[int]arrangement.AppSeen{
		10: {RunningApp: running(appA, 10)},
		11: {RunningApp: running(appB, 11), Hidden: true},
		31: launcherB,
	}
	if !reflect.DeepEqual(c.apps, want) {
		t.Fatalf("seeded Current holds running apps %+v, want %+v", c.apps, want)
	}
}

// An app's launch adds its running app to Current with its hidden state read
// from the app, and the arrival is published as AppChanged, hidden or shown:
// an app can launch hidden (a login item set to hide), and one launched
// shown is reconciled as one that changed.
func TestScreenAnAppsLaunchSeedsItsHiddenStateAndPublishesIt(t *testing.T) {
	r := &fakeReader{pic: withApps(testPicture())}
	b, _, out := startScreen(t, r, CurrentChanged{}, AppChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	appC, appD := running(arrangement.App{Bundle: "c.app", Name: "C"}, 12), running(arrangement.App{Bundle: "d.app", Name: "D"}, 13)
	r.editPic(func(p *snapshot) { holding(p, arrangement.AppSeen{RunningApp: appC, Hidden: true}) })
	b.Publish(event.AppLaunched{Stamp: event.Now(), RunningApp: appC})
	if c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current; c.apps[12] != (arrangement.AppSeen{RunningApp: appC, Hidden: true}) {
		t.Fatalf("after C launched hidden Current holds %+v, want C hidden", c.apps[12])
	}
	appIs(t, expectEvent(t, out, AppChanged{}, time.Second), appC, true, "C's launch, hidden")
	b.Publish(event.AppLaunched{Stamp: event.Now(), RunningApp: appD})
	if c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current; c.apps[13] != (arrangement.AppSeen{RunningApp: appD}) {
		t.Fatalf("after D launched shown Current holds %+v, want D shown", c.apps[13])
	}
	appIs(t, expectEvent(t, out, AppChanged{}, time.Second), appD, false, "D's launch, shown")
}

// A running app's termination takes it out of Current, and with it its hidden
// state; a termination of a process Current does not hold changes nothing.
func TestScreenATerminatedRunningAppLeavesCurrent(t *testing.T) {
	r := &fakeReader{pic: holding(withApps(twoWindows(), 11), launcherB)}
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	b.Publish(event.AppTerminated{Stamp: event.Now(), RunningApp: running(arrangement.App{Name: "Z"}, 99)})
	expectNone(t, out, 200*time.Millisecond)
	b.Publish(event.AppTerminated{Stamp: event.Now(), RunningApp: launcherB.RunningApp})
	c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current
	if _, held := c.apps[31]; held || len(c.apps) != 2 {
		t.Fatalf("after B's launcher terminated Current holds %+v, want A and B's windowed process only", c.apps)
	}
}

// Validation reads each running app's hidden state: a difference is
// published at once and taken into Current only when the next full read
// agrees on it.
func TestScreenValidationAdoptsAHiddenStateDifferenceOnlyWhenTwoConsecutiveReadsAgree(t *testing.T) {
	r := &fakeReader{pic: withApps(testPicture())}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{}, AppChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	settleOne(t, b, r, out) // the validations below settle nothing new
	// A is hidden with no notification.
	r.editPic(func(p *snapshot) { withApps(p, 10) })
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	d := expectEvent(t, out, Difference{}, time.Second).(Difference)
	if !strings.Contains(d.Text, "A") || !strings.Contains(d.Text, "hidden") {
		t.Fatalf("difference %q, want it to name A as hidden", d.Text)
	}
	expectNone(t, out, 200*time.Millisecond)
	if sc.pic.apps[10].Hidden {
		t.Fatal("Current took A's hidden state from one read")
	}
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectEvent(t, out, Difference{}, time.Second)
	if c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current; !c.apps[10].Hidden {
		t.Fatal("after two reads agreeing A is hidden Current holds A shown")
	}
	appIs(t, expectEvent(t, out, AppChanged{}, time.Second), running(appA, 10), true, "two reads agreeing A is hidden")
}

// A running app the full read no longer lists, its termination missed, is
// dropped from Current only when two consecutive reads agree, as a window
// is.
func TestScreenValidationDropsARunningAppTheReadNoLongerListsOnlyWhenTwoConsecutiveReadsAgree(t *testing.T) {
	r := &fakeReader{pic: holding(withApps(testPicture()), launcherB)}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	settleOne(t, b, r, out)
	r.editPic(func(p *snapshot) { delete(p.apps, 31) }) // B's launcher ended unseen
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	if d := expectEvent(t, out, Difference{}, time.Second).(Difference); !strings.Contains(d.Text, "B") {
		t.Fatalf("difference %q, want it to name B", d.Text)
	}
	expectNone(t, out, 200*time.Millisecond)
	if _, held := sc.pic.apps[31]; !held {
		t.Fatal("Current dropped B's launcher on one read")
	}
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectEvent(t, out, Difference{}, time.Second)
	if c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current; len(c.apps) != 1 {
		t.Fatalf("after two reads without B's launcher Current holds %+v, want A only", c.apps)
	}
}

// A running app the full read lists that Current lacks, its launch missed,
// is taken into Current only when two consecutive reads agree, and its
// arrival is published as AppChanged, as a launch's is.
func TestScreenValidationAddsARunningAppTheReadListsOnlyWhenTwoConsecutiveReadsAgree(t *testing.T) {
	r := &fakeReader{pic: withApps(testPicture())}
	b, sc, out := startScreen(t, r, CurrentChanged{}, WindowChanged{}, Difference{}, AppChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second)
	settleOne(t, b, r, out)
	r.editPic(func(p *snapshot) { holding(p, launcherB) }) // B's launcher started unseen
	b.Publish(Tick{Stamp: event.Now(), N: 1})
	if d := expectEvent(t, out, Difference{}, time.Second).(Difference); !strings.Contains(d.Text, "B") {
		t.Fatalf("difference %q, want it to name B", d.Text)
	}
	expectNone(t, out, 200*time.Millisecond)
	if _, held := sc.pic.apps[31]; held {
		t.Fatal("Current took B's launcher from one read")
	}
	b.Publish(Tick{Stamp: event.Now(), N: 2})
	expectEvent(t, out, Difference{}, time.Second)
	if c := expectEvent(t, out, CurrentChanged{}, time.Second).(CurrentChanged).Current; c.apps[31] != launcherB {
		t.Fatalf("after two reads listing B's launcher Current holds %+v, want it shown", c.apps)
	}
	appIs(t, expectEvent(t, out, AppChanged{}, time.Second), launcherB.RunningApp, false, "two reads listing B's launcher")
}

// Anki: a hidden app lists its standard window to Accessibility as
// AXDialog. A window whose running app Current holds hidden is not asked
// about, at startup or later, until the app is shown.
func TestScreenAWindowOfAHiddenAppIsAskedAboutOnceTheAppIsShown(t *testing.T) {
	r := kindReader()
	withApps(r.pic, 10)
	scriptAX(r, map[uint32]string{1: "AXDialog", 3: "AXDialog"}, nil)
	b, _, out := startScreen(t, r, CurrentChanged{})
	expectEvent(t, out, CurrentChanged{}, time.Second) // startup
	wantKind(t, publishAndSync(t, b, out, quiet(1)), kindUnknown, "its events settled while A is hidden")
	wantAsks(t, r, 10, 0, "its events settled while A is hidden")
	r.editPic(func(p *snapshot) { withApps(p) })
	scriptAX(r, map[uint32]string{1: standardSubrole, 3: standardSubrole}, nil)
	c := publishAndSync(t, b, out, event.AppShown{Stamp: event.Now(), RunningApp: running(appA, 10)})
	wantKind(t, c, kindStandard, "A was shown")
	wantAsks(t, r, 10, 1, "A was shown")
}
