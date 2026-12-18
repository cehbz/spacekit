package main

import (
	"context"
	"log"
	"sort"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
	"github.com/cehbz/spacekit/internal/skylight"
	"github.com/cehbz/spacekit/internal/spacekey"
)

// orders are the window-server calls a restore issues; liveOrders is the real
// set, run on the main thread by the restorer.
type orders interface {
	assign(pid int, space uint64) error
	unassign(pid int) error
	setFrame(pid int, wid uint32, f layout.Rect) error
	fullscreen(pid int, wid uint32) error
	exitFullscreen(pid int, wid uint32) error
	switchSpace(display string, right bool) error
	hide(pid int) error
	unhide(pid int) error
	// hold and release a window as the Dock holds one dragged across a
	// space switch: a held window goes with its display's switch.
	hold(wid uint32) error
	release(wid uint32) error
	// desktop posts the Desktop n shortcut, which switches the display
	// holding that desktop to it with the native slide.
	desktop(n int) error
	// swipe steps a display one space along its order with no animation.
	swipe(display string, right bool) error
	frontApp() int // the pid of the app in front, 0 when none is
	activate(pid int) error
}

type liveOrders struct{}

func (liveOrders) assign(pid int, space uint64) error { return skylight.AssignApp(pid, space) }
func (liveOrders) unassign(pid int) error             { return skylight.UnassignApp(pid) }
func (liveOrders) setFrame(pid int, wid uint32, f layout.Rect) error {
	return skylight.SetWindowFrame(pid, wid, f.X, f.Y, f.W, f.H)
}
func (liveOrders) fullscreen(pid int, wid uint32) error {
	return skylight.SetWindowFullscreen(pid, wid)
}
func (liveOrders) exitFullscreen(pid int, wid uint32) error {
	return skylight.ClearWindowFullscreen(pid, wid)
}
func (liveOrders) switchSpace(display string, right bool) error {
	return spacekey.StepOn(display, right)
}
func (liveOrders) hide(pid int) error   { return skylight.HideApp(pid) }
func (liveOrders) unhide(pid int) error { return skylight.UnhideApp(pid) }

// The hold's pauses: from the hold to the shortcut, from the display's
// arrival at the target to the release, and after the release.
const (
	holdLead    = 20 * time.Millisecond
	releaseLead = 150 * time.Millisecond
	releaseTail = 100 * time.Millisecond
)

func (liveOrders) hold(wid uint32) error {
	if err := skylight.HoldWindow(wid); err != nil {
		return err
	}
	time.Sleep(holdLead)
	return nil
}

func (liveOrders) release(wid uint32) error {
	time.Sleep(releaseLead)
	err := skylight.ReleaseWindow(wid)
	time.Sleep(releaseTail)
	return err
}

func (liveOrders) desktop(n int) error                    { return spacekey.Desktop(n) }
func (liveOrders) swipe(display string, right bool) error { return spacekey.SwipeOn(display, right) }
func (liveOrders) frontApp() int                          { return skylight.FrontApp() }
func (liveOrders) activate(pid int) error                 { return skylight.ActivateApp(pid) }

// target is what a step expects Current to report for one window: the
// space it should be on, the frame it should have (on space, when that is
// set too), the display whose fullscreen space it should be on, or that it
// has left fullscreen.
type target struct {
	space      uint64
	frame      *layout.Rect
	fullscreen string
	exited     bool // the window has left fullscreen onto a user space
}

func (t target) confirmedBy(c WindowChanged) bool {
	switch {
	case c.Gone:
		return false
	case t.exited:
		return c.Fullscreen == "" && c.Space != 0
	case t.fullscreen != "":
		return c.Fullscreen == t.fullscreen
	case t.frame != nil:
		return arrangement.SameFrame(*t.frame, c.Frame) && (t.space == 0 || c.Space == t.space)
	}
	return c.Space == t.space
}

