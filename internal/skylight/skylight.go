// Package skylight wraps the private SkyLight read-side calls, assigning an
// app to a space, and the Dock's window hold. All symbols are resolved at
// runtime (dlopen/objc runtime) so a removed API degrades to an error
// instead of a crash or link failure.
package skylight

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation -framework AppKit -framework CoreGraphics -framework CoreFoundation -framework ApplicationServices
#include <CoreFoundation/CoreFoundation.h>
#include <CoreGraphics/CoreGraphics.h>
#include <dlfcn.h>
#include <stdlib.h>
#include <stdbool.h>

// Screen Recording access (CoreGraphics, 10.15+). kCGWindowName is only
// populated for the caller's CGWindowListCopyWindowInfo when this is granted.
extern bool CGPreflightScreenCaptureAccess(void);
extern bool CGRequestScreenCaptureAccess(void);

typedef int (*sk_conn_fn)(void);
typedef unsigned long long (*sk_active_fn)(int);
typedef CFArrayRef (*sk_copy_displays_fn)(int);
typedef CFArrayRef (*sk_spaces_for_windows_fn)(int, int, CFArrayRef);

static void *sk_handle(void) {
	static void *h = NULL;
	if (!h) h = dlopen("/System/Library/PrivateFrameworks/SkyLight.framework/SkyLight", RTLD_LAZY);
	return h;
}

static void *sk_sym(const char *sls, const char *cgs) {
	void *h = sk_handle();
	if (!h) return NULL;
	void *f = dlsym(h, sls);
	return f ? f : dlsym(h, cgs);
}

static int sk_cid(void) {
	static sk_conn_fn f = NULL;
	if (!f) f = (sk_conn_fn)sk_sym("SLSMainConnectionID", "CGSMainConnectionID");
	return f ? f() : 0;
}

// sk_assign_app assigns the process to the space, or ends its assignment
// when sid is 0. Returns the call's CGError, -1 when it is missing.
static int sk_assign_app(int pid, unsigned long long sid) {
	typedef CGError (*fn)(int, pid_t, uint64_t);
	static fn f = NULL;
	if (!f) f = (fn)sk_sym("SLSProcessAssignToSpace", "CGSProcessAssignToSpace");
	return f ? f(sk_cid(), pid, sid) : -1;
}

// sk_hotkey reads symbolic hotkey id: its keycode, its modifier flags and
// whether it is enabled. Returns 0, SLSGetSymbolicHotKeyValue's CGError, or
// -1 when a symbol is missing.
static int sk_hotkey(uint32_t id, uint16_t *keycode, uint32_t *flags, int *enabled) {
	typedef CGError (*get_fn)(uint32_t, uint16_t *, uint16_t *, uint32_t *);
	typedef bool (*on_fn)(uint32_t);
	static get_fn get = NULL;
	static on_fn on = NULL;
	if (!get) get = (get_fn)sk_sym("SLSGetSymbolicHotKeyValue", "CGSGetSymbolicHotKeyValue");
	if (!on) on = (on_fn)sk_sym("SLSIsSymbolicHotKeyEnabled", "CGSIsSymbolicHotKeyEnabled");
	if (!get || !on) return -1;
	uint16_t ch;
	CGError rc = get(id, &ch, keycode, flags);
	if (rc != kCGErrorSuccess) return (int)rc;
	*enabled = on(id) ? 1 : 0;
	return 0;
}

// sk_drag_window sends the Dock the drag-window message msg for wid: 1
// holds the window as one dragged, 2 releases it (HIServices). Returns 0,
// -1 when the symbol is missing.
static int sk_drag_window(int msg, uint32_t wid) {
	typedef void (*fn)(int, uint32_t);
	static fn f = NULL;
	if (!f) f = (fn)dlsym(RTLD_DEFAULT, "CoreDockSendDragWindowMessage");
	if (!f) return -1;
	f(msg, wid);
	return 0;
}

