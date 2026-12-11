package arrangement

import (
	"testing"

	"github.com/cehbz/spacekit/internal/layout"
)

var (
	full   = layout.Rect{X: 0, Y: 30, W: 1280, H: 1410}
	shrunk = layout.Rect{X: 0, Y: 517, W: 735, H: 923}
)

func TestInPlaceHysteresis(t *testing.T) {
	p := Placement{Space: "S1", Frame: full}
	cases := []struct {
		name string
		q    Placement
		want bool
	}{
		{"identical", Placement{Space: "S1", Frame: full}, true},
		{"three points off on every edge", Placement{Space: "S1", Frame: layout.Rect{X: 3, Y: 27, W: 1280, H: 1410}}, true},
		{"width one point narrower", Placement{Space: "S1", Frame: layout.Rect{X: 0, Y: 30, W: 1279, H: 1410}}, true},
		{"four points off", Placement{Space: "S1", Frame: layout.Rect{X: 4, Y: 30, W: 1280, H: 1410}}, false},
		{"far edge four points off", Placement{Space: "S1", Frame: layout.Rect{X: 0, Y: 30, W: 1284, H: 1410}}, false},
		{"shrunk", Placement{Space: "S1", Frame: shrunk}, false},
		{"other space, same frame", Placement{Space: "S2", Frame: full}, false},
	}
	for _, c := range cases {
		if got := p.InPlace(c.q); got != c.want {
			t.Errorf("%s: InPlace = %v, want %v", c.name, got, c.want)
		}
	}
}

func rec(binding uint32, space string, f layout.Rect) Recorded {
	return Recorded{Window: int64(binding) + 100, Binding: binding, Placed: true, Placement: Placement{Space: space, Frame: f}}
}

func saw(binding uint32, space string, f layout.Rect) Seen {
	return Seen{Binding: binding, Name: "A", PID: 1, Placement: Placement{Space: space, Frame: f}}
}

func kinds(ds []Decision) []Kind {
	var ks []Kind
	for _, d := range ds {
		ks = append(ks, d.Kind)
	}
	return ks
}

func wantKinds(t *testing.T, ds []Decision, want ...Kind) {
	t.Helper()
	got := kinds(ds)
	if len(got) != len(want) {
		t.Fatalf("decisions = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("decisions = %v, want %v", got, want)
		}
	}
}

func TestReconcileFirstSightingAdopts(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S1", full)}}.Reconcile(nil).Windows
	wantKinds(t, ds, Adopt)
	if ds[0].Window != 0 {
		t.Fatalf("a never-seen window has no store identity yet, got %d", ds[0].Window)
	}
}

func TestReconcileBoundWithoutPlacementAdoptsForTheSameWindow(t *testing.T) {
	r := Recorded{Window: 7, Binding: 1}
	ds := Look{Windows: []Seen{saw(1, "S1", full)}}.Reconcile([]Recorded{r}).Windows
	wantKinds(t, ds, Adopt)
	if ds[0].Window != 7 {
		t.Fatalf("Window = %d, want 7", ds[0].Window)
	}
}

func TestReconcileInPlaceIsSilent(t *testing.T) {
	jitter := layout.Rect{X: 1, Y: 30, W: 1279, H: 1410}
	ds := Look{Windows: []Seen{saw(1, "S1", jitter)}}.Reconcile([]Recorded{rec(1, "S1", full)}).Windows
	wantKinds(t, ds)
}

func sys(bindings ...uint32) map[uint32]bool {
	m := map[uint32]bool{}
	for _, b := range bindings {
		m[b] = true
	}
	return m
}

func TestReconcileUserChangeMovesTheTarget(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S1", shrunk)}}.Reconcile([]Recorded{rec(1, "S1", full)}).Windows
	wantKinds(t, ds, Adopt)
	if ds[0].Window != 101 {
		t.Fatalf("Window = %d, want 101", ds[0].Window)
	}
}

func TestReconcileUserMoveToAnotherSpaceMovesTheTarget(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S2", full)}}.Reconcile([]Recorded{rec(1, "S1", full)}).Windows
	wantKinds(t, ds, Adopt)
}