// wants is what a step's orders should bring about, each confirmed by one
// of the screen's events: windows at their targets (WindowChanged), displays
// showing a space (shows) or no longer showing one (leaves), by SpaceShown,
// and running apps hidden or shown (apps, by pid: the hidden state wanted),
// by AppChanged. unplaced, unswitched and unordered are the windows,
// displays and apps the step could not order: they fail at once.
type wants struct {
	windows    map[uint32]target
	shows      map[string]uint64
	leaves     map[string]uint64
	apps       map[int]bool
	unplaced   []uint32
	unswitched []string
	unordered  []int
}

func (w wants) pending() bool { return len(w.windows)+len(w.shows)+len(w.leaves)+len(w.apps) > 0 }

// empty reports whether the step neither ordered nor failed anything.
func (w wants) empty() bool {
	return !w.pending() && len(w.unplaced)+len(w.unswitched)+len(w.unordered) == 0
}

// confirm takes off what e confirms and reports whether it confirmed anything.
func (w wants) confirm(e event.Event) bool {
	switch e := e.(type) {
	case WindowChanged:
		if t, ok := w.windows[e.Window]; ok && t.confirmedBy(e) {
			delete(w.windows, e.Window)
			return true
		}
	case SpaceShown:
		if s, ok := w.shows[e.Display]; ok && s == e.Space {
			delete(w.shows, e.Display)
			return true
		}
		if s, ok := w.leaves[e.Display]; ok && s != e.Space {
			delete(w.leaves, e.Display)
			return true
		}
	case AppChanged:
		if hidden, ok := w.apps[e.PID]; ok && hidden == e.Hidden {
			delete(w.apps, e.PID)
			return true
		}
	}
	return false
}

// step is one stage of a restore: orders to issue against the latest Current,
// returning what they should bring about. A repeating step is issued again
// after each wait that confirmed everything, until it orders nothing.
type step struct {
	name   string
	issue  func(o orders, cur *snapshot) wants
	repeat bool
	// required: a step the next ones build on; when it is not confirmed in
	// full, the sequence ends there and the restore reports what it has.
	required bool
	// end, when set, runs once the step's wait is over, however it ended.
	end func(o orders)
}

// restorer carries out restore requests one at a time as sequential steps, each
// confirmed by the screen's events or ended by the deadline.
type restorer struct {
	b        *bus.Bus
	sub      *bus.Subscription
	o        orders
	onMain   func(func())
	deadline time.Duration
	cur      *snapshot // the latest Current while a restore runs
}

// newRestorer subscribes at once. stepTimeout (2 s) is declared with the
// other timings in watch.go.
func newRestorer(b *bus.Bus, o orders, onMain func(func())) *restorer {
	return &restorer{b: b, o: o, onMain: onMain, deadline: stepTimeout,
		sub: b.Subscribe("restorer", RestoreWanted{}, WindowChanged{}, SpaceShown{}, AppChanged{}, CurrentChanged{}, DisplayBurstBegan{})}
}

func (p *restorer) run(ctx context.Context) {
	defer p.sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-p.sub.C():
			if !ok {
				return
			}
			if req, ok := e.(RestoreWanted); ok {
				p.restore(ctx, req)
			}
		}
	}
}

// appStep hides or shows the running app of each decision, to its hidden
// target, and expects each running app's change in Current to that state
// (DESIGN.md, Restore).
func appStep(name string, ds []arrangement.AppDecision) step {
	return step{name: name, issue: func(o orders, _ *snapshot) wants {
		w := wants{apps: map[int]bool{}}
		for _, d := range ds {
			pid := d.Seen.PID
			order := o.unhide
			if d.Want {
				order = o.hide
			}
			if err := order(pid); err != nil {
				failures.fail(failf("%s %s (pid %d): %v", name, d.Seen.Name, pid, err))
				w.unordered = append(w.unordered, pid)
				continue
			}
			w.apps[pid] = d.Want
		}
		return w
	}}
}

// mover is a window to move to another space, with its running app.
type mover struct {
	wid uint32
	pid int
}

