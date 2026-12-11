package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/layout"
	"strings"
)

var (
	session = time.Unix(1790000000, 0)
	t0      = time.UnixMilli(1790000100000)
	full    = layout.Rect{X: 0, Y: 30, W: 1280, H: 1410}
	half    = layout.Rect{X: 0, Y: 517, W: 735, H: 923}
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func count(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// arrangementWith returns the arrangement for a display set with the given
// space keys recorded, as a reconciliation records them before placing windows.
func arrangementWith(t *testing.T, s *Store, displaySet string, keys ...string) int64 {
	t.Helper()
	arr, err := s.Arrangement(displaySet)
	if err != nil {
		t.Fatal(err)
	}
	spaces := make([]layout.SavedSpace, len(keys))
	for i, k := range keys {
		spaces[i] = layout.SavedSpace{UUID: k, DisplayUUID: "D1", Index: i}
	}
	if err := s.SetSpaces(arr, spaces); err != nil {
		t.Fatal(err)
	}
	return arr
}

func seen(wid uint32, space string, f layout.Rect) arrangement.Seen {
	return arrangement.Seen{Binding: wid, Bundle: "com.example", Name: "Example", PID: 9, Title: "t",
		Placement: arrangement.Placement{Space: space, Frame: f}}
}

func adoptNew(t *testing.T, s *Store, arr int64, wid uint32, space string, f layout.Rect) arrangement.Recorded {
	t.Helper()
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(wid, space, f)}}}); err != nil {
		t.Fatal(err)
	}
	rs, err := s.Recorded(arr, session)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Binding == wid {
			return r
		}
	}
	t.Fatalf("window %d not recorded", wid)
	return arrangement.Recorded{}
}

func TestArrangementIsOnePerDisplaySet(t *testing.T) {
	s := open(t)
	a, _ := s.Arrangement("D1,D2")
	b, _ := s.Arrangement("D1,D2")
	c, _ := s.Arrangement("D2")
	if a == 0 || a != b || c == a {
		t.Fatalf("ids: %d %d %d", a, b, c)
	}
}

func TestSpacesUpsert(t *testing.T) {
	s := open(t)
	arr, _ := s.Arrangement("D1")
	if err := s.SetSpaces(arr, []layout.SavedSpace{{UUID: "A", DisplayUUID: "D1", Index: 0}, {UUID: "B", DisplayUUID: "D1", Index: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSpaces(arr, []layout.SavedSpace{{UUID: "B", DisplayUUID: "D1", Index: 0}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Spaces(arr)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("a space no longer present keeps its row: got %+v", got)
	}
	for _, sp := range got {
		if sp.UUID == "B" && sp.Index != 0 {
			t.Fatalf("B's index should have been updated: %+v", sp)
		}
	}
}

func TestAdoptCreatesWindowBindingAndPlacement(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if r.Window == 0 || !r.Placed || r.Space != "S1" || r.Frame != full || r.Dirty {
		t.Fatalf("recorded = %+v", r)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window`); n != 1 {
		t.Fatalf("windows = %d", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM event WHERE kind = 'adopted'`); n != 1 {
		t.Fatalf("adopted events = %d", n)
	}
}

func TestAdoptAgainClosesTheOldVersion(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	r := adoptNew(t, s, arr, 42, "S1", full)
	err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(time.Minute), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: r.Window, Seen: seen(42, "S2", half)}}})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM placement WHERE window_id = ?`, r.Window); n != 2 {
		t.Fatalf("versions = %d, want 2", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM placement WHERE window_id = ? AND closed_by IS NULL`, r.Window); n != 1 {
		t.Fatalf("open versions = %d, want 1", n)
	}
	rs, _ := s.Recorded(arr, session)
	if len(rs) != 1 || rs[0].Space != "S2" || rs[0].Frame != half {
		t.Fatalf("recorded = %+v", rs)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window`); n != 1 {
		t.Fatalf("adopting a known window must not create another: %d", n)
	}
}

func TestRecordedIsScopedToLoginSessionAndArrangement(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1,D2", "S1")
	adoptNew(t, s, arr, 42, "S1", full)
	if rs, _ := s.Recorded(arr, session.Add(time.Hour)); len(rs) != 0 {
		t.Fatalf("another login session has no bindings: %+v", rs)
	}
	other, _ := s.Arrangement("D2")
	rs, _ := s.Recorded(other, session)
	if len(rs) != 1 || rs[0].Placed {
		t.Fatalf("bound this login session but not placed in the other arrangement: %+v", rs)
	}
}

func one(t *testing.T, s *Store, arr int64) arrangement.Recorded {
	t.Helper()
	rs, err := s.Recorded(arr, session)
	if err != nil || len(rs) != 1 {
		t.Fatalf("recorded = %+v, %v", rs, err)
	}
	return rs[0]
}

func TestDirtyThenClean(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Dirty, Window: r.Window, Seen: seen(42, "S1", half)}}}); err != nil {
		t.Fatal(err)
	}
	if got := one(t, s, arr); !got.Dirty || got.Progress != arrangement.Untried || got.Frame != full {
		t.Fatalf("dirty keeps its placement: %+v", got)
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Clean, Window: r.Window, Seen: seen(42, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}
	if got := one(t, s, arr); got.Dirty {
		t.Fatalf("clean: %+v", got)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM event WHERE kind IN ('dirty', 'clean')`); n != 2 {
		t.Fatalf("journal events = %d, want 2", n)
	}
}

func TestRestoreRecordsProgress(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	r := adoptNew(t, s, arr, 42, "S1", full)
	want := arrangement.Placement{Space: "S1", Frame: full}
	ds := []arrangement.Decision{
		{Kind: arrangement.Dirty, Window: r.Window, Seen: seen(42, "S2", half)},
		{Kind: arrangement.Restore, Window: r.Window, Seen: seen(42, "S2", half), Want: want, Move: true, Resize: true},
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: ds}); err != nil {
		t.Fatal(err)
	}
	if got := one(t, s, arr); got.Progress != arrangement.Attempted {
		t.Fatalf("Progress = %v, want Attempted", got.Progress)
	}
}

func TestIdleRestoreWritesNothing(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	before := count(t, s, `SELECT COUNT(*) FROM change`)
	idle := arrangement.Decision{Kind: arrangement.Restore, Window: r.Window, Seen: seen(42, "S1", half), Want: arrangement.Placement{Space: "S1", Frame: full}}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{idle}}); err != nil {
		t.Fatal(err)
	}
	if after := count(t, s, `SELECT COUNT(*) FROM change`); after != before {
		t.Fatalf("a restore that did nothing must not write a change: %d -> %d", before, after)
	}
}

func TestFailedKeepsTheTarget(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	ds := []arrangement.Decision{{Kind: arrangement.Dirty, Window: r.Window, Seen: seen(42, "S1", half)}}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: ds}); err != nil {
		t.Fatal(err)
	}
	failed := arrangement.Decision{Kind: arrangement.Failed, Window: r.Window, Seen: seen(42, "S1", half),
		Want: arrangement.Placement{Space: "S1", Frame: full}}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{failed}}); err != nil {
		t.Fatal(err)
	}
	got := one(t, s, arr)
	if !got.Dirty || got.Space != "S1" || got.Frame != full {
		t.Fatalf("a failed restore leaves the target and the dirty mark: %+v", got)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM event WHERE kind = 'failed'`); n != 1 {
		t.Fatalf("failed events = %d", n)
	}
}

// A failed restore records an attempt, so the window leaves the untried marks.
func TestFailedMarksAnAttempt(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	failed := []arrangement.Decision{
		{Kind: arrangement.Dirty, Window: r.Window, Seen: seen(42, "S1", half)},
		{Kind: arrangement.Failed, Window: r.Window, Seen: seen(42, "S1", half), Want: arrangement.Placement{Space: "S1", Frame: full}},
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: failed}); err != nil {
		t.Fatal(err)
	}
	if got := one(t, s, arr); !got.Dirty || got.Progress != arrangement.Attempted {
		t.Fatalf("after a failed restore: %+v, want dirty with an attempt", got)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM event WHERE kind = 'failed'`); n != 1 {
		t.Fatalf("failed events = %d, want 1", n)
	}
}

