package main

/*
#include <os/log.h>
#include <pthread.h>
#include <stdlib.h>

static os_log_t failure_log;
static pthread_once_t failure_log_once = PTHREAD_ONCE_INIT;

static void failure_log_create(void) {
	failure_log = os_log_create("bz.ceh.spacekeeper", "failure");
}

// log_failure writes msg to the unified log at error level, public.
static void log_failure(const char *msg) {
	pthread_once(&failure_log_once, failure_log_create);
	os_log_error(failure_log, "%{public}s", msg);
}

// log_titled_failure writes a failure naming a window: head and tail public,
// the window's title private, which the unified log redacts.
static void log_titled_failure(const char *head, const char *title, const char *tail) {
	pthread_once(&failure_log_once, failure_log_create);
	os_log_error(failure_log, "%{public}s%{private}s%{public}s", head, title, tail);
}
*/
import "C"

import "unsafe"

// osLog is the unified log, subsystem bz.ceh.spacekeeper, category failure.
type osLog struct{}

func (osLog) Error(f failure) {
	if !f.titled {
		msg := C.CString(f.String())
		defer C.free(unsafe.Pointer(msg))
		C.log_failure(msg)
		return
	}
	head, title, tail := C.CString(f.head), C.CString(f.title), C.CString(f.tail)
	defer C.free(unsafe.Pointer(head))
	defer C.free(unsafe.Pointer(title))
	defer C.free(unsafe.Pointer(tail))
	C.log_titled_failure(head, title, tail)
}