// moveStep moves each group of windows to its space by assigning each
// window's running app there, which moves the app's windows with no visible
// switch, and unassigns each app when the step ends, since macOS opens an
// assigned app's later windows on that space.
func moveStep(name string, groups map[uint64][]mover) step {
	var assigned []int
	return step{name: name,
		issue: func(o orders, _ *snapshot) wants {
			w := wants{windows: map[uint32]target{}}
			for space, ms := range groups {
				for _, m := range ms {
					assigned = append(assigned, m.pid)
					if err := o.assign(m.pid, space); err != nil {
						log.Printf("%s: assigning pid %d to space %d: %v", name, m.pid, space, err)
						w.unplaced = append(w.unplaced, m.wid)
						continue
					}
					w.windows[m.wid] = target{space: space}
				}
			}
			return w
		},
		end: func(o orders) {
			for _, pid := range assigned {
				if err := o.unassign(pid); err != nil {
					failures.fail(failf("%s: pid %d is left assigned to a space, where its later windows will open: %v", name, pid, err))
				}
			}
		}}
}

// framing is a window to be given a frame through Accessibility, on space
// when that is set.
type framing struct {
	wid   uint32
	pid   int
	frame layout.Rect
	space uint64
}

// resizeStep gives each window its frame and expects it there. A window
// Current already holds at its frame, on its space when one is set, is not
// framed: a window moved by a held switch may arrive before the step.
func resizeStep(name string, fs []framing) step {
	return step{name: name, issue: func(o orders, cur *snapshot) wants {
		w := wants{windows: map[uint32]target{}}
		for _, x := range fs {
			if lw, ok := cur.window(x.wid); ok && arrangement.SameFrame(lw.Frame, x.frame) &&
				(x.space == 0 || cur.winSpace[x.wid] == x.space) {
				continue
			}
			if err := o.setFrame(x.pid, x.wid, x.frame); err != nil {
				log.Printf("%s: framing window %d: %v", name, x.wid, err)
				w.unplaced = append(w.unplaced, x.wid)
				continue
			}
			f := x.frame
			w.windows[x.wid] = target{frame: &f, space: x.space}
		}
		return w
	}}
}

// heldMove is a window to be held across its display's switch to space to,
// or shown there when it is already on to, then given frame there.
type heldMove struct {
	wid     uint32
	pid     int
	to      uint64
	display string // the display whose order holds to
	frame   layout.Rect
}

// switched holds each display a restore switched, with the space it showed
// before its first switch.
type switched map[string]uint64

// note records that display, showing shown, is to be switched, unless it
// already was.
func (s switched) note(display string, shown uint64) {
	if _, ok := s[display]; !ok {
		s[display] = shown
	}
}

// steps move the window: when its display shows to, where the shortcut
// moves nothing, the display is first switched without animation to the
// window's space (view); the window is held while the display switches to
// to with its Desktop shortcut, confirmed by the display showing to, and
// released however that ends (hold); it is then framed while to is shown
// (resize). Every step is required. A window already on to is not held:
// its display is switched to to without animation (view) and the window
// framed there. A window on another display whose target an earlier switch
// has shown is moved by its frame (moveBy). A space with no Desktop
// shortcut fails the window without an order.
func (c heldMove) steps(cur *snapshot, sw switched) []step {
	at := cur.winSpace[c.wid]
	shown := cur.currentOf[c.display] == c.to
	resize := resizeStep("resize", []framing{{c.wid, c.pid, c.frame, c.to}})
	resize.required = true
	if shown && cur.displayOf(at) != c.display {
		return []step{resize}
	}
	if at == c.to {
		return []step{c.view(c.to, sw), resize}
	}
	n, ok := cur.desktop(c.to)
	if !ok {
		return []step{{name: "hold", required: true, issue: func(orders, *snapshot) wants {
			log.Printf("hold: window %d: space %d has no Desktop shortcut", c.wid, c.to)
			return wants{unplaced: []uint32{c.wid}}
		}}}
	}
	var steps []step
	if shown {
		steps = append(steps, c.view(at, sw))
	}
	var held bool
	return append(steps,
		step{name: "hold", required: true,
			issue: func(o orders, cur *snapshot) wants {
				sw.note(c.display, cur.currentOf[c.display])
				if err := o.hold(c.wid); err != nil {
					failures.fail(failf("restore: holding window %d: %v", c.wid, err))
					return wants{unplaced: []uint32{c.wid}}
				}
				held = true
				if err := o.desktop(n); err != nil {
					failures.fail(failf("restore: window %d not moved to space %d: %v", c.wid, c.to, err))
					return wants{unplaced: []uint32{c.wid}}
				}
				return wants{shows: map[string]uint64{c.display: c.to}}
			},
			end: func(o orders) {
				if !held {
					return
				}
				if err := o.release(c.wid); err != nil {
					failures.fail(failf("restore: window %d is left held, which blocks trackpad and Dock swipes: %v", c.wid, err))
				}
			}},
		resize)
}

