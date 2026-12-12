package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/layout"
	"github.com/cehbz/spacekit/internal/skylight"
)

// fakeUnifiedLog records the failures written to it.
type fakeUnifiedLog struct {
	mu  sync.Mutex
	got []failure
}

func (f *fakeUnifiedLog) Error(x failure) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, x)
}

func (f *fakeUnifiedLog) failures() []failure {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]failure(nil), f.got...)
}

// captureFailures points the agent's sink at a buffer standing for watch.log
// and a fake unified log for the test's duration.
func captureFailures(t *testing.T) (*bytes.Buffer, *fakeUnifiedLog) {
	t.Helper()
	var buf bytes.Buffer
	u := &fakeUnifiedLog{}
	saved := failures
	failures = failureSink{file: log.New(&buf, "", 0), unified: u}
	t.Cleanup(func() { failures = saved })
	return &buf, u
}

// reachedBoth checks that a failure whose line starts with prefix reached
// watch.log as that line and the unified log, untitled.
func reachedBoth(t *testing.T, file *bytes.Buffer, u *fakeUnifiedLog, prefix string) {
	t.Helper()
	var line string
	for _, l := range strings.Split(file.String(), "\n") {
		if strings.HasPrefix(l, prefix) {
			line = l
			break
		}
	}
	if line == "" {
		t.Fatalf("watch.log:\n%s\nwant a line starting %q", file.String(), prefix)
	}
	for _, f := range u.failures() {
		if f.String() == line {
			if f.titled {
				t.Fatalf("unified log got %+v, want it untitled", f)
			}
			return
		}
	}
	t.Fatalf("unified log got %+v, want %q", u.failures(), line)
}

func TestReconcileFailureReachesBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	st, db := faultyStore(t)
	m := idleModel(st, 7, &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)})
	execSQL(t, db, `ALTER TABLE arrangement RENAME TO arrangement_gone`)
	m.reconcile("startup", nil, nil, false, nil)
	reachedBoth(t, file, u, "reconcile (startup) failed: ")
}

func TestTickReconcileFailureReachesBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	st, db := faultyStore(t)
	m := idleModel(st, 7, &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)})
	execSQL(t, db, `ALTER TABLE arrangement RENAME TO arrangement_gone`)
	m.reconcileMarked()
	reachedBoth(t, file, u, "reconcile (tick) failed: ")
}

func TestTitlesFailureReachesBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	st, db := faultyStore(t)
	m := idleModel(st, 7, &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)})
	m.reconcile("startup", nil, nil, false, nil)
	m.pic.settled = map[uint32]string{1: "uno"}
	execSQL(t, db, `CREATE TRIGGER no_titles BEFORE UPDATE OF title ON window BEGIN SELECT RAISE(ABORT, 'titles refused'); END`)
	m.reconcile("window settled", []uint32{1}, nil, false, nil)
	reachedBoth(t, file, u, "reconcile (window settled): titles: ")
}

func TestPruneFailuresReachBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	st, db := faultyStore(t)
	p := newPruner(bus.New(), st, 9)
	execSQL(t, db, `ALTER TABLE binding RENAME TO binding_gone`)
	execSQL(t, db, `ALTER TABLE stream RENAME TO stream_gone`)
	p.prune(time.Now())
	reachedBoth(t, file, u, "prune failed: ")
	reachedBoth(t, file, u, "prune stream failed: ")
}

// A failed restore names its window's title apart, so the unified log can keep
// it private; watch.log has the line as before.
func TestRestoreFailureReachesBothLogsWithTheTitleApart(t *testing.T) {
	file, u := captureFailures(t)
	logDecisions("restore ended", []arrangement.Decision{{Kind: arrangement.Failed, Window: 7,
		Seen: arrangement.Seen{Binding: 13, Name: "Google Chrome", Title: "Login | Charles Schwab Brokerage",
			Placement: arrangement.Placement{Space: "972AEF80-1F7C-4B2B-9C58-8C3C7E5A6F10", Frame: layout.Rect{X: 99, Y: 55, W: 814, H: 89}}},
		Want: arrangement.Placement{Space: "D1962D28-0000-0000-0000-000000000000", Frame: layout.Rect{X: 0, Y: 25, W: 1470, H: 900}}}})
	line := "restore failed: Google Chrome | Login | Charles Schwab B at 972AEF80 99,55 814x89; target D1962D28 0,25 1470x900"
	if !strings.Contains(file.String(), line+"\n") {
		t.Fatalf("watch.log:\n%s\nwant a line %q", file.String(), line)
	}
	want := titledFailure("restore failed: Google Chrome | ", "Login | Charles Schwab B", " at 972AEF80 99,55 814x89; target D1962D28 0,25 1470x900")
	if got := u.failures(); len(got) != 1 || got[0] != want {
		t.Fatalf("unified log got %+v, want %+v", got, want)
	}
}

func TestAppRestoreFailureReachesBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	logAppDecisions("restore ended", []arrangement.AppDecision{{Kind: arrangement.Failed,
		Seen: arrangement.AppSeen{RunningApp: arrangement.RunningApp{App: arrangement.App{Bundle: "jp.naver.line.mac", Name: "LINE"}, PID: 21}},
		Want: true}})
	line := "restore failed: LINE shown; target hidden"
	if !strings.Contains(file.String(), line+"\n") {
		t.Fatalf("watch.log:\n%s\nwant a line %q", file.String(), line)
	}
	reachedBoth(t, file, u, line)
}

// A hide or show the restorer could not order, such as one AppKit answered
// YES, reaches both logs, since a YES may mean macOS fixed AppKit's check.
func TestAppOrderFailureReachesBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	o := &fakeOrders{calls: make(chan string, 1), appErr: errors.New("app 21: AppKit returned YES")}
	line := appRestore(running(arrangement.App{Bundle: "jp.naver.line.mac", Name: "LINE"}, 21), true)
	appStep("hide", []arrangement.AppDecision{line}).issue(o, nil)
	reachedBoth(t, file, u, "hide LINE (pid 21): app 21: AppKit returned YES")
}

// spaceListFails is a fakeReader whose space list cannot be read.
type spaceListFails struct{ *fakeReader }

func (spaceListFails) spaceList() ([]skylight.Display, error) {
	return nil, errors.New("no displays")
}

func TestScreenReadFailuresReachBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	r := &fakeReader{pic: testPicture(), fullReadErrs: 1}
	sc := newScreen(bus.New(), spaceListFails{r}, func(fn func()) { fn() })
	sc.send = func([]uint32) error { return nil }
	sc.seed()
	reachedBoth(t, file, u, "screen (startup): read failed: ")
	sc.seed()
	r.fullReadErrs = 1
	sc.validate("tick")
	reachedBoth(t, file, u, "validate (tick): read failed: ")
	sc.readSpaces()
	reachedBoth(t, file, u, "screen: reading spaces failed: ")
}

// The error the agent exits on at start, a bad config file, reaches both.
func TestExitFailureReachesBothLogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("unmanged = [\"b.app\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := readConfig(path)
	if err == nil {
		t.Fatal("readConfig of an unknown key: no error")
	}
	var file bytes.Buffer
	u := &fakeUnifiedLog{}
	failureSink{file: log.New(&file, "", 0), unified: u}.fail(exitFailure(err))
	reachedBoth(t, &file, u, "spacekeeper: config "+path+": unknown keys unmanged")
}

// Without a unified log wired (every command but watch) a failure goes to
// the file alone.
func TestFailureWithoutUnifiedLogGoesToTheFile(t *testing.T) {
	var file bytes.Buffer
	failureSink{file: log.New(&file, "", 0)}.fail(failf("prune failed: %v", errors.New("x")))
	if file.String() != "prune failed: x\n" {
		t.Fatalf("file got %q, want the line", file.String())
	}
}

func TestJournalFailureReachesBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	st, db := faultyStore(t)
	b := bus.New()
	j := newJournal(b, st)
	execSQL(t, db, `ALTER TABLE stream RENAME TO stream_gone`)
	b.Publish(Tick{N: 1})
	b.Close()
	j.run()
	reachedBoth(t, file, u, "journal: ")
}

// The agent's bus reports a subscriber's first dropped event as a failure.
func TestBusDropReachesBothLogs(t *testing.T) {
	file, u := captureFailures(t)
	b := newAgentBus()
	b.Subscribe("slow")
	for i := 0; i <= bus.Depth; i++ {
		b.Publish(Tick{N: i})
	}
	reachedBoth(t, file, u, "bus: slow fell 4096 events behind; dropping")
}