func TestAdoptOfADirtyWindowCleansIt(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	r := adoptNew(t, s, arr, 42, "S1", full)
	ds := []arrangement.Decision{{Kind: arrangement.Dirty, Window: r.Window, Seen: seen(42, "S1", half)}}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: ds}); err != nil {
		t.Fatal(err)
	}
	ds = []arrangement.Decision{{Kind: arrangement.Adopt, Window: r.Window, Seen: seen(42, "S2", half)}}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: ds}); err != nil {
		t.Fatal(err)
	}
	got := one(t, s, arr)
	if got.Dirty {
		t.Fatalf("Dirty = true after an adopt: %+v", got)
	}
	if got.Space != "S2" || got.Frame != half {
		t.Fatalf("the target follows the window: %+v", got)
	}
}

func TestMarkAllDirtyMarksPlacedWindowsOfThisLoginSessionAndResetsProgress(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	a := adoptNew(t, s, arr, 1, "S1", full)
	adoptNew(t, s, arr, 2, "S1", full)
	moved := []arrangement.Decision{
		{Kind: arrangement.Dirty, Window: a.Window, Seen: seen(1, "S2", half)},
		{Kind: arrangement.Restore, Window: a.Window, Seen: seen(1, "S2", half), Want: arrangement.Placement{Space: "S1", Frame: full}, Move: true},
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: moved}); err != nil {
		t.Fatal(err)
	}
	n, err := s.MarkAllDirty(arr, session, t0, "display change", []uint32{1, 2})
	if err != nil || n != 2 {
		t.Fatalf("MarkAllDirty = %d, %v; want 2", n, err)
	}
	rs, _ := s.Recorded(arr, session)
	for _, r := range rs {
		if !r.Dirty || r.Progress != arrangement.Untried {
			t.Fatalf("every placed window dirty afresh: %+v", r)
		}
	}
	if n, _ := s.MarkAllDirty(arr, session.Add(time.Hour), t0, "display change", []uint32{1, 2}); n != 0 {
		t.Fatalf("another login session has nothing bound: %d", n)
	}
}

func TestDirtyUntriedListsThisLoginSessionsMarkedWindows(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	adoptNew(t, s, arr, 1, "S1", full)
	b := adoptNew(t, s, arr, 2, "S1", full)
	adoptNew(t, s, arr, 3, "S1", full)
	if _, err := s.MarkAllDirty(arr, session, t0, "dirty", []uint32{1}); err != nil {
		t.Fatal(err)
	}
	tried := []arrangement.Decision{
		{Kind: arrangement.Dirty, Window: b.Window, Seen: seen(2, "S2", half)},
		{Kind: arrangement.Restore, Window: b.Window, Seen: seen(2, "S2", half), Want: arrangement.Placement{Space: "S1", Frame: full}, Move: true, Resize: true},
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "display settled", Windows: tried}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.DirtyUntried(arr, session)
	if err != nil || len(ids) != 1 || ids[0] != 1 {
		t.Fatalf("DirtyUntried = %v, %v; want [1]", ids, err)
	}
	if ids, _ := s.DirtyUntried(arr, session.Add(time.Hour)); len(ids) != 0 {
		t.Fatalf("another login session has nothing bound: %v", ids)
	}
}

func TestRefreshTitles(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	sn := seen(42, "S1", full)
	sn.Title = "renamed"
	if err := s.RefreshTitles(session, []arrangement.Seen{sn}); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := s.db.QueryRow(`SELECT title FROM window WHERE id = ?`, r.Window).Scan(&title); err != nil || title != "renamed" {
		t.Fatalf("title = %q, %v", title, err)
	}
}

func seenTitled(wid uint32, title, space string, f layout.Rect) arrangement.Seen {
	s := seen(wid, space, f)
	s.Title = title
	return s
}

func TestOpenMigratesAndReopens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM pragma_table_info('binding') WHERE name = 'run'`); n != 0 {
		t.Fatalf("binding.run present after Open")
	}
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if n := count(t, s2, `PRAGMA user_version`); n != len(migrations) {
		t.Fatalf("user_version = %d, want %d", n, len(migrations))
	}
}

func TestOpenDropsTheRunColumnKeepingBindings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		schemaV0,
		`ALTER TABLE binding ADD COLUMN run INTEGER NOT NULL DEFAULT 0`,
		`PRAGMA user_version = 1`,
		`INSERT INTO window(id, bundle, app, title, first_seen) VALUES (16, 'net.whatsapp.WhatsApp', 'WhatsApp', 'WhatsApp', 0)`,
		`INSERT INTO binding(window_id, boot, wid, run) VALUES (16, 1790000000, 149, 555)`,
	} {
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
	if n := count(t, s, `SELECT COUNT(*) FROM pragma_table_info('binding') WHERE name = 'run'`); n != 0 {
		t.Fatalf("binding.run present after migration")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM binding WHERE window_id = 16 AND session = 1790000000 AND wid = 149`); n != 1 {
		t.Fatalf("binding lost in migration")
	}
}

// A binding is keyed by its login session: Open renames binding.boot to
// session on a version-6 database, keeping its rows, and a fresh database
// ends with the same column.
func TestOpenRenamesBootToSessionKeepingBindings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v6.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // the setup's Fatalf paths
	db.SetMaxOpenConns(1)
	qs := append([]string{schemaV0}, migrations[:6]...)
	qs = append(qs,
		`PRAGMA user_version = 6`,
		`INSERT INTO app(id, bundle, name) VALUES (1, 'net.whatsapp.WhatsApp', 'WhatsApp')`,
		`INSERT INTO window(id, app_id, title, first_seen) VALUES (16, 1, 'WhatsApp', 0)`,
		`INSERT INTO binding(window_id, boot, wid) VALUES (16, 1790000000, 149)`)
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
	if n := count(t, s, `SELECT COUNT(*) FROM pragma_table_info('binding') WHERE name = 'boot'`); n != 0 {
		t.Fatal("binding.boot present after migration")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM binding WHERE window_id = 16 AND session = 1790000000 AND wid = 149`); n != 1 {
		t.Fatal("binding lost in migration")
	}
	if win, err := s.WindowByBinding(time.Unix(1790000000, 0), 149); err != nil || win != 16 {
		t.Fatalf("WindowByBinding = %d, %v; want 16", win, err)
	}

	fresh := open(t)
	if n := count(t, fresh, `SELECT COUNT(*) FROM pragma_table_info('binding') WHERE name = 'session'`); n != 1 {
		t.Fatal("fresh database has no binding.session")
	}
}

// A database from before the migration has the disturbance table; Open drops it.
func TestMigrationDropsDisturbance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		schemaV0,
		`CREATE TABLE IF NOT EXISTS disturbance (id INTEGER PRIMARY KEY, kind TEXT NOT NULL, began INTEGER NOT NULL, ended INTEGER)`,
		`CREATE TABLE IF NOT EXISTS stream (id INTEGER PRIMARY KEY, at INTEGER NOT NULL, kind TEXT NOT NULL, payload TEXT NOT NULL)`,
		`PRAGMA user_version = 3`,
	} {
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
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'disturbance'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("disturbance table still present")
	}
}

func TestStoredCarriesTheLatestBinding(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S2")
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seenTitled(42, "autobrr", "S2", full)}}}); err != nil {
		t.Fatal(err)
	}
	st, err := s.Stored(arr)
	if err != nil || len(st) != 1 {
		t.Fatalf("Stored = %+v, %v", st, err)
	}
	o := st[0]
	if o.Title != "autobrr" || o.Bundle != "com.example" || o.Space != "S2" || o.Frame != full || o.Session != session.Unix() || o.Binding != 42 {
		t.Fatalf("stored = %+v", o)
	}
}

func TestBindGivesAStoredWindowAFreshIdAndMarksItDirty(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S2", "S5")
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seenTitled(42, "autobrr", "S2", full)}}}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.Stored(arr)
	f := seenTitled(900, "autobrr - renamed", "S5", full)
	if err := s.Bind(arr, session, t0.Add(time.Minute), "relaunch", []Bound{{Window: st[0].Window, Seen: f}}); err != nil {
		t.Fatal(err)
	}
	rs, _ := s.Recorded(arr, session)
	var got *arrangement.Recorded
	for i := range rs {
		if rs[i].Binding == 900 {
			got = &rs[i]
		}
	}
	if got == nil || got.Window != st[0].Window || !got.Dirty || got.Space != "S2" {
		t.Fatalf("the fresh id is the same window, dirty against its recorded placement: %+v", rs)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window`); n != 1 {
		t.Fatalf("binding must not create a window: %d", n)
	}
	st2, _ := s.Stored(arr)
	if st2[0].Binding != 900 || st2[0].Title != "autobrr - renamed" {
		t.Fatalf("latest binding and title: %+v", st2[0])
	}
	if n := count(t, s, `SELECT COUNT(*) FROM event WHERE kind = 'bound'`); n != 1 {
		t.Fatalf("bound events = %d", n)
	}
}

