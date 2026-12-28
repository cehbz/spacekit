package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/event"
	"github.com/cehbz/spacekit/internal/layout"
	"github.com/cehbz/spacekit/internal/skylight"
	"github.com/cehbz/spacekit/internal/sysevents"
)

// reader is the screen's view of the window server; liveReader is the real
// one and tests script their own.
type reader interface {
	readAll() (*snapshot, error)
	window(wid uint32) (layout.LiveWindow, []uint64, error)
	spaceList() ([]skylight.Display, error)
	visibleFrame(uuid string) (layout.Rect, error)
	// axList is an app's Accessibility list: each window it lists, with its
	// subrole. errAXUntrusted: the agent has no Accessibility grant.
	axList(pid int) (map[uint32]string, error)
	// appHidden is a running app's hidden state, read at its launch.
	appHidden(pid int) (bool, error)
	// watchTitles asks a running app to report its windows' title changes
	// (event.AppTitleChanged).
	watchTitles(pid int) error
	// orderedIn reports whether the window server has a window ordered in; a
	// minimized or closed window is ordered out while it stays listed.
	orderedIn(wid uint32) (bool, error)
	// titles is the window server's titles of the windows given, in one read;
	// a window its list omits is left out.
	titles(wids []uint32) (map[uint32]string, error)
	// screenRecording reports whether the agent has the Screen Recording
	// grant, without which every title reads empty.
	screenRecording() bool
	// sessionLocked reports whether the login session is locked, read at the
	// screen's start.
	sessionLocked() bool
}

// errAXUntrusted is an Accessibility list read without the Accessibility
// grant (AXIsProcessTrusted false).
var errAXUntrusted = skylight.ErrAXUntrusted

// axStandardWindow is the subrole an app gives a standard window.
const axStandardWindow = "AXStandardWindow"

type liveReader struct{}

func (liveReader) readAll() (*snapshot, error)                            { return readAll() }
func (liveReader) window(wid uint32) (layout.LiveWindow, []uint64, error) { return readWindow(wid) }
func (liveReader) spaceList() ([]skylight.Display, error)                 { return skylight.ManagedDisplaySpaces() }
func (liveReader) visibleFrame(uuid string) (layout.Rect, error)          { return liveVisibleFrame(uuid) }
func (liveReader) axList(pid int) (map[uint32]string, error)              { return skylight.WindowSubroles(pid) }
func (liveReader) appHidden(pid int) (bool, error)                        { return skylight.AppHidden(pid) }
func (liveReader) watchTitles(pid int) error                              { return sysevents.WatchTitles(pid) }
func (liveReader) orderedIn(wid uint32) (bool, error)                     { return skylight.WindowOrderedIn(wid) }
func (liveReader) titles(wids []uint32) (map[uint32]string, error) {
	return skylight.WindowTitles(wids)
}
func (liveReader) screenRecording() bool { return skylight.ScreenRecordingGranted() }
func (liveReader) sessionLocked() bool   { return skylight.SessionLocked() }

// screen keeps Current from the window server's events and the system's app
// notifications, and publishes it by value after every change. It owns the
// per-window request set, kept at every placeable window it knows. The tick
// validates Current against a read of the screen.
type screen struct {
	b                        *bus.Bus
	sub                      *bus.Subscription
	r                        reader
	onMain                   func(func())
	send                     func([]uint32) error
	pic                      *snapshot
	set                      watched
	pending                  map[uint32]*layout.LiveWindow // last validation's differences: the window as read, nil when gone
	pendingSpace             map[uint32]uint64
	pendingGone              map[uint32]bool              // listed windows the last validation's read did not list
	pendingApps              map[int]*arrangement.AppSeen // last validation's differing running apps, by pid: the app as read, nil when gone
	lastTitle                map[uint32]string            // each window's title at its latest read
	unsettled                map[uint32]bool              // windows whose own events have not settled
	axLost                   bool                         // the latest Accessibility list was read without the grant
	axFailed                 map[int]bool                 // apps whose Accessibility lists failed since they last listed, by pid
	titleTried               map[int]bool                 // apps whose title changes the screen asked to watch, by pid
	titlesLost               bool                         // the latest look found no Screen Recording grant
	locked                   bool                         // the login session is locked
	overview                 bool                         // Mission Control or Exposé is showing
	sendFailing, overflowing bool
}

