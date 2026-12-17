package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
)

func TestFirstReconcileOfLogin(t *testing.T) {
	first := func(s *Store, at time.Time) bool {
		t.Helper()
		ok, err := s.FirstReconcileOfLogin(at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	s := open(t)
	if !first(s, session) {
		t.Fatal("empty store: want the first reconciliation of the login")
	}
	if err := s.RecordLogin(session, []arrangement.App{{Name: "term"}}); err != nil {
		t.Fatal(err)
	}
	if first(s, session) {
		t.Fatal("after an app's login is recorded: want not the first reconciliation")
	}
	later := session.Add(24 * time.Hour)
	if !first(s, later) {
		t.Fatal("another login session: want the first reconciliation")
	}
	arr := arrangementWith(t, s, "D1", "s1")
	if err := s.Record(arrangement.Change{Arr: arr, Session: later, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(1, "s1", full)}}}); err != nil {
		t.Fatal(err)
	}
	if first(s, later) {
		t.Fatal("after a binding in the session: want not the first reconciliation")
	}
}

// Opening a version-8 store seeds each app's logins from its binding history:
// an app is present at a login when a window of it was adopted or bound
// within 5 minutes of the login's first adopt or bind.
func TestOpenSeedsAppLoginsFromBindingHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v8.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // the setup's Fatalf paths
	db.SetMaxOpenConns(1)
	l1, l2 := session.Unix(), session.Add(24*time.Hour).Unix()
	first1, first2 := l1*1000+100000, l2*1000+50000
	minute := time.Minute.Milliseconds()
	qs := append([]string{schemaV0}, migrations[:8]...)
	qs = append(qs,
		`PRAGMA user_version = 8`,
		`INSERT INTO app(id, bundle, name) VALUES (1, 'a.app', 'A'), (2, 'b.app', 'B'), (3, '', 'C')`,
		`INSERT INTO window(id, app_id, title, first_seen) VALUES (1, 1, 'a', 0), (2, 2, 'b', 0), (3, 3, 'c', 0)`,
		fmt.Sprintf(`INSERT INTO binding(window_id, session, wid) VALUES
		  (1, %[1]d, 11), (2, %[1]d, 12), (3, %[1]d, 13), (1, %[2]d, 21), (2, %[2]d, 22)`, l1, l2),
		fmt.Sprintf(`INSERT INTO change(id, at, cause) VALUES
		  (1, %d, 'startup'), (2, %d, 'window settled'), (3, %d, 'window settled'),
		  (4, %d, 'startup'), (5, %d, 'window settled')`,
			first1, first1+4*minute, first1+6*minute, first2, first2+6*minute),
		// Login 1: A at the first reconciliation, B 4 minutes after it, C 6 minutes.
		// Login 2: A bound at the first reconciliation, C only marked dirty then, B
		// bound 6 minutes after it.
		`INSERT INTO event(change_id, window_id, kind) VALUES
		  (1, 1, 'adopted'), (2, 2, 'adopted'), (3, 3, 'adopted'),
		  (4, 1, 'bound'), (4, 3, 'dirty'), (5, 2, 'bound')`)
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows, err := s.db.Query(`SELECT app_id, session FROM app_login ORDER BY app_id, session`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][2]int64
	for rows.Next() {
		var r [2]int64
		if err := rows.Scan(&r[0], &r[1]); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := [][2]int64{{1, l1}, {1, l2}, {2, l1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("app_login = %v, want %v: A at both logins, B 4 minutes into login 1, C never", got, want)
	}
	if m, err := s.Managed(arrangement.App{Bundle: "a.app", Name: "A"}); err != nil || !m {
		t.Fatalf("Managed(A) = %v, %v; want managed", m, err)
	}
}

// A marked record is never dirty: marking drops its dirty mark, binding it
// in a later login marks it dirty nowhere, and a prune past the marking
// change keeps that change, which the mark refers to.
func TestAMarkedRecordIsNeverDirtyAndItsChangeOutlivesPrune(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if _, err := s.MarkAllDirty(arr, session, t0, "dirty", []uint32{42}); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "window settled", Windows: []arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM dirty WHERE window_id = ?`, r.Window); n != 0 {
		t.Fatalf("a marked record is dirty in %d arrangement(s), want none", n)
	}
	later := session.Add(24 * time.Hour)
	if err := s.Bind(arr, later, t0.Add(24*time.Hour), "startup", []Bound{{Window: r.Window, Seen: seen(43, "S1", half)}}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM dirty WHERE window_id = ?`, r.Window); n != 0 {
		t.Fatalf("a marked record bound again is dirty in %d arrangement(s), want none", n)
	}
	rs, err := s.Recorded(arr, later)
	if err != nil || len(rs) != 1 || rs[0].Binding != 43 || !rs[0].Unkept {
		t.Fatalf("Recorded = %+v, %v; want the record bound as 43 and marked", rs, err)
	}
	if _, err := s.Prune(t0.Add(48*time.Hour), later, 9); err != nil {
		t.Fatalf("prune past the marking change: %v", err)
	}
	if w, err := s.Window(r.Window); err != nil || w.UnkeptBy == 0 {
		t.Fatalf("after a prune the record is marked by %d (%v), want the mark kept", w.UnkeptBy, err)
	}
}