// view switches the window's display to space without animation, a swipe
// per space, noting the display as switched.
func (c heldMove) view(space uint64, sw switched) step {
	return step{name: "view", repeat: true, required: true, issue: func(o orders, cur *snapshot) wants {
		sw.note(c.display, cur.currentOf[c.display])
		return stepTo(c.display, space, swipe)(o, cur)
	}}
}

// route is how one window reaches its target space and frame (DESIGN.md,
// Restore): held across its display's switch, or by up to three steps, each
// when set: staged by assigning its app to the space its target display
// shows, framed through Accessibility, and sent home by assigning its app to
// its target space.
type route struct {
	m     mover
	held  *heldMove
	stage uint64 // 0: not staged
	frame *framing
	home  uint64 // 0: not sent home
}

// route is window h.wid's route to h.to, framed there at h.frame when resize
// is set, each move the one moveBy names. A window whose display shows no
// space, or which is on the shown space and wants it, is framed in place. A
// window moved by assignment that needs a frame is first staged to the
// space its target display shows (Accessibility frames only shown windows),
// framed and sent home; its stage is itself by assignment, or by its frame
// from another display, and a window whose stage would be held is held
// across to its target instead, since a held window is framed there.
func (a appWindows) route(cur *snapshot, h heldMove, resize bool) route {
	r := route{m: mover{h.wid, h.pid}}
	at, shown := cur.winSpace[h.wid], cur.currentOf[h.display]
	framed := func(space uint64) *framing { return &framing{h.wid, h.pid, h.frame, space} }
	if resize && (shown == 0 || at == shown && h.to == shown) {
		r.frame = framed(0)
		return r
	}
	switch a.moveBy(cur, h.pid, h.wid, at, h.to) {
	case byFrame:
		r.frame = framed(h.to)
		return r
	case byHold:
		r.held = &h
		return r
	}
	if !resize {
		r.home = h.to
		return r
	}
	if at == shown {
		r.frame = framed(0)
	} else {
		switch a.moveBy(cur, h.pid, h.wid, at, shown) {
		case byAssign:
			r.stage, r.frame = shown, framed(0)
		case byFrame:
			r.frame = framed(shown)
		default:
			r.held = &h
			return r
		}
	}
	if h.to != shown {
		r.home = h.to
	}
	return r
}

// alone is the route's steps for its window by itself, each required, the
// frame step named frame.
func (r route) alone(cur *snapshot, sw switched) []step {
	if r.held != nil {
		return r.held.steps(cur, sw)
	}
	var steps []step
	add := func(s step) {
		s.required = true
		steps = append(steps, s)
	}
	if r.stage != 0 {
		add(moveStep("stage", map[uint64][]mover{r.stage: {r.m}}))
	}
	if r.frame != nil {
		add(resizeStep("frame", []framing{*r.frame}))
	}
	if r.home != 0 {
		add(moveStep("home", map[uint64][]mover{r.home: {r.m}}))
	}
	return steps
}