// newScreen subscribes at once; run takes the seed read.
func newScreen(b *bus.Bus, r reader, onMain func(func())) *screen {
	return &screen{b: b, r: r, onMain: onMain, send: skylight.RequestWindowNotifications, axFailed: map[int]bool{},
		titleTried: map[int]bool{}, unsettled: map[uint32]bool{},
		sub: b.Subscribe("screen", event.WindowAttached{}, event.WindowDetached{}, event.WindowMoved{}, event.WindowResized{}, event.WindowShown{},
			event.WindowDestroyed{}, event.SpaceCreated{}, event.SpaceDestroyed{}, event.SpaceSwitched{}, event.DisplayReconfigured{},
			event.AppLaunched{}, event.AppHidden{}, event.AppShown{}, event.AppTerminated{}, event.AppTitleChanged{},
			event.SessionLocked{}, event.SessionUnlocked{}, event.OverviewShown{}, event.OverviewEnded{},
			WindowQuiet{}, DisplayQuiet{}, Tick{})}
}

func (s *screen) run(ctx context.Context) {
	defer s.sub.Close()
	s.onMain(func() { s.locked = s.r.sessionLocked() })
	s.seed()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-s.sub.C():
			if !ok {
				return
			}
			s.handle(e)
		}
	}
}

func (s *screen) handle(e event.Event) {
	switch e.(type) { // taken before the seed read too
	case event.SessionLocked:
		s.locked = true
	case event.SessionUnlocked:
		s.locked = false
	case event.OverviewShown:
		s.overview = true
	case event.OverviewEnded:
		s.overview = false
	}
	if s.pic == nil { // not started: the seed read failed or was deferred
		if _, ok := e.(Tick); ok {
			s.seed()
		}
		return
	}
	switch e := e.(type) {
	case Tick:
		s.validate(event.Name(e))
	case event.SpaceCreated, event.SpaceDestroyed, event.SpaceSwitched, event.DisplayReconfigured:
		s.readSpaces()
	case event.WindowAttached:
		s.readOne(e.Window)
	case event.WindowMoved:
		s.readOne(e.Window)
	case event.WindowResized:
		s.readOne(e.Window)
	case event.WindowShown:
		if _, held := s.pic.window(e.Window); held && s.pic.settledKind(e.Window) == kindUnknown {
			s.readOne(e.Window)
		}
	case WindowQuiet:
		delete(s.unsettled, e.Window)
		s.ask(func(w layout.LiveWindow) bool { return w.ID == e.Window })
	case DisplayQuiet:
		// The settler drops the window runs a display change cuts short.
		cut := s.unsettled
		s.unsettled = map[uint32]bool{}
		s.ask(func(w layout.LiveWindow) bool { return cut[w.ID] })
	case event.SessionUnlocked, event.OverviewEnded:
		s.ask(anyWindow)
	case event.AppTitleChanged:
		s.readAppTitles(e.PID)
	case event.WindowDetached:
		sp, placed := s.pic.winSpace[e.Window]
		d, fs := s.pic.fsWindow[e.Window]
		if (placed && sp == e.Space) || (fs && s.pic.fsSpace[e.Space] == d) {
			s.transit(e.Window)
		}
	case event.WindowDestroyed:
		s.remove(e.Window, false)
		delete(s.pic.kinds, e.Window)
	case event.AppLaunched:
		s.launched(e.RunningApp)
	case event.AppHidden:
		s.hide(e.RunningApp, true)
	case event.AppShown:
		s.hide(e.RunningApp, false)
		s.ask(func(w layout.LiveWindow) bool { return w.OwnerPID == e.PID })
	case event.AppTerminated:
		s.terminated(e.RunningApp)
	}
}

// launched adds a running app to Current with its hidden state read from the
// app, and publishes its arrival: an app can launch hidden. One gone by the
// read is logged and left out; its termination follows.
func (s *screen) launched(a arrangement.RunningApp) {
	var hidden bool
	var err error
	s.onMain(func() { hidden, err = s.r.appHidden(a.PID) })
	if err != nil {
		log.Printf("screen: %s (pid %d) launched: hidden state unread: %v", a.Name, a.PID, err)
		return
	}
	s.setApp(arrangement.AppSeen{RunningApp: a, Hidden: hidden})
}

// hide takes a running app's hide or show into Current. A running app
// Current does not hold is left to validation, which adds it.
func (s *screen) hide(a arrangement.RunningApp, hidden bool) {
	held, ok := s.pic.apps[a.PID]
	if !ok || held.Hidden == hidden {
		return
	}
	held.Hidden = hidden
	s.setApp(held)
}

