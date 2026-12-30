#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>

// The running apps that may own windows, those whose activation policy is
// not prohibited, each with its pid, bundle id, name, hidden state and launch
// date (unix milliseconds, 0 when macOS has none), as an XML plist; NULL when it cannot be encoded. Public AppKit API.
CFDataRef sk_running_apps(void) {
	@autoreleasepool {
		NSMutableArray *out = [NSMutableArray array];
		for (NSRunningApplication *a in [[NSWorkspace sharedWorkspace] runningApplications]) {
			if (a.activationPolicy == NSApplicationActivationPolicyProhibited) continue;
			[out addObject:@{
				@"pid": @(a.processIdentifier),
				@"bundle": a.bundleIdentifier ?: @"",
				@"name": a.localizedName ?: @"",
				@"hidden": @(a.hidden),
				@"launched": @(llround(a.launchDate.timeIntervalSince1970 * 1000)),
			}];
		}
		return CFPropertyListCreateData(NULL, (__bridge CFTypeRef)out, kCFPropertyListXMLFormat_v1_0, 0, NULL);
	}
}

// An app's hidden state, through NSRunningApplication: 1 hidden, 0 shown,
// -1 when no running app has the pid.
int sk_app_hidden(int pid) {
	@autoreleasepool {
		NSRunningApplication *a = [NSRunningApplication runningApplicationWithProcessIdentifier:(pid_t)pid];
		if (!a) return -1;
		return a.hidden ? 1 : 0;
	}
}

// Asks the app running as pid to hide (hidden 1) or unhide (hidden 0) and
// returns what AppKit returned, 1 for YES and 0 for NO, or -1 when no
// running app has the pid; appHiddenResult (skylight.go) reads the answer.
// The app's did-hide or did-unhide notification reports the outcome.
int sk_app_set_hidden(int pid, int hidden) {
	@autoreleasepool {
		NSRunningApplication *a = [NSRunningApplication runningApplicationWithProcessIdentifier:(pid_t)pid];
		if (!a) return -1;
		return (hidden ? [a hide] : [a unhide]) ? 1 : 0;
	}
}

// The pid of the app in front, 0 when none is.
int sk_front_app(void) {
	@autoreleasepool {
		NSRunningApplication *a = [[NSWorkspace sharedWorkspace] frontmostApplication];
		return a ? (int)a.processIdentifier : 0;
	}
}

// Activates the app running as pid: 1 when AppKit took the request, 0 when
// it refused it, -1 when no running app has the pid.
int sk_activate_app(int pid) {
	@autoreleasepool {
		NSRunningApplication *a = [NSRunningApplication runningApplicationWithProcessIdentifier:(pid_t)pid];
		if (!a) return -1;
		return [a activateWithOptions:0] ? 1 : 0;
	}
}