func TestJournalShowsWhatEachChangeDid(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	r := adoptNew(t, s, arr, 42, "S1", full) // change 1: first sighting
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(time.Minute), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: r.Window, Seen: seen(42, "S2", half)}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(2 * time.Minute), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Dirty, Window: r.Window, Seen: seen(42, "S2", full)}}}); err != nil {
		t.Fatal(err)
	}
	j, err := s.Journal(10)
	if err != nil || len(j) != 3 {
		t.Fatalf("Journal = %d entries, %v", len(j), err)
	}
	if j[0].ID >= j[1].ID || j[1].ID >= j[2].ID {
		t.Fatalf("oldest first: %v %v %v", j[0].ID, j[1].ID, j[2].ID)
	}
	first := j[0].Events[0]
	if first.Kind != "adopted" || first.App != "Example" || first.From != nil || first.To == nil || first.To.Space != "S1" {
		t.Fatalf("first sighting has no From: %+v", first)
	}
	second := j[1].Events[0]
	if second.From == nil || second.From.Space != "S1" || second.From.Frame != full || second.To == nil || second.To.Space != "S2" || second.To.Frame != half {
		t.Fatalf("adoption shows from and to: %+v", second)
	}
	if !j[1].At.Equal(t0.Add(time.Minute)) || j[1].Cause != "look" {
		t.Fatalf("entry = %+v", j[1])
	}
	third := j[2].Events[0]
	if third.Kind != "dirty" || third.From != nil || third.To != nil {
		t.Fatalf("a dirty mark changes no placement: %+v", third)
	}
	if last, _ := s.Journal(1); len(last) != 1 || last[0].ID != j[2].ID {
		t.Fatalf("Journal(1) = %+v", last)
	}
}

func TestUndoRestoresThePriorPlacementAndMarksTheWindowDirty(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(time.Minute), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: r.Window, Seen: seen(42, "S2", half)}}}); err != nil {
		t.Fatal(err)
	}
	bad := int64(count(t, s, `SELECT MAX(id) FROM change`))
	reverted, skipped, err := s.Undo(bad, t0.Add(2*time.Minute))
	if err != nil || reverted != 1 || skipped != 0 {
		t.Fatalf("Undo = %d, %d, %v", reverted, skipped, err)
	}
	got := one(t, s, arr)
	if got.Space != "S1" || got.Frame != full || !got.Dirty || got.Progress != arrangement.Untried {
		t.Fatalf("back at the prior placement and dirty: %+v", got)
	}
	j, _ := s.Journal(1)
	if j[0].Cause != "undo" || len(j[0].Events) != 1 || j[0].Events[0].Kind != "undone" {
		t.Fatalf("the undo is journaled: %+v", j[0])
	}
}

func TestUndoLeavesWindowsThatChangedAgain(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2", "S3")
	r := adoptNew(t, s, arr, 42, "S1", full)
	s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(time.Minute), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: r.Window, Seen: seen(42, "S2", half)}}})
	bad := int64(count(t, s, `SELECT MAX(id) FROM change`))
	s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(2 * time.Minute), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: r.Window, Seen: seen(42, "S3", full)}}})
	before := count(t, s, `SELECT COUNT(*) FROM change`)
	reverted, skipped, err := s.Undo(bad, t0.Add(3*time.Minute))
	if err != nil || reverted != 0 || skipped != 1 {
		t.Fatalf("Undo = %d, %d, %v", reverted, skipped, err)
	}
	if got := one(t, s, arr); got.Space != "S3" || got.Dirty {
		t.Fatalf("a later placement stands: %+v", got)
	}
	if after := count(t, s, `SELECT COUNT(*) FROM change`); after != before {
		t.Fatalf("an undo that reverts nothing writes nothing: %d -> %d", before, after)
	}
}

func TestUndoOfAFirstSightingLeavesNoPlacement(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	adoptNew(t, s, arr, 42, "S1", full)
	reverted, _, err := s.Undo(1, t0.Add(time.Minute))
	if err != nil || reverted != 1 {
		t.Fatalf("Undo = %d, %v", reverted, err)
	}
	if got := one(t, s, arr); got.Placed {
		t.Fatalf("no earlier placement to return to: %+v", got)
	}
}

func TestUndoOfAnUnknownChangeIsAnError(t *testing.T) {
	s := open(t)
	if _, _, err := s.Undo(99, t0); err == nil {
		t.Fatal("want an error")
	}
}