// plan turns the decisions into steps, each window by its route: the
// windows' stages, frames and homes are each one step, in that order. The
// windows to be moved by a hold are returned apart, as are the windows
// wanting fullscreen: each one's steps are planned from Current when its
// turn comes, as are the windows fullscreen now, which leave fullscreen
// first (exits).
func plan(req RestoreWanted) (steps []step, holds []heldMove, fullscreens, exits []arrangement.Decision) {
	cur := req.Current
	resolved := layout.ResolveSpaces(req.Spaces, cur.displays)
	displayOf := make(map[string]string, len(req.Spaces))
	for _, sp := range req.Spaces {
		displayOf[sp.UUID] = sp.DisplayUUID
	}
	home := make(map[uint64][]mover)
	stage := make(map[uint64][]mover)
	var resize []framing
	for _, d := range req.Decisions {
		if d.Seen.Fullscreen != "" {
			exits = append(exits, d)
			continue
		}
		if d.Want.Fullscreen != "" {
			fullscreens = append(fullscreens, d)
			continue
		}
		dest, ok := resolved[d.Want.Space]
		if !ok || !d.Resize && !d.Move {
			continue
		}
		h := heldMove{d.Seen.Binding, d.Seen.PID, dest, displayOf[d.Want.Space], d.Want.Frame}
		r := req.AppWindows.route(cur, h, d.Resize)
		if r.held != nil {
			holds = append(holds, *r.held)
			continue
		}
		if r.stage != 0 {
			stage[r.stage] = append(stage[r.stage], r.m)
		}
		if r.frame != nil {
			resize = append(resize, *r.frame)
		}
		if r.home != 0 {
			home[r.home] = append(home[r.home], r.m)
		}
	}
	if len(stage) > 0 {
		steps = append(steps, moveStep("stage", stage))
	}
	if len(resize) > 0 {
		steps = append(steps, resizeStep("resize", resize))
	}
	if len(home) > 0 {
		steps = append(steps, moveStep("home", home))
	}
	return steps, holds, fullscreens, exits
}

// fullscreenSteps take one window fullscreen on its target display: moved
// to the space the display shows when it is elsewhere (Chrome's
// Accessibility reaches only windows on a shown space) and given that
// display's visible frame, by its route there, since AXFullScreen set
// before the app has placed the window on the new display builds the
// transition on the old one; AXFullScreen set and confirmed by the window's attach to a
// fullscreen space on that display and the display's switch away from the
// shown space, then the display stepped back to that space. A window
// Current already reports at the visible frame is not framed. The move and
// the frame are required steps: either left unconfirmed ends the window's
// sequence there, with no AXFullScreen. A display showing no user space (an
// earlier window's return failed), or one Current holds no visible frame
// for, has nowhere to stage to: the window fails without an order.
func fullscreenSteps(cur *snapshot, d arrangement.Decision, aw appWindows, sw switched) []step {
	display, wid, pid := d.Want.Fullscreen, d.Seen.Binding, d.Seen.PID
	shown := cur.currentOf[display]
	unplaced := func(name string) []step {
		return []step{{name: name, issue: func(orders, *snapshot) wants {
			return wants{unplaced: []uint32{wid}}
		}}}
	}
	if _, user := cur.idToKey[shown]; !user {
		return unplaced("fullscreen")
	}
	var steps []step
	if at := cur.winSpace[wid]; at != shown {
		vis, ok := cur.visible(display)
		if !ok {
			return unplaced("frame")
		}
		steps = aw.route(cur, heldMove{wid, pid, shown, display, vis}, true).alone(cur, sw)
	}
	return append(steps,
		step{name: "fullscreen", issue: func(o orders, _ *snapshot) wants {
			if err := o.fullscreen(pid, wid); err != nil {
				log.Printf("making window %d fullscreen: %v", wid, err)
				return wants{unplaced: []uint32{wid}}
			}
			return wants{windows: map[uint32]target{wid: {fullscreen: display}}, leaves: map[string]uint64{display: shown}}
		}},
		step{name: "return", issue: stepTo(display, shown, slide), repeat: true})
}

