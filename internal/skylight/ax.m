#import <Foundation/Foundation.h>
#import <ApplicationServices/ApplicationServices.h>

// Private: maps an AX element to its CGWindowID. Same symbol AeroSpace and
// others rely on; there is no public AXUIElement <-> CGWindowID bridge.
extern AXError _AXUIElementGetWindow(AXUIElementRef element, CGWindowID *outID);

// Window titles keyed by CGWindowID for one app, as a plist array of
// {id, title} dicts. Reads AXTitle, which only needs Accessibility — unlike
// CGWindowListCopyWindowInfo's kCGWindowName, which needs Screen Recording.
CFDataRef sk_window_titles(int pid) {
	AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
	if (!app) return NULL;
	CFArrayRef windows = NULL;
	if (AXUIElementCopyAttributeValue(app, kAXWindowsAttribute, (CFTypeRef *)&windows) != kAXErrorSuccess || !windows) {
		CFRelease(app);
		return NULL;
	}
	NSMutableArray *out = [NSMutableArray array];
	for (CFIndex i = 0; i < CFArrayGetCount(windows); i++) {
		AXUIElementRef w = (AXUIElementRef)CFArrayGetValueAtIndex(windows, i);
		CGWindowID wid = 0;
		if (_AXUIElementGetWindow(w, &wid) != kAXErrorSuccess || wid == 0) continue;
		CFTypeRef t = NULL;
		NSString *title = @"";
		if (AXUIElementCopyAttributeValue(w, kAXTitleAttribute, &t) == kAXErrorSuccess && t) {
			title = [NSString stringWithFormat:@"%@", (__bridge id)t];
			CFRelease(t);
		}
		[out addObject:@{@"id": @(wid), @"title": title}];
	}
	CFRelease(windows);
	CFRelease(app);
	CFDataRef d = CFPropertyListCreateData(NULL, (__bridge CFTypeRef)out, kCFPropertyListXMLFormat_v1_0, 0, NULL);
	return d;
}

// Move/resize the window with the given CGWindowID to the frame. The window is
// found by walking the owning app's AX windows and matching CGWindowID, since
// frames can only be set through the Accessibility API (CGWindow bounds are
// read-only). Returns 0 on success, 1 if AX is not permitted / app has no
// windows, 2 if the window id was not found, 3 if setting an attribute failed.
int sk_set_window_frame(int pid, uint32_t wid, double x, double y, double w, double h) {
	AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
	if (!app) return 1;

	CFArrayRef windows = NULL;
	AXError err = AXUIElementCopyAttributeValue(app, kAXWindowsAttribute, (CFTypeRef *)&windows);
	if (err != kAXErrorSuccess || !windows) {
		CFRelease(app);
		return 1;
	}

	int rc = 2;
	CFIndex n = CFArrayGetCount(windows);
	for (CFIndex i = 0; i < n; i++) {
		AXUIElementRef win = (AXUIElementRef)CFArrayGetValueAtIndex(windows, i);
		CGWindowID got = 0;
		if (_AXUIElementGetWindow(win, &got) != kAXErrorSuccess || got != wid) continue;

		CGPoint pos = CGPointMake(x, y);
		CGSize size = CGSizeMake(w, h);
		AXValueRef posVal = AXValueCreate(kAXValueCGPointType, &pos);
		AXValueRef sizeVal = AXValueCreate(kAXValueCGSizeType, &size);
		// Position first: a window near the bottom of a display has its
		// height clamped to the remaining screen if the size lands first
		// (observed: y=517 clamped 1410 to 923). Then size, then position
		// again for apps that shift the origin when resizing.
		AXError e0 = AXUIElementSetAttributeValue(win, kAXPositionAttribute, posVal);
		AXError e1 = AXUIElementSetAttributeValue(win, kAXSizeAttribute, sizeVal);
		AXError e2 = AXUIElementSetAttributeValue(win, kAXPositionAttribute, posVal);
		CFRelease(posVal);
		CFRelease(sizeVal);
		rc = (e0 == kAXErrorSuccess && e1 == kAXErrorSuccess && e2 == kAXErrorSuccess) ? 0 : 3;
		break;
	}

	CFRelease(windows);
	CFRelease(app);
	return rc;
}