func TestPruneDropsOldHistoryAndKeepsWhatIsCurrent(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	old := t0.Add(-100 * 24 * time.Hour)
	oldSession := session.Add(-100 * 24 * time.Hour)

	// A window of this login session with one stale version and a current one.
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: old, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(1, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}
	live := one(t, s, arr)
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: old.Add(time.Hour), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: live.Window, Seen: seen(1, "S2", half)}}}); err != nil {
		t.Fatal(err)
	}
	// A window last bound in a login session long ago.
	if err := s.Record(arrangement.Change{Arr: arr, Session: oldSession, At: old, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(2, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}

	// keep 1: the long-gone window's app has one window bound more recently.
	n, err := s.Prune(t0.Add(-90*24*time.Hour), session, 1)
	if err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v; want the one closed stale version", n, err)
	}
	if got := one(t, s, arr); got.Space != "S2" || got.Frame != half {
		t.Fatalf("the current placement survives: %+v", got)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window`); n != 1 {
		t.Fatalf("the long-gone window is deleted: %d windows", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM placement`); n != 1 {
		t.Fatalf("placements = %d, want 1", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM change`); n != 1 {
		t.Fatalf("only the change the current placement was opened by remains: %d", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM event`); n != 0 {
		t.Fatalf("events of pruned changes are deleted: %d", n)
	}
	if again, _ := s.Prune(t0.Add(-90*24*time.Hour), session, 1); again != 0 {
		t.Fatalf("a second prune finds nothing: %d", again)
	}
}

// A window closed since it was recorded has nothing that could clean it,
// and a window recreated under a fresh id has two bindings in the login
// session: only windows on screen are marked dirty, each once.
func TestMarkAllDirtyMarksOnlyWindowsOnScreenEachOnce(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	a := adoptNew(t, s, arr, 1, "S1", full)
	adoptNew(t, s, arr, 2, "S1", full) // closed since: not among the live ids
	if err := s.Bind(arr, session, t0, "relaunch", []Bound{{Window: a.Window, Seen: seen(9, "S1", full)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Clean, Window: a.Window, Seen: seen(9, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}
	n, err := s.MarkAllDirty(arr, session, t0, "display change", []uint32{9})
	if err != nil || n != 1 {
		t.Fatalf("MarkAllDirty = %d, %v; want 1", n, err)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM dirty`); got != 1 {
		t.Fatalf("dirty rows = %d, want 1", got)
	}
	if got := count(t, s, `SELECT window_id FROM dirty`); int64(got) != a.Window {
		t.Fatalf("the window on screen is the one marked dirty: %d", got)
	}
}

func TestStreamRoundTrip(t *testing.T) {
	s := open(t)
	at := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	rows := []Raw{
		{At: at, Kind: "window moved", Payload: `{"Window":7}`},
		{At: at.Add(time.Second), Kind: "window quiet", Payload: `{"Window":7}`},
	}
	if err := s.RecordStream(rows); err != nil {
		t.Fatal(err)
	}
	got, err := s.Stream(0, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Kind != "window moved" || !got[1].At.Equal(at.Add(time.Second)) {
		t.Fatalf("Stream = %+v", got)
	}
	if got, _ = s.Stream(1, time.Time{}); len(got) != 1 || got[0].Kind != "window quiet" {
		t.Fatalf("last 1 = %+v", got)
	}
	if got, _ = s.Stream(0, at.Add(500*time.Millisecond)); len(got) != 1 || got[0].Kind != "window quiet" {
		t.Fatalf("since = %+v", got)
	}
	if got, _ = s.Stream(0, time.Time{}, "window moved"); len(got) != 1 || got[0].Kind != "window moved" {
		t.Fatalf("kinds = %+v", got)
	}
}

func TestPruneStream(t *testing.T) {
	s := open(t)
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	s.RecordStream([]Raw{{At: at, Kind: "a"}, {At: at.Add(48 * time.Hour), Kind: "b"}})
	n, err := s.PruneStream(at.Add(24 * time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("PruneStream = %d, %v; want 1", n, err)
	}
	if got, _ := s.Stream(0, time.Time{}); len(got) != 1 || got[0].Kind != "b" {
		t.Fatalf("after prune = %+v", got)
	}
}

// A window recorded only in another arrangement is a binding candidate here,
// unplaced.
func TestStoredReturnsWindowsPlacedElsewhereUnplaced(t *testing.T) {
	s := open(t)
	air, _ := s.Arrangement("D1")
	dual := arrangementWith(t, s, "D1,D2", "S9")
	if err := s.Record(arrangement.Change{Arr: dual, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seenTitled(42, "autobrr", "S9", full)}}}); err != nil {
		t.Fatal(err)
	}
	st, err := s.Stored(air)
	if err != nil || len(st) != 1 {
		t.Fatalf("Stored(air) = %+v, %v; want the dual-only window", st, err)
	}
	o := st[0]
	if o.Placed || o.Space != "" || o.Title != "autobrr" || o.Bundle != "com.example" || o.Name != "Example" || o.Session != session.Unix() || o.Binding != 42 {
		t.Fatalf("stored = %+v; want unplaced, with title, app and latest binding", o)
	}
	st, _ = s.Stored(dual)
	if len(st) != 1 || !st[0].Placed || st[0].Space != "S9" || st[0].Frame != full {
		t.Fatalf("Stored(dual) = %+v; want placed on S9", st)
	}
}

// Binding a window that has no placement here does not mark it dirty: the
// next reconciliation adopts it where it is.
func TestBindToAWindowUnplacedHereIsNotDirty(t *testing.T) {
	s := open(t)
	air, _ := s.Arrangement("D1")
	dual := arrangementWith(t, s, "D1,D2", "S9")
	if err := s.Record(arrangement.Change{Arr: dual, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seenTitled(42, "autobrr", "S9", full)}}}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.Stored(air)
	if len(st) != 1 {
		t.Fatalf("Stored(air) = %+v, want the dual-only window", st)
	}
	session2 := session.Add(24 * time.Hour)
	if err := s.Bind(air, session2, t0.Add(24*time.Hour), "startup", []Bound{{Window: st[0].Window, Seen: seenTitled(900, "autobrr", "S1", half)}}); err != nil {
		t.Fatal(err)
	}
	rs, _ := s.Recorded(air, session2)
	if len(rs) != 1 || rs[0].Window != st[0].Window || rs[0].Placed || rs[0].Dirty {
		t.Fatalf("Recorded(air) = %+v; want the same window, unplaced, not dirty", rs)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM dirty`); n != 0 {
		t.Fatalf("dirty rows = %d, want 0", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window`); n != 1 {
		t.Fatalf("windows = %d, want 1", n)
	}
}

// Two windows of one bundle with different owner names share an app row;
// two bundle-less apps are told apart by name.
func TestAppsAreKeyedByBundleOrName(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	a := seenTitled(1, "a", "S1", full)
	b := seenTitled(2, "b", "S1", half)
	b.Name = "Example (Renamed)"
	c := seenTitled(3, "c", "S1", full)
	c.App = arrangement.App{Bundle: "", Name: "term"}
	d := seenTitled(4, "d", "S1", half)
	d.App = arrangement.App{Bundle: "", Name: "sh"}
	for _, w := range []arrangement.Seen{a, b, c, d} {
		if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: w}}}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, s, `SELECT COUNT(*) FROM app`); n != 3 {
		t.Fatalf("apps = %d, want 3 (one bundle, two names)", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window w JOIN app p ON p.id = w.app_id WHERE p.bundle = 'com.example'`); n != 2 {
		t.Fatalf("windows under com.example = %d, want 2", n)
	}
}

// A version-4 database: window carries bundle and app, placement has no
// foreign key to space. Open splits app out and keeps every row.
func TestMigrationSplitsAppFromWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v4.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		schemaV0,
		`CREATE TABLE IF NOT EXISTS stream (id INTEGER PRIMARY KEY, at INTEGER NOT NULL, kind TEXT NOT NULL, payload TEXT NOT NULL)`,
		`PRAGMA user_version = 4`,
		`INSERT INTO arrangement(id, display_set) VALUES (1, 'D1'), (2, 'D1,D2')`,
		`INSERT INTO space(arrangement_id, key, display, idx) VALUES (1, 'S1', 'D1', 0), (2, 'S1', 'D1', 0), (2, 'S9', 'D2', 0)`,
		`INSERT INTO window(id, bundle, app, title, first_seen) VALUES
		   (16, 'com.google.Chrome', 'Google Chrome', 'autobrr', 0),
		   (17, 'com.google.Chrome', 'Google Chrome', 'Review', 0),
		   (18, '', 'term', 'zsh', 0),
		   (19, 'com.google.Chrome', 'Chrome', 'Gmail', 0)`,
		`INSERT INTO binding(window_id, boot, wid) VALUES (16, 1790000000, 149), (17, 1790000000, 150), (18, 1790000000, 151)`,
		`INSERT INTO change(id, at, cause) VALUES (1, 1790000100000, 'look'), (2, 1790000200000, 'look')`,
		`INSERT INTO placement(id, window_id, arrangement_id, space, x, y, w, h, opened_by, closed_by) VALUES
		   (1, 16, 2, 'S9', 0, 30, 1280, 1410, 1, NULL),
		   (2, 17, 2, 'S1', 0, 30, 1280, 1410, 1, 2),
		   (3, 17, 2, 'S9', 0, 30, 640, 700, 2, NULL),
		   (4, 18, 1, 'S1', 0, 517, 735, 923, 1, NULL)`,
		`INSERT INTO owed(window_id, arrangement_id, progress, since) VALUES (16, 2, 1, 2)`,
		`INSERT INTO event(change_id, window_id, kind) VALUES (1, 16, 'adopted'), (2, 17, 'adopted')`,
	} {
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
	if v := count(t, s, `PRAGMA user_version`); v != len(migrations) {
		t.Fatalf("user_version = %d, want %d", v, len(migrations))
	}
	if n := count(t, s, `SELECT COUNT(*) FROM app`); n != 2 {
		t.Fatalf("apps = %d, want 2", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM pragma_table_info('window') WHERE name IN ('bundle', 'app')`); n != 0 {
		t.Fatal("window still carries bundle or app")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window w JOIN app a ON a.id = w.app_id WHERE a.bundle = 'com.google.Chrome' AND a.name = 'Chrome'`); n != 3 {
		t.Fatalf("Chrome windows under the latest window's name = %d, want 3", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM window w JOIN app a ON a.id = w.app_id WHERE a.bundle = '' AND a.name = 'term' AND w.title = 'zsh'`); n != 1 {
		t.Fatalf("bundle-less window = %d, want 1", n)
	}
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM placement`:                                                         4,
		`SELECT COUNT(*) FROM placement WHERE closed_by IS NULL`:                                 3,
		`SELECT COUNT(*) FROM binding`:                                                           3,
		`SELECT COUNT(*) FROM dirty WHERE window_id = 16 AND progress = 1`:                       1,
		`SELECT COUNT(*) FROM event`:                                                             2,
		`SELECT COUNT(*) FROM pragma_foreign_key_list('placement') WHERE "table" = 'space'`:      2,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'placement_current'`: 1,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'window_app'`:        1,
		`PRAGMA foreign_keys`: 1,
	} {
		if n := count(t, s, q); n != want {
			t.Fatalf("%s = %d, want %d", q, n, want)
		}
	}
	var violations int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil {
		t.Fatal(err)
	}
	if violations != 0 {
		t.Fatalf("foreign_key_check: %d violation(s)", violations)
	}
	st, err := s.Stored(1)
	if err != nil || len(st) != 4 {
		t.Fatalf("Stored(air) = %+v, %v; want all four windows", st, err)
	}
	// Reopening is a no-op at the latest version.
	s.Close()
	if s2, err := Open(path); err != nil {
		t.Fatalf("reopen: %v", err)
	} else {
		s2.Close()
	}
}

// A window's history lists its decisions oldest first, each with its
// change's cause, and the placement a change opened for it.
func TestHistoryListsAWindowsDecisionsInOrder(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	steps := []struct {
		cause string
		ds    []arrangement.Decision
	}{
		{"display settled", []arrangement.Decision{{Kind: arrangement.Dirty, Window: r.Window, Seen: seen(42, "S1", half)},
			{Kind: arrangement.Restore, Window: r.Window, Seen: seen(42, "S1", half), Want: arrangement.Placement{Space: "S1", Frame: full}, Resize: true}}},
		{"restore ended", []arrangement.Decision{{Kind: arrangement.Clean, Window: r.Window, Seen: seen(42, "S1", full)}}},
	}
	for i, st := range steps {
		if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(time.Duration(i+1) * time.Second), Cause: st.cause, Windows: st.ds}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.History(r.Window, 10)
	if err != nil {
		t.Fatal(err)
	}
	var kinds, causes []string
	for _, h := range got {
		kinds = append(kinds, h.Kind)
		causes = append(causes, h.Cause)
	}
	if strings.Join(kinds, " ") != "adopted dirty restored clean" {
		t.Fatalf("kinds = %v, want adopted dirty restored clean", kinds)
	}
	if strings.Join(causes, " ") != "look display settled display settled restore ended" {
		t.Fatalf("causes = %v", causes)
	}
	if got[0].Opened == nil || got[0].Opened.Frame != full || got[1].Opened != nil {
		t.Fatalf("the adopt opened the placement, the dirty mark opened none: %+v %+v", got[0].Opened, got[1].Opened)
	}
	if !got[1].At.After(got[0].At) || !got[3].At.After(got[2].At) {
		t.Fatalf("history is oldest first: %v", got)
	}
	if last, err := s.History(r.Window, 2); err != nil || len(last) != 2 || last[0].Kind != "restored" {
		t.Fatalf("the last two: %+v %v", last, err)
	}
}

// A window record carries its app, title, current targets with their dirty
// marks, and the login sessions and ids it has been bound under.
func TestWindowRecordCarriesTargetsAndBindings(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "display settled", Windows: []arrangement.Decision{{Kind: arrangement.Dirty, Window: r.Window, Seen: seen(42, "S1", half)}}}); err != nil {
		t.Fatal(err)
	}
	win, err := s.WindowByBinding(session, 42)
	if err != nil || win != r.Window {
		t.Fatalf("WindowByBinding = %d, %v; want %d", win, err, r.Window)
	}
	if none, err := s.WindowByBinding(session, 43); err != nil || none != 0 {
		t.Fatalf("an unbound id yields 0: %d, %v", none, err)
	}
	rec, err := s.Window(r.Window)
	if err != nil {
		t.Fatal(err)
	}
	if rec.App != "Example" || rec.Bundle != "com.example" || rec.Title != "t" || len(rec.Targets) != 1 {
		t.Fatalf("record %+v", rec)
	}
	tg := rec.Targets[0]
	if tg.DisplaySet != "D1" || tg.Space != "S1" || tg.Frame != full || !tg.Dirty || tg.Since.IsZero() {
		t.Fatalf("target %+v", tg)
	}
	bs, err := s.Bindings(r.Window)
	if err != nil || len(bs) != 1 || bs[0].WID != 42 || !bs[0].Session.Equal(session) {
		t.Fatalf("bindings %+v %v", bs, err)
	}
}

// seenAs is window wid seen at placement p.
func seenAs(wid uint32, p arrangement.Placement) arrangement.Seen {
	s := seen(wid, "", layout.Rect{})
	s.Placement = p
	return s
}

// adoptAt records that window win (wid in this login session) is now at p.
func adoptAt(t *testing.T, s *Store, arr int64, at time.Time, win int64, wid uint32, p arrangement.Placement) {
	t.Helper()
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: at, Cause: "window settled", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: win, Seen: seenAs(wid, p)}}}); err != nil {
		t.Fatalf("recording %+v: %v", p, err)
	}
}