// exitSteps take a fullscreen window out of fullscreen: its display is
// stepped to the fullscreen space, since an app lists a fullscreen window
// for Accessibility only while its space is shown, AXFullScreen is cleared,
// and the window's attach to a user space and the display's switch away from
// the fullscreen space confirm it. Both steps are required. The caller steps
// the display back after the window's target steps, or after a failed show
// or exit, so the window stays reachable meanwhile; it does not when the
// display showed the fullscreen space itself, which the exit destroys, or
// when the restore was cancelled. A window whose fullscreen space Current does
// not know fails without an order.
func exitSteps(cur *snapshot, d arrangement.Decision) []step {
	wid, pid := d.Seen.Binding, d.Seen.PID
	display := cur.fsWindow[wid]
	fs, known := cur.fsSpaceOf[wid]
	if !known || indexOf(cur.order[display], fs) < 0 {
		return []step{{name: "exit", issue: func(orders, *snapshot) wants {
			return wants{unplaced: []uint32{wid}}
		}}}
	}
	return []step{
		{name: "show", issue: stepTo(display, fs, slide), repeat: true, required: true},
		{name: "exit", required: true, issue: func(o orders, _ *snapshot) wants {
			if err := o.exitFullscreen(pid, wid); err != nil {
				log.Printf("taking window %d out of fullscreen: %v", wid, err)
				return wants{unplaced: []uint32{wid}}
			}
			return wants{windows: map[uint32]target{wid: {exited: true}}, leaves: map[string]uint64{display: fs}}
		}},
	}
}

// stepper steps a display one space along its order: slide with Ctrl+Arrow
// and the native slide, swipe with no animation.
type stepper func(o orders, display string, right bool) error

func slide(o orders, display string, right bool) error { return o.switchSpace(display, right) }
func swipe(o orders, display string, right bool) error { return o.swipe(display, right) }

// stepTo steps display one space toward to by step and expects the display
// to show the next space along its order. Nothing is ordered once the
// display shows to; when either space is not in its order the display fails
// unswitched.
// Ctrl+Arrow and the swipe act on the display under the pointer, so each
// step is posted with the pointer on display; the first, posted at the
// attach, switches, and a window staged onto a display's shown space goes
// fullscreen there.
func stepTo(display string, to uint64, step stepper) func(o orders, cur *snapshot) wants {
	return func(o orders, cur *snapshot) wants {
		at := cur.currentOf[display]
		if at == to {
			return wants{}
		}
		order := cur.order[display]
		from, dest := indexOf(order, at), indexOf(order, to)
		if from < 0 || dest < 0 {
			log.Printf("stepping display %.8s toward space %d: space %d or %d not in its order", display, to, at, to)
			return wants{unswitched: []string{display}}
		}
		right, next := dest > from, from-1
		if right {
			next = from + 1
		}
		if err := step(o, display, right); err != nil {
			log.Printf("stepping display %.8s toward space %d: %v", display, to, err)
			return wants{unswitched: []string{display}}
		}
		return wants{shows: map[string]uint64{display: order[next]}}
	}
}

func indexOf(ids []uint64, id uint64) int {
	for i, x := range ids {
		if x == id {
			return i
		}
	}
	return -1
}