// setApp holds running app a in Current as given, and publishes Current,
// then a's AppChanged: its arrival or its change of hidden state. A running
// app Current already holds as given publishes nothing.
func (s *screen) setApp(a arrangement.AppSeen) {
	if held, ok := s.pic.apps[a.PID]; ok && held == a {
		return
	}
	if s.pic.apps == nil {
		s.pic.apps = map[int]arrangement.AppSeen{}
	}
	s.pic.apps[a.PID] = a
	s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
	s.b.Publish(AppChanged{Stamp: event.Now(), AppSeen: a})
}

// terminated drops a running app from Current; one Current does not hold
// changes nothing.
func (s *screen) terminated(a arrangement.RunningApp) {
	delete(s.titleTried, a.PID) // its watch ends with it
	if _, ok := s.pic.apps[a.PID]; !ok {
		return
	}
	delete(s.pic.apps, a.PID)
	s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
}

// readOne reads one window and places it in Current. The window list omits a
// window for up to 200 ms after an attach, so a held window it omits keeps
// its listing and takes the read's space and frame; one Current does not hold
// is not placed and leaves all. A held window read on no known space is in
// transit. A window that is not placeable is removed. A read the window list
// answered is a read of the window's title, unless the Screen Recording grant
// is missing.
func (s *screen) readOne(wid uint32) {
	var w layout.LiveWindow
	var spaces []uint64
	var err error
	s.onMain(func() { w, spaces, err = s.r.window(wid) })
	held, isHeld := s.pic.window(wid)
	titleRead := err == nil && (w.Title != "" || s.titlesGranted())
	if err == nil && !titleRead {
		w.Title = held.Title
	}
	switch {
	case errors.Is(err, skylight.ErrNotListed) && isHeld:
		if w.ID == wid { // the bounds read
			held.Frame = w.Frame
		}
		w = held
	case err != nil:
		s.remove(wid, !errors.Is(err, skylight.ErrNotListed))
		return
	}
	var user []uint64
	fsDisplay := ""
	var fsID uint64
	for _, id := range spaces {
		if _, ok := s.pic.idToKey[id]; ok {
			user = append(user, id)
		} else if d, ok := s.pic.fsSpace[id]; ok {
			fsDisplay, fsID = d, id
		}
	}
	switch {
	case len(user) == 1:
		delete(s.pic.fsWindow, wid)
		delete(s.pic.fsSpaceOf, wid)
		s.pic.winSpace[wid] = user[0]
	case len(user) == 0 && fsDisplay != "":
		delete(s.pic.winSpace, wid)
		s.pic.fsWindow[wid] = fsDisplay
		s.pic.fsSpaceOf[wid] = fsID
	case len(user) == 0 && isHeld:
		s.transit(wid)
		return
	default:
		s.remove(wid, true)
		return
	}
	if titleRead {
		s.readTitle(wid, w.Title)
	}
	replaced := false
	for i := range s.pic.windows {
		if s.pic.windows[i].ID == wid {
			s.pic.windows[i] = w
			replaced = true
		}
	}
	if !replaced {
		s.pic.windows = append(s.pic.windows, w)
		listed := false
		for _, a := range s.pic.all {
			listed = listed || a.ID == wid
		}
		if !listed {
			s.pic.all = append(s.pic.all, layout.ListedWindow{ID: wid, OwnerName: w.OwnerName, Title: w.Title})
		}
		s.request()
	}
	s.publish(WindowChanged{Stamp: event.Now(), Window: wid, Space: s.pic.winSpace[wid], Fullscreen: s.pic.fsWindow[wid], Frame: w.Frame})
}

// transit takes a held window off its space between a detach and the attach
// that follows: it stays in Current, on no space, so no reconciliation sees it. A
// window already in transit is left as it is.
func (s *screen) transit(wid uint32) {
	_, placed := s.pic.winSpace[wid]
	_, fs := s.pic.fsWindow[wid]
	if !placed && !fs {
		return
	}
	delete(s.pic.winSpace, wid)
	delete(s.pic.fsWindow, wid)
	delete(s.pic.fsSpaceOf, wid)
	w, _ := s.pic.window(wid)
	s.publish(WindowChanged{Stamp: event.Now(), Window: wid, Frame: w.Frame})
}