// Read the AX position/size of the window with the given CGWindowID. Returns
// 0 on success, 1 if the app has no AX window list, 2 if the window is not in
// it (typically: it is on an inactive space).
int sk_window_ax_frame(int pid, uint32_t wid, double *x, double *y, double *w, double *h) {
	AXUIElementRef app = AXUIElementCreateApplication(pid);
	CFArrayRef windows = NULL;
	if (AXUIElementCopyAttributeValue(app, kAXWindowsAttribute, (CFTypeRef *)&windows) != kAXErrorSuccess || !windows) {
		CFRelease(app);
		return 1;
	}
	int rc = 2;
	CFIndex n = CFArrayGetCount(windows);
	for (CFIndex i = 0; i < n; i++) {
		AXUIElementRef win = (AXUIElementRef)CFArrayGetValueAtIndex(windows, i);
		CGWindowID got = 0;
		if (_AXUIElementGetWindow(win, &got) != kAXErrorSuccess || got != wid) continue;
		AXValueRef pv = NULL, sv = NULL;
		CGPoint p = CGPointZero; CGSize s = CGSizeZero;
		if (AXUIElementCopyAttributeValue(win, kAXPositionAttribute, (CFTypeRef *)&pv) == kAXErrorSuccess && pv) { AXValueGetValue(pv, kAXValueCGPointType, &p); CFRelease(pv); }
		if (AXUIElementCopyAttributeValue(win, kAXSizeAttribute, (CFTypeRef *)&sv) == kAXErrorSuccess && sv) { AXValueGetValue(sv, kAXValueCGSizeType, &s); CFRelease(sv); }
		*x = p.x; *y = p.y; *w = s.width; *h = s.height;
		rc = 0;
		break;
	}
	CFRelease(windows);
	CFRelease(app);
	return rc;
}

// Copy the role and subrole Accessibility reports for the window with the
// given CGWindowID into role and subrole (n bytes each, "" when unset).
// Returns 0 on success, 1 if AX is not permitted or the app has no AX
// windows, 2 if the window is not in its app's AX list.
int sk_window_ax_role(int pid, uint32_t wid, char *role, char *subrole, int n) {
	role[0] = subrole[0] = 0;
	AXUIElementRef app = AXUIElementCreateApplication(pid);
	CFArrayRef windows = NULL;
	if (AXUIElementCopyAttributeValue(app, kAXWindowsAttribute, (CFTypeRef *)&windows) != kAXErrorSuccess || !windows) {
		CFRelease(app);
		return 1;
	}
	int rc = 2;
	for (CFIndex i = 0; i < CFArrayGetCount(windows); i++) {
		AXUIElementRef win = (AXUIElementRef)CFArrayGetValueAtIndex(windows, i);
		CGWindowID got = 0;
		if (_AXUIElementGetWindow(win, &got) != kAXErrorSuccess || got != wid) continue;
		CFTypeRef v = NULL;
		if (AXUIElementCopyAttributeValue(win, kAXRoleAttribute, &v) == kAXErrorSuccess && v) {
			if (CFGetTypeID(v) == CFStringGetTypeID()) CFStringGetCString((CFStringRef)v, role, n, kCFStringEncodingUTF8);
			CFRelease(v);
		}
		v = NULL;
		if (AXUIElementCopyAttributeValue(win, kAXSubroleAttribute, &v) == kAXErrorSuccess && v) {
			if (CFGetTypeID(v) == CFStringGetTypeID()) CFStringGetCString((CFStringRef)v, subrole, n, kCFStringEncodingUTF8);
			CFRelease(v);
		}
		rc = 0;
		break;
	}
	CFRelease(windows);
	CFRelease(app);
	return rc;
}