static unsigned long long sk_active_space(void) {
	static sk_active_fn f = NULL;
	if (!f) f = (sk_active_fn)sk_sym("SLSGetActiveSpace", "CGSGetActiveSpace");
	return f ? f(sk_cid()) : 0;
}

static bool sk_session_locked(void) {
	CFDictionaryRef d = CGSessionCopyCurrentDictionary();
	if (!d) return false;
	CFTypeRef v = CFDictionaryGetValue(d, CFSTR("CGSSessionScreenIsLocked"));
	bool locked = v && CFGetTypeID(v) == CFBooleanGetTypeID() && CFBooleanGetValue((CFBooleanRef)v);
	CFRelease(d);
	return locked;
}

// CF objects cross into Go as XML plist bytes; howett.net/plist decodes them.
static CFDataRef sk_plist(CFTypeRef obj) {
	if (!obj) return NULL;
	return CFPropertyListCreateData(NULL, obj, kCFPropertyListXMLFormat_v1_0, 0, NULL);
}

static CFDataRef sk_copy_managed_display_spaces(void) {
	static sk_copy_displays_fn f = NULL;
	if (!f) f = (sk_copy_displays_fn)sk_sym("SLSCopyManagedDisplaySpaces", "CGSCopyManagedDisplaySpaces");
	if (!f) return NULL;
	CFArrayRef arr = f(sk_cid());
	if (!arr) return NULL;
	CFDataRef d = sk_plist(arr);
	CFRelease(arr);
	return d;
}

static CFDataRef sk_spaces_for_window(uint32_t wid) {
	static sk_spaces_for_windows_fn f = NULL;
	if (!f) f = (sk_spaces_for_windows_fn)sk_sym("SLSCopySpacesForWindows", "CGSCopySpacesForWindows");
	if (!f) return NULL;
	CFNumberRef n = CFNumberCreate(NULL, kCFNumberSInt32Type, &wid);
	CFArrayRef wids = CFArrayCreate(NULL, (const void **)&n, 1, &kCFTypeArrayCallBacks);
	// 0x7 = current | other | user-created spaces (CGSInternal CGSSpace.h)
	CFArrayRef arr = f(sk_cid(), 0x7, wids);
	CFRelease(n);
	CFRelease(wids);
	if (!arr) return NULL;
	CFDataRef d = sk_plist(arr);
	CFRelease(arr);
	return d;
}

typedef CGError (*sk_request_fn)(int, uint32_t *, int);

// Returns -1 when the symbol is missing, else the CGError.
static int sk_request_window_notifications(uint32_t *wids, int n) {
	static sk_request_fn f = NULL;
	if (!f) f = (sk_request_fn)sk_sym("SLSRequestNotificationsForWindows", "CGSRequestNotificationsForWindows");
	if (!f) return -1;
	return (int)f(sk_cid(), wids, n);
}

typedef CGError (*sk_bounds_fn)(int cid, uint32_t wid, CGRect *out);

// Returns -1 when the symbol is missing, else the CGError.
static int sk_window_bounds(uint32_t wid, double *x, double *y, double *w, double *h) {
	static sk_bounds_fn f = NULL;
	if (!f) f = (sk_bounds_fn)sk_sym("SLSGetWindowBounds", "CGSGetWindowBounds");
	if (!f) return -1;
	CGRect r;
	CGError rc = f(sk_cid(), wid, &r);
	if (rc != kCGErrorSuccess) return (int)rc;
	*x = r.origin.x; *y = r.origin.y; *w = r.size.width; *h = r.size.height;
	return 0;
}

// sk_window_ordered_in writes whether wid is ordered in. Returns -1 when the
// symbol is missing, else the CGError.
static int sk_window_ordered_in(uint32_t wid, int *in) {
	typedef CGError (*fn)(int, uint32_t, uint8_t *);
	static fn f = NULL;
	if (!f) f = (fn)sk_sym("SLSWindowIsOrderedIn", "CGSWindowIsOrderedIn");
	if (!f) return -1;
	uint8_t v = 0;
	CGError rc = f(sk_cid(), wid, &v);
	*in = v != 0;
	return (int)rc;
}

