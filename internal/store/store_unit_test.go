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
