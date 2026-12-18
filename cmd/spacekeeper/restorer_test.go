package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
)

type fakeOrders struct {
	calls      chan string // every order but unassign and release, which the log alone holds
	assignErr  error
	frameErr   error
	appErr     error // what hide and unhide return
	desktopErr error // what desktop returns: a disabled Desktop shortcut

	mu         sync.Mutex
	switchedOn []string      // the display of each switchSpace, in order
	frames     []layout.Rect // the frame of each setFrame, in order
	apps       []int         // the pid of each hide and unhide, in order
	front      int           // the pid of the app in front, which activate sets
	// log holds each assign ("assign pid space"), unassign ("unassign pid"),
	// setFrame ("frame"), hold ("hold wid"), release ("release wid"), desktop
	// ("desktop n"), swipe ("swipe display left|right") and activate
	// ("activate pid"), in order.
	log []string
}

func (f *fakeOrders) hold(wid uint32) error {
	f.note(fmt.Sprintf("hold %d", wid))
	f.calls <- "hold"
	return nil
}

func (f *fakeOrders) release(wid uint32) error {
	f.note(fmt.Sprintf("release %d", wid))
	return nil
}

func (f *fakeOrders) desktop(n int) error {
	f.note(fmt.Sprintf("desktop %d", n))
	f.calls <- "desktop"
	return f.desktopErr
}

func (f *fakeOrders) swipe(display string, right bool) error {
	dir := "left"
	if right {
		dir = "right"
	}
	f.note(fmt.Sprintf("swipe %s %s", display, dir))
	f.calls <- "swipe " + dir
	return nil
}

func (f *fakeOrders) frontApp() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.front
}

func (f *fakeOrders) activate(pid int) error {
	f.mu.Lock()
	f.front = pid
	f.mu.Unlock()
	f.note(fmt.Sprintf("activate %d", pid))
	f.calls <- "activate"
	return nil
}

// inFront puts the app running as pid in front, as a held switch can.
func (f *fakeOrders) inFront(pid int) {
	f.mu.Lock()
	f.front = pid
	f.mu.Unlock()
}

func (f *fakeOrders) assign(pid int, space uint64) error {
	f.note(fmt.Sprintf("assign %d %d", pid, space))
	f.calls <- "assign"
	return f.assignErr
}

func (f *fakeOrders) unassign(pid int) error {
	f.note(fmt.Sprintf("unassign %d", pid))
	return nil
}

func (f *fakeOrders) note(order string) {
	f.mu.Lock()
	f.log = append(f.log, order)
	f.mu.Unlock()
}

// logged is every assign, unassign and setFrame so far, in order.
func (f *fakeOrders) logged() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

func (f *fakeOrders) setFrame(pid int, wid uint32, fr layout.Rect) error {
	f.mu.Lock()
	f.frames = append(f.frames, fr)
	f.log = append(f.log, "frame")
	f.mu.Unlock()
	f.calls <- "frame"
	return f.frameErr
}
func (f *fakeOrders) fullscreen(pid int, wid uint32) error { f.calls <- "fullscreen"; return nil }
func (f *fakeOrders) exitFullscreen(pid int, wid uint32) error {
	f.calls <- "exit"
	return nil
}
func (f *fakeOrders) switchSpace(display string, right bool) error {
	f.mu.Lock()
	f.switchedOn = append(f.switchedOn, display)
	f.mu.Unlock()
	if right {
		f.calls <- "right"
	} else {
		f.calls <- "left"
	}
	return nil
}

func (f *fakeOrders) hide(pid int) error   { f.app(pid); f.calls <- "hide"; return f.appErr }
func (f *fakeOrders) unhide(pid int) error { f.app(pid); f.calls <- "unhide"; return f.appErr }

func (f *fakeOrders) app(pid int) {
	f.mu.Lock()
	f.apps = append(f.apps, pid)
	f.mu.Unlock()
}

// appPIDs is the pid of each hide and unhide, in order.
func (f *fakeOrders) appPIDs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.apps...)
}

func (f *fakeOrders) switchDisplays() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.switchedOn...)
}

// lastFrame is the frame of the latest setFrame, if any.
func (f *fakeOrders) lastFrame() (layout.Rect, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.frames) == 0 {
		return layout.Rect{}, false
	}
	return f.frames[len(f.frames)-1], true
}

// hiddenRestore: window 2 on hidden space 200 (display D1 shows 100) wants
// frame 10,10 200x200 on its home space s2: stage to 100, resize, home to 200.
func hiddenRestore() RestoreWanted {
	p := twoWindows()
	p.windows[1].Frame = layout.Rect{X: 10, Y: 10, W: 100, H: 100}
	d := arrangement.Decision{Kind: arrangement.Restore, Window: 2,
		Seen: arrangement.Seen{Binding: 2, Name: "B", PID: 11, Placement: arrangement.Placement{Space: "s2", Frame: p.windows[1].Frame}},
		Want: arrangement.Placement{Space: "s2", Frame: layout.Rect{X: 10, Y: 10, W: 200, H: 200}}, Resize: true}
	return RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, Decisions: []arrangement.Decision{d}, AppWindows: appWindows{11: {2: 200}}}
}

func startRestorer(t *testing.T, deadline time.Duration) (*bus.Bus, *fakeOrders, *bus.Subscription, context.CancelFunc) {
	b := bus.New()
	o := &fakeOrders{calls: make(chan string, 10)}
	p := newRestorer(b, o, func(fn func()) { fn() })
	p.deadline = deadline
	out := b.Subscribe("t", RestoreStarted{}, RestoreEnded{})
	ctx, cancel := context.WithCancel(context.Background())
	go p.run(ctx)
	return b, o, out, cancel
}

func order(t *testing.T, o *fakeOrders, want string) {
	t.Helper()
	select {
	case got := <-o.calls:
		if got != want {
			t.Fatalf("order %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("no %q order", want)
	}
}

func changed(w uint32, space uint64, f layout.Rect) WindowChanged {
	return WindowChanged{Stamp: event.Now(), Window: w, Space: space, Frame: f}
}

func TestRestoreStepsConfirmFromChanges(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(hiddenRestore())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign") // stage
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 100, H: 100}))
	order(t, o, "frame")
	b.Publish(changed(2, 100, layout.Rect{X: 11, Y: 10, W: 200, H: 201})) // within the band
	order(t, o, "assign")                                                 // home
	b.Publish(changed(2, 200, layout.Rect{X: 11, Y: 10, W: 200, H: 201}))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if rep.Cancelled || len(rep.Steps) != 3 {
		t.Fatalf("report %+v", rep)
	}
	for _, s := range rep.Steps {
		if s.Confirmed != 1 || len(s.Unconfirmed) != 0 || s.Took > 500*time.Millisecond {
			t.Fatalf("step %+v", s)
		}
	}
}

func TestRestoreStepDeadline(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 30*time.Millisecond)
	defer cancel()
	b.Publish(hiddenRestore())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	order(t, o, "frame")
	order(t, o, "assign")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	for _, s := range rep.Steps {
		if s.Confirmed != 0 || len(s.Unconfirmed) != 1 || s.Unconfirmed[0] != 2 || s.Took < 30*time.Millisecond {
			t.Fatalf("step %+v", s)
		}
	}
}