// sk_window_descriptions is the window server's listing of n windows.
static CFDataRef sk_window_descriptions(uint32_t *wids, int n) {
	CFMutableArrayRef ids = CFArrayCreateMutable(NULL, n, NULL);
	for (int i = 0; i < n; i++) CFArrayAppendValue(ids, (const void *)(uintptr_t)wids[i]);
	CFArrayRef arr = CGWindowListCreateDescriptionFromArray(ids);
	CFRelease(ids);
	if (!arr) return NULL;
	CFDataRef d = sk_plist(arr);
	CFRelease(arr);
	return d;
}

typedef CFTypeRef (*sk_query_fn)(int, CFArrayRef, int);
typedef CFTypeRef (*sk_copy_fn)(CFTypeRef);
typedef int (*sk_count_fn)(CFTypeRef);
typedef bool (*sk_adv_fn)(CFTypeRef);
typedef uint32_t (*sk_u32_fn)(CFTypeRef);
// sk_window_parent writes the window server's parent id for wid (0 when the
// window is attached to nothing). Returns -1 when the symbols are missing,
// -2 when the query answers for a different count of windows.
static int sk_window_parent(uint32_t wid, uint32_t *parent) {
	static sk_query_fn query; static sk_copy_fn copy; static sk_count_fn count; static sk_adv_fn adv; static sk_u32_fn getparent;
	if (!query) {
		query = (sk_query_fn)sk_sym("SLSWindowQueryWindows", "CGSWindowQueryWindows");
		copy = (sk_copy_fn)sk_sym("SLSWindowQueryResultCopyWindows", "CGSWindowQueryResultCopyWindows");
		count = (sk_count_fn)sk_sym("SLSWindowIteratorGetCount", "CGSWindowIteratorGetCount");
		adv = (sk_adv_fn)sk_sym("SLSWindowIteratorAdvance", "CGSWindowIteratorAdvance");
		getparent = (sk_u32_fn)sk_sym("SLSWindowIteratorGetParentID", "CGSWindowIteratorGetParentID");
	}
	if (!query || !copy || !count || !adv || !getparent) return -1;
	CFNumberRef n = CFNumberCreate(NULL, kCFNumberSInt32Type, &wid);
	CFArrayRef arr = CFArrayCreate(NULL, (const void **)&n, 1, &kCFTypeArrayCallBacks);
	int rc = -2;
	CFTypeRef q = query(sk_cid(), arr, 1);
	if (q) {
		CFTypeRef it = copy(q);
		if (it) {
			if (count(it) == 1 && adv(it)) {
				*parent = getparent(it);
				rc = 0;
			}
			CFRelease(it);
		}
		CFRelease(q);
	}
	CFRelease(arr);
	CFRelease(n);
	return rc;
}

static CFDataRef sk_window_list(void) {
	CFArrayRef arr = CGWindowListCopyWindowInfo(kCGWindowListOptionAll, kCGNullWindowID);
	if (!arr) return NULL;
	CFDataRef d = sk_plist(arr);
	CFRelease(arr);
	return d;
}

static CFDataRef sk_window_info(uint32_t wid) {
	CFArrayRef arr = CGWindowListCopyWindowInfo(kCGWindowListOptionIncludingWindow, wid);
	if (!arr) return NULL;
	CFDataRef d = sk_plist(arr);
	CFRelease(arr);
	return d;
}