// Marking every window on screen dirty leaves a marked record clean, and the
// count of dirty windows leaves it out.
func TestMarkAllDirtyLeavesAMarkedRecordClean(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	adoptNew(t, s, arr, 43, "S1", half)
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "window settled", Windows: []arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}
	n, err := s.MarkAllDirty(arr, session, t0, "dirty", []uint32{42, 43})
	if err != nil {
		t.Fatal(err)
	}
	if d := count(t, s, `SELECT COUNT(*) FROM dirty WHERE window_id = ?`, r.Window); d != 0 {
		t.Fatalf("MarkAllDirty made a marked record dirty in %d arrangement(s), want none", d)
	}
	if n != 1 {
		t.Fatalf("MarkAllDirty = %d dirty, want 1: the unmarked window only", n)
	}
}

// Undoing a placement change of a record a later change marked restores the
// placement and leaves the record undirty.
func TestUndoOfAPlacementChangeLeavesAMarkedRecordUndirty(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(time.Minute), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: r.Window, Seen: seen(42, "S2", half)}}}); err != nil {
		t.Fatal(err)
	}
	moved := int64(count(t, s, `SELECT MAX(id) FROM change`))
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(2 * time.Minute), Cause: "window settled", Windows: []arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S2", half)}}}); err != nil {
		t.Fatal(err)
	}
	if reverted, _, err := s.Undo(moved, t0.Add(3*time.Minute)); err != nil || reverted != 1 {
		t.Fatalf("Undo = %d, %v; want the placement reverted", reverted, err)
	}
	if d := count(t, s, `SELECT COUNT(*) FROM dirty WHERE window_id = ?`, r.Window); d != 0 {
		t.Fatalf("the undo made a marked record dirty in %d arrangement(s), want none", d)
	}
}

// Undoing a change whose mark a later change superseded leaves the mark as
// the later change set it.
func TestUndoOfASupersededMarkLeavesTheMark(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	mark := func(at time.Time) int64 {
		t.Helper()
		if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: at, Cause: "window settled", Windows: []arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S1", full)}}}); err != nil {
			t.Fatal(err)
		}
		return int64(count(t, s, `SELECT MAX(id) FROM change`))
	}
	first := mark(t0.Add(time.Minute))
	later := mark(t0.Add(2 * time.Minute))
	if reverted, _, err := s.Undo(first, t0.Add(3*time.Minute)); err != nil || reverted != 0 {
		t.Fatalf("Undo = %d, %v; want nothing reverted", reverted, err)
	}
	if w, err := s.Window(r.Window); err != nil || w.UnkeptBy != later {
		t.Fatalf("after the undo the record is marked by change %d (%v), want %d", w.UnkeptBy, err, later)
	}
	if d := count(t, s, `SELECT COUNT(*) FROM dirty WHERE window_id = ?`, r.Window); d != 0 {
		t.Fatalf("the undo made a marked record dirty in %d arrangement(s), want none", d)
	}
}

