package main

import (
	"fmt"
	"log"
)

// failure is a line the agent writes when something went wrong: a fixed
// prefix naming its kind, then its variable parts. A failure that names a
// window carries the window's title apart, between head and tail, so that
// the unified log can keep it private.
type failure struct {
	head   string
	title  string
	tail   string
	titled bool
}

// failf is a failure naming no window.
func failf(format string, a ...any) failure {
	return failure{head: fmt.Sprintf(format, a...)}
}

// titledFailure is a failure naming a window, its title between head and tail.
func titledFailure(head, title, tail string) failure {
	return failure{head: head, title: title, tail: tail, titled: true}
}

// String is the failure's line as watch.log has it, the title in place.
func (f failure) String() string { return f.head + f.title + f.tail }

// unifiedLog is the macOS unified log at error level, read by the user's
// monitor.
type unifiedLog interface {
	Error(failure)
}

// failureSink writes each failure to watch.log (file) and, when the agent
// has wired one, to the unified log.
type failureSink struct {
	file    *log.Logger
	unified unifiedLog // nil: watch.log only (every command but watch)
}

func (s failureSink) fail(f failure) {
	s.file.Print(f.String())
	if s.unified != nil {
		s.unified.Error(f)
	}
}

// failures is the agent's sink: the standard logger, which watch points at
// watch.log, and the unified log once watch wires it.
var failures = failureSink{file: log.Default()}

// exitFailure is the error a command exits on.
func exitFailure(err error) failure { return failf("spacekeeper: %v", err) }
