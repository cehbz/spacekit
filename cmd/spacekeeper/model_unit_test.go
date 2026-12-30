package main

import (
	"bytes"
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/bus"
	"github.com/cehbz/spacekit/internal/store"
)

// faultyStore is a store in which every fixture app is managed, with a side
// connection to its database through which a test renames a table, so that
// the store calls reading it fail.
func faultyStore(t *testing.T) (*store.Store, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	manage(t, st, fixtureApps...)
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return st, db
}

func execSQL(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

// idleModel is a model on st for the login session begun at that day of
// November 2026, its reconciliations called by the test rather than by events.
func idleModel(st *store.Store, day int, clock *testClock) *model {
	m := newModel(bus.New(), st, defaultConfig())
	m.session = func() time.Time { return time.Date(2026, 11, day, 7, 0, 0, 0, time.UTC) }
	m.now = clock.now
	m.pic = withKind(twoWindows(), kindStandard, 1, 2)
	return m
}

// A store error reading whether an app is managed is an error, not an
// unmanaged app.
func TestManagedOnlyFailsOnAStoreError(t *testing.T) {
	st, db := faultyStore(t)
	m := idleModel(st, 7, &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)})
	if got, err := m.managedOnly(seenWindows(m.pic)); err != nil || len(got) != 2 {
		t.Fatalf("managedOnly = %d windows, %v; want both, no error", len(got), err)
	}
	execSQL(t, db, `ALTER TABLE app RENAME TO app_gone`)
	if got, err := m.managedOnly(seenWindows(m.pic)); err == nil {
		t.Fatalf("managedOnly with the app table gone = %d windows, no error; want an error", len(got))
	}
}

// The login's first reconciliation stays the first until one completes: a retry
// after a failure past the login's recording still binds as the login's first
// reconciliation.
func TestLoginsFirstReconcileIsPendingUntilOneCompletes(t *testing.T) {
	st, db := faultyStore(t)
	clock := &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)}
	m := idleModel(st, 7, clock)
	session, all := m.session(), seenWindows(m.pic)
	execSQL(t, db, `ALTER TABLE arrangement RENAME TO arrangement_gone`)
	m.reconcile("startup", nil, nil, false, nil) // records the login, then fails
	execSQL(t, db, `ALTER TABLE arrangement_gone RENAME TO arrangement`)
	if login, err := m.recordLogin(session, clock.now(), all); err != nil || !login.pending {
		t.Fatalf("after a failed first reconciliation recordLogin = %+v, %v; want the login's first reconciliation", login, err)
	}
	m.reconcile("startup (retry)", nil, nil, false, nil)
	if login, err := m.recordLogin(session, clock.now(), all); err != nil || login.pending {
		t.Fatalf("after a completed reconciliation recordLogin = %+v, %v; want a later reconciliation", login, err)
	}
}

// A window marked dirty whose app is unmanaged is not reconciled at the tick:
// with only it marked, the tick reconciles nothing; with a managed window marked
// too, it reconciles.
func TestTickSkipsMarksOfUnmanagedApps(t *testing.T) {
	st, _ := faultyStore(t)
	clock := &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)}
	m := idleModel(st, 7, clock)
	m.reconcile("startup", nil, nil, false, nil) // adopts windows 1 (A) and 2 (B)
	arr, err := st.Arrangement(displaySet(m.pic.spaces))
	if err != nil {
		t.Fatal(err)
	}
	m.cfg.Unmanaged = []string{"b.app"}
	if _, err := st.MarkAllDirty(arr, m.session(), clock.now(), "dirty", []uint32{2}); err != nil {
		t.Fatal(err)
	}
	clock.reads = 0
	m.reconcileMarked()
	if clock.reads != 0 {
		t.Fatal("the tick reconciled with only listed B's window 2 marked")
	}
	if _, err := st.MarkAllDirty(arr, m.session(), clock.now(), "dirty", []uint32{1}); err != nil {
		t.Fatal(err)
	}
	clock.reads = 0
	m.reconcileMarked()
	if clock.reads == 0 {
		t.Fatal("the tick did not reconcile with managed A's window 1 marked")
	}
}

// A launch that leaves windows expected logs how many, once: B's window 2 at
// its relaunch, and nothing for A, whose window is still open, or for B's
// launch seen again.
func TestALaunchLogsHowManyWindowsItExpects(t *testing.T) {
	st, _ := faultyStore(t)
	clock := &testClock{at: time.Date(2026, 11, 7, 7, 1, 0, 0, time.UTC)}
	m := idleModel(st, 7, clock)
	m.reconcile("startup", nil, nil, false, nil) // adopts windows 1 (A) and 2 (B)
	if err := st.End(m.session(), 2, clock.now()); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	flags := log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	a, b := running(appA, 20), running(appB, 21)
	a.Launched = clock.now().Add(time.Minute)
	b.Launched = a.Launched
	for _, r := range []arrangement.RunningApp{a, b, b} {
		if err := m.launch(r); err != nil {
			t.Fatal(err)
		}
	}
	if want := "B (pid 21) launched: 1 window(s) expected\n"; logged.String() != want {
		t.Fatalf("log:\n%s\nwant %q", logged.String(), want)
	}
}
