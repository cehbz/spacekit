#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>
#include <dlfcn.h>
#include <string.h>

char *sk_bundle_id_for_pid(int pid) {
	NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:(pid_t)pid];
	NSString *bid = app.bundleIdentifier;
	if (!bid) return NULL;
	return strdup([bid UTF8String]);
}