// Entering fullscreen by hand replaces the window's placement with the
// fullscreen target, and leaving replaces that with the landing placement,
// each as a new version. The fullscreen target is not one of the spaces.
func TestFullscreenTargetReplacesAPlacementAndBack(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	fs := arrangement.FullscreenOn("D1")
	adoptAt(t, s, arr, t0.Add(time.Minute), r.Window, 42, fs)
	if got := one(t, s, arr); !got.Placed || got.Placement != fs {
		t.Fatalf("after entering fullscreen: %+v, want the target fullscreen on D1", got)
	}
	back := arrangement.Placement{Space: "S1", Frame: half}
	adoptAt(t, s, arr, t0.Add(2*time.Minute), r.Window, 42, back)
	if got := one(t, s, arr); got.Placement != back {
		t.Fatalf("after leaving fullscreen: %+v, want S1 at the landing frame", got)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM placement WHERE window_id = ?`, r.Window); n != 3 {
		t.Fatalf("versions = %d, want 3", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM placement WHERE window_id = ? AND closed_by IS NULL`, r.Window); n != 1 {
		t.Fatalf("open versions = %d, want 1", n)
	}
	spaces, err := s.Spaces(arr)
	if err != nil || len(spaces) != 1 || spaces[0].UUID != "S1" {
		t.Fatalf("Spaces = %+v, %v; want S1 only", spaces, err)
	}
}

// Every reader of targets returns the fullscreen form: binding candidates,
// the window record, its history and the journal.
func TestFullscreenTargetReadsBackEverywhere(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	fs := arrangement.FullscreenOn("D1")
	adoptAt(t, s, arr, t0.Add(time.Minute), r.Window, 42, fs)
	st, err := s.Stored(arr)
	if err != nil || len(st) != 1 || !st[0].Placed || st[0].Placement != fs {
		t.Fatalf("Stored = %+v, %v; want the candidate fullscreen on D1", st, err)
	}
	rec, err := s.Window(r.Window)
	if err != nil || len(rec.Targets) != 1 || rec.Targets[0].Placement != fs {
		t.Fatalf("Window targets = %+v, %v; want fullscreen on D1", rec.Targets, err)
	}
	hist, err := s.History(r.Window, 10)
	if err != nil || len(hist) != 2 || hist[1].Opened == nil || *hist[1].Opened != fs {
		t.Fatalf("History = %+v, %v; want the second adopt to open fullscreen on D1", hist, err)
	}
	js, err := s.Journal(10)
	if err != nil || len(js) == 0 {
		t.Fatalf("Journal = %+v, %v", js, err)
	}
	ev := js[len(js)-1].Events
	if len(ev) != 1 || ev[0].From == nil || *ev[0].From != (arrangement.Placement{Space: "S1", Frame: full}) || ev[0].To == nil || *ev[0].To != fs {
		t.Fatalf("the last change's events %+v, want S1 -> fullscreen on D1", ev)
	}
}