char *sk_bundle_id_for_pid(int pid);
// Implemented in ax.m.
int sk_window_ax_frame(int pid, uint32_t wid, double *x, double *y, double *w, double *h);
int sk_window_ax_role(int pid, uint32_t wid, char *role, char *subrole, int n);
int sk_set_window_frame(int pid, uint32_t wid, double x, double y, double w, double h);
int sk_set_window_fullscreen(int pid, uint32_t wid, int on);
int sk_ax_trusted(void);
CFDataRef sk_window_subroles(int pid, int *axerr, int *subrole);
// Implemented in app.m.
CFDataRef sk_running_apps(void);
int sk_app_hidden(int pid);
int sk_app_set_hidden(int pid, int hidden);
int sk_front_app(void);
int sk_activate_app(int pid);
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"

	"howett.net/plist"
)

// Space is one Mission Control space as reported by SLSCopyManagedDisplaySpaces.
type Space struct {
	ManagedSpaceID uint64 `plist:"ManagedSpaceID"`
	ID64           uint64 `plist:"id64"`
	UUID           string `plist:"uuid"`
	Type           int    `plist:"type"`
}

// ID prefers ManagedSpaceID and falls back to id64 (WindowKit pattern).
func (s Space) ID() uint64 {
	if s.ManagedSpaceID != 0 {
		return s.ManagedSpaceID
	}
	return s.ID64
}

// UserSpace reports whether this is a regular desktop (type 0), as opposed
// to a fullscreen/tiled space (type 4) which cannot be a move target.
func (s Space) UserSpace() bool { return s.Type == 0 }

// Display is one monitor with its ordered spaces.
type Display struct {
	UUID         string  `plist:"Display Identifier"`
	CurrentSpace Space   `plist:"Current Space"`
	Spaces       []Space `plist:"Spaces"`
}

// WindowBounds matches the kCGWindowBounds dictionary.
type WindowBounds struct {
	X      float64 `plist:"X"`
	Y      float64 `plist:"Y"`
	Width  float64 `plist:"Width"`
	Height float64 `plist:"Height"`
}

// WindowInfo is one entry from CGWindowListCopyWindowInfo. Name is empty
// without the Screen Recording permission.
type WindowInfo struct {
	Number    uint32       `plist:"kCGWindowNumber"`
	OwnerPID  int          `plist:"kCGWindowOwnerPID"`
	OwnerName string       `plist:"kCGWindowOwnerName"`
	Name      string       `plist:"kCGWindowName"`
	Layer     int          `plist:"kCGWindowLayer"`
	Alpha     float64      `plist:"kCGWindowAlpha"`
	Bounds    WindowBounds `plist:"kCGWindowBounds"`
}

func decodeData(d C.CFDataRef, what string, v any) error {
	if d == 0 {
		return fmt.Errorf("%s unavailable (symbol missing or call returned NULL)", what)
	}
	defer C.CFRelease(C.CFTypeRef(d))
	b := C.GoBytes(unsafe.Pointer(C.CFDataGetBytePtr(d)), C.int(C.CFDataGetLength(d)))
	if _, err := plist.Unmarshal(b, v); err != nil {
		return fmt.Errorf("decoding %s: %w", what, err)
	}
	return nil
}

// ActiveSpaceID returns the current space of the active display, 0 if unknown.
func ActiveSpaceID() uint64 {
	return uint64(C.sk_active_space())
}

// SessionLocked reports whether the login session's screen is locked.
func SessionLocked() bool { return bool(C.sk_session_locked()) }

// ManagedDisplaySpaces returns every display with its ordered spaces.
func ManagedDisplaySpaces() ([]Display, error) {
	var displays []Display
	if err := decodeData(C.sk_copy_managed_display_spaces(), "SLSCopyManagedDisplaySpaces", &displays); err != nil {
		return nil, err
	}
	return displays, nil
}

// SpacesForWindow returns the space IDs a window belongs to (normally one;
// several for sticky/all-spaces windows).
func SpacesForWindow(wid uint32) ([]uint64, error) {
	var ids []uint64
	if err := decodeData(C.sk_spaces_for_window(C.uint32_t(wid)), "SLSCopySpacesForWindows", &ids); err != nil {
		return nil, err
	}
	return ids, nil
}