// remove drops a window from Current: on a destroy, on a read that finds it
// not placeable, and when two validations read it gone. A read that finds a
// held window unlisted does not remove it: the list omits a window around an
// attach. A window the window server still lists stays in all, the whole
// window list; one it no longer lists leaves all even if Current never held it.
func (s *screen) remove(wid uint32, listed bool) {
	_, inCurrent := s.pic.window(wid)
	if !listed {
		for i := range s.pic.all {
			if s.pic.all[i].ID == wid {
				s.pic.all = append(s.pic.all[:i], s.pic.all[i+1:]...)
				break
			}
		}
	}
	if !inCurrent {
		return
	}
	delete(s.pic.winSpace, wid)
	delete(s.pic.fsWindow, wid)
	delete(s.pic.fsSpaceOf, wid)
	delete(s.pic.settled, wid)
	delete(s.lastTitle, wid)
	if !listed {
		delete(s.pic.kinds, wid)
	}
	for i := range s.pic.windows {
		if s.pic.windows[i].ID == wid {
			s.pic.windows = append(s.pic.windows[:i], s.pic.windows[i+1:]...)
			break
		}
	}
	s.request()
	s.publish(WindowChanged{Stamp: event.Now(), Window: wid, Gone: true})
}

// readSpaces rebuilds the space list in Current and publishes it, then a
// SpaceShown for each display that now shows another space.
func (s *screen) readSpaces() {
	before := s.pic.currentOf
	var displays []skylight.Display
	var err error
	s.onMain(func() {
		displays, err = s.r.spaceList()
		if err == nil {
			s.pic.setSpaces(displays)
			s.pic.fillVisible(s.r.visibleFrame)
		}
	})
	if err != nil {
		failures.fail(failf("screen: reading spaces failed: %v", err))
		return
	}
	s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
	disps := make([]string, 0, len(s.pic.currentOf))
	for d := range s.pic.currentOf {
		disps = append(disps, d)
	}
	sort.Strings(disps)
	shown := map[uint64]bool{}
	for _, d := range disps {
		if sp := s.pic.currentOf[d]; sp != before[d] {
			s.b.Publish(SpaceShown{Stamp: event.Now(), Display: d, Space: sp})
			shown[sp] = true
		}
	}
	s.ask(func(w layout.LiveWindow) bool {
		sp, placed := s.pic.spaceOf(w.ID)
		return placed && shown[sp]
	})
}

// publish emits Current, as a fresh copy, and then the change. Bus delivery
// is FIFO per subscriber, so whatever a consumer publishes in reaction to the
// change (the restorer's RestoreEnded) reaches the model after the Current it
// describes.
func (s *screen) publish(c WindowChanged) {
	if c.Gone {
		delete(s.unsettled, c.Window)
	} else {
		s.unsettled[c.Window] = true
	}
	s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
	s.b.Publish(c)
}

// seed takes the one read Current starts from. It is retried on the tick
// while it fails or while the overview shows thumbnails, whose frames are not
// the windows'.
func (s *screen) seed() {
	var fresh *snapshot
	var err error
	s.onMain(func() { fresh, err = s.r.readAll() })
	if err != nil {
		failures.fail(failf("screen (startup): read failed: %v", err))
		return
	}
	if layout.OverviewOpen(fresh.all) {
		log.Printf("screen (startup): overview open, seed deferred")
		return
	}
	s.pic = fresh
	s.pic.settled = map[uint32]string{}
	s.pic.kinds = map[uint32]windowKind{}
	s.lastTitle = map[uint32]string{}
	s.request()
	s.titlesGranted()
	settled := s.settleKinds(anyWindow)
	s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
	s.kindsSettled(settled)
}