func TestMigrationGivesSpacesAFullscreenColumn(t *testing.T) {
	s := open(t)
	if n := count(t, s, `SELECT COUNT(*) FROM pragma_table_info('space') WHERE name = 'fullscreen'`); n != 1 {
		t.Fatalf("space.fullscreen columns = %d, want 1", n)
	}
}

// A window that shows no title keeps the title its record has, since an empty
// title is no identity and the last real one is the evidence for a later bind.
func TestBindWithAnEmptyTitleKeepsTheRecordsTitle(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S2")
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seenTitled(42, "LINE", "S2", full)}}}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.Stored(arr)
	if err := s.Bind(arr, session, t0.Add(time.Minute), "relaunch", []Bound{{Window: st[0].Window, Seen: seenTitled(900, "", "S2", full)}}); err != nil {
		t.Fatal(err)
	}
	st2, _ := s.Stored(arr)
	if st2[0].Binding != 900 || st2[0].Title != "LINE" {
		t.Fatalf("binding and title after an untitled bind: %+v", st2[0])
	}
}

func TestRefreshTitlesKeepsTheTitleOfAWindowNowUntitled(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	named := seenTitled(42, "LINE", "S1", full)
	if err := s.RefreshTitles(session, []arrangement.Seen{named}); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshTitles(session, []arrangement.Seen{seenTitled(42, "", "S1", full)}); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := s.db.QueryRow(`SELECT title FROM window WHERE id = ?`, r.Window).Scan(&title); err != nil || title != "LINE" {
		t.Fatalf("title = %q, %v", title, err)
	}
}

// boundIn records a new window of app bundle, bound as wid in login session
// in, first seen at that session's start, and returns its id.
func boundIn(t *testing.T, s *Store, arr int64, bundle string, in time.Time, wid uint32) int64 {
	t.Helper()
	w := seen(wid, "S1", full)
	w.App = arrangement.App{Bundle: bundle, Name: bundle}
	if err := s.Record(arrangement.Change{Arr: arr, Session: in, At: in, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: w}}}); err != nil {
		t.Fatal(err)
	}
	win, err := s.WindowByBinding(in, wid)
	if err != nil || win == 0 {
		t.Fatalf("window %d not recorded: %v", wid, err)
	}
	return win
}

func windowsOf(t *testing.T, s *Store, bundle string) map[int64]bool {
	t.Helper()
	rows, err := s.db.Query(`SELECT w.id FROM window w JOIN app a ON a.id = w.app_id WHERE a.bundle = ?`, bundle)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out[id] = true
	}
	return out
}

// Past the cutoff a window is deleted once its app has N windows bound more
// recently: an app keeps its N most recently bound windows however old.
func TestPruneKeepsEachAppsNMostRecentlyBoundWindows(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	cutoff := t0.Add(-90 * 24 * time.Hour)
	day := func(d int) time.Time { return session.Add(time.Duration(d) * 24 * time.Hour) }
	var many []int64 // twelve windows, all last bound before the cutoff, oldest first
	for i := 0; i < 12; i++ {
		many = append(many, boundIn(t, s, arr, "many.app", day(-200+i), uint32(100+i)))
	}
	var old []int64 // three windows bound before the cutoff, nine after
	for i := 0; i < 3; i++ {
		old = append(old, boundIn(t, s, arr, "mixed.app", day(-150+i), uint32(200+i)))
	}
	for i := 0; i < 9; i++ {
		boundIn(t, s, arr, "mixed.app", day(-30+i), uint32(300+i))
	}
	for i := 0; i < 3; i++ { // three windows, all before the cutoff
		boundIn(t, s, arr, "few.app", day(-120+i), uint32(400+i))
	}
	if _, err := s.Prune(cutoff, session, 9); err != nil {
		t.Fatal(err)
	}
	kept := windowsOf(t, s, "many.app")
	if len(kept) != 9 {
		t.Fatalf("many.app keeps %d windows, want its 9 most recently bound", len(kept))
	}
	for _, win := range many[:3] {
		if kept[win] {
			t.Fatalf("many.app kept window %d, one of its 3 least recently bound", win)
		}
	}
	kept = windowsOf(t, s, "mixed.app")
	if len(kept) != 9 {
		t.Fatalf("mixed.app keeps %d windows, want the 9 bound after the cutoff", len(kept))
	}
	for _, win := range old {
		if kept[win] {
			t.Fatalf("mixed.app kept window %d, bound before the cutoff with 9 bound since", win)
		}
	}
	if n := len(windowsOf(t, s, "few.app")); n != 3 {
		t.Fatalf("few.app keeps %d windows, want all 3", n)
	}
}

// A window bound in the current login session is never deleted, even when
// the session began before the cutoff and its app has more than N windows
// bound in it.
func TestPruneNeverDeletesAWindowBoundInTheCurrentLoginSession(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	cutoff := t0.Add(-90 * 24 * time.Hour)
	current := cutoff.Add(-10 * 24 * time.Hour) // a login session older than the cutoff
	for i := 0; i < 12; i++ {
		boundIn(t, s, arr, "busy.app", current, uint32(100+i))
	}
	if _, err := s.Prune(cutoff, current, 9); err != nil {
		t.Fatal(err)
	}
	if n := len(windowsOf(t, s, "busy.app")); n != 12 {
		t.Fatalf("busy.app keeps %d windows, want all 12 bound in the current login session", n)
	}
}

// Missed counts the logins after a window's latest binding in which its app
// had a bound window, not every login.
func TestStoredMissedCountsOnlyLoginsInWhichItsAppWasBound(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	day := func(d int) time.Time { return session.Add(time.Duration(d) * 24 * time.Hour) }
	win := boundIn(t, s, arr, "com.example", day(1), 1)
	boundIn(t, s, arr, "other.app", day(2), 2) // its app absent in login 2
	boundIn(t, s, arr, "com.example", day(3), 3)
	boundIn(t, s, arr, "other.app", day(4), 4) // and in login 4
	boundIn(t, s, arr, "com.example", day(5), 5)
	st, err := s.Stored(arr)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range st {
		if o.Window == win {
			if o.Missed != 2 {
				t.Fatalf("Missed = %d, want 2: logins 3 and 5", o.Missed)
			}
			return
		}
	}
	t.Fatalf("window %d not among the stored windows", win)
}