// RequestWindowNotifications asks the window server to deliver per-window
// notifications (moved, resized, shown, hidden, destroyed) for exactly these
// windows; each call replaces the previous set. At most 1024 ids are accepted.
func RequestWindowNotifications(wids []uint32) error {
	var p *C.uint32_t
	if len(wids) > 0 {
		p = (*C.uint32_t)(unsafe.Pointer(&wids[0]))
	}
	switch rc := C.sk_request_window_notifications(p, C.int(len(wids))); {
	case rc < 0:
		return errors.New("SLSRequestNotificationsForWindows unavailable")
	case rc != 0:
		return fmt.Errorf("SLSRequestNotificationsForWindows: CGError %d", int(rc))
	}
	return nil
}

// WindowFrame is a window's frame as the window server holds it
// (SLSGetWindowBounds), as against the drawn rect the window list reports,
// which a space slide or the overview transforms. Main thread only.
func WindowFrame(wid uint32) (x, y, w, h float64, err error) {
	var cx, cy, cw, ch C.double
	switch rc := C.sk_window_bounds(C.uint32_t(wid), &cx, &cy, &cw, &ch); {
	case rc < 0:
		return 0, 0, 0, 0, errors.New("SLSGetWindowBounds unavailable")
	case rc != 0:
		return 0, 0, 0, 0, fmt.Errorf("SLSGetWindowBounds: CGError %d", int(rc))
	}
	return float64(cx), float64(cy), float64(cw), float64(ch), nil
}

// ErrNotListed reports a window the window server no longer lists.
var ErrNotListed = errors.New("window not listed")

// WindowInfoFor is the window server's listing of one window. Main thread only.
func WindowInfoFor(wid uint32) (WindowInfo, error) {
	d := C.sk_window_info(C.uint32_t(wid))
	if d == 0 {
		return WindowInfo{}, errors.New("CGWindowListCopyWindowInfo failed")
	}
	var wins []WindowInfo
	if err := decodeData(d, "window info", &wins); err != nil {
		return WindowInfo{}, err
	}
	for _, w := range wins {
		if w.Number == wid {
			return w, nil
		}
	}
	return WindowInfo{}, ErrNotListed
}

// WindowList returns all windows in the session, including other spaces.
func WindowList() ([]WindowInfo, error) {
	var wins []WindowInfo
	if err := decodeData(C.sk_window_list(), "CGWindowListCopyWindowInfo", &wins); err != nil {
		return nil, err
	}
	return wins, nil
}

// ScreenRecordingGranted reports whether this binary has Screen Recording
// access, which CGWindowListCopyWindowInfo needs to return window titles.
func ScreenRecordingGranted() bool { return bool(C.CGPreflightScreenCaptureAccess()) }

// RequestScreenRecording registers the binary with TCC and prompts if access
// is undetermined. Granting takes effect on the next process launch. Calling
// this is how a CLI gets correctly listed; hand-adding it in System Settings
// often does not bind.
func RequestScreenRecording() bool { return bool(C.CGRequestScreenCaptureAccess()) }

// WindowOrderedIn reports whether the window server has wid ordered in: a
// minimized or closed window and a hidden app's are listed but ordered out.
func WindowOrderedIn(wid uint32) (bool, error) {
	var in C.int
	if rc := C.sk_window_ordered_in(C.uint32_t(wid), &in); rc != 0 {
		return false, fmt.Errorf("SLSWindowIsOrderedIn of window %d: %d", wid, int(rc))
	}
	return in != 0, nil
}

// WindowTitles is the window server's titles of the windows given, in one
// read, empty without the Screen Recording grant; an unlisted window is left
// out. Main thread only.
func WindowTitles(wids []uint32) (map[uint32]string, error) {
	out := make(map[uint32]string, len(wids))
	if len(wids) == 0 {
		return out, nil
	}
	var wins []WindowInfo
	if err := decodeData(C.sk_window_descriptions((*C.uint32_t)(unsafe.Pointer(&wids[0])), C.int(len(wids))), "window descriptions", &wins); err != nil {
		return nil, err
	}
	for _, w := range wins {
		out[w.Number] = w.Name
	}
	return out, nil
}