// Opening a version-10 store renames its table of dirty windows and rewrites
// the old event kind and change cause to dirty.
func TestOpenRenamesTheDirtyTableAndRewritesItsOldRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v10.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // the setup's Fatalf paths
	db.SetMaxOpenConns(1)
	qs := append([]string{schemaV0}, migrations[:10]...)
	qs = append(qs,
		`PRAGMA user_version = 10`,
		`INSERT INTO app(id, bundle, name) VALUES (1, 'a.app', 'A')`,
		`INSERT INTO window(id, app_id, title, first_seen) VALUES (1, 1, 'a', 0)`,
		`INSERT INTO arrangement(id, display_set) VALUES (1, 'D1')`,
		`INSERT INTO change(id, at, cause) VALUES (1, 1790000100000, 'manual owe')`,
		`INSERT INTO owed(window_id, arrangement_id, progress, since) VALUES (1, 1, 1, 1)`,
		`INSERT INTO event(change_id, window_id, kind) VALUES (1, 1, 'owed')`)
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n := count(t, s, `SELECT COUNT(*) FROM dirty WHERE window_id = 1 AND arrangement_id = 1 AND progress = 1`); n != 1 {
		t.Fatalf("dirty rows for the window = %d, want 1", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM event WHERE kind = 'dirty'`); n != 1 {
		t.Fatalf("events of kind dirty = %d, want 1", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM change WHERE cause = 'dirty'`); n != 1 {
		t.Fatalf("changes with cause dirty = %d, want 1", n)
	}
	if v := count(t, s, `PRAGMA user_version`); v != len(migrations) {
		t.Fatalf("user_version = %d, want %d", v, len(migrations))
	}
}

