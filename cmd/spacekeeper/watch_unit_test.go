package main

import (
	"bytes"
	"log"
	"os"
	"testing"

	"github.com/cehbz/spacekit/internal/arrangement"
)

// An app both dirty and restored in one reconciliation is named once.
func TestLogAppDecisionsNamesAnAppOnce(t *testing.T) {
	var buf bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	b := arrangement.AppSeen{RunningApp: arrangement.RunningApp{App: arrangement.App{Bundle: "b.app", Name: "B"}, PID: 21}}
	a := arrangement.AppSeen{RunningApp: arrangement.RunningApp{App: arrangement.App{Name: "A"}, PID: 20}, Hidden: true}
	logAppDecisions("startup", []arrangement.AppDecision{
		{Kind: arrangement.Dirty, Seen: b}, {Kind: arrangement.Restore, Seen: b, Want: true},
		{Kind: arrangement.Dirty, Seen: a}, {Kind: arrangement.Restore, Seen: a},
	})
	want := "reconcile (startup): apps adopted 0, dirty 2, restored 2, clean 0, failed 0: B; A\n"
	if buf.String() != want {
		t.Fatalf("log:\n%s\nwant %q", buf.String(), want)
	}
}