// validate compares a read of the screen with Current. Every difference is
// logged and published, the measure of how well the events keep Current.
// Current is not replaced: a difference is adopted only when the previous
// validation reported the same one for that window, so a read taken while
// the screen is in motion (a space slide) changes nothing, and a missed
// event is caught one validation late. A failed read, or one taken while the
// overview shows thumbnails, compares nothing and leaves the previous
// validation's differences standing, so consecutive validations span it.
// A window read on a space Current does not know waits for the space event.
// A compared read is a read of the title of every window Current holds,
// unless the Screen Recording grant is missing.
// The read also corrects whether the overview is showing, and finding a missed
// end asks about the windows of unknown kind.
func (s *screen) validate(cause string) {
	var fresh *snapshot
	var err error
	s.onMain(func() { fresh, err = s.r.readAll() })
	if err != nil {
		failures.fail(failf("validate (%s): read failed: %v", cause, err))
		return
	}
	missedEnd := s.overview
	s.overview = layout.OverviewOpen(fresh.all)
	missedEnd = missedEnd && !s.overview
	if s.overview {
		log.Printf("validate (%s): overview open, nothing compared", cause)
		return
	}
	granted := s.titlesGranted()
	next := map[uint32]*layout.LiveWindow{}
	nextSpace := map[uint32]uint64{}
	var adopt []difference
	for _, d := range differences(s.pic, fresh) {
		log.Printf("validate (%s): %s", cause, d.text)
		s.b.Publish(Difference{Stamp: event.Now(), Text: d.text})
		if d.window == 0 {
			continue // spaces follow space events; a difference there is only reported
		}
		w, placed := fresh.window(d.window)
		if held, ok := s.pic.window(d.window); ok && !granted {
			w.Title = held.Title
		}
		if placed {
			next[d.window] = &w
			nextSpace[d.window] = fresh.winSpace[d.window]
		} else {
			next[d.window] = nil
		}
		prev, seen := s.pending[d.window]
		switch {
		case !seen:
		case prev == nil && !placed:
			adopt = append(adopt, d)
		case prev != nil && placed && s.pendingSpace[d.window] == fresh.winSpace[d.window] && arrangement.SameFrame(prev.Frame, w.Frame) &&
			s.knownSpace(d.window, fresh):
			adopt = append(adopt, d)
		}
	}
	s.pending, s.pendingSpace = next, nextSpace
	for _, d := range adopt {
		log.Printf("validate (%s): adopted %s", cause, d.text)
		if w := next[d.window]; w != nil {
			s.place(*w, nextSpace[d.window], fresh)
		} else {
			s.remove(d.window, fresh.lists(d.window))
		}
		delete(s.pending, d.window)
	}
	s.validateApps(cause, fresh)
	if granted && s.readTitles(fresh) {
		s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
	}
	s.unlist(cause, fresh)
	if missedEnd {
		s.ask(anyWindow)
	}
}