// An app's logins are recorded, and an app is managed once it has two.
func TestAppIsManagedAfterTwoLogins(t *testing.T) {
	s := open(t)
	twice := arrangement.App{Bundle: "com.example", Name: "Example"}
	once := arrangement.App{Name: "term"}
	if err := s.RecordLogin(session, []arrangement.App{twice, once}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLogin(session.Add(24*time.Hour), []arrangement.App{twice}); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Managed(twice); err != nil || !m {
		t.Fatalf("Managed(two logins) = %v, %v; want managed", m, err)
	}
	if m, err := s.Managed(once); err != nil || m {
		t.Fatalf("Managed(one login) = %v, %v; want unmanaged", m, err)
	}
}

// A window whose only binding another window took over (the window server
// reused its id in that login session) has no binding but keeps its
// placements and events. Older than the cutoff and among its app's keep most
// recently bound, it survives Prune, and Prune succeeds and does the rest of
// its pruning.
func TestPruneKeepsAnUnboundWindowWithinKeepAndPrunesTheRest(t *testing.T) {
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1", "S2")
	old := t0.Add(-100 * 24 * time.Hour)
	oldSession := session.Add(-100 * 24 * time.Hour)
	if err := s.Record(arrangement.Change{Arr: arr, Session: oldSession, At: old, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(7, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}
	unbound, err := s.WindowByBinding(oldSession, 7)
	if err != nil || unbound == 0 {
		t.Fatalf("window 7 not recorded: %v", err)
	}
	if err := s.Record(arrangement.Change{Arr: arr, Session: oldSession, At: old, Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(8, "S2", half)}}}); err != nil {
		t.Fatal(err)
	}
	other, err := s.WindowByBinding(oldSession, 8)
	if err != nil || other == 0 {
		t.Fatalf("window 8 not recorded: %v", err)
	}
	// The other window moved, closing a placement version before the cutoff.
	if err := s.Record(arrangement.Change{Arr: arr, Session: oldSession, At: old.Add(time.Hour), Cause: "look", Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Window: other, Seen: seen(8, "S1", half)}}}); err != nil {
		t.Fatal(err)
	}
	// The other window takes id 7 in the same login session: the first has no binding left.
	if err := s.Bind(arr, oldSession, old.Add(2*time.Hour), "relaunch", []Bound{{Window: other, Seen: seen(7, "S1", half)}}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM binding WHERE window_id = ?`, unbound); n != 0 {
		t.Fatalf("fixture: the first window keeps %d bindings, want none", n)
	}

	n, err := s.Prune(t0.Add(-90*24*time.Hour), session, 9)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if n != 1 {
		t.Fatalf("Prune deleted %d closed versions, want the other window's one", n)
	}
	if kept := windowsOf(t, s, "com.example"); !kept[unbound] || !kept[other] {
		t.Fatalf("windows kept %v, want %d (unbound, within keep) and %d", kept, unbound, other)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM placement WHERE window_id = ? AND closed_by IS NULL`, unbound); n != 1 {
		t.Fatalf("the unbound window has %d current placements, want its one", n)
	}
}

// A record marked not standard by a change keeps the mark across a reopen,
// and the change's journal entry shows the window unkept.
func TestAMarkNotStandardSurvivesAReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	arr := arrangementWith(t, s, "D1", "S1")
	r := adoptNew(t, s, arr, 42, "S1", full)
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0.Add(time.Minute), Cause: "window settled", Windows: []arrangement.Decision{{Kind: arrangement.Unkept, Window: r.Window, Seen: seen(42, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}
	marked := int64(count(t, s, `SELECT MAX(id) FROM change`))
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	w, err := s2.Window(r.Window)
	if err != nil {
		t.Fatal(err)
	}
	if w.UnkeptBy != marked {
		t.Fatalf("after a reopen the record is marked by change %d, want %d", w.UnkeptBy, marked)
	}
	j, err := s2.Journal(1)
	if err != nil || len(j) != 1 || j[0].ID != marked || len(j[0].Events) != 1 || j[0].Events[0].Kind != "unkept" {
		t.Fatalf("journal %+v (%v), want change %d with the window unkept", j, err, marked)
	}
}

// Open brings a version-9 database's records over unmarked, and a record
// carried over can then be marked.
func TestMigrationLeavesExistingRecordsUnmarked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v9.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // the setup's Fatalf paths
	db.SetMaxOpenConns(1)
	qs := append([]string{schemaV0}, migrations[:9]...)
	qs = append(qs,
		`PRAGMA user_version = 9`,
		`INSERT INTO app(id, bundle, name) VALUES (1, 'com.google.Chrome', 'Google Chrome')`,
		`INSERT INTO window(id, app_id, title, first_seen) VALUES (16, 1, '', 0)`,
		`INSERT INTO binding(window_id, session, wid) VALUES (16, 1790000000, 149)`)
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
	w, err := s.Window(16)
	if err != nil {
		t.Fatal(err)
	}
	if w.UnkeptBy != 0 {
		t.Fatalf("record 16 carried over marked by change %d, want unmarked", w.UnkeptBy)
	}
	arr := arrangementWith(t, s, "D1", "S1")
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "one-off: not standard", Windows: []arrangement.Decision{{Kind: arrangement.Unkept, Window: 16, Seen: seen(149, "S1", full)}}}); err != nil {
		t.Fatal(err)
	}
	if w, err := s.Window(16); err != nil || w.UnkeptBy == 0 {
		t.Fatalf("record 16 after a change marked it: marked by %d (%v), want the change", w.UnkeptBy, err)
	}
}

// exampleApp is the app of seen's windows.
var exampleApp = arrangement.App{Bundle: "com.example", Name: "Example"}

// appSeen is Example running as pid 9, hidden or shown.
func appSeen(hidden bool) arrangement.AppSeen {
	return arrangement.AppSeen{App: exampleApp, PID: 9, Hidden: hidden}
}

// recordApps records app decisions as one change at at.
func recordApps(t *testing.T, s *Store, arr int64, at time.Time, ds ...arrangement.AppDecision) {
	t.Helper()
	if err := s.Record(arrangement.Change{Arr: arr, Session: session, At: at, Cause: "look", Apps: ds}); err != nil {
		t.Fatal(err)
	}
}

// appTarget is Example's hidden target as the store holds it.
func appTarget(t *testing.T, s *Store) arrangement.AppRecorded {
	t.Helper()
	r, err := s.AppTarget(exampleApp)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A Change's app decisions are recorded under the change, with its time and
// cause, also when it decides nothing about a window.
func TestRecordRecordsAChangesAppDecisionsUnderItsTimeAndCause(t *testing.T) {
	pending(t)
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "app changed",
		Apps: []arrangement.AppDecision{{Kind: arrangement.Adopt, Seen: appSeen(true)}}})
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.Journal(10)
	if err != nil || len(j) != 1 {
		t.Fatalf("Journal = %d entries, %v; want the change", len(j), err)
	}
	if e := j[0]; !e.At.Equal(t0) || e.Cause != "app changed" || len(e.Events) != 1 || !e.Events[0].OfApp || e.Events[0].App != "Example" {
		t.Fatalf("journal entry %+v, want Example's app event at t0 under cause app changed", e)
	}
	if got := appTarget(t, s); !got.Targeted || !got.Hidden {
		t.Fatalf("Example's hidden target %+v, want hidden", got)
	}
}

// An app's hidden target is versioned like a placement: an adopt closes the
// version it replaces and opens one, and the journal shows both.
func TestAnAppsHiddenTargetIsVersionedLikeAPlacement(t *testing.T) {
	pending(t)
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	recordApps(t, s, arr, t0, arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(false)})
	if got := appTarget(t, s); !got.Targeted || got.Hidden || got.Dirty {
		t.Fatalf("after adopting Example shown: %+v, want a shown target, clean", got)
	}
	recordApps(t, s, arr, t0.Add(time.Minute), arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(true)})
	if got := appTarget(t, s); !got.Targeted || !got.Hidden || got.Dirty {
		t.Fatalf("after adopting Example hidden: %+v, want a hidden target, clean", got)
	}
	j, err := s.Journal(2)
	if err != nil || len(j) != 2 {
		t.Fatalf("Journal = %d entries, %v; want 2", len(j), err)
	}
	first, second := j[0].Events, j[1].Events
	if len(first) != 1 || !first[0].OfApp || first[0].Kind != "adopted" || first[0].App != "Example" ||
		first[0].FromHidden != nil || first[0].ToHidden == nil || *first[0].ToHidden {
		t.Fatalf("first adopt: %+v, want Example's app event opening a shown target from none", first)
	}
	if len(second) != 1 || !second[0].OfApp || second[0].FromHidden == nil || *second[0].FromHidden ||
		second[0].ToHidden == nil || !*second[0].ToHidden {
		t.Fatalf("second adopt: %+v, want Example's app event from shown to hidden", second)
	}
}