func TestRestoreFrameOutsideBandDoesNotConfirm(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 50*time.Millisecond)
	defer cancel()
	b.Publish(hiddenRestore())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(changed(2, 100, layout.Rect{}))
	order(t, o, "frame")
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 190, H: 200})) // 10 off
	order(t, o, "assign")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if s := rep.Steps[1]; s.Confirmed != 0 || len(s.Unconfirmed) != 1 {
		t.Fatalf("resize step %+v, want unconfirmed", s)
	}
}

func TestRestoreCancelledByDisplayRun(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(hiddenRestore())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if !rep.Cancelled || len(rep.Steps) != 1 {
		t.Fatalf("report %+v, want cancelled after one step", rep)
	}
	select {
	case got := <-o.calls:
		t.Fatalf("order %q after cancel", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRestoreCancelledByShutdown(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	b.Publish(hiddenRestore())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	cancel()
	if rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded); !rep.Cancelled {
		t.Fatalf("report %+v, want cancelled", rep)
	}
}

func TestRestoreMoveOnlyWindowGoesHomeInOneStep(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	req := hiddenRestore()
	req.Decisions[0].Move, req.Decisions[0].Resize = true, false
	req.Decisions[0].Seen.Space = "s1"
	req.Current.winSpace[2] = 100
	b.Publish(req)
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(changed(2, 200, layout.Rect{}))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if len(rep.Steps) != 1 || rep.Steps[0].Name != "home" || rep.Steps[0].Confirmed != 1 {
		t.Fatalf("report %+v", rep)
	}
}

func TestRestoreQueuedDisplayRunCancelsBeforeNextOrder(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(hiddenRestore())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 100, H: 100}))
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if !rep.Cancelled || len(rep.Steps) != 1 {
		t.Fatalf("report %+v, want cancelled after one step", rep)
	}
	select {
	case got := <-o.calls:
		t.Fatalf("order %q after cancel", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRestoreDisplayRunCancelsAfterFailedOrders(t *testing.T) {
	b := bus.New()
	o := &fakeOrders{calls: make(chan string, 10), assignErr: errors.New("refused")}
	p := newRestorer(b, o, func(fn func()) {
		b.Publish(DisplayBurstBegan{Stamp: event.Now()}) // queued before the step ends
		fn()
	})
	out := b.Subscribe("t", RestoreStarted{}, RestoreEnded{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.run(ctx)
	b.Publish(hiddenRestore())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if !rep.Cancelled || len(rep.Steps) != 1 {
		t.Fatalf("report %+v, want cancelled after one step", rep)
	}
	select {
	case got := <-o.calls:
		t.Fatalf("order %q after cancel", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func noOrder(t *testing.T, o *fakeOrders, within time.Duration) {
	t.Helper()
	select {
	case got := <-o.calls:
		t.Fatalf("order %q, want none", got)
	case <-time.After(within):
	}
}

// fsPicture is twoWindows on D1, whose spaces are s1 (100), s2 (200) and
// then the fullscreen spaces fs in order; D1 shows shown, its visible frame
// is 0,30 2560x1410, and each of fsWin is fullscreen on D1.
func fsPicture(shown uint64, fs []uint64, fsWin ...uint32) *snapshot {
	p := twoWindows()
	p.order = map[string][]uint64{"D1": append([]uint64{100, 200}, fs...)}
	for _, id := range fs {
		p.fsSpace[id] = "D1"
	}
	p.current = map[uint64]bool{shown: true}
	p.displays[0].Visible = layout.Rect{X: 0, Y: 30, W: 2560, H: 1410}
	p.currentOf = map[string]uint64{"D1": shown}
	for _, w := range fsWin {
		delete(p.winSpace, w)
		p.fsWindow[w] = "D1"
	}
	return p
}

// fullscreenRestore asks for each of wids, in order, to be fullscreen on D1,
// with Current p.
func fullscreenRestore(p *snapshot, wids ...uint32) RestoreWanted {
	var ds []arrangement.Decision
	for _, wid := range wids {
		w, _ := p.window(wid)
		ds = append(ds, arrangement.Decision{Kind: arrangement.Restore, Window: int64(wid),
			Seen: arrangement.Seen{Binding: wid, Name: w.OwnerName, PID: w.OwnerPID, Title: w.Title,
				Placement: arrangement.Placement{Space: p.idToKey[p.winSpace[wid]], Frame: w.Frame}},
			Want: arrangement.FullscreenOn("D1"), Move: true})
	}
	return RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, Decisions: ds}
}

// shows publishes Current p and D1 showing its shown space, as the screen
// does after a space event.
func shows(b *bus.Bus, p *snapshot) {
	b.Publish(current(p))
	b.Publish(SpaceShown{Stamp: event.Now(), Display: "D1", Space: p.currentOf["D1"]})
}

// attaches publishes Current p and window wid attached to D1's fullscreen
// space, as the screen does after the attach event.
func attaches(b *bus.Bus, p *snapshot, wid uint32) {
	b.Publish(current(p))
	b.Publish(WindowChanged{Stamp: event.Now(), Window: wid, Fullscreen: "D1"})
}

func stepNames(rep RestoreEnded) string {
	var names []string
	for _, s := range rep.Steps {
		names = append(names, s.Name)
	}
	return strings.Join(names, " ")
}

// Window 2, on hidden s2, is staged to s1, which D1 shows; once there it is
// given D1's visible frame; AXFullScreen is set only once that frame is
// reported; its attach to fullscreen space 300 and D1's switch away confirm
// that; then D1 is stepped back 300 -> 200 -> 100, each step confirmed.
func TestRestoreFullscreenStagesFramesSetsFullscreenAndReturnsTheDisplay(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	vis := layout.Rect{X: 0, Y: 30, W: 2560, H: 1410}
	b.Publish(fullscreenRestore(fsPicture(100, nil), 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")               // stage to the space D1 shows
	noOrder(t, o, 100*time.Millisecond) // the frame waits for the window to be there
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	order(t, o, "frame")
	if got, ok := o.lastFrame(); !ok || got != vis {
		t.Fatalf("frame ordered %v, %v; want D1's visible frame %v", got, ok, vis)
	}
	noOrder(t, o, 100*time.Millisecond) // AXFullScreen waits for the frame
	b.Publish(changed(2, 100, vis))
	order(t, o, "fullscreen")
	shows(b, fsPicture(300, []uint64{300}, 2))
	attaches(b, fsPicture(300, []uint64{300}, 2), 2)
	order(t, o, "left")
	shows(b, fsPicture(200, []uint64{300}, 2))
	order(t, o, "left")
	shows(b, fsPicture(100, []uint64{300}, 2))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "stage frame fullscreen return return" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want stage frame fullscreen return return", got, rep.Cancelled)
	}
	for _, s := range rep.Steps {
		if s.Confirmed == 0 || len(s.Unconfirmed)+len(s.Unswitched) > 0 {
			t.Fatalf("step %+v, want it confirmed", s)
		}
	}
	if got, want := o.switchDisplays(), []string{"D1", "D1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("switches ordered on %q, want %q", got, want)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// A staged window that already has D1's visible frame is not framed: the
// frame step orders nothing and AXFullScreen follows the stage's confirm.
func TestRestoreFullscreenSkipsTheFrameWhenTheWindowAlreadyHasIt(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	vis := layout.Rect{X: 0, Y: 30, W: 2560, H: 1410}
	p := fsPicture(100, nil)
	for i := range p.windows {
		if p.windows[i].ID == 2 {
			p.windows[i].Frame = vis
		}
	}
	b.Publish(fullscreenRestore(p, 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(changed(2, 100, vis))
	order(t, o, "fullscreen")
	shows(b, fsPicture(300, []uint64{300}, 2))
	attaches(b, fsPicture(300, []uint64{300}, 2), 2)
	order(t, o, "left")
	shows(b, fsPicture(200, []uint64{300}, 2))
	order(t, o, "left")
	shows(b, fsPicture(100, []uint64{300}, 2))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "stage frame fullscreen return return" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want stage frame fullscreen return return", got, rep.Cancelled)
	}
	if f := rep.Steps[1]; f.Confirmed != 0 || len(f.Unconfirmed)+len(f.Unswitched) > 0 {
		t.Fatalf("frame step %+v, want nothing ordered and nothing unconfirmed", f)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// A frame within the tolerance confirms the frame step; one 10 points off
// does not, and the restore ends with the step unconfirmed and no AXFullScreen.
func TestRestoreFullscreenFrameConfirmsWithinTolerance(t *testing.T) {
	for _, c := range []struct {
		name    string
		got     layout.Rect
		confirm bool
	}{
		{"3 points off", layout.Rect{X: 0, Y: 27, W: 2560, H: 1413}, true},
		{"10 points off", layout.Rect{X: 0, Y: 30, W: 2560, H: 1400}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, o, out, cancel := startRestorer(t, 300*time.Millisecond)
			defer cancel()
			b.Publish(fullscreenRestore(fsPicture(100, nil), 2))
			expectEvent(t, out, RestoreStarted{}, time.Second)
			order(t, o, "assign")
			b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
			order(t, o, "frame")
			b.Publish(changed(2, 100, c.got))
			if c.confirm {
				order(t, o, "fullscreen")
				return
			}
			noOrder(t, o, 400*time.Millisecond)
			rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
			last := rep.Steps[len(rep.Steps)-1]
			if stepNames(rep) != "stage frame" || last.Confirmed != 0 || !reflect.DeepEqual(last.Unconfirmed, []uint32{2}) {
				t.Fatalf("report %+v, want stage then an unconfirmed frame step for window 2", rep)
			}
		})
	}
}

// A frame order that fails leaves the window unplaced: the restore ends after
// the frame step with no AXFullScreen.
func TestRestoreFullscreenFrameOrderErrorEndsTheRestore(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 300*time.Millisecond)
	defer cancel()
	o.frameErr = errors.New("ax refused")
	b.Publish(fullscreenRestore(fsPicture(100, nil), 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	order(t, o, "frame")
	noOrder(t, o, 100*time.Millisecond)
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	last := rep.Steps[len(rep.Steps)-1]
	if stepNames(rep) != "stage frame" || !reflect.DeepEqual(last.Unconfirmed, []uint32{2}) {
		t.Fatalf("report %+v, want stage then a frame step unplaced for window 2", rep)
	}
}

// A stage the window server never reports ends the restore after the stage
// step: no frame and no AXFullScreen are ordered.
func TestRestoreFullscreenUnconfirmedStageEndsTheRestore(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 100*time.Millisecond)
	defer cancel()
	b.Publish(fullscreenRestore(fsPicture(100, nil), 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	noOrder(t, o, 300*time.Millisecond)
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if stepNames(rep) != "stage" || !reflect.DeepEqual(rep.Steps[0].Unconfirmed, []uint32{2}) {
		t.Fatalf("report %+v, want one unconfirmed stage step for window 2", rep)
	}
}

// A target display Current holds no visible frame for fails the staged
// window without an order.
func TestRestoreFullscreenFailsWithoutAVisibleFrame(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 300*time.Millisecond)
	defer cancel()
	p := fsPicture(100, nil)
	p.displays[0].Visible = layout.Rect{}
	b.Publish(fullscreenRestore(p, 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	noOrder(t, o, 100*time.Millisecond)
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if stepNames(rep) != "frame" || !reflect.DeepEqual(rep.Steps[0].Unconfirmed, []uint32{2}) {
		t.Fatalf("report %+v, want one frame step with window 2 unplaced and no order", rep)
	}
}

// Only the window's attach to a fullscreen space on the target display
// confirms AXFullScreen: a change on the user space or fullscreen on another
// display does not. Unconfirmed, with D1 still on 100, nothing is returned.
func TestRestoreFullscreenIsConfirmedOnlyByTheAttachOnItsDisplay(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 200*time.Millisecond)
	defer cancel()
	p := fsPicture(100, nil)
	p.winSpace[2] = 100 // already on the space D1 shows: no stage
	b.Publish(fullscreenRestore(p, 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "fullscreen")
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	b.Publish(WindowChanged{Stamp: event.Now(), Window: 2, Fullscreen: "D2"})
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if len(rep.Steps) != 1 || rep.Steps[0].Name != "fullscreen" || rep.Steps[0].Confirmed != 0 || len(rep.Steps[0].Unconfirmed) != 1 {
		t.Fatalf("report %+v, want one unconfirmed fullscreen step", rep)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// The window may attach before the display's switch is reported: the return
// waits for the switch.
func TestRestoreFullscreenWaitsForTheDisplayToLeaveItsSpace(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	p := fsPicture(100, nil)
	p.winSpace[2] = 100
	b.Publish(fullscreenRestore(p, 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "fullscreen")
	attaches(b, fsPicture(100, []uint64{300}, 2), 2) // D1 not switched yet
	noOrder(t, o, 100*time.Millisecond)
	shows(b, fsPicture(300, []uint64{300}, 2))
	order(t, o, "left")
	shows(b, fsPicture(200, []uint64{300}, 2))
	order(t, o, "left")
	shows(b, fsPicture(100, []uint64{300}, 2))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "fullscreen return return" {
		t.Fatalf("steps %q, want fullscreen return return", got)
	}
}

// A switch that lands elsewhere (the key acted on another display, or the
// user switched) leaves the return unconfirmed, and no further key is posted.
func TestRestoreReturnStopsWhenTheSwitchLandsElsewhere(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 300*time.Millisecond)
	defer cancel()
	p := fsPicture(100, nil)
	p.winSpace[2] = 100
	b.Publish(fullscreenRestore(p, 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "fullscreen")
	shows(b, fsPicture(300, []uint64{300}, 2))
	attaches(b, fsPicture(300, []uint64{300}, 2), 2)
	order(t, o, "left")
	b.Publish(SpaceShown{Stamp: event.Now(), Display: "D2", Space: 900})
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	last := rep.Steps[len(rep.Steps)-1]
	if stepNames(rep) != "fullscreen return" || last.Confirmed != 0 || len(last.Unswitched) != 1 || last.Unswitched[0] != "D1" {
		t.Fatalf("report %+v, want the return unconfirmed for D1", rep)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// Two windows wanting fullscreen on D1 are restored one after the other: the
// second is staged, framed and made fullscreen only once D1 is back on 100.
func TestRestoreTwoFullscreenWindowsOnOneDisplayOneAfterTheOther(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	vis := layout.Rect{X: 0, Y: 30, W: 2560, H: 1410}
	b.Publish(fullscreenRestore(fsPicture(100, nil), 1, 2)) // 1 on s1, shown; 2 on s2
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "fullscreen") // window 1: already on the shown space
	shows(b, fsPicture(300, []uint64{300}, 1))
	attaches(b, fsPicture(300, []uint64{300}, 1), 1)
	for _, at := range []uint64{200, 100} {
		order(t, o, "left")
		shows(b, fsPicture(at, []uint64{300}, 1))
	}
	order(t, o, "assign") // window 2 is staged only now
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	order(t, o, "frame")
	b.Publish(changed(2, 100, vis))
	order(t, o, "fullscreen")
	shows(b, fsPicture(400, []uint64{300, 400}, 1, 2))
	attaches(b, fsPicture(400, []uint64{300, 400}, 1, 2), 2)
	for _, at := range []uint64{300, 200, 100} {
		order(t, o, "left")
		shows(b, fsPicture(at, []uint64{300, 400}, 1, 2))
	}
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "fullscreen return return stage frame fullscreen return return return" {
		t.Fatalf("steps %q", got)
	}
}

// The first window's return is left unconfirmed, so D1 stays on its
// fullscreen space: the second window, planned from that Current, has no
// space to be staged to and fails without an order.
func TestRestoreSecondFullscreenWindowFailsWhenTheDisplayWasNotReturned(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 200*time.Millisecond)
	defer cancel()
	b.Publish(fullscreenRestore(fsPicture(100, nil), 1, 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "fullscreen")
	shows(b, fsPicture(300, []uint64{300}, 1))
	attaches(b, fsPicture(300, []uint64{300}, 1), 1)
	order(t, o, "left") // never confirmed: D1 stays on 300
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	last := rep.Steps[len(rep.Steps)-1]
	if got := stepNames(rep); got != "fullscreen return fullscreen" || len(last.Unconfirmed) != 1 || last.Unconfirmed[0] != 2 {
		t.Fatalf("report %+v (steps %q), want window 2's fullscreen failed after the unconfirmed return", rep, got)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// A return toward a space Current's order no longer lists is a failed
// return: D1 is reported unswitched and no key is posted.
func TestRestoreReturnTowardASpaceMissingFromTheOrderFails(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	p := fsPicture(100, nil)
	p.winSpace[2] = 100
	b.Publish(fullscreenRestore(p, 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "fullscreen")
	after := fsPicture(300, []uint64{300}, 2)
	after.order["D1"] = []uint64{200, 300} // 100 gone
	shows(b, after)
	attaches(b, after, 2)
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	last := rep.Steps[len(rep.Steps)-1]
	if got := stepNames(rep); got != "fullscreen return" || len(last.Unswitched) != 1 || last.Unswitched[0] != "D1" {
		t.Fatalf("report %+v (steps %q), want the return unswitched for D1", rep, got)
	}
	if !strings.Contains(rep.String(), "1 unconfirmed") {
		t.Fatalf("report line %q, want the return counted unconfirmed", rep.String())
	}
	noOrder(t, o, 50*time.Millisecond)
}

// With neither the attach nor the switch confirmed, D1 still shows the space
// it showed when the restore began: no key is posted and the window is reported
// unconfirmed.
func TestRestoreNoReturnWhenTheDisplayDidNotMove(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 100*time.Millisecond)
	defer cancel()
	p := fsPicture(100, nil)
	p.winSpace[2] = 100
	b.Publish(fullscreenRestore(p, 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "fullscreen")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "fullscreen" || len(rep.Steps[0].Unconfirmed) != 1 || rep.Steps[0].Unconfirmed[0] != 2 {
		t.Fatalf("report %+v (steps %q), want window 2 unconfirmed and no return", rep, got)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// twoDisplays is twoWindows with window fsWin fullscreen on D1's fullscreen
// space 400 (D1: s1 100 shown, s2 200, then 400) and a second display D2
// showing s3 (300). Both displays have visible frames.
func twoDisplays(fsWin uint32) *snapshot {
	p := twoWindows()
	p.idToKey[300] = "s3"
	p.spaces = append(p.spaces, layout.SavedSpace{UUID: "s3", DisplayUUID: "D2"})
	p.displays[0].Visible = layout.Rect{X: 0, Y: 30, W: 2560, H: 1410}
	p.displays = append(p.displays, layout.CurrentDisplay{UUID: "D2", Spaces: []layout.CurrentSpace{{ID: 300, UUID: "s3"}}, Visible: layout.Rect{X: -1470, Y: 283, W: 1470, H: 923}})
	p.order = map[string][]uint64{"D1": {100, 200, 400}, "D2": {300}}
	p.fsSpace[400] = "D1"
	p.current = map[uint64]bool{100: true, 300: true}
	p.currentOf = map[string]uint64{"D1": 100, "D2": 300}
	delete(p.winSpace, fsWin)
	p.fsWindow[fsWin] = "D1"
	p.fsSpaceOf[fsWin] = 400
	return p
}

// showing returns p with display d showing space sp.
func showing(p *snapshot, d string, sp uint64) *snapshot {
	delete(p.current, p.currentOf[d])
	p.currentOf[d] = sp
	p.current[sp] = true
	return p
}

// exited returns p with window wid out of fullscreen on space sp at frame f.
func exited(p *snapshot, wid uint32, sp uint64, f layout.Rect) *snapshot {
	delete(p.fsWindow, wid)
	delete(p.fsSpaceOf, wid)
	p.winSpace[wid] = sp
	for i := range p.windows {
		if p.windows[i].ID == wid {
			p.windows[i].Frame = f
		}
	}
	return p
}

func showsOn(b *bus.Bus, p *snapshot, d string) {
	b.Publish(current(p))
	b.Publish(SpaceShown{Stamp: event.Now(), Display: d, Space: p.currentOf[d]})
}

// Window 2 is fullscreen on D1 (space 400, not shown) and belongs fullscreen
// on D2. The restore steps D1 to 400, clears AXFullScreen, confirmed by the
// window's attach to a user space, then stages, frames and fullscreens the
// window on D2, steps D2 back, and last steps D1 back to 100.
func TestRestoreExitsFullscreenBeforeAFullscreenTargetOnAnotherDisplay(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	p := twoDisplays(2)
	land := layout.Rect{X: 10, Y: 10, W: 200, H: 200}
	visD2 := layout.Rect{X: -1470, Y: 283, W: 1470, H: 923}
	b.Publish(RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, Decisions: []arrangement.Decision{{
		Kind: arrangement.Restore, Window: 2,
		Seen: arrangement.Seen{Binding: 2, Name: "B", PID: 11, Title: "two", Placement: arrangement.FullscreenOn("D1")},
		Want: arrangement.FullscreenOn("D2"), Move: true}}})
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "right") // D1 100 -> 200
	showsOn(b, showing(twoDisplays(2), "D1", 200), "D1")
	order(t, o, "right") // D1 200 -> 400
	showsOn(b, showing(twoDisplays(2), "D1", 400), "D1")
	order(t, o, "exit")
	noOrder(t, o, 100*time.Millisecond) // waits for the window to land on a user space
	after := exited(showing(twoDisplays(2), "D1", 200), 2, 200, land)
	b.Publish(current(after))
	b.Publish(changed(2, 200, land))
	b.Publish(SpaceShown{Stamp: event.Now(), Display: "D1", Space: 200})
	order(t, o, "assign") // stage to D2's shown space 300
	b.Publish(changed(2, 300, land))
	order(t, o, "frame")
	if got, ok := o.lastFrame(); !ok || got != visD2 {
		t.Fatalf("frame ordered %v, %v; want D2's visible frame %v", got, ok, visD2)
	}
	b.Publish(changed(2, 300, visD2))
	order(t, o, "fullscreen")
	fs := exited(twoDisplays(2), 2, 300, visD2)
	fs.fsSpace[500] = "D2"
	fs.order["D2"] = []uint64{300, 500}
	delete(fs.winSpace, 2)
	fs.fsWindow[2] = "D2"
	fs.fsSpaceOf[2] = 500
	fs = showing(fs, "D1", 200)
	showsOn(b, showing(fs, "D2", 500), "D2")
	b.Publish(WindowChanged{Stamp: event.Now(), Window: 2, Fullscreen: "D2"})
	order(t, o, "left") // D2 500 -> 300
	showsOn(b, showing(fs, "D2", 300), "D2")
	order(t, o, "left") // D1 200 -> 100, last
	showsOn(b, showing(fs, "D1", 100), "D1")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "show show exit stage frame fullscreen return return" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want show show exit stage frame fullscreen return return", got, rep.Cancelled)
	}
	for _, s := range rep.Steps {
		if s.Confirmed == 0 || len(s.Unconfirmed)+len(s.Unswitched) > 0 {
			t.Fatalf("step %+v, want it confirmed", s)
		}
	}
	if got, want := o.switchDisplays(), []string{"D1", "D1", "D2", "D1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("switches ordered on %q, want %q", got, want)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// Window 2 is fullscreen on D1 and belongs on s2 at a frame: the restore steps
// D1 to the fullscreen space, clears AXFullScreen, resizes the window where
// it lands (s2, which D1 then shows) and steps D1 back to 100.
func TestRestoreExitsFullscreenForAPlacementTarget(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	p := twoDisplays(2)
	land := layout.Rect{X: 10, Y: 10, W: 200, H: 200}
	want := layout.Rect{X: 300, Y: 200, W: 900, H: 700}
	b.Publish(RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, Decisions: []arrangement.Decision{{
		Kind: arrangement.Restore, Window: 2,
		Seen: arrangement.Seen{Binding: 2, Name: "B", PID: 11, Title: "two", Placement: arrangement.FullscreenOn("D1")},
		Want: arrangement.Placement{Space: "s2", Frame: want}, Move: true, Resize: true}}})
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "right")
	showsOn(b, showing(twoDisplays(2), "D1", 200), "D1")
	order(t, o, "right")
	showsOn(b, showing(twoDisplays(2), "D1", 400), "D1")
	order(t, o, "exit")
	after := exited(showing(twoDisplays(2), "D1", 200), 2, 200, land)
	b.Publish(current(after))
	b.Publish(changed(2, 200, land))
	b.Publish(SpaceShown{Stamp: event.Now(), Display: "D1", Space: 200})
	order(t, o, "frame") // the resize, on the shown space the window landed on
	if got, ok := o.lastFrame(); !ok || got != want {
		t.Fatalf("frame ordered %v, %v; want the target frame %v", got, ok, want)
	}
	b.Publish(changed(2, 200, want))
	order(t, o, "left") // D1 200 -> 100
	showsOn(b, exited(twoDisplays(2), 2, 200, want), "D1")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "show show exit resize return" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want show show exit resize return", got, rep.Cancelled)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// When the exit never confirms (the app ignores AXFullScreen), the window
// stays fullscreen, the restore reports the exit unconfirmed, and the display is
// still stepped back to the space it showed.
func TestRestoreStepsTheDisplayBackAfterAFailedExit(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 300*time.Millisecond)
	defer cancel()
	p := twoDisplays(2)
	b.Publish(RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, Decisions: []arrangement.Decision{{
		Kind: arrangement.Restore, Window: 2,
		Seen: arrangement.Seen{Binding: 2, Name: "B", PID: 11, Title: "two", Placement: arrangement.FullscreenOn("D1")},
		Want: arrangement.FullscreenOn("D2"), Move: true}}})
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "right")
	showsOn(b, showing(twoDisplays(2), "D1", 200), "D1")
	order(t, o, "right")
	showsOn(b, showing(twoDisplays(2), "D1", 400), "D1")
	order(t, o, "exit")
	// no attach to a user space: the exit times out
	order(t, o, "left") // D1 400 -> 200
	showsOn(b, showing(twoDisplays(2), "D1", 200), "D1")
	order(t, o, "left") // D1 200 -> 100
	showsOn(b, showing(twoDisplays(2), "D1", 100), "D1")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "show show exit return return" {
		t.Fatalf("steps %q, want show show exit return return", got)
	}
	if ex := rep.Steps[2]; ex.Name != "exit" || !reflect.DeepEqual(ex.Unconfirmed, []uint32{2}) {
		t.Fatalf("exit step %+v, want window 2 unconfirmed", ex)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// The display shows the window's own fullscreen space when the restore starts:
// nothing to show, the exit runs, and there is no space to return to, since
// the exit destroyed the one it showed.
func TestRestoreExitDoesNotReturnToTheDestroyedFullscreenSpace(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	p := showing(twoDisplays(2), "D1", 400)
	land := layout.Rect{X: 10, Y: 10, W: 200, H: 200}
	want := layout.Rect{X: 300, Y: 200, W: 900, H: 700}
	b.Publish(RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, Decisions: []arrangement.Decision{{
		Kind: arrangement.Restore, Window: 2,
		Seen: arrangement.Seen{Binding: 2, Name: "B", PID: 11, Title: "two", Placement: arrangement.FullscreenOn("D1")},
		Want: arrangement.Placement{Space: "s2", Frame: want}, Move: true, Resize: true}}})
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "exit")
	after := exited(showing(twoDisplays(2), "D1", 200), 2, 200, land)
	delete(after.fsSpace, 400)
	after.order["D1"] = []uint64{100, 200}
	b.Publish(current(after))
	b.Publish(changed(2, 200, land))
	b.Publish(SpaceShown{Stamp: event.Now(), Display: "D1", Space: 200})
	order(t, o, "frame")
	b.Publish(changed(2, 200, want))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "exit resize" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want exit resize", got, rep.Cancelled)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// appRestore is an app decision restoring running app r to hidden target
// want.
func appRestore(r arrangement.RunningApp, want bool) arrangement.AppDecision {
	return arrangement.AppDecision{Kind: arrangement.Restore, Seen: arrangement.AppSeen{RunningApp: r, Hidden: !want}, Want: want}
}

// appNow is running app r's AppChanged with hidden state hidden.
func appNow(r arrangement.RunningApp, hidden bool) AppChanged {
	return AppChanged{Stamp: event.Now(), AppSeen: arrangement.AppSeen{RunningApp: r, Hidden: hidden}}
}

// A restore shows an app before its windows' steps, which may need the app
// shown, and hides an app after them, each confirmed by the app's change in
// Current.
func TestRestoreShowsAnAppBeforeItsWindowsStepsAndHidesAnAppAfterThem(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	req := hiddenRestore()
	req.Apps = []arrangement.AppDecision{appRestore(running(appB, 11), true), appRestore(running(appA, 10), false)}
	b.Publish(req)
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "unhide")
	b.Publish(appNow(running(appA, 10), false))
	order(t, o, "assign") // stage
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 100, H: 100}))
	order(t, o, "frame")
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	order(t, o, "assign") // home
	b.Publish(changed(2, 200, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	order(t, o, "hide")
	b.Publish(appNow(running(appB, 11), true))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "show stage resize home hide" {
		t.Fatalf("steps %q, want show stage resize home hide", got)
	}
	for _, s := range rep.Steps {
		if s.Confirmed != 1 || len(s.Unconfirmed)+len(s.UnconfirmedApps) != 0 {
			t.Fatalf("step %+v, want it confirmed", s)
		}
	}
	if pids := o.appPIDs(); !reflect.DeepEqual(pids, []int{10, 11}) {
		t.Fatalf("hid and showed pids %v, want A (10) shown then B (11) hidden", pids)
	}
}

// An app's hide is confirmed only by that running app's change to hidden:
// left unconfirmed within the step's timeout, it is reported unconfirmed, a
// failed restore.
func TestRestoreAnAppHideUnconfirmedWithinTheStepTimeoutIsReportedUnconfirmed(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 50*time.Millisecond)
	defer cancel()
	p := twoWindows()
	b.Publish(RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, Apps: []arrangement.AppDecision{appRestore(running(appB, 11), true)}})
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "hide")
	b.Publish(appNow(running(appB, 11), false)) // B shown again: no confirmation
	b.Publish(appNow(running(appA, 10), true))  // another app hidden: no confirmation
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if len(rep.Steps) != 1 || rep.Steps[0].Name != "hide" || rep.Steps[0].Confirmed != 0 ||
		!reflect.DeepEqual(rep.Steps[0].UnconfirmedApps, []int{11}) {
		t.Fatalf("report %+v, want one hide step leaving B (11) unconfirmed", rep)
	}
}

// A hide macOS does not take is reported unconfirmed at once, a failed
// restore, without waiting out the step's timeout.
func TestRestoreAnAppHideMacOSDoesNotTakeIsReportedUnconfirmedAtOnce(t *testing.T) {
	b, o, out, cancel := startRestorer(t, 10*time.Second)
	defer cancel()
	o.appErr = errors.New("not delivered")
	p := twoWindows()
	b.Publish(RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, Apps: []arrangement.AppDecision{appRestore(running(appB, 11), true)}})
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "hide")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if len(rep.Steps) != 1 || rep.Steps[0].Name != "hide" || rep.Steps[0].Confirmed != 0 ||
		!reflect.DeepEqual(rep.Steps[0].UnconfirmedApps, []int{11}) {
		t.Fatalf("report %+v, want one hide step leaving B (11) unconfirmed", rep)
	}
}

// A restore cancelled during its windows' steps hides no app: the hide comes
// after the last window step, and a cancel stops the steps still to run.
func TestRestoreCancelledDuringItsWindowsStepsHidesNoApp(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	req := hiddenRestore()
	req.Apps = []arrangement.AppDecision{appRestore(running(appB, 11), true)}
	b.Publish(req)
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(DisplayBurstBegan{Stamp: event.Now()})
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if !rep.Cancelled || stepNames(rep) != "stage" {
		t.Fatalf("report %+v, want cancelled after the stage step", rep)
	}
	noOrder(t, o, 50*time.Millisecond)
	if pids := o.appPIDs(); len(pids) != 0 {
		t.Fatalf("hid or showed pids %v after the cancel, want none", pids)
	}
}

// A single-window app's window goes to its space by its app: the running app
// is assigned to the space and, once the window is there, unassigned.
func TestRestoreMovesASingleWindowAppByAssigningItAndThenUnassignsIt(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(moveHome())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	time.Sleep(50 * time.Millisecond)
	if got, want := o.logged(), []string{"assign 11 200"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("before the window arrives: orders %q, want %q", got, want)
	}
	b.Publish(changed(2, 200, layout.Rect{}))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if stepNames(rep) != "home" || rep.Steps[0].Confirmed != 1 {
		t.Fatalf("report %+v, want one confirmed home step", rep)
	}
	if got, want := o.logged(), []string{"assign 11 200", "unassign 11"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orders %q, want %q", got, want)
	}
}

// moveHome is window 2 on s1, at its frame, belonging on s2.
func moveHome() RestoreWanted {
	req := hiddenRestore()
	req.Decisions[0].Move, req.Decisions[0].Resize = true, false
	req.Decisions[0].Seen.Space = "s1"
	req.Current.winSpace[2] = 100
	return req
}

// An app is unassigned however its move ends: the window never arriving, a
// display change, a shutdown or a refused order.
func TestRestoreUnassignsTheAppHoweverItsMoveEnds(t *testing.T) {
	for _, c := range []struct {
		name      string
		end       func(*bus.Bus, context.CancelFunc)
		err       error
		cancelled bool
	}{
		{name: "never arrives", end: func(*bus.Bus, context.CancelFunc) {}},
		{name: "display change", end: func(b *bus.Bus, _ context.CancelFunc) { b.Publish(DisplayBurstBegan{Stamp: event.Now()}) }, cancelled: true},
		{name: "shutdown", end: func(_ *bus.Bus, cancel context.CancelFunc) { cancel() }, cancelled: true},
		{name: "refused", end: func(*bus.Bus, context.CancelFunc) {}, err: errors.New("refused")},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, o, out, cancel := startRestorer(t, 100*time.Millisecond)
			defer cancel()
			o.assignErr = c.err
			b.Publish(moveHome())
			expectEvent(t, out, RestoreStarted{}, time.Second)
			order(t, o, "assign")
			c.end(b, cancel)
			rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
			if rep.Cancelled != c.cancelled || stepNames(rep) != "home" || !reflect.DeepEqual(rep.Steps[0].Unconfirmed, []uint32{2}) {
				t.Fatalf("report %+v, want window 2 unconfirmed, cancelled %v", rep, c.cancelled)
			}
			if got, want := o.logged(), []string{"assign 11 200", "unassign 11"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("orders %q, want %q", got, want)
			}
		})
	}
}

// A hidden window off its frame is brought to the shown space, resized and
// sent back, its app unassigned after each move.
func TestRestoreResizesASingleWindowAppsHiddenWindowOnTheShownSpace(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(hiddenRestore())
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 100, H: 100}))
	order(t, o, "frame")
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	order(t, o, "assign")
	b.Publish(changed(2, 200, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	expectEvent(t, out, RestoreEnded{}, time.Second)
	if got, want := o.logged(), []string{"assign 11 100", "unassign 11", "frame", "assign 11 200", "unassign 11"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orders %q, want %q", got, want)
	}
}

// Window 2 of B (11), on s1 at its frame and belonging on s2, is moved by
// assigning B when B's other window is on s2 too, and is held across a
// switch to s2 when B's other window is elsewhere, since assigning B would
// take that window along.
func TestRestoreAssignsAnAppWhoseOtherWindowsAreOnTheTargetAndHoldsTheWindowOtherwise(t *testing.T) {
	for _, c := range []struct {
		name  string
		other uint64 // the space of B's window 3
		first string // the first order
	}{
		{"other window on the target", 200, "assign"},
		{"other window elsewhere", 100, "hold"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, o, out, cancel := startRestorer(t, 100*time.Millisecond)
			defer cancel()
			req := moveHome()
			req.AppWindows = appWindows{11: {2: 100, 3: c.other}}
			b.Publish(req)
			expectEvent(t, out, RestoreStarted{}, time.Second)
			order(t, o, c.first)
			expectEvent(t, out, RestoreEnded{}, time.Second)
			got := o.logged()
			if c.first == "assign" && !reflect.DeepEqual(got, []string{"assign 11 200", "unassign 11"}) {
				t.Fatalf("orders %q, want B assigned to s2 (200) and unassigned", got)
			}
			if c.first == "hold" && (len(got) < 2 || got[0] != "hold 2" || got[1] != "desktop 2") {
				t.Fatalf("orders %q, want window 2 held and Desktop 2 posted", got)
			}
		})
	}
}

// threeSpaces is twoWindows with D1 holding s1 (100, shown), s2 (200) and
// s3 (300), and B's window 2 on space at.
func threeSpaces(at uint64) *snapshot {
	p := twoWindows()
	p.idToKey[300] = "s3"
	p.spaces = append(p.spaces, layout.SavedSpace{UUID: "s3", DisplayUUID: "D1", Index: 2})
	p.displays[0].Spaces = append(p.displays[0].Spaces, layout.CurrentSpace{ID: 300, UUID: "s3"})
	p.order = map[string][]uint64{"D1": {100, 200, 300}}
	p.winSpace[2] = at
	return p
}

// withD2 is p with a second display D2 showing s3 (300), its only space.
func withD2(p *snapshot) *snapshot {
	p.idToKey[300] = "s3"
	p.spaces = append(p.spaces, layout.SavedSpace{UUID: "s3", DisplayUUID: "D2"})
	p.displays = append(p.displays, layout.CurrentDisplay{UUID: "D2", Spaces: []layout.CurrentSpace{{ID: 300, UUID: "s3"}}})
	p.order = map[string][]uint64{"D1": {100, 200}, "D2": {300}}
	p.current[300] = true
	p.currentOf["D2"] = 300
	return p
}

// bFrame is window 2's frame in twoWindows; bWant is the frame its restores
// want.
var (
	bFrame = layout.Rect{X: 10, Y: 10, W: 200, H: 200}
	bWant  = layout.Rect{X: 40, Y: 50, W: 600, H: 400}
)

// toSpace asks for B's window 2, on its space in p, to be on the space keyed
// want at bWant, with B's other windows (3, 4, ...) on spaces others.
func toSpace(p *snapshot, want string, others ...uint64) RestoreWanted {
	aw := appWindows{11: {2: p.winSpace[2]}}
	for i, sp := range others {
		aw[11][uint32(3+i)] = sp
	}
	return RestoreWanted{Stamp: event.Now(), Arr: 1, Current: p, Spaces: p.spaces, AppWindows: aw,
		Decisions: []arrangement.Decision{moveOf(p, 2, want, bWant)}}
}

// moveOf is the decision restoring B's window wid, on its space in p, to the
// space keyed want at frame f.
func moveOf(p *snapshot, wid uint32, want string, f layout.Rect) arrangement.Decision {
	w, _ := p.window(wid)
	return arrangement.Decision{Kind: arrangement.Restore, Window: int64(wid),
		Seen: arrangement.Seen{Binding: wid, Name: "B", PID: 11, Placement: arrangement.Placement{Space: p.idToKey[p.winSpace[wid]], Frame: w.Frame}},
		Want: arrangement.Placement{Space: want, Frame: f}, Move: true, Resize: true}
}

// B's window 2, on shown s1, belongs on hidden s2 at another frame, and B has
// another window on s1: window 2 is held while D1 switches to s2 with Desktop
// 2, released, resized while s2 is shown, and D1 is switched back to s1
// without animation.
func TestRestoreHoldsAWindowAcrossASwitchToItsTargetAndSwitchesTheDisplayBack(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(toSpace(threeSpaces(100), "s2", 100))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "hold")
	order(t, o, "desktop")
	noOrder(t, o, 100*time.Millisecond) // the resize waits for D1 to show s2
	showsOn(b, showing(threeSpaces(200), "D1", 200), "D1")
	order(t, o, "frame")
	if got, ok := o.lastFrame(); !ok || got != bWant {
		t.Fatalf("frame ordered %v, %v; want %v", got, ok, bWant)
	}
	b.Publish(changed(2, 200, bWant))
	order(t, o, "swipe left")
	showsOn(b, threeSpaces(200), "D1")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "hold resize back" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want hold resize back", got, rep.Cancelled)
	}
	for _, s := range rep.Steps {
		if s.Confirmed == 0 || len(s.Unconfirmed)+len(s.Unswitched) > 0 {
			t.Fatalf("step %+v, want it confirmed", s)
		}
	}
	if got, want := o.logged(), []string{"hold 2", "desktop 2", "release 2", "frame", "swipe D1 left"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orders %q, want %q", got, want)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// B's window 2, on hidden s2, belongs on s1, which D1 shows, and B has
// another window on s2. Desktop 1 would not move D1, so D1 is first switched
// without animation to s2, then window 2 is held across D1's switch to s1;
// D1 then shows the space it showed, and nothing is left to switch back.
func TestRestoreBringsAWindowGoingToTheShownSpaceIntoViewFirst(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(toSpace(threeSpaces(200), "s1", 200))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "swipe right")
	showsOn(b, showing(threeSpaces(200), "D1", 200), "D1")
	order(t, o, "hold")
	order(t, o, "desktop")
	showsOn(b, threeSpaces(100), "D1")
	order(t, o, "frame")
	b.Publish(changed(2, 100, bWant))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "view hold resize" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want view hold resize", got, rep.Cancelled)
	}
	if got, want := o.logged(), []string{"swipe D1 right", "hold 2", "desktop 1", "release 2", "frame"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orders %q, want %q", got, want)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// B's window 2, on D1's hidden s2, belongs on s3, which D2 shows, and B has
// another window on s2: window 2 is moved by its frame alone, with no switch.
func TestRestoreMovesAWindowToAnotherDisplaysShownSpaceByItsFrame(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(toSpace(withD2(twoWindows()), "s3", 200))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "frame")
	if got, ok := o.lastFrame(); !ok || got != bWant {
		t.Fatalf("frame ordered %v, %v; want %v", got, ok, bWant)
	}
	b.Publish(changed(2, 300, bWant))
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "resize" || rep.Steps[0].Confirmed != 1 {
		t.Fatalf("report %+v (steps %q), want one confirmed resize", rep, got)
	}
	if got := o.logged(); !reflect.DeepEqual(got, []string{"frame"}) {
		t.Fatalf("orders %q, want the frame alone", got)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// B's windows 2 and 3, on shown s1 beside B's window 4, belong on s2 and
// s3: each is held across its own switch and resized there, and D1 is
// switched back to s1 once, after both, a swipe per space.
func TestRestoreSwitchesADisplayBackOnceAfterAllItsWindows(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	want3 := layout.Rect{X: 700, Y: 20, W: 500, H: 500}
	picture := func(at2, at3, shown uint64) *snapshot {
		p := threeSpaces(at2)
		p.windows = append(p.windows, layout.LiveWindow{ID: 3, OwnerPID: 11, OwnerName: "B", Title: "three", Frame: bFrame})
		p.winSpace[3] = at3
		return showing(p, "D1", shown)
	}
	p := picture(100, 100, 100)
	req := toSpace(p, "s2", 100, 100)
	req.Decisions = append(req.Decisions, moveOf(p, 3, "s3", want3))
	req.AppWindows[11][3] = 100
	b.Publish(req)
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "hold")
	order(t, o, "desktop")
	showsOn(b, picture(200, 100, 200), "D1")
	order(t, o, "frame")
	b.Publish(changed(2, 200, bWant))
	order(t, o, "hold")
	order(t, o, "desktop")
	showsOn(b, picture(200, 300, 300), "D1")
	order(t, o, "frame")
	b.Publish(changed(3, 300, want3))
	order(t, o, "swipe left")
	showsOn(b, picture(200, 300, 200), "D1")
	order(t, o, "swipe left")
	showsOn(b, picture(200, 300, 100), "D1")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "hold resize hold resize back back" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want hold resize hold resize back back", got, rep.Cancelled)
	}
	want := []string{"hold 2", "desktop 2", "release 2", "frame", "hold 3", "desktop 3", "release 3", "frame", "swipe D1 left", "swipe D1 left"}
	if got := o.logged(); !reflect.DeepEqual(got, want) {
		t.Fatalf("orders %q, want %q", got, want)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// B's window 2 is on its target s2 (200), which D1 does not show, at the
// wrong frame, and B's other window is on s1: it cannot be staged by
// assigning B, so D1 is switched to s2 without animation, window 2 is
// resized there, and D1 is switched back to s1 without animation, with no
// hold and no Desktop shortcut.
func TestRestoreResizesAWindowOnItsHiddenTargetBySwitchingItsDisplayWithoutAnimation(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	b.Publish(toSpace(threeSpaces(200), "s2", 100))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "swipe right")
	noOrder(t, o, 100*time.Millisecond) // the resize waits for D1 to show s2
	showsOn(b, showing(threeSpaces(200), "D1", 200), "D1")
	order(t, o, "frame")
	if got, ok := o.lastFrame(); !ok || got != bWant {
		t.Fatalf("frame ordered %v, %v; want %v", got, ok, bWant)
	}
	b.Publish(changed(2, 200, bWant))
	order(t, o, "swipe left")
	showsOn(b, threeSpaces(200), "D1")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "view resize back" || rep.Cancelled {
		t.Fatalf("steps %q, cancelled %v; want view resize back", got, rep.Cancelled)
	}
	if got, want := o.logged(), []string{"swipe D1 right", "frame", "swipe D1 left"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orders %q, want %q", got, want)
	}
	noOrder(t, o, 50*time.Millisecond)
}

// A held window is released however the switch ends: never confirmed, a
// display change, a shutdown, or the shortcut refused.
func TestRestoreReleasesAHeldWindowHoweverTheSwitchEnds(t *testing.T) {
	for _, c := range []struct {
		name      string
		end       func(*bus.Bus, context.CancelFunc)
		err       error
		cancelled bool
	}{
		{name: "never confirmed", end: func(*bus.Bus, context.CancelFunc) {}},
		{name: "display change", end: func(b *bus.Bus, _ context.CancelFunc) { b.Publish(DisplayBurstBegan{Stamp: event.Now()}) }, cancelled: true},
		{name: "shutdown", end: func(_ *bus.Bus, cancel context.CancelFunc) { cancel() }, cancelled: true},
		{name: "refused", end: func(*bus.Bus, context.CancelFunc) {}, err: errors.New("refused")},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, o, out, cancel := startRestorer(t, 100*time.Millisecond)
			defer cancel()
			o.desktopErr = c.err
			b.Publish(toSpace(threeSpaces(100), "s2", 100))
			expectEvent(t, out, RestoreStarted{}, time.Second)
			order(t, o, "hold")
			order(t, o, "desktop")
			c.end(b, cancel)
			rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
			if rep.Cancelled != c.cancelled || stepNames(rep) != "hold" {
				t.Fatalf("report %+v, want the hold step alone, cancelled %v", rep, c.cancelled)
			}
			if got, want := o.logged(), []string{"hold 2", "desktop 2", "release 2"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("orders %q, want %q", got, want)
			}
		})
	}
}

// A switch back that is not confirmed is a failure: the restore reports D1
// unswitched, a failure line is written, and D1 is left where it is, with no
// further swipe.
func TestRestoreReportsAnUnconfirmedSwitchBackAndLeavesTheDisplay(t *testing.T) {
	file, _ := captureFailures(t)
	b, o, out, cancel := startRestorer(t, 200*time.Millisecond)
	defer cancel()
	b.Publish(toSpace(threeSpaces(100), "s2", 100))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "hold")
	order(t, o, "desktop")
	showsOn(b, showing(threeSpaces(200), "D1", 200), "D1")
	order(t, o, "frame")
	b.Publish(changed(2, 200, bWant))
	order(t, o, "swipe left") // never confirmed
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	last := rep.Steps[len(rep.Steps)-1]
	if got := stepNames(rep); got != "hold resize back" || last.Confirmed != 0 || !reflect.DeepEqual(last.Unswitched, []string{"D1"}) {
		t.Fatalf("report %+v (steps %q), want the switch back unswitched for D1", rep, got)
	}
	noOrder(t, o, 100*time.Millisecond)
	if !strings.Contains(file.String(), "not switched back") {
		t.Fatalf("failures %q, want the switch back reported", file.String())
	}
}

// The app in front before the restore, A (10), is in front after it, though
// the held switch put B (11) in front.
func TestRestoreBringsBackTheAppThatWasInFront(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	o.inFront(10)
	b.Publish(toSpace(threeSpaces(100), "s2", 100))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "hold")
	order(t, o, "desktop")
	o.inFront(11)
	showsOn(b, showing(threeSpaces(200), "D1", 200), "D1")
	order(t, o, "frame")
	b.Publish(changed(2, 200, bWant))
	order(t, o, "swipe left")
	showsOn(b, threeSpaces(200), "D1")
	order(t, o, "activate")
	expectEvent(t, out, RestoreEnded{}, time.Second)
	if front := o.frontApp(); front != 10 {
		t.Fatalf("app in front %d, want A (10)", front)
	}
	if got := o.logged(); got[len(got)-1] != "activate 10" {
		t.Fatalf("orders %q, want A (10) activated last", got)
	}
}

// A disabled Desktop shortcut fails the window's restore: the window is
// released and not resized, and the failure is reported.
func TestRestoreFailsAWindowWhoseDesktopShortcutIsDisabled(t *testing.T) {
	file, _ := captureFailures(t)
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	o.desktopErr = errors.New("the Desktop 2 shortcut is disabled")
	b.Publish(toSpace(threeSpaces(100), "s2", 100))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "hold")
	order(t, o, "desktop")
	rep := expectEvent(t, out, RestoreEnded{}, time.Second).(RestoreEnded)
	if got := stepNames(rep); got != "hold" || !reflect.DeepEqual(rep.Steps[0].Unconfirmed, []uint32{2}) {
		t.Fatalf("report %+v (steps %q), want the hold step failing window 2", rep, got)
	}
	if got, want := o.logged(), []string{"hold 2", "desktop 2", "release 2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orders %q, want %q", got, want)
	}
	if !strings.Contains(file.String(), "the Desktop 2 shortcut is disabled") {
		t.Fatalf("failures %q, want the disabled shortcut reported", file.String())
	}
	noOrder(t, o, 50*time.Millisecond)
}

// A single-window app going fullscreen is brought to the space its target
// display shows by its app, unassigned before the window is framed.
func TestRestoreStagesASingleWindowAppForFullscreenByAssigningIt(t *testing.T) {
	b, o, out, cancel := startRestorer(t, time.Second)
	defer cancel()
	vis := layout.Rect{X: 0, Y: 30, W: 2560, H: 1410}
	b.Publish(fullscreenRestore(fsPicture(100, nil), 2))
	expectEvent(t, out, RestoreStarted{}, time.Second)
	order(t, o, "assign")
	b.Publish(changed(2, 100, layout.Rect{X: 10, Y: 10, W: 200, H: 200}))
	order(t, o, "frame")
	b.Publish(changed(2, 100, vis))
	order(t, o, "fullscreen")
	if got, want := o.logged(), []string{"assign 11 100", "unassign 11", "frame"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("orders %q, want %q", got, want)
	}
}