// validateApps compares the running apps fresh, a full read, lists with
// those Current holds: a running app Current lacks, one it holds that the
// read no longer lists, and a hidden state that differs. Each difference is
// logged and published, and taken into Current only when the previous
// validation reported the same one for that process (DESIGN.md, Current).
func (s *screen) validateApps(cause string, fresh *snapshot) {
	pids := make([]int, 0, len(fresh.apps)+len(s.pic.apps))
	for pid := range fresh.apps {
		pids = append(pids, pid)
	}
	for pid := range s.pic.apps {
		if _, listed := fresh.apps[pid]; !listed {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	next := map[int]*arrangement.AppSeen{}
	var adopt []int
	for _, pid := range pids {
		held, isHeld := s.pic.apps[pid]
		read, listed := fresh.apps[pid]
		var text string
		switch {
		case !isHeld:
			text = fmt.Sprintf("missed running app %d %s, %s", pid, read.Name, hiddenWord(read.Hidden))
		case !listed:
			text = fmt.Sprintf("kept running app %d %s that is gone", pid, held.Name)
		case held.Hidden != read.Hidden:
			text = fmt.Sprintf("running app %d %s %s, had %s", pid, read.Name, hiddenWord(read.Hidden), hiddenWord(held.Hidden))
		default:
			continue
		}
		log.Printf("validate (%s): %s", cause, text)
		s.b.Publish(Difference{Stamp: event.Now(), Text: text})
		if listed {
			next[pid] = &read
		} else {
			next[pid] = nil
		}
		if prev, seen := s.pendingApps[pid]; seen && sameRead(prev, next[pid]) {
			adopt = append(adopt, pid)
		}
	}
	s.pendingApps = next
	for _, pid := range adopt {
		a := next[pid]
		log.Printf("validate (%s): adopted running app %d", cause, pid)
		delete(s.pendingApps, pid)
		if a != nil {
			s.setApp(*a)
		} else {
			s.terminated(s.pic.apps[pid].RunningApp)
		}
	}
}

// sameRead reports whether two validations read a running app alike: both
// found it gone, or both read it with the same identity and hidden state.
func sameRead(a, b *arrangement.AppSeen) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// hiddenWord is a hidden state as the logs show it.
func hiddenWord(hidden bool) string {
	if hidden {
		return "hidden"
	}
	return "shown"
}

// readTitle takes a read of a window's title: the title settles once two
// consecutive reads agree on it, and a read that disagrees leaves the
// settled one. It reports whether the settled title changed.
func (s *screen) readTitle(wid uint32, title string) bool {
	prev, read := s.lastTitle[wid]
	s.lastTitle[wid] = title
	if !read || prev != title || title == "" || s.pic.settled[wid] == title {
		return false
	}
	s.pic.settled[wid] = title
	return true
}

// readTitles takes fresh, a full read, as a read of the title of every
// window Current holds: Current takes the title as read. It reports whether
// a title changed or settled, for the caller to publish Current.
func (s *screen) readTitles(fresh *snapshot) bool {
	changed := false
	for i := range s.pic.windows {
		w := &s.pic.windows[i]
		if f, ok := fresh.window(w.ID); ok {
			changed = s.readTitle(w.ID, f.Title) || w.Title != f.Title || changed
			w.Title = f.Title
		}
	}
	return changed
}

// titlesGranted reports whether the Screen Recording grant is there, without
// which titles are unread. The look is slow: a read following an event takes
// it only for an empty title. A missing grant is a failure,
// reported once each time it is found missing.
func (s *screen) titlesGranted() bool {
	var granted bool
	s.onMain(func() { granted = s.r.screenRecording() })
	switch {
	case !granted && !s.titlesLost:
		failures.fail(failf(`screen: no Screen Recording grant, so titles are unread. Run: open "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture", turn on spacekeeper, then run: launchctl kickstart -k gui/%d/bz.ceh.spacekeeper`, os.Getuid()))
	case granted && s.titlesLost:
		log.Printf("screen: Screen Recording grant back")
	}
	s.titlesLost = !granted
	return granted
}

// readAppTitles reads the titles of app pid's windows in Current from the
// window server in one read, and publishes each window whose title differs. A
// title that only settles publishes Current alone.
func (s *screen) readAppTitles(pid int) {
	var wids []uint32
	for _, w := range s.pic.windows {
		if w.OwnerPID == pid {
			wids = append(wids, w.ID)
		}
	}
	if len(wids) == 0 {
		return
	}
	var titles map[uint32]string
	var err error
	s.onMain(func() { titles, err = s.r.titles(wids) })
	if err != nil {
		failures.fail(failf("screen: reading titles of pid %d failed: %v", pid, err))
		return
	}
	for _, title := range titles {
		if title == "" {
			if !s.titlesGranted() {
				return
			}
			break
		}
	}
	settled := false
	var changed []layout.LiveWindow
	for i := range s.pic.windows {
		w := &s.pic.windows[i]
		title, read := titles[w.ID]
		if !read {
			continue
		}
		settled = s.readTitle(w.ID, title) || settled
		if w.Title != title {
			w.Title = title
			changed = append(changed, *w)
		}
	}
	if settled && len(changed) == 0 {
		s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
	}
	for _, w := range changed {
		s.publish(WindowChanged{Stamp: event.Now(), Window: w.ID, Space: s.pic.winSpace[w.ID], Fullscreen: s.pic.fsWindow[w.ID], Frame: w.Frame})
	}
}

func anyWindow(layout.LiveWindow) bool { return true }

// ask settles the kinds of the windows which picks and publishes Current and
// a KindSettled for each that settled.
func (s *screen) ask(which func(layout.LiveWindow) bool) {
	settled := s.settleKinds(which)
	if len(settled) == 0 {
		return
	}
	s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
	s.kindsSettled(settled)
}

// settleKinds asks the apps of the windows which picks for their
// Accessibility lists, each app once, and settles the kind of each window an
// answer is conclusive for (DESIGN.md, Current). It returns those windows.
func (s *screen) settleKinds(which func(layout.LiveWindow) bool) []uint32 {
	if s.locked || s.overview {
		return nil
	}
	lists := map[int]map[uint32]string{}
	var settled []uint32
	for _, w := range s.pic.windows {
		if !which(w) || !s.askable(w) {
			continue
		}
		if k := kindIn(s.pic, w, s.appList(w.OwnerPID, w.OwnerName, lists)); k != kindUnknown {
			s.pic.kinds[w.ID] = k
			settled = append(settled, w.ID)
		}
	}
	return settled
}

// askable reports whether window w's app may be asked about it.
func (s *screen) askable(w layout.LiveWindow) bool {
	sp, placed := s.pic.spaceOf(w.ID)
	if s.pic.settledKind(w.ID) != kindUnknown || s.unsettled[w.ID] || !placed || !s.pic.current[sp] || s.pic.hiddenApp(w.OwnerPID) {
		return false
	}
	var in bool
	var err error
	s.onMain(func() { in, err = s.r.orderedIn(w.ID) })
	if err != nil {
		failures.fail(failf("screen: whether window %d is ordered in is unread: %v", w.ID, err))
	}
	return err == nil && in
}

// appList is app pid's Accessibility list for one read, asked of the app
// once per read and kept in lists; nil when the list could not be read,
// which leaves every kind it would answer unknown. A list read without the
// Accessibility grant is a failure, reported once each time the grant is
// lost. An app whose list failed for any reason but the grant is logged
// once until it lists again.
func (s *screen) appList(pid int, app string, lists map[int]map[uint32]string) map[uint32]string {
	if l, asked := lists[pid]; asked {
		return l
	}
	var l map[uint32]string
	var err error
	s.onMain(func() { l, err = s.r.axList(pid) })
	untrusted := errors.Is(err, errAXUntrusted)
	switch {
	case untrusted && !s.axLost:
		failures.fail(failf("screen: no Accessibility grant: window kinds are unknown until it returns"))
	case !untrusted && s.axLost:
		log.Printf("screen: Accessibility grant back")
	}
	s.axLost = untrusted
	switch {
	case err == nil:
		delete(s.axFailed, pid)
	case untrusted:
	default:
		if !s.axFailed[pid] {
			log.Printf("accessibility: %s (pid %d) lists no windows: %v", app, pid, err)
		}
		s.axFailed[pid] = true
	}
	if err != nil {
		l = nil
	}
	lists[pid] = l
	return l
}

// kindIn is window w's kind by its app's Accessibility list, read while p
// shows w's space: standard when the list gives it subrole AXStandardWindow,
// not standard when it gives another subrole, or omits w while listing
// another window of the app that p has on w's space; unknown otherwise.
func kindIn(p *snapshot, w layout.LiveWindow, list map[uint32]string) windowKind {
	if subrole, listed := list[w.ID]; listed {
		if subrole == axStandardWindow {
			return kindStandard
		}
		return kindNotStandard
	}
	sp, _ := p.spaceOf(w.ID)
	for _, o := range p.windows {
		if o.ID == w.ID || o.OwnerPID != w.OwnerPID {
			continue
		}
		if osp, placed := p.spaceOf(o.ID); placed && osp == sp {
			if _, listed := list[o.ID]; listed {
				return kindNotStandard
			}
		}
	}
	return kindUnknown
}

// kindsSettled publishes a KindSettled for each window, after the Current
// that carries its settled kind.
func (s *screen) kindsSettled(wids []uint32) {
	for _, wid := range wids {
		s.b.Publish(KindSettled{Stamp: event.Now(), Window: wid, Standard: s.pic.kinds[wid] == kindStandard})
	}
}

// knownSpace reports whether Current knows the space fresh read the window
// on; a fullscreen window's space is its display's.
func (s *screen) knownSpace(wid uint32, fresh *snapshot) bool {
	if _, fs := fresh.fsWindow[wid]; fs {
		return true
	}
	_, ok := s.pic.idToKey[fresh.winSpace[wid]]
	return ok
}

// unlist drops from the whole window list every window two consecutive
// reads did not list. A window out of the request set sends no destroy
// event, so the read is what tells Current it is gone.
func (s *screen) unlist(cause string, fresh *snapshot) {
	listed := make(map[uint32]bool, len(fresh.all))
	for _, a := range fresh.all {
		listed[a.ID] = true
	}
	gone := map[uint32]bool{}
	kept := make([]layout.ListedWindow, 0, len(s.pic.all))
	for _, a := range s.pic.all {
		switch {
		case listed[a.ID]:
		case s.pendingGone[a.ID]:
			log.Printf("validate (%s): adopted: window %d is no longer listed", cause, a.ID)
			continue
		default:
			gone[a.ID] = true
		}
		kept = append(kept, a)
	}
	s.pendingGone = gone
	if len(kept) == len(s.pic.all) {
		return
	}
	s.pic.all = kept
	s.b.Publish(CurrentChanged{Stamp: event.Now(), Current: s.pic.clone()})
}

// place sets one window in Current as fresh read it (its listing, title,
// frame and space) and publishes the change.
func (s *screen) place(w layout.LiveWindow, space uint64, fresh *snapshot) {
	delete(s.pic.fsWindow, w.ID)
	delete(s.pic.fsSpaceOf, w.ID)
	if d, fs := fresh.fsWindow[w.ID]; fs {
		delete(s.pic.winSpace, w.ID)
		s.pic.fsWindow[w.ID] = d
		s.pic.fsSpaceOf[w.ID] = fresh.fsSpaceOf[w.ID]
	} else {
		s.pic.winSpace[w.ID] = space
	}
	replaced := false
	for i := range s.pic.windows {
		if s.pic.windows[i].ID == w.ID {
			s.pic.windows[i] = w
			replaced = true
		}
	}
	if !replaced {
		s.pic.windows = append(s.pic.windows, w)
	}
	if !s.pic.lists(w.ID) {
		s.pic.all = append(s.pic.all, layout.ListedWindow{ID: w.ID, OwnerName: w.OwnerName, Title: w.Title})
	}
	s.request()
	s.publish(WindowChanged{Stamp: event.Now(), Window: w.ID, Space: s.pic.winSpace[w.ID], Fullscreen: s.pic.fsWindow[w.ID], Frame: w.Frame})
}

// difference is one thing validation found Current had wrong: window names
// the window, 0 for a space difference.
type difference struct {
	window uint32
	text   string
}

// differences lists what Current got wrong, one line each.
func differences(have, want *snapshot) []difference {
	var out []difference
	byID := func(ws []layout.LiveWindow) map[uint32]layout.LiveWindow {
		m := make(map[uint32]layout.LiveWindow, len(ws))
		for _, w := range ws {
			m[w.ID] = w
		}
		return m
	}
	h, w := byID(have.windows), byID(want.windows)
	ids := make([]uint32, 0, len(w))
	for id := range w {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		ww := w[id]
		hw, ok := h[id]
		switch {
		case !ok:
			out = append(out, difference{id, fmt.Sprintf("missed window %d %s | %s", id, ww.OwnerName, ww.Title)})
		case have.winSpace[id] != want.winSpace[id]:
			out = append(out, difference{id, fmt.Sprintf("window %d %s on space %d, had %d", id, ww.OwnerName, want.winSpace[id], have.winSpace[id])})
		case !arrangement.SameFrame(hw.Frame, ww.Frame):
			out = append(out, difference{id, fmt.Sprintf("window %d %s at %.0f,%.0f %.0fx%.0f, had %.0f,%.0f %.0fx%.0f", id, ww.OwnerName,
				ww.Frame.X, ww.Frame.Y, ww.Frame.W, ww.Frame.H, hw.Frame.X, hw.Frame.Y, hw.Frame.W, hw.Frame.H)})
		}
	}
	ids = ids[:0]
	for id := range h {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		hw := h[id]
		if _, ok := w[id]; !ok {
			out = append(out, difference{id, fmt.Sprintf("kept window %d %s | %s that is gone", id, hw.OwnerName, hw.Title)})
		}
	}
	if len(have.spaces) != len(want.spaces) {
		out = append(out, difference{0, fmt.Sprintf("%d spaces, had %d", len(want.spaces), len(have.spaces))})
	}
	disps := make([]string, 0, len(want.currentOf))
	for d := range want.currentOf {
		disps = append(disps, d)
	}
	sort.Strings(disps)
	for _, d := range disps {
		cur := want.currentOf[d]
		if have.currentOf[d] != cur {
			out = append(out, difference{0, fmt.Sprintf("display %.8s shows space %d, had %d", d, cur, have.currentOf[d])})
		}
	}
	return out
}

// request gives the window server the request set: every placeable window
// in Current. A failing send and an overflow are logged when they begin.
func (s *screen) request() {
	ids := make([]uint32, 0, len(s.pic.windows))
	for _, w := range s.pic.windows {
		ids = append(ids, w.ID)
	}
	s.set.Set(ids)
	var err error
	s.onMain(func() { err = s.send(s.set.IDs()) })
	if err != nil && !s.sendFailing {
		log.Printf("requesting window notifications: %v", err)
	}
	s.sendFailing = err != nil
	n := s.set.Overflow()
	if n > 0 && !s.overflowing {
		log.Printf("watching %d windows; %d more are left to validation", watchedCap, n)
	}
	s.overflowing = n > 0
	s.watchTitles()
}

// watchTitles asks each app with a window in Current to report its windows'
// title changes (watchTitle).
func (s *screen) watchTitles() {
	for _, w := range s.pic.windows {
		s.watchTitle(w.OwnerPID, w.OwnerName)
	}
}

// watchTitle asks a running app, once, to report its windows' title changes.
// A watch that fails is a failure, not tried again: the app's titles are then
// read only with its windows' other events and the minute's full read.
func (s *screen) watchTitle(pid int, app string) {
	if s.titleTried[pid] {
		return
	}
	s.titleTried[pid] = true
	var err error
	s.onMain(func() { err = s.r.watchTitles(pid) })
	if err != nil {
		failures.fail(failf("screen: %s (pid %d): title changes unwatched: %v", app, pid, err))
	}
}
