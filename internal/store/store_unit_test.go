package store

import (
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
)

func TestFirstDecideOfLogin(t *testing.T) {
	first := func(s *Store, at time.Time) bool {
		t.Helper()
		ok, err := s.FirstDecideOfLogin(at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	s := open(t)
	if !first(s, session) {
		t.Fatal("empty store: want the first decide of the login")
	}
	if err := s.RecordLogin(session, []App{{Name: "term"}}); err != nil {
		t.Fatal(err)
	}
	if first(s, session) {
		t.Fatal("after an app's login is recorded: want not the first decide")
	}
	later := session.Add(24 * time.Hour)
	if !first(s, later) {
		t.Fatal("another login session: want the first decide")
	}
	arr := arrangementWith(t, s, "D1", "s1")
	if err := s.Apply(arr, later, t0, "look", []arrangement.Decision{{Kind: arrangement.Adopt, Seen: seen(1, "s1", full)}}); err != nil {
		t.Fatal(err)
	}
	if first(s, later) {
		t.Fatal("after a binding in the session: want not the first decide")
	}
}
