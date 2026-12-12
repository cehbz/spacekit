#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>

// The running apps that may own windows, those whose activation policy is
// not prohibited, each with its pid, bundle id, name and hidden state, as an
// XML plist; NULL when it cannot be encoded. Public AppKit API.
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

// Asks the app running as pid to hide (hidden 1) or unhide (hidden 0): 0
// when the request was delivered, 1 when it could not be delivered (the app
// quit or can't be hidden), -1 when no running app has the pid. The app's
// did-hide or did-unhide notification reports the outcome.
int sk_app_set_hidden(int pid, int hidden) {
	@autoreleasepool {
		NSRunningApplication *a = [NSRunningApplication runningApplicationWithProcessIdentifier:(pid_t)pid];
		if (!a) return -1;
		BOOL ok = hidden ? [a hide] : [a unhide];
		return ok ? 0 : 1;
	}
}