// RunningApp is one process of an app as NSWorkspace lists it, with its
// hidden state and its launch date in unix milliseconds, 0 when macOS has none.
type RunningApp struct {
	PID      int    `plist:"pid"`
	Bundle   string `plist:"bundle"`
	Name     string `plist:"name"`
	Hidden   bool   `plist:"hidden"`
	Launched int64  `plist:"launched"`
}

// RunningApps lists the running apps that may own windows: every one whose
// activation policy is not prohibited. Main thread only.
func RunningApps() ([]RunningApp, error) {
	var out []RunningApp
	if err := decodeData(C.sk_running_apps(), "running apps", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ErrNoApp is a pid no running app has.
var ErrNoApp = errors.New("no running app has the pid")

// AppHidden reports whether the app running as pid is hidden, as
// NSRunningApplication reports it.
func AppHidden(pid int) (bool, error) {
	switch C.sk_app_hidden(C.int(pid)) {
	case 1:
		return true, nil
	case 0:
		return false, nil
	}
	return false, fmt.Errorf("app %d: %w", pid, ErrNoApp)
}

// HideApp asks the app running as pid to hide; its did-hide notification
// confirms it. An error is ErrAppKitYes or ErrNoApp.
func HideApp(pid int) error { return setAppHidden(pid, 1) }

// UnhideApp asks the app running as pid to unhide; its did-unhide
// notification confirms it.
func UnhideApp(pid int) error { return setAppHidden(pid, 0) }

func setAppHidden(pid int, hidden C.int) error {
	return appHiddenResult(pid, int(C.sk_app_set_hidden(C.int(pid), hidden)))
}

// sk_app_set_hidden's answers: AppKit's return, or no running app.
const (
	appKitNo     = 0
	appKitYes    = 1
	noRunningApp = -1
)

// ErrAppKitYes is AppKit's YES to a hide or unhide, which on macOS 27.2.1
// means the request was not sent; once every hide and show returns it, macOS
// has fixed AppKit's check and appHiddenResult must take YES as sent.
var ErrAppKitYes = errors.New("AppKit returned YES, a request not sent on macOS 27.2.1; " +
	"if every hide and show returns it, AppKit's check is fixed and skylight's appHiddenResult must flip")

// appHiddenResult maps sk_app_set_hidden's answer for pid to an error. On
// macOS 27.2.1 NSRunningApplication's hide and unhide return
// _LSSendNotification(...) != 0, and that call returns 0 once it has sent
// the request, so AppKit's NO is a request sent, the reverse of its header,
// and its YES one that was not.
func appHiddenResult(pid, answer int) error {
	switch answer {
	case appKitNo:
		return nil
	case noRunningApp:
		return fmt.Errorf("app %d: %w", pid, ErrNoApp)
	}
	return fmt.Errorf("app %d: %w", pid, ErrAppKitYes)
}

// BundleIDForPID resolves a process's bundle identifier, "" if none.
func BundleIDForPID(pid int) string {
	cs := C.sk_bundle_id_for_pid(C.int(pid))
	if cs == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(cs))
	return C.GoString(cs)
}

// SetWindowFrame moves and resizes a window via the Accessibility API
// (CGWindow bounds are read-only). Requires the process to be AX-trusted.
func SetWindowFrame(pid int, wid uint32, x, y, w, h float64) error {
	rc := C.sk_set_window_frame(C.int(pid), C.uint32_t(wid),
		C.double(x), C.double(y), C.double(w), C.double(h))
	switch rc {
	case 0:
		return nil
	case 1:
		return errors.New("Accessibility not permitted or app has no AX windows")
	case 2:
		return errors.New("window not found in its app's AX window list")
	case 3:
		return errors.New("app refused the position/size change")
	default:
		return fmt.Errorf("set-frame failed (rc=%d)", int(rc))
	}
}

// SetWindowFullscreen asks the window's app, through Accessibility, to take
// the window fullscreen (AXFullScreen). macOS creates the fullscreen space on
// the window's display, switches that display to it, and attaches the window
// there about half a second later. Requires the process to be AX-trusted;
// Chrome finds only windows on a shown space.
func SetWindowFullscreen(pid int, wid uint32) error {
	return fullscreenResult(C.sk_set_window_fullscreen(C.int(pid), C.uint32_t(wid), 1))
}

// ClearWindowFullscreen asks the window's app, through Accessibility, to
// leave fullscreen (AXFullScreen false). The window must be listed by its
// app, which it is while its fullscreen space is shown; macOS then attaches
// it to a user space of that display about half a second later and destroys
// the fullscreen space. Requires the process to be AX-trusted.
func ClearWindowFullscreen(pid int, wid uint32) error {
	return fullscreenResult(C.sk_set_window_fullscreen(C.int(pid), C.uint32_t(wid), 0))
}

func fullscreenResult(rc C.int) error {
	switch rc {
	case 0:
		return nil
	case 1:
		return errors.New("Accessibility not permitted or app has no AX windows")
	case 2:
		return errors.New("window not found in its app's AX window list")
	case 3:
		return errors.New("app refused AXFullScreen")
	default:
		return fmt.Errorf("set-fullscreen failed (rc=%d)", int(rc))
	}
}

// WindowAXFrame reads a window's frame as its app reports it through
// Accessibility. ok is false when the app does not list the window (windows
// on an inactive space, or an app without AX). Compared with the CGWindow
// bounds this reveals a window whose app believes it is on another display.
func WindowAXFrame(pid int, wid uint32) (x, y, w, h float64, ok bool) {
	var cx, cy, cw, ch C.double
	rc := C.sk_window_ax_frame(C.int(pid), C.uint32_t(wid), &cx, &cy, &cw, &ch)
	return float64(cx), float64(cy), float64(cw), float64(ch), rc == 0
}

// WindowAXRole is the role and subrole a window's app reports for it through
// Accessibility, such as AXWindow and AXStandardWindow; ok is false when the
// app does not list the window (windows on an inactive space, or an app
// without AX).
func WindowAXRole(pid int, wid uint32) (role, subrole string, ok bool) {
	var r, s [128]C.char
	rc := C.sk_window_ax_role(C.int(pid), C.uint32_t(wid), &r[0], &s[0], C.int(len(r)))
	return C.GoString(&r[0]), C.GoString(&s[0]), rc == 0
}

// ErrAXUntrusted is an Accessibility read by a process without the
// Accessibility grant (AXIsProcessTrusted false).
var ErrAXUntrusted = errors.New("not trusted for Accessibility")

// WindowSubroles is an app's Accessibility window list: each window it
// lists, by CGWindowID, with the subrole its app reports ("" when unset),
// such as AXStandardWindow. An app lists only the windows on a shown space.
// The error is ErrAXUntrusted without the Accessibility grant, and names the
// AXError and the read when the app's list, or a window's subrole other than
// an unset one, cannot be read. Main thread only.
func WindowSubroles(pid int) (map[uint32]string, error) {
	var axerr, subrole C.int
	d := C.sk_window_subroles(C.int(pid), &axerr, &subrole)
	if d == 0 {
		if C.sk_ax_trusted() == 0 {
			return nil, ErrAXUntrusted
		}
		return nil, subrolesError(pid, int(axerr), subrole != 0)
	}
	var entries []struct {
		ID      uint64 `plist:"id"`
		Subrole string `plist:"subrole"`
	}
	if err := decodeData(d, "AX window list", &entries); err != nil {
		return nil, err
	}
	out := make(map[uint32]string, len(entries))
	for _, e := range entries {
		out[uint32(e.ID)] = e.Subrole
	}
	return out, nil
}

// subrolesError is a failed window list's error: the AXError and the read it
// failed, a window's subrole or the list itself, or no data when the list
// came back without an AXError.
func subrolesError(pid, axerr int, subrole bool) error {
	switch {
	case axerr == 0:
		return fmt.Errorf("no data listing the windows of pid %d", pid)
	case subrole:
		return fmt.Errorf("AXError %d reading a window's subrole for pid %d", axerr, pid)
	}
	return fmt.Errorf("AXError %d listing the windows of pid %d", axerr, pid)
}

// WindowParent is the window the window server has wid attached to (a sheet's
// or panel's host window), 0 when it is attached to nothing. Main thread only.
func WindowParent(wid uint32) (uint32, error) {
	var parent C.uint32_t
	switch rc := C.sk_window_parent(C.uint32_t(wid), &parent); {
	case rc == -1:
		return 0, errors.New("SLSWindowQueryWindows unavailable")
	case rc != 0:
		return 0, fmt.Errorf("SLSWindowQueryWindows: no answer for window %d", wid)
	}
	return uint32(parent), nil
}

// AssignApp assigns a running app to a space: macOS moves all its windows
// there, with no visible switch, and opens its later ones there until
// UnassignApp. Callers verify the move by the windows' attach events.
func AssignApp(pid int, space uint64) error { return assignApp(pid, space) }

// UnassignApp ends a running app's assignment: its windows stay where they
// are and its later ones open on the space showing.
func UnassignApp(pid int) error { return assignApp(pid, 0) }

func assignApp(pid int, space uint64) error {
	switch rc := C.sk_assign_app(C.int(pid), C.ulonglong(space)); rc {
	case 0:
		return nil
	case -1:
		return errors.New("SLSProcessAssignToSpace unavailable (API removed in this macOS?)")
	default:
		return fmt.Errorf("SLSProcessAssignToSpace: CGError %d", int(rc))
	}
}

// SymbolicHotKey is symbolic hotkey id as System Settings holds it: its
// keycode, its modifier flags as CGEventFlags, and whether it is enabled.
// The Desktop n shortcut is id 117+n.
func SymbolicHotKey(id int) (keycode uint16, flags uint64, enabled bool, err error) {
	var k C.uint16_t
	var f C.uint32_t
	var on C.int
	switch rc := C.sk_hotkey(C.uint32_t(id), &k, &f, &on); rc {
	case 0:
		return uint16(k), uint64(f), on != 0, nil
	case -1:
		return 0, 0, false, errors.New("SLSGetSymbolicHotKeyValue or SLSIsSymbolicHotKeyEnabled unavailable")
	default:
		return 0, 0, false, fmt.Errorf("SLSGetSymbolicHotKeyValue(%d): CGError %d", id, int(rc))
	}
}

// HoldWindow has the Dock hold a window as it holds one the user drags: a
// held window goes with its display's switch to another space, and the
// Dock ignores trackpad and Dock swipes until ReleaseWindow.
func HoldWindow(wid uint32) error { return dragWindow(1, wid) }

// ReleaseWindow ends HoldWindow's hold.
func ReleaseWindow(wid uint32) error { return dragWindow(2, wid) }

func dragWindow(msg int, wid uint32) error {
	if C.sk_drag_window(C.int(msg), C.uint32_t(wid)) != 0 {
		return errors.New("CoreDockSendDragWindowMessage unavailable")
	}
	return nil
}

// FrontApp is the pid of the app in front, 0 when none is.
func FrontApp() int { return int(C.sk_front_app()) }

// ActivateApp brings the app running as pid to the front.
func ActivateApp(pid int) error {
	switch C.sk_activate_app(C.int(pid)) {
	case 1:
		return nil
	case -1:
		return fmt.Errorf("app %d: %w", pid, ErrNoApp)
	}
	return fmt.Errorf("app %d: AppKit refused the activation", pid)
}