func TestReconcileSystemChangeIsDirtyAndRestored(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S1", shrunk)}, System: sys(1)}.Reconcile([]Recorded{rec(1, "S1", full)}).Windows
	wantKinds(t, ds, Dirty, Restore)
	if ds[1].Move || !ds[1].Resize || ds[1].Want.Frame != full {
		t.Fatalf("on the right space at the wrong frame: resize only: %+v", ds[1])
	}
	if p, ok := ds[1].Progress(); !ok || p != Attempted {
		t.Fatalf("Progress = %v %v, want Attempted", p, ok)
	}
}

func TestReconcileSystemMoveToAnotherSpaceIsRestored(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S2", full)}, System: sys(1)}.Reconcile([]Recorded{rec(1, "S1", full)}).Windows
	wantKinds(t, ds, Dirty, Restore)
	if !ds[1].Move || ds[1].Resize || ds[1].Want.Space != "S1" {
		t.Fatalf("want a move back to S1 only, got %+v", ds[1])
	}
}

func dirtyRec(binding uint32, space string, f layout.Rect, p Progress) Recorded {
	r := rec(binding, space, f)
	r.Dirty, r.Progress = true, p
	return r
}

func TestReconcileDirtyAtTargetIsClean(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S1", full)}, System: sys(1)}.Reconcile([]Recorded{dirtyRec(1, "S1", full, Untried)}).Windows
	wantKinds(t, ds, Clean)
	ds = Look{Windows: []Seen{saw(1, "S1", full)}}.Reconcile([]Recorded{dirtyRec(1, "S1", full, Attempted)}).Windows
	wantKinds(t, ds, Clean)
}

func TestReconcileDirtyOffTargetIsRestored(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S2", shrunk)}, System: sys(1)}.Reconcile([]Recorded{dirtyRec(1, "S1", full, Untried)}).Windows
	wantKinds(t, ds, Restore)
	if !ds[0].Move || !ds[0].Resize || ds[0].Want != (Placement{Space: "S1", Frame: full}) {
		t.Fatalf("want move and resize to the target, got %+v", ds[0])
	}
}

func TestReconcileFailedRestoreIsReportedOnce(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S1", shrunk)}, System: sys(1)}.Reconcile([]Recorded{dirtyRec(1, "S1", full, Attempted)}).Windows
	wantKinds(t, ds, Failed)
	if ds[0].Want != (Placement{Space: "S1", Frame: full}) || ds[0].Move || ds[0].Resize {
		t.Fatalf("a failed restore names the target and orders nothing: %+v", ds[0])
	}
	if _, ok := ds[0].Progress(); ok {
		t.Fatal("a failed restore records no progress")
	}
}

func TestReconcileUserMoveOfADirtyWindowMovesTheTarget(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S1", shrunk)}}.Reconcile([]Recorded{dirtyRec(1, "S1", full, Attempted)}).Windows
	wantKinds(t, ds, Adopt)
}

func TestReconcileIgnoresRecordedWindowsNotSeen(t *testing.T) {
	ds := Look{}.Reconcile([]Recorded{rec(1, "S1", full)}).Windows
	wantKinds(t, ds)
}

func TestReconcileRetryRestoresAnAttemptedWindowAgain(t *testing.T) {
	r := []Recorded{dirtyRec(1, "S1", full, Attempted)}
	ds := Look{Windows: []Seen{saw(1, "S1", shrunk)}, System: sys(1), Retry: true}.Reconcile(r).Windows
	wantKinds(t, ds, Restore)
	if ds[0].Move || !ds[0].Resize || ds[0].Want != (Placement{Space: "S1", Frame: full}) {
		t.Fatalf("want a resize back to the target, got %+v", ds[0])
	}
	ds = Look{Windows: []Seen{saw(1, "S1", shrunk)}, System: sys(1)}.Reconcile(r).Windows
	wantKinds(t, ds, Failed)
}