// Opening a version-11 store rewrites what the journal and the stream stored
// of a restore, which they called a put: the event kind, the change cause,
// the stream kinds and the cause inside a stream payload.
func TestOpenRewritesTheOldNamesOfARestore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v11.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // the setup's Fatalf paths
	db.SetMaxOpenConns(1)
	qs := append([]string{schemaV0}, migrations[:11]...)
	qs = append(qs,
		`PRAGMA user_version = 11`,
		`INSERT INTO app(id, bundle, name) VALUES (1, 'a.app', 'A')`,
		`INSERT INTO window(id, app_id, title, first_seen) VALUES (1, 1, 'a', 0)`,
		`INSERT INTO change(id, at, cause) VALUES (1, 1790000100000, 'put ended')`,
		`INSERT INTO change(id, at, cause) VALUES (2, 1790000200000, 'window settled')`,
		`INSERT INTO event(change_id, window_id, kind) VALUES (1, 1, 'put')`,
		`INSERT INTO event(change_id, window_id, kind) VALUES (2, 1, 'clean')`,
		`INSERT INTO stream(at, kind, payload) VALUES (1, 'put wanted', '{"Windows":1}')`,
		`INSERT INTO stream(at, kind, payload) VALUES (2, 'put started', '{}')`,
		`INSERT INTO stream(at, kind, payload) VALUES (3, 'put ended', '{"Cancelled":false}')`,
		`INSERT INTO stream(at, kind, payload) VALUES (4, 'target changed', '{"Cause":"put ended","Decisions":[]}')`,
		`INSERT INTO stream(at, kind, payload) VALUES (5, 'target changed', '{"Cause":"window settled","Decisions":[]}')`)
	for _, q := range qs {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM event WHERE kind = 'restored'`:                                               1,
		`SELECT COUNT(*) FROM event WHERE kind = 'put'`:                                                    0,
		`SELECT COUNT(*) FROM event WHERE kind = 'clean'`:                                                  1,
		`SELECT COUNT(*) FROM change WHERE cause = 'restore ended'`:                                        1,
		`SELECT COUNT(*) FROM change WHERE cause LIKE 'put%'`:                                              0,
		`SELECT COUNT(*) FROM change WHERE cause = 'window settled'`:                                       1,
		`SELECT COUNT(*) FROM stream WHERE kind IN ('restore wanted', 'restore started', 'restore ended')`: 3,
		`SELECT COUNT(*) FROM stream WHERE kind LIKE 'put%'`:                                               0,
		`SELECT COUNT(*) FROM stream WHERE payload LIKE '%"Cause":"restore ended"%'`:                       1,
		`SELECT COUNT(*) FROM stream WHERE payload LIKE '%put%'`:                                           0,
		`SELECT COUNT(*) FROM stream WHERE payload LIKE '%"Cause":"window settled"%'`:                      1,
	} {
		if n := count(t, s, q); n != want {
			t.Fatalf("%s = %d, want %d", q, n, want)
		}
	}
}

// shape lists a store's tables with their columns and foreign keys, and its
// indexes with their uniqueness, origin, columns and WHERE clause.
func shape(t *testing.T, s *Store) []string {
	t.Helper()
	query := func(q string, args ...any) []string {
		t.Helper()
		rows, err := s.db.Query(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				t.Fatal(err)
			}
			out = append(out, l)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	var out []string
	for _, tbl := range query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`) {
		out = append(out, "table "+tbl)
		for _, c := range query(`SELECT name || ':' || type || ':' || [notnull] || ':' || COALESCE(dflt_value, '') || ':' || pk
			FROM pragma_table_info(?) ORDER BY cid`, tbl) {
			out = append(out, "  column "+c)
		}
		for _, f := range query(`SELECT id || ':' || seq || ':' || "table" || '.' || COALESCE("to", '') || ' from ' || "from"
			FROM pragma_foreign_key_list(?) ORDER BY id, seq`, tbl) {
			out = append(out, "  foreign key "+f)
		}
		for _, ix := range query(`SELECT name || ' unique=' || [unique] || ' origin=' || origin || ' partial=' || partial
			FROM pragma_index_list(?) ORDER BY name`, tbl) {
			name := strings.Fields(ix)[0]
			cols := query(`SELECT COALESCE(name, '<expr>') || ':' || desc || ':' || coll FROM pragma_index_xinfo(?) WHERE key = 1 ORDER BY seqno`, name)
			where := query(`SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'index' AND name = ?`, name)
			clause := ""
			if len(where) == 1 {
				if i := strings.Index(where[0], " WHERE "); i >= 0 {
					clause = strings.Join(strings.Fields(where[0][i:]), " ")
				}
			}
			out = append(out, "  index "+ix+" ("+strings.Join(cols, ", ")+")"+clause)
		}
	}
	return out
}