// Set or clear AXFullScreen on the window with the given CGWindowID. Returns 0 on
// success, 1 if AX is not permitted or the app has no AX windows, 2 if the
// window is not in its app's AX list (Chrome lists only windows on a shown
// space), 3 if the app refused.
int sk_set_window_fullscreen(int pid, uint32_t wid, int on) {
	AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
	if (!app) return 1;
	CFArrayRef windows = NULL;
	if (AXUIElementCopyAttributeValue(app, kAXWindowsAttribute, (CFTypeRef *)&windows) != kAXErrorSuccess || !windows) {
		CFRelease(app);
		return 1;
	}
	int rc = 2;
	CFIndex n = CFArrayGetCount(windows);
	for (CFIndex i = 0; i < n; i++) {
		AXUIElementRef win = (AXUIElementRef)CFArrayGetValueAtIndex(windows, i);
		CGWindowID got = 0;
		if (_AXUIElementGetWindow(win, &got) != kAXErrorSuccess || got != wid) continue;
		rc = AXUIElementSetAttributeValue(win, CFSTR("AXFullScreen"), on ? kCFBooleanTrue : kCFBooleanFalse) == kAXErrorSuccess ? 0 : 3;
		break;
	}
	CFRelease(windows);
	CFRelease(app);
	return rc;
}

// Whether this process holds the Accessibility grant.
int sk_ax_trusted(void) { return AXIsProcessTrusted() ? 1 : 0; }

// The windows an app lists through Accessibility, as a plist array of
// {id, subrole} dicts keyed by CGWindowID, subrole "" when unset. An app
// lists only the windows on a shown space. Returns NULL with *axerr set to
// the AXError when the app's window list cannot be read (a hung app answers
// kAXErrorCannotComplete; a process without the grant kAXErrorAPIDisabled),
// or any window's subrole cannot, and *subrole set to 1 when the failed read
// was a subrole: a window with no subrole (kAXErrorNoValue,
// kAXErrorAttributeUnsupported) is listed with "", any other error fails the
// whole list, since it says nothing of the window. NULL with *axerr 0 is a
// list that came back with no data. The app has 0.5 s to answer each
// request, not AX's default of several seconds, since the caller runs on the
// main thread.
CFDataRef sk_window_subroles(int pid, int *axerr, int *subrole) {
	*axerr = 0;
	*subrole = 0;
	AXUIElementRef app = AXUIElementCreateApplication((pid_t)pid);
	if (!app) return NULL;
	AXUIElementSetMessagingTimeout(app, 0.5);
	CFArrayRef windows = NULL;
	AXError err = AXUIElementCopyAttributeValue(app, kAXWindowsAttribute, (CFTypeRef *)&windows);
	if (err != kAXErrorSuccess || !windows) {
		*axerr = err;
		CFRelease(app);
		return NULL;
	}
	NSMutableArray *out = [NSMutableArray array];
	for (CFIndex i = 0; i < CFArrayGetCount(windows); i++) {
		AXUIElementRef w = (AXUIElementRef)CFArrayGetValueAtIndex(windows, i);
		CGWindowID wid = 0;
		if (_AXUIElementGetWindow(w, &wid) != kAXErrorSuccess || wid == 0) continue;
		AXUIElementSetMessagingTimeout(w, 0.5);
		NSString *sub = @"";
		CFTypeRef v = NULL;
		AXError serr = AXUIElementCopyAttributeValue(w, kAXSubroleAttribute, &v);
		if (serr == kAXErrorSuccess && v) {
			if (CFGetTypeID(v) == CFStringGetTypeID()) sub = [NSString stringWithString:(__bridge NSString *)v];
			CFRelease(v);
		} else if (serr != kAXErrorSuccess && serr != kAXErrorNoValue && serr != kAXErrorAttributeUnsupported) {
			*axerr = serr;
			*subrole = 1;
			CFRelease(windows);
			CFRelease(app);
			return NULL;
		}
		[out addObject:@{@"id": @(wid), @"subrole": sub}];
	}
	CFRelease(windows);
	CFRelease(app);
	return CFPropertyListCreateData(NULL, (__bridge CFTypeRef)out, kCFPropertyListXMLFormat_v1_0, 0, NULL);
}