// A dirty window no restore has tried yet was marked by an explicit instruction
// (the dirty command, undo, a reappearance): it is restored whatever the cause of
// the reconciliation.
func TestReconcileUntriedDirtyIsRestoredWhateverTheCause(t *testing.T) {
	ds := Look{Windows: []Seen{saw(1, "S2", shrunk)}}.Reconcile([]Recorded{dirtyRec(1, "S1", full, Untried)}).Windows
	wantKinds(t, ds, Restore)
	if !ds[0].Move || !ds[0].Resize || ds[0].Want != (Placement{Space: "S1", Frame: full}) {
		t.Fatalf("want move and resize to the target, got %+v", ds[0])
	}
}

func TestInPlaceComparesForms(t *testing.T) {
	cases := []struct {
		name string
		p, q Placement
		want bool
	}{
		{"fullscreen on the same display", FullscreenOn("D1"), FullscreenOn("D1"), true},
		{"fullscreen on another display", FullscreenOn("D1"), FullscreenOn("D2"), false},
		{"fullscreen against a placement", FullscreenOn("D1"), Placement{Space: "S1", Frame: full}, false},
		{"a placement against fullscreen", Placement{Space: "S1", Frame: full}, FullscreenOn("D1"), false},
	}
	for _, c := range cases {
		if got := c.p.InPlace(c.q); got != c.want {
			t.Errorf("%s: InPlace = %v, want %v", c.name, got, c.want)
		}
	}
}

// A window whose target is fullscreen on D1 reappears as a normal window: it
// is dirty, and the restore is one move, to fullscreen on D1.
func TestReconcileReappearedNormalWithAFullscreenTargetIsRestoredToFullscreen(t *testing.T) {
	r := Recorded{Window: 101, Binding: 1, Placed: true, Placement: FullscreenOn("D1")}
	ds := Look{Windows: []Seen{saw(1, "S1", full)}, System: sys(1)}.Reconcile([]Recorded{r}).Windows
	wantKinds(t, ds, Dirty, Restore)
	if d := ds[1]; !d.Move || d.Resize || d.Want != FullscreenOn("D1") {
		t.Fatalf("want one move to fullscreen on D1, got %+v", d)
	}
}

// runningA is app A's running app in these tests, hidden or shown.
func runningA(hidden bool) AppSeen {
	return AppSeen{Bundle: "a.app", Name: "A", PID: 1, Hidden: hidden}
}

// A change alters the record by any decision about an app: its hidden target
// adopted, the app marked dirty or clean, a hide or show tried or failed.
// A window's restore that orders nothing alters nothing.
func TestAChangeWithAnAppDecisionAltersTheRecord(t *testing.T) {
	pending(t)
	idle := Decision{Kind: Restore, Seen: saw(1, "S1", full)} // nothing to move or resize
	if (Change{Windows: []Decision{idle}}).Alters() {
		t.Fatal("a change whose only decision is a restore ordering nothing alters the record")
	}
	for _, k := range []Kind{Adopt, Dirty, Clean, Restore, Failed} {
		c := Change{Windows: []Decision{idle}, Apps: []AppDecision{{Kind: k, Seen: runningA(false), Want: true}}}
		if !c.Alters() {
			t.Errorf("a change with an app decision of kind %d does not alter the record", k)
		}
	}
}

// A change's restores are the windows it moves or resizes and the apps it
// hides or shows; a window's restore that orders nothing is none.
func TestAChangesRestoresAreItsWindowsToMoveOrResizeAndItsAppsToHideOrShow(t *testing.T) {
	pending(t)
	move := Decision{Kind: Restore, Seen: saw(1, "S2", full), Want: Placement{Space: "S1", Frame: full}, Move: true}
	idle := Decision{Kind: Restore, Seen: saw(2, "S1", full)}
	adopt := Decision{Kind: Adopt, Seen: saw(3, "S1", full)}
	hide := AppDecision{Kind: Restore, Seen: runningA(false), Want: true}
	adoptApp := AppDecision{Kind: Adopt, Seen: runningA(true)}
	ws, apps := Change{Windows: []Decision{move, idle, adopt}, Apps: []AppDecision{adoptApp, hide}}.Restores()
	if len(ws) != 1 || ws[0].Seen.Binding != 1 {
		t.Fatalf("window restores %+v, want window 1's move only", ws)
	}
	if len(apps) != 1 || apps[0] != hide {
		t.Fatalf("app restores %+v, want A's hide only", apps)
	}
}