// A fresh store takes schema.sql whole and a version-10 store is migrated:
// both end with the same tables, columns and indexes, at the same version.
func TestFreshStoreAndMigratedStoreHaveTheSameSchema(t *testing.T) {
	fresh, err := Open(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()

	path := filepath.Join(t.TempDir(), "v10.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // the setup's Fatalf paths
	db.SetMaxOpenConns(1)
	for _, q := range append(append([]string{schemaV0}, migrations[:10]...), `PRAGMA user_version = 10`) {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	migrated, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()

	if got, want := shape(t, migrated), shape(t, fresh); !reflect.DeepEqual(got, want) {
		t.Fatalf("migrated store:\n%s\nfresh store:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for name, s := range map[string]*Store{"fresh": fresh, "migrated": migrated} {
		if v := count(t, s, `PRAGMA user_version`); v != len(migrations) {
			t.Fatalf("%s store: user_version = %d, want %d", name, v, len(migrations))
		}
	}
}

// Opening a current store again leaves it as it was: schema.sql is for fresh
// stores only, so no table of an earlier version comes back.
func TestOpeningACurrentStoreAgainRecreatesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "again.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	want := shape(t, s)
	s.Close()
	for i := 0; i < 2; i++ {
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := shape(t, s); !reflect.DeepEqual(got, want) {
			t.Fatalf("after reopening %d time(s):\n%s\nwant:\n%s", i+1, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if n := count(t, s, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'owed'`); n != 0 {
			t.Fatalf("an owed table came back after reopening %d time(s)", i+1)
		}
		s.Close()
	}
}

// quitSetup records windows 1 and 2 of one app bound in session, and returns
// the app, the arrangement and their records.
func quitSetup(t *testing.T, s *Store) (arrangement.App, int64, []arrangement.Recorded) {
	t.Helper()
	arr := arrangementWith(t, s, "D1", "S1")
	a := arrangement.App{Bundle: "com.example", Name: "Example"}
	return a, arr, []arrangement.Recorded{adoptNew(t, s, arr, 1, "S1", full), adoptNew(t, s, arr, 2, "S1", half)}
}

// A quit that ended no window of the app leaves the app's earlier quit.
func TestAQuitThatEndedNoWindowOfTheAppLeavesTheEarlierQuit(t *testing.T) {
	s := open(t)
	a, _, rs := quitSetup(t, s)
	if n, err := s.RecordQuit(a, session, t0, []uint32{1}); err != nil || n != 1 {
		t.Fatalf("RecordQuit = %d, %v; want 1", n, err)
	}
	if n, err := s.RecordQuit(a, session, t0.Add(time.Minute), []uint32{99}); err != nil || n != 0 {
		t.Fatalf("RecordQuit of an unbound id = %d, %v; want 0", n, err)
	}
	if err := s.Relaunched(a, session, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := s.QuitWithRelaunchedSince(session, t0)
	if err != nil || !reflect.DeepEqual(got, map[int64]bool{rs[0].Window: true}) {
		t.Fatalf("QuitWithRelaunchedSince = %v, %v; want only window %d", got, err, rs[0].Window)
	}
}

// An app quits only with its own windows: another app's window whose id the
// quit also names stays out.
func TestAnAppQuitsOnlyWithItsOwnWindows(t *testing.T) {
	s := open(t)
	a, arr, rs := quitSetup(t, s)
	other := seen(3, "S1", full)
	other.Bundle, other.Name = "com.other", "Other"
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: other}}}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RecordQuit(a, session, t0, []uint32{1, 3}); err != nil || n != 1 {
		t.Fatalf("RecordQuit = %d, %v; want 1", n, err)
	}
	if err := s.Relaunched(a, session, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := s.QuitWithRelaunchedSince(session, t0)
	if err != nil || !reflect.DeepEqual(got, map[int64]bool{rs[0].Window: true}) {
		t.Fatalf("QuitWithRelaunchedSince = %v, %v; want only window %d", got, err, rs[0].Window)
	}
}

// A second launch leaves the first relaunch time.
func TestASecondLaunchLeavesTheFirstRelaunchTime(t *testing.T) {
	s := open(t)
	a, _, rs := quitSetup(t, s)
	if _, err := s.RecordQuit(a, session, t0, []uint32{1, 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.Relaunched(a, session, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.Relaunched(a, session, t0.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := s.QuitWithRelaunchedSince(session, t0.Add(time.Minute))
	if err != nil || len(got) != 2 || !got[rs[0].Window] || !got[rs[1].Window] {
		t.Fatalf("since the first launch = %v, %v; want both windows", got, err)
	}
	if got, err := s.QuitWithRelaunchedSince(session, t0.Add(2*time.Minute)); err != nil || len(got) != 0 {
		t.Fatalf("since after the first launch = %v, %v; want none", got, err)
	}
}

// A launch in another login session, or before the quit, is not the relaunch.
func TestOnlyALaterLaunchInTheQuitsSessionIsTheRelaunch(t *testing.T) {
	s := open(t)
	a, _, _ := quitSetup(t, s)
	if _, err := s.RecordQuit(a, session, t0, []uint32{1}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		session, at time.Time
	}{{session.Add(time.Hour), t0.Add(time.Minute)}, {session, t0.Add(-time.Minute)}} {
		if err := s.Relaunched(a, c.session, c.at); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.QuitWithRelaunchedSince(session, t0.Add(-time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("QuitWithRelaunchedSince = %v, %v; want none", got, err)
	}
	if err := s.Relaunched(a, session, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.QuitWithRelaunchedSince(session, t0.Add(-time.Hour)); err != nil || len(got) != 1 {
		t.Fatalf("after a later launch in the session = %v, %v; want the window", got, err)
	}
}

// Prune deletes a window the app quit with in an earlier session, and the quit
// row that held it.
func TestPruneDeletesAWindowAnAppQuitWithInAnEarlierSession(t *testing.T) {
	s := open(t)
	a, _, rs := quitSetup(t, s)
	if _, err := s.RecordQuit(a, session, t0, []uint32{1}); err != nil {
		t.Fatal(err)
	}
	later := session.Add(24 * time.Hour)
	if _, err := s.Prune(t0.Add(48*time.Hour), later, 0); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window WHERE id = ?`, rs[0].Window); n != 0 {
		t.Fatalf("window %d survived the prune", rs[0].Window)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM quit_window`); n != 0 {
		t.Fatalf("%d quit_window row(s) survived the prune", n)
	}
}

// DeleteAppRecords deletes the windows its app quit with.
func TestDeleteAppRecordsDeletesTheWindowsTheAppQuitWith(t *testing.T) {
	s := open(t)
	a, _, rs := quitSetup(t, s)
	if _, err := s.RecordQuit(a, session, t0, []uint32{1}); err != nil {
		t.Fatal(err)
	}
	n, err := s.DeleteAppRecords(a)
	if err != nil || n != 2 {
		t.Fatalf("DeleteAppRecords = %d, %v; want 2 windows", n, err)
	}
	if c := count(t, s, `SELECT COUNT(*) FROM window WHERE id = ?`, rs[0].Window); c != 0 {
		t.Fatalf("window %d survived", rs[0].Window)
	}
	if c := count(t, s, `SELECT COUNT(*) FROM quit_window`); c != 0 {
		t.Fatalf("%d quit_window row(s) survived", c)
	}
}

// Where a failed restore left the window is read back, in either form, from a
// fresh store and from a version-14 store brought up to date.
func TestRecordedReadsWhereAFailedRestoreLeftTheWindow(t *testing.T) {
	upgraded := filepath.Join(t.TempDir(), "v14.db")
	db, err := sql.Open("sqlite", "file:"+upgraded)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // the setup's Fatalf paths
	db.SetMaxOpenConns(1)
	for _, q := range append(append([]string{schemaV0}, migrations[:14]...), `PRAGMA user_version = 14`) {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	for name, path := range map[string]string{"fresh": filepath.Join(t.TempDir(), "new.db"), "upgraded": upgraded} {
		for form, left := range map[string]arrangement.Placement{
			"on a space": {Space: "S1", Frame: half},
			"fullscreen": arrangement.FullscreenOn("D1"),
		} {
			t.Run(name+" "+form, func(t *testing.T) {
				s, err := Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				arr := arrangementWith(t, s, "D1 "+form, "S1")
				r := adoptNew(t, s, arr, map[string]uint32{"on a space": 42, "fullscreen": 43}[form], "S1", full)
				if r.Left != nil {
					t.Fatalf("before any restore: left at %+v, want none", *r.Left)
				}
				at := seen(r.Binding, "S1", half)
				at.Placement = left
				ds := []arrangement.Decision{{Kind: arrangement.Dirty, Window: r.Window, Seen: at},
					{Kind: arrangement.Failed, Window: r.Window, Seen: at, Want: r.Placement}}
				if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: ds}); err != nil {
					t.Fatal(err)
				}
				rs, err := s.Recorded(arr, session)
				if err != nil {
					t.Fatal(err)
				}
				for _, got := range rs {
					if got.Window == r.Window && (got.Left == nil || *got.Left != left) {
						t.Fatalf("left at %+v, want %+v", got.Left, left)
					}
				}
			})
		}
	}
}
