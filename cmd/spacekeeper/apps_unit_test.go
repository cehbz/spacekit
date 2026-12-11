package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/layout"
	"github.com/cehbz/spacekit/internal/store"
)

// appsStore holds an app present at two logins with two windows, an app
// with no bundle id present at one login with one window, and Finder,
// present at two logins with one window, which the config lists. Every
// window is placed and dirty.
func appsStore(t *testing.T) (*store.Store, config) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	arr, err := st.Arrangement("D1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSpaces(arr, []layout.SavedSpace{{UUID: "S1", DisplayUUID: "D1"}}); err != nil {
		t.Fatal(err)
	}
	l1, l2 := time.Unix(1790000000, 0), time.Unix(1790086400, 0)
	kept := arrangement.App{Bundle: "m.app", Name: "M"}
	once := arrangement.App{Name: "Once"}
	finder := arrangement.App{Bundle: "com.apple.finder", Name: "Finder"}
	if err := st.RecordLogin(l1, []arrangement.App{kept, once, finder}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordLogin(l2, []arrangement.App{kept, finder}); err != nil {
		t.Fatal(err)
	}
	var ds []arrangement.Decision
	var wids []uint32
	for i, a := range []arrangement.App{kept, kept, once, finder} {
		wid := uint32(i + 1)
		wids = append(wids, wid)
		ds = append(ds, arrangement.Decision{Kind: arrangement.Adopt, Seen: arrangement.Seen{
			Binding: wid, App: a, Title: "w",
			Placement: arrangement.Placement{Space: "S1", Frame: layout.Rect{X: 0, Y: 30, W: 800, H: 600}}}})
	}
	at := l2.Add(time.Minute)
	if err := st.Record(arrangement.Change{Arr: arr, Session: l2, At: at, Cause: "startup", Windows: ds}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkAllDirty(arr, l2, at.Add(time.Second), "dirty", wids); err != nil {
		t.Fatal(err)
	}
	return st, config{Unmanaged: []string{"com.apple.finder"}, Keep: 9}
}

func fields(out string) [][]string {
	var got [][]string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		got = append(got, strings.Fields(line))
	}
	return got
}

func windowCounts(t *testing.T, st *store.Store) map[string]int {
	t.Helper()
	apps, err := st.AppRecords()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, a := range apps {
		got[a.Name] = a.Windows
	}
	return got
}

// The report lists an app present at one login and a listed app as
// unmanaged, each with its logins and windows, and changes nothing.
func TestAppsReportsUnmanagedApps(t *testing.T) {
	st, cfg := appsStore(t)
	var out strings.Builder
	if err := reportApps(&out, st, cfg, false); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"unmanaged", "2", "1", "com.apple.finder"},
		{"managed", "2", "2", "m.app"},
		{"unmanaged", "1", "1", "Once"},
	}
	if got := fields(out.String()); !reflect.DeepEqual(got, want) {
		t.Fatalf("report:\n%s\nwant fields %q", out.String(), want)
	}
	if got, want := windowCounts(t, st), map[string]int{"Finder": 1, "M": 2, "Once": 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("windows after the report = %v, want %v unchanged", got, want)
	}
}

// -apply deletes exactly the unmanaged apps' windows.
func TestAppsApplyDeletesTheUnmanagedAppsWindows(t *testing.T) {
	st, cfg := appsStore(t)
	var out strings.Builder
	if err := reportApps(&out, st, cfg, true); err != nil {
		t.Fatal(err)
	}
	if got, want := windowCounts(t, st), map[string]int{"Finder": 0, "M": 2, "Once": 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("windows after -apply = %v, want %v", got, want)
	}
	for _, line := range []string{"deleted 1 window(s) of com.apple.finder", "deleted 1 window(s) of Once"} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("output:\n%s\nwant a line %q", out.String(), line)
		}
	}
	if strings.Contains(out.String(), "of m.app") {
		t.Fatalf("output:\n%s\nreports a deletion from the managed app", out.String())
	}
}