// An app is marked dirty with no restore tried, a restore or a failed restore
// records the attempt and leaves the target, and clean takes the mark away.
func TestAnAppIsDirtyRestoredAndCleanLikeAWindow(t *testing.T) {
	pending(t)
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	recordApps(t, s, arr, t0, arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(true)})
	recordApps(t, s, arr, t0.Add(time.Minute), arrangement.AppDecision{Kind: arrangement.Dirty, Seen: appSeen(false)})
	if got := appTarget(t, s); !got.Hidden || !got.Dirty || got.Progress != arrangement.Untried {
		t.Fatalf("after dirty: %+v, want the hidden target, dirty with no restore tried", got)
	}
	recordApps(t, s, arr, t0.Add(2*time.Minute), arrangement.AppDecision{Kind: arrangement.Restore, Seen: appSeen(false), Want: true})
	if got := appTarget(t, s); !got.Hidden || !got.Dirty || got.Progress != arrangement.Attempted {
		t.Fatalf("after a restore: %+v, want the hidden target, dirty with a restore tried", got)
	}
	recordApps(t, s, arr, t0.Add(3*time.Minute), arrangement.AppDecision{Kind: arrangement.Failed, Seen: appSeen(false), Want: true})
	if got := appTarget(t, s); !got.Hidden || !got.Dirty || got.Progress != arrangement.Attempted {
		t.Fatalf("after a failed restore: %+v, want the hidden target kept, still dirty", got)
	}
	recordApps(t, s, arr, t0.Add(4*time.Minute), arrangement.AppDecision{Kind: arrangement.Clean, Seen: appSeen(true)})
	if got := appTarget(t, s); !got.Hidden || got.Dirty {
		t.Fatalf("after clean: %+v, want the hidden target, clean", got)
	}
	var kinds []string
	j, _ := s.Journal(5)
	for _, e := range j {
		for _, ev := range e.Events {
			kinds = append(kinds, ev.Kind)
		}
	}
	if strings.Join(kinds, " ") != "adopted dirty restored failed clean" {
		t.Fatalf("journal events %v, want adopted dirty restored failed clean", kinds)
	}
}

// One reconciliation is one change, its apps' events beside its windows'.
func TestJournalListsAChangesAppEventsBesideItsWindowEvents(t *testing.T) {
	pending(t)
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	err := s.Record(arrangement.Change{Arr: arr, Session: session, At: t0, Cause: "startup",
		Windows: []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(42, "S1", full)}},
		Apps:    []arrangement.AppDecision{{Kind: arrangement.Adopt, Seen: appSeen(true)}}})
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.Journal(10)
	if err != nil || len(j) != 1 {
		t.Fatalf("Journal = %d entries, %v; want one change", len(j), err)
	}
	var window, app int
	for _, ev := range j[0].Events {
		if ev.OfApp {
			app++
		} else {
			window++
		}
	}
	if window != 1 || app != 1 {
		t.Fatalf("change events %+v, want one window's and one app's", j[0].Events)
	}
}

// Undo restores the hidden target a change closed and marks the app dirty
// with no restore tried, so the agent restores the app.
func TestUndoRestoresAnAppsHiddenTargetAndMarksItDirty(t *testing.T) {
	pending(t)
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	recordApps(t, s, arr, t0, arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(false)})
	recordApps(t, s, arr, t0.Add(time.Minute), arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(true)})
	if got := appTarget(t, s); !got.Targeted || !got.Hidden {
		t.Fatalf("after the hide: %+v, want a hidden target", got)
	}
	hide := int64(count(t, s, `SELECT MAX(id) FROM change`))
	reverted, skipped, err := s.Undo(hide, t0.Add(2*time.Minute))
	if err != nil || reverted != 1 || skipped != 0 {
		t.Fatalf("Undo = %d, %d, %v; want one reverted", reverted, skipped, err)
	}
	if got := appTarget(t, s); !got.Targeted || got.Hidden || !got.Dirty || got.Progress != arrangement.Untried {
		t.Fatalf("after undo: %+v, want the shown target back, dirty with no restore tried", got)
	}
	j, _ := s.Journal(1)
	if j[0].Cause != "undo" || len(j[0].Events) != 1 || j[0].Events[0].Kind != "undone" || !j[0].Events[0].OfApp {
		t.Fatalf("the undo is journaled: %+v", j[0])
	}
}

// An app whose hidden target changed again since the change is left alone,
// as a window whose placement changed again is.
func TestUndoLeavesAnAppWhoseHiddenTargetChangedAgain(t *testing.T) {
	pending(t)
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	recordApps(t, s, arr, t0, arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(false)})
	recordApps(t, s, arr, t0.Add(time.Minute), arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(true)})
	if got := appTarget(t, s); !got.Targeted || !got.Hidden {
		t.Fatalf("after the hide: %+v, want a hidden target", got)
	}
	hide := int64(count(t, s, `SELECT MAX(id) FROM change`))
	recordApps(t, s, arr, t0.Add(2*time.Minute), arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(false)})
	if got := appTarget(t, s); !got.Targeted || got.Hidden {
		t.Fatalf("before undo: %+v, want the shown target the last adopt opened", got)
	}
	reverted, skipped, err := s.Undo(hide, t0.Add(3*time.Minute))
	if err != nil || reverted != 0 || skipped != 1 {
		t.Fatalf("Undo = %d, %d, %v; want one skipped", reverted, skipped, err)
	}
	if got := appTarget(t, s); got.Hidden || got.Dirty {
		t.Fatalf("after undo: %+v, want the later shown target standing, clean", got)
	}
}

// The dirty command marks dirty, with no restore tried, every app that has a
// window on screen and a hidden target, alongside the windows; an app with
// no window on screen is left.
func TestMarkAllDirtyMarksTheAppsOfWindowsOnScreenThatHaveAHiddenTarget(t *testing.T) {
	pending(t)
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	adoptNew(t, s, arr, 42, "S1", full) // Example's window, on screen
	other := arrangement.App{Bundle: "com.other", Name: "Other"}
	recordApps(t, s, arr, t0,
		arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(true)},
		arrangement.AppDecision{Kind: arrangement.Adopt, Seen: arrangement.AppSeen{App: other, PID: 8}})
	if got := appTarget(t, s); !got.Targeted || !got.Hidden {
		t.Fatalf("before dirty: %+v, want Example's hidden target", got)
	}
	if _, err := s.MarkAllDirty(arr, session, t0.Add(time.Minute), "dirty", []uint32{42}); err != nil {
		t.Fatal(err)
	}
	if got := appTarget(t, s); !got.Hidden || !got.Dirty || got.Progress != arrangement.Untried {
		t.Fatalf("Example after dirty: %+v, want its hidden target, dirty with no restore tried", got)
	}
	if got, err := s.AppTarget(other); err != nil || got.Dirty {
		t.Fatalf("Other, with no window on screen, after dirty: %+v, %v; want it clean", got, err)
	}
}

// An app's hidden target is versioned like a window's targets: a version
// closed long ago is pruned with the change that closed it, the events older
// than the cutoff go, and the current version and the change that opened it
// stay.
func TestPruneDropsAnAppsOldHiddenTargetsAndKeepsItsCurrentOne(t *testing.T) {
	pending(t)
	s := open(t)
	arr := arrangementWith(t, s, "D1", "S1")
	old := t0.Add(-100 * 24 * time.Hour)
	recordApps(t, s, arr, old, arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(false)})
	recordApps(t, s, arr, old.Add(time.Hour), arrangement.AppDecision{Kind: arrangement.Adopt, Seen: appSeen(true)})

	n, err := s.Prune(t0.Add(-90*24*time.Hour), session, 1)
	if err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v; want the one closed hidden-target version", n, err)
	}
	if got := appTarget(t, s); !got.Targeted || !got.Hidden {
		t.Fatalf("the current hidden target survives: %+v", got)
	}
	j, err := s.Journal(10)
	if err != nil || len(j) != 1 {
		t.Fatalf("Journal = %d entries, %v; want only the change the current target was opened by", len(j), err)
	}
	if ev := j[0].Events; len(ev) != 0 {
		t.Fatalf("events older than the cutoff are deleted, as a window's are: %+v", ev)
	}
	if again, _ := s.Prune(t0.Add(-90*24*time.Hour), session, 1); again != 0 {
		t.Fatalf("a second prune finds nothing: %d", again)
	}
}