// restore carries out one request: the apps to be shown are shown first,
// since a window's steps may need its app shown, then the windows' steps;
// then each display the restore switched is switched back without
// animation, the app that was in front is brought back to the front, and
// the apps to be hidden are hidden last. A cancelled restore does none of
// the last three.
func (p *restorer) restore(ctx context.Context, req RestoreWanted) {
	p.cur = req.Current
	steps, holds, fullscreens, exits := plan(req)
	var show, hide []arrangement.AppDecision
	for _, d := range req.Apps {
		if d.Want {
			hide = append(hide, d)
		} else {
			show = append(show, d)
		}
	}
	p.b.Publish(RestoreStarted{Stamp: event.Now(), Windows: len(req.Decisions)})
	front := p.frontApp()
	sw := switched{}
	var rep RestoreEnded
	if len(show) > 0 {
		p.runSteps(ctx, []step{appStep("show", show)}, &rep)
	}
	if !rep.Cancelled {
		p.runSteps(ctx, steps, &rep)
	}
	p.moveHeld(ctx, holds, sw, &rep)
	for _, d := range exits {
		if rep.Cancelled || (len(rep.Steps) > 0 && p.cancelledBeforeOrder(ctx)) {
			rep.Cancelled = true
			break
		}
		display := p.cur.fsWindow[d.Seen.Binding]
		shown := p.cur.currentOf[display]
		_, user := p.cur.idToKey[shown]
		// After a failed show or exit the window stays where it is, but the
		// display is still stepped back off the fullscreen space. A display
		// that showed the window's fullscreen space has nothing to return to.
		if p.runSteps(ctx, exitSteps(p.cur, d), &rep) {
			if d.Want.Fullscreen != "" {
				p.runSteps(ctx, fullscreenSteps(p.cur, d, req.AppWindows, sw), &rep)
			} else {
				// The window has left fullscreen: plan it as the window it now is.
				d.Seen.Fullscreen = ""
				placed, held, _, _ := plan(RestoreWanted{Arr: req.Arr, Current: p.cur, Spaces: req.Spaces, Decisions: []arrangement.Decision{d}, AppWindows: req.AppWindows})
				p.runSteps(ctx, placed, &rep)
				p.moveHeld(ctx, held, sw, &rep)
			}
		}
		if user && !rep.Cancelled {
			p.runSteps(ctx, []step{{name: "return", issue: stepTo(display, shown, slide), repeat: true}}, &rep)
		}
	}
	for _, d := range fullscreens {
		if rep.Cancelled || (len(rep.Steps) > 0 && p.cancelledBeforeOrder(ctx)) {
			rep.Cancelled = true
			break
		}
		p.runSteps(ctx, fullscreenSteps(p.cur, d, req.AppWindows, sw), &rep)
	}
	p.switchBack(ctx, sw, &rep)
	if !rep.Cancelled {
		p.bringToFront(front)
	}
	if len(hide) > 0 && !rep.Cancelled {
		p.runSteps(ctx, []step{appStep("hide", hide)}, &rep)
	}
	rep.Stamp = event.Now()
	log.Print(rep.String())
	p.b.Publish(rep)
}

// moveHeld runs each held move's steps in turn, planned from Current when its turn
// comes, until the restore is cancelled.
func (p *restorer) moveHeld(ctx context.Context, holds []heldMove, sw switched, rep *RestoreEnded) {
	for _, c := range holds {
		if rep.Cancelled || (len(rep.Steps) > 0 && p.cancelledBeforeOrder(ctx)) {
			rep.Cancelled = true
			return
		}
		p.runSteps(ctx, c.steps(p.cur, sw), rep)
	}
}

// switchBack switches each display the restore switched back to the space
// it showed, without animation, unless the restore was cancelled. A switch
// back left unconfirmed is a failure, and the display is left where it is.
func (p *restorer) switchBack(ctx context.Context, sw switched, rep *RestoreEnded) {
	displays := make([]string, 0, len(sw))
	for d := range sw {
		displays = append(displays, d)
	}
	sort.Strings(displays)
	for _, d := range displays {
		if rep.Cancelled {
			return
		}
		to := sw[d]
		if !p.runSteps(ctx, []step{{name: "back", issue: stepTo(d, to, swipe), repeat: true}}, rep) && !rep.Cancelled {
			failures.fail(failf("restore: display %.8s not switched back to space %d; it is left on space %d", d, to, p.cur.currentOf[d]))
		}
	}
}

// frontApp is the pid of the app in front, 0 when none is.
func (p *restorer) frontApp() int {
	var pid int
	p.onMain(func() { pid = p.o.frontApp() })
	return pid
}

// bringToFront activates the app running as pid when another is in front.
func (p *restorer) bringToFront(pid int) {
	if pid == 0 || p.frontApp() == pid {
		return
	}
	var err error
	p.onMain(func() { err = p.o.activate(pid) })
	if err != nil {
		failures.fail(failf("restore: bringing pid %d back to the front: %v", pid, err))
	}
}

