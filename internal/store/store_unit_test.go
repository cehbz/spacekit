package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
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
	if err := s.RecordLogin(session, []App{{Name: "term"}}); err != nil {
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
	if err := s.Apply(arr, later, t0, "look", []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(1, "s1", full)}}); err != nil {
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
	qs := append([]string{schema}, migrations[:8]...)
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
	if m, err := s.Managed(App{Bundle: "a.app", Name: "A"}); err != nil || !m {
		t.Fatalf("Managed(A) = %v, %v; want managed", m, err)
	}
}

// A marked record is owed nothing: marking drops its dirty mark, binding it
// in a later login marks it dirty nowhere, and a prune past the marking
// change keeps that change, which the mark refers to.
func TestAMarkedRecordIsOwedNothingAndItsChangeOutlivesPrune(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if _, err := s.OweAll(arr, session, t0, "owe", []uint32{42}); err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(arr, session, t0, "window settled",
		[]arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S1", full)}}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM owed WHERE window_id = ?`, r.Window); n != 0 {
		t.Fatalf("a marked record is dirty in %d arrangement(s), want none", n)
	}
	later := session.Add(24 * time.Hour)
	if err := s.Bind(arr, later, t0.Add(24*time.Hour), "startup", []Bound{{Window: r.Window, Seen: seen(43, "S1", half)}}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM owed WHERE window_id = ?`, r.Window); n != 0 {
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

// Owing every window on screen leaves a marked record undirty, and the count
// of dirty windows leaves it out.
func TestOweAllLeavesAMarkedRecordUndirty(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	adoptNew(t, s, arr, 43, "S1", half)
	if err := s.Apply(arr, session, t0, "window settled",
		[]arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S1", full)}}); err != nil {
		t.Fatal(err)
	}
	n, err := s.OweAll(arr, session, t0, "owe", []uint32{42, 43})
	if err != nil {
		t.Fatal(err)
	}
	if d := count(t, s, `SELECT COUNT(*) FROM owed WHERE window_id = ?`, r.Window); d != 0 {
		t.Fatalf("owe made a marked record dirty in %d arrangement(s), want none", d)
	}
	if n != 1 {
		t.Fatalf("OweAll = %d dirty, want 1: the unmarked window only", n)
	}
}

// Undoing a placement change of a record a later change marked restores the
// placement and leaves the record undirty.
func TestUndoOfAPlacementChangeLeavesAMarkedRecordUndirty(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if err := s.Apply(arr, session, t0.Add(time.Minute), "look",
		[]arrangement.Decision{{Kind: arrangement.Adopt, Window: r.Window, Seen: seen(42, "S2", half)}}); err != nil {
		t.Fatal(err)
	}
	moved := int64(count(t, s, `SELECT MAX(id) FROM change`))
	if err := s.Apply(arr, session, t0.Add(2*time.Minute), "window settled",
		[]arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S2", half)}}); err != nil {
		t.Fatal(err)
	}
	if reverted, _, err := s.Undo(moved, t0.Add(3*time.Minute)); err != nil || reverted != 1 {
		t.Fatalf("Undo = %d, %v; want the placement reverted", reverted, err)
	}
	if d := count(t, s, `SELECT COUNT(*) FROM owed WHERE window_id = ?`, r.Window); d != 0 {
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
		if err := s.Apply(arr, session, at, "window settled",
			[]arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S1", full)}}); err != nil {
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
	if d := count(t, s, `SELECT COUNT(*) FROM owed WHERE window_id = ?`, r.Window); d != 0 {
		t.Fatalf("the undo made a marked record dirty in %d arrangement(s), want none", d)
	}
}