// runSteps issues each step and waits for it, recording it in rep; a
// repeating step stops at the first wait that does not confirm everything.
// Before each order but the restore's first, shutdown or a queued display
// run cancels the restore (cancelledBeforeOrder). It reports whether the
// sequence completed: every step ran and the last left no window or app
// unconfirmed and no display unswitched, a repeating step that ends by
// ordering nothing counting as complete. A sequence stopped at a required
// step or cancelled is not complete.
func (p *restorer) runSteps(ctx context.Context, steps []step, rep *RestoreEnded) bool {
	complete := true
	for _, s := range steps {
		for {
			if len(rep.Steps) > 0 && p.cancelledBeforeOrder(ctx) {
				rep.Cancelled = true
				return false
			}
			var want wants
			p.onMain(func() { want = s.issue(p.o, p.cur) })
			if s.repeat && want.empty() {
				complete = true
				break
			}
			res := p.await(ctx, s.name, want, rep)
			if s.end != nil {
				p.onMain(func() { s.end(p.o) })
			}
			rep.Steps = append(rep.Steps, res)
			failed := len(res.Unconfirmed)+len(res.Unswitched)+len(res.UnconfirmedApps) > 0
			complete = !failed
			if rep.Cancelled || (s.required && failed) {
				return false
			}
			if !s.repeat || res.Confirmed == 0 || failed {
				break
			}
		}
	}
	return complete
}

// await waits until the screen's events confirm everything the step wants,
// the deadline passes, or shutdown or a display run cancels the restore. Current
// keeps the restorer's copy fresh meanwhile.
func (p *restorer) await(ctx context.Context, name string, want wants, rep *RestoreEnded) RestoreStep {
	res := RestoreStep{Name: name}
	t0 := time.Now()
	deadline := time.After(p.deadline)
wait:
	for want.pending() {
		select {
		case <-ctx.Done():
			rep.Cancelled = true
			break wait
		case <-deadline:
			break wait
		case e, ok := <-p.sub.C():
			if !ok {
				rep.Cancelled = true
				break wait
			}
			switch e := e.(type) {
			case CurrentChanged:
				p.cur = e.Current
			case RestoreWanted:
				log.Print("restore: a restore request arrived mid-restore; dropped")
			case DisplayBurstBegan:
				rep.Cancelled = true
				break wait
			default:
				if want.confirm(e) {
					res.Confirmed++
				}
			}
		}
	}
	res.Took = time.Since(t0)
	res.Unconfirmed = append(res.Unconfirmed, want.unplaced...)
	for wid := range want.windows {
		res.Unconfirmed = append(res.Unconfirmed, wid)
	}
	sort.Slice(res.Unconfirmed, func(i, j int) bool { return res.Unconfirmed[i] < res.Unconfirmed[j] })
	res.Unswitched = append(res.Unswitched, want.unswitched...)
	for d := range want.shows {
		res.Unswitched = append(res.Unswitched, d)
	}
	for d := range want.leaves {
		res.Unswitched = append(res.Unswitched, d)
	}
	sort.Strings(res.Unswitched)
	res.UnconfirmedApps = append(res.UnconfirmedApps, want.unordered...)
	for pid := range want.apps {
		res.UnconfirmedApps = append(res.UnconfirmedApps, pid)
	}
	sort.Ints(res.UnconfirmedApps)
	return res
}

// cancelledBeforeOrder reports whether shutdown or a queued display run
// stops the restore before its next order. Queued WindowChanged, SpaceShown
// and AppChanged events precede the order and cannot confirm it, so they are
// discarded; queued Current is kept.
func (p *restorer) cancelledBeforeOrder(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	for {
		select {
		case e, ok := <-p.sub.C():
			if !ok {
				return true
			}
			switch e := e.(type) {
			case CurrentChanged:
				p.cur = e.Current
			case DisplayBurstBegan:
				return true
			case RestoreWanted:
				log.Print("restore: a restore request arrived mid-restore; dropped")
			}
		default:
			return false
		}
	}
}
