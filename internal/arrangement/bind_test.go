package arrangement

import (
	"testing"

	"github.com/cehbz/spacekit/internal/layout"
)

const thisSession = int64(1790652986)

func fresh(wid uint32, title string, f layout.Rect) Seen {
	return Seen{Binding: wid, Bundle: "com.google.Chrome", Name: "Google Chrome", PID: 5, Title: title,
		Placement: Placement{Space: "S5", Frame: f}}
}

// left is a stored Chrome window bound earlier in this login session.
func left(win int64, title string, space string, f layout.Rect) Stored {
	return Stored{Window: win, Bundle: "com.google.Chrome", Name: "Google Chrome", Title: title,
		Placement: Placement{Space: space, Frame: f}, Placed: true, Session: thisSession, Binding: uint32(win)}
}

// elsewhere is a stored Chrome window with a record only in another
// arrangement: no placement here, last bound in an earlier login session.
func elsewhere(win int64, title string) Stored {
	return Stored{Window: win, Bundle: "com.google.Chrome", Name: "Google Chrome", Title: title,
		Session: thisSession - 86400, Binding: uint32(win)}
}

func TestBindUnplacedCandidateOnTitle(t *testing.T) {
	got := Bind([]Seen{fresh(900, "autobrr", full)}, []Stored{elsewhere(1, "autobrr")}, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if got[900] != 1 {
		t.Fatalf("got %v, want 900->1: a record from another arrangement binds on title", got)
	}
}

func TestBindUnplacedCandidateNeverOnFrame(t *testing.T) {
	// An unplaced candidate has no frame here; a window near the origin must
	// not match its empty one.
	tiny := layout.Rect{X: 0, Y: 0, W: 2, H: 2}
	// A second fresh window of the app.
	two := []Seen{fresh(900, "renamed", tiny), fresh(901, "other", odd)}
	got := Bind(two, []Stored{elsewhere(1, "autobrr")}, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams())
	if len(got) != 0 {
		t.Fatalf("got %v, want nothing: no placement here means no frame evidence", got)
	}
}

func TestBindUnplacedTwinsAreAmbiguous(t *testing.T) {
	st := []Stored{elsewhere(1, "autobrr"), elsewhere(2, "autobrr")}
	got := Bind([]Seen{fresh(900, "autobrr", full)}, st, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if len(got) != 0 {
		t.Fatalf("got %v, want nothing: two unplaced records with the title", got)
	}
}

var (
	rightHalf = layout.Rect{X: 1280, Y: 30, W: 1280, H: 1410}
	odd       = layout.Rect{X: 300, Y: 200, W: 900, H: 700}
	oddMoved  = layout.Rect{X: 1300, Y: 600, W: 900, H: 700} // odd's size, far from it
)

func TestBindByTitle(t *testing.T) {
	got := Bind([]Seen{fresh(900, "autobrr", full)}, []Stored{left(1, "autobrr", "S2", rightHalf), left(2, "Review", "S3", odd)}, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if len(got) != 1 || got[900] != 1 {
		t.Fatalf("got %v, want 900->1", got)
	}
}

func TestBindTitleBeatsSharedFrame(t *testing.T) {
	// Both stored windows have the fresh window's frame; only one has its title.
	st := []Stored{left(1, "autobrr", "S2", full), left(2, "Review", "S3", full)}
	got := Bind([]Seen{fresh(900, "Review", full)}, st, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if got[900] != 2 {
		t.Fatalf("got %v, want 900->2", got)
	}
}

func TestBindByFrameWhenTheTitleChanged(t *testing.T) {
	st := []Stored{left(1, "old title", "S5", odd), left(2, "Review", "S3", full)}
	got := Bind([]Seen{fresh(900, "renamed tab", odd)}, st, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if got[900] != 1 {
		t.Fatalf("got %v, want 900->1", got)
	}
}

func TestBindNothingWithoutEvidence(t *testing.T) {
	// Two fresh windows of the app.
	two := []Seen{fresh(900, "brand new", odd), fresh(901, "also new", rightHalf)}
	got := Bind(two, []Stored{left(1, "autobrr", "S2", full)}, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams())
	if len(got) != 0 {
		t.Fatalf("no shared title or frame: got %v", got)
	}
}

func TestBindNothingWhenAmbiguous(t *testing.T) {
	// Two untitled stored windows with the same frame: no telling which.
	st := []Stored{left(1, "", "S2", odd), left(2, "", "S3", odd)}
	if got := Bind([]Seen{fresh(900, "", odd)}, st, thisSession, false, map[uint32]bool{900: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("ambiguous stored windows: got %v", got)
	}
	// Two fresh windows with the title of one stored window.
	two := []Seen{fresh(900, "New Tab", full), fresh(901, "New Tab", rightHalf)}
	if got := Bind(two, []Stored{left(1, "New Tab", "S2", odd)}, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("ambiguous fresh windows: got %v", got)
	}
}

func TestBindTitleAndFrameResolvesTwins(t *testing.T) {
	// Same title twice; frames tell them apart.
	st := []Stored{left(1, "New Tab", "S2", full), left(2, "New Tab", "S3", rightHalf)}
	two := []Seen{fresh(900, "New Tab", rightHalf), fresh(901, "New Tab", full)}
	got := Bind(two, st, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams())
	if got[900] != 2 || got[901] != 1 {
		t.Fatalf("got %v, want 900->2 901->1", got)
	}
}

func TestBindSkipsLiveAndOtherApps(t *testing.T) {
	liveOne := left(1, "autobrr", "S2", full) // still listed under its id
	other := left(3, "autobrr", "S2", full)
	other.App = App{Bundle: "com.apple.Safari", Name: "Safari"}
	got := Bind([]Seen{fresh(900, "autobrr", full)}, []Stored{liveOne, other}, thisSession, false, map[uint32]bool{900: true, 1: true}, DefaultParams())
	if len(got) != 0 {
		t.Fatalf("got %v, want none", got)
	}
}

func TestBindInTheSameProcess(t *testing.T) {
	// The app rebuilt its window without restarting: the record whose id
	// left the list is a candidate.
	rebuilt := left(16, "WhatsApp", "S2", full)
	got := Bind([]Seen{fresh(24389, "WhatsApp", rightHalf)}, []Stored{rebuilt}, thisSession, false, map[uint32]bool{24389: true}, DefaultParams())
	if got[24389] != 16 {
		t.Fatalf("got %v, want 24389->16", got)
	}
}

func TestBindNothingBetweenTwoDeadTwins(t *testing.T) {
	st := []Stored{left(1, "WhatsApp", "S2", full), left(2, "WhatsApp", "S3", rightHalf)}
	if got := Bind([]Seen{fresh(900, "WhatsApp", odd)}, st, thisSession, false, map[uint32]bool{900: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("two dead records with the title: got %v", got)
	}
}

func TestBindAcrossLoginSessions(t *testing.T) {
	prev := left(1, "autobrr", "S5", full)
	prev.Session = thisSession - 86400 // an earlier login session; its id says nothing about this one
	never := Stored{Window: 2, Bundle: "com.google.Chrome", Name: "Google Chrome", Title: "Review", Placement: Placement{Space: "S5", Frame: rightHalf}, Placed: true}
	two := []Seen{fresh(900, "autobrr", full), fresh(901, "Review", rightHalf)}
	got := Bind(two, []Stored{prev, never}, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams())
	if got[900] != 1 || got[901] != 2 {
		t.Fatalf("got %v, want 900->1 901->2", got)
	}
}

func TestBindEachStoredWindowOnce(t *testing.T) {
	st := []Stored{left(1, "autobrr", "S2", full)}
	two := []Seen{fresh(900, "autobrr", full), fresh(901, "other", full)}
	got := Bind(two, st, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams())
	if len(got) != 1 || got[900] != 1 {
		t.Fatalf("title and frame beats frame alone: got %v, want only 900->1", got)
	}
}

func TestBindTitleIgnoresCountPrefix(t *testing.T) {
	got := Bind([]Seen{fresh(900, "(3) Facebook", oddMoved)}, []Stored{left(1, "(1) Facebook", "S2", odd)}, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if got[900] != 1 {
		t.Fatalf("got %v, want 900->1: titles differ only in the unread count", got)
	}
}

func TestBindTitleIgnoresInfixedCount(t *testing.T) {
	got := Bind([]Seen{fresh(900, "Inbox (34) - x", oddMoved)}, []Stored{left(1, "Inbox (2) - x", "S2", odd)}, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if got[900] != 1 {
		t.Fatalf("got %v, want 900->1: titles differ only in the infixed count", got)
	}
}

func TestBindTitleIgnoresDroppedPairCount(t *testing.T) {
	got := Bind([]Seen{fresh(900, "Home | FetLife", oddMoved)}, []Stored{left(1, "(6/0) Home | FetLife", "S2", odd)}, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if got[900] != 1 {
		t.Fatalf("got %v, want 900->1: the stored title had a count the fresh one dropped", got)
	}
}

func TestBindTitleIgnoresTrailingCount(t *testing.T) {
	got := Bind([]Seen{fresh(900, "Signal (1)", oddMoved)}, []Stored{left(1, "Signal", "S2", odd)}, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if got[900] != 1 {
		t.Fatalf("got %v, want 900->1: titles differ only in the trailing count", got)
	}
}

func TestBindCountRuleKeepsOtherText(t *testing.T) {
	for _, c := range []struct{ fresh, stored string }{
		{"New Tab", "(2) New Tab Settings"}, // differ beyond the count
		{"Foo", "(beta) Foo"},               // not a count
		{"(3)", "(1)"},                      // nothing left to compare
	} {
		// A second fresh window of the app.
		got := Bind([]Seen{fresh(900, c.fresh, full), fresh(901, "other", rightHalf)}, []Stored{left(1, c.stored, "S2", odd)}, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams())
		if len(got) != 0 {
			t.Fatalf("%q vs %q: got %v, want nothing", c.fresh, c.stored, got)
		}
	}
}

// A fullscreen window has no frame to compare: a fullscreen candidate binds
// a fullscreen window on title only.
func TestBindFullscreenOffersNoFrameEvidence(t *testing.T) {
	stored := []Stored{{Window: 1, Bundle: "com.google.Chrome", Name: "Google Chrome", Title: "autobrr",
		Placement: FullscreenOn("D1"), Placed: true, Session: thisSession - 86400, Binding: 1}}
	renamed := Seen{Binding: 900, Bundle: "com.google.Chrome", Name: "Google Chrome", PID: 5, Title: "renamed", Placement: FullscreenOn("D1")}
	other := fresh(901, "other", odd) // a second fresh window of the app
	if got := Bind([]Seen{renamed, other}, stored, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("got %v, want nothing: fullscreen windows offer no frame evidence", got)
	}
	same := renamed
	same.Title = "autobrr"
	if got := Bind([]Seen{same}, stored, thisSession, false, map[uint32]bool{900: true}, DefaultParams()); got[900] != 1 {
		t.Fatalf("got %v, want 900->1 on title", got)
	}
}

// Frame evidence outranks a title match (user decision 2026-11-21): Chrome's
// loading title matched a stale popup record while the frame named the real
// window.
func TestBindFrameBeatsTitle(t *testing.T) {
	st := []Stored{left(165, "edgeplay Mail", "S1", odd), left(371, "Follow The Money - edgeplay Mail", "S5", full)}
	got := Bind([]Seen{fresh(900, "edgeplay Mail", full)}, st, thisSession, false, map[uint32]bool{900: true}, DefaultParams())
	if got[900] != 371 {
		t.Fatalf("got %v, want 900->371: the frame, not the loading title", got)
	}
}

// Two twins of one login session on the strongest evidence stay ambiguous,
// and a record with weaker evidence from a later login session does not step
// in below them.
func TestBindAmbiguityAtAStrongerLevelBlocksWeakerOnes(t *testing.T) {
	twinA := left(1, "PocketSmith", "S2", odd)
	twinA.Session = thisSession - 2*86400
	twinB := left(2, "PocketSmith", "S3", odd)
	twinB.Session = thisSession - 2*86400
	other := left(3, "Unrelated", "S4", rightHalf)
	other.Session = thisSession - 86400
	if got := Bind([]Seen{fresh(900, "PocketSmith", odd)}, []Stored{twinA, twinB, other}, thisSession, false, map[uint32]bool{900: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("got %v, want nothing: the twins are ambiguous and the later record is weaker evidence", got)
	}
}

// target is where the Score tests' candidate is kept: 800x600 on S5.
var target = layout.Rect{X: 100, Y: 100, W: 800, H: 600}

// at is r moved by dx, dy and grown by dw, dh.
func at(r layout.Rect, dx, dy, dw, dh float64) layout.Rect {
	return layout.Rect{X: r.X + dx, Y: r.Y + dy, W: r.W + dw, H: r.H + dh}
}

// candidate is a stored Chrome window titled title with its target at f on
// S5, the fresh windows' space.
func candidate(title string, f layout.Rect) Stored {
	return left(1, title, "S5", f)
}

func score(f Seen, c Stored) float64 { return Score(f, c, []Stored{c}, DefaultParams()) }

func TestScoreNearerSizeScoresMore(t *testing.T) {
	c := candidate("", target)
	same, near, far := score(fresh(900, "", target), c), score(fresh(900, "", at(target, 0, 0, 35, 0)), c), score(fresh(900, "", at(target, 0, 0, 400, 0)), c)
	if !(same > near && near > far) {
		t.Fatalf("size differences 0, 35, 400 pts score %v, %v, %v; want decreasing", same, near, far)
	}
}

func TestScoreNearerPositionScoresMoreAtTheSameSize(t *testing.T) {
	c := candidate("", target)
	same, near, far := score(fresh(900, "", target), c), score(fresh(900, "", at(target, 40, 0, 0, 0)), c), score(fresh(900, "", at(target, 400, 300, 0, 0)), c)
	if !(same > near && near > far) {
		t.Fatalf("position differences 0, 40, 400 pts score %v, %v, %v; want decreasing", same, near, far)
	}
}

func TestScoreCandidateOnTheFreshWindowsSpaceScoresMore(t *testing.T) {
	f := fresh(900, "", target)
	here, there := candidate("", target), candidate("", target)
	there.Space = "S2"
	if a, b := score(f, here), score(f, there); !(a > b) {
		t.Fatalf("same space %v, other space %v; want the same space to score more", a, b)
	}
}

// A different title says nothing: it scores as an untitled window does. The
// same title says something.
func TestScoreDifferentTitleSaysNothing(t *testing.T) {
	c := candidate("A", target)
	other, untitled, same := score(fresh(900, "B", target), c), score(fresh(900, "", target), c), score(fresh(900, "A", target), c)
	if other != untitled {
		t.Fatalf("title B against A scores %v, untitled %v; want the same", other, untitled)
	}
	if !(same > untitled) {
		t.Fatalf("title A against A scores %v, untitled %v; want the same title to score more", same, untitled)
	}
}

func TestScoreTitleIgnoresUnreadCounts(t *testing.T) {
	c := candidate("Inbox", target)
	counted, plain, untitled := score(fresh(900, "(3) Inbox", target), c), score(fresh(900, "Inbox", target), c), score(fresh(900, "", target), c)
	if counted != plain || !(counted > untitled) {
		t.Fatalf("(3) Inbox %v, Inbox %v, untitled %v against Inbox; want the first two equal and above untitled", counted, plain, untitled)
	}
}

// A title held by fewer of the app's stored windows scores more. The holders
// counted include the app's live windows.
func TestScoreRarerTitleScoresMore(t *testing.T) {
	c := candidate("Inbox", target)
	f := fresh(900, "Inbox", target)
	alone := []Stored{c, left(2, "Calendar", "S2", odd), left(3, "Drive", "S3", rightHalf)}
	shared := []Stored{c}
	for i := int64(2); i <= 5; i++ {
		shared = append(shared, left(i, "Inbox", "S2", odd)) // bound in this login session, still on screen
	}
	p := DefaultParams()
	if one, five := Score(f, c, alone, p), Score(f, c, shared, p); !(one > five) {
		t.Fatalf("one holder %v, five holders %v; want the rarer title to score more", one, five)
	}
}

func TestScoreRecentlyBoundCandidateScoresMore(t *testing.T) {
	f := fresh(900, "", target)
	recent, stale := candidate("", target), candidate("", target)
	stale.Missed = 3
	if a, b := score(f, recent), score(f, stale); !(a > b) {
		t.Fatalf("Missed 0 scores %v, Missed 3 %v; want the recent candidate to score more", a, b)
	}
}

func TestScoreCandidateWithNoTargetHereScoresLess(t *testing.T) {
	f := fresh(900, "", target)
	placed := candidate("", target)
	unplaced := placed
	unplaced.Placed, unplaced.Placement = false, Placement{}
	if a, b := score(f, placed), score(f, unplaced); !(b < a) {
		t.Fatalf("no target here %v, a target at the fresh frame %v; want no target to score less", b, a)
	}
}

// A fullscreen fresh window offers no place: its score is the same whatever
// the candidate's target frame, while a normal window's is not.
func TestScoreFullscreenFreshWindowHasNoPlace(t *testing.T) {
	near, far := candidate("autobrr", target), candidate("autobrr", at(target, 900, 500, 600, 400))
	fs := fresh(900, "autobrr", target)
	fs.Placement = FullscreenOn("D1")
	if a, b := score(fs, near), score(fs, far); a != b {
		t.Fatalf("fullscreen fresh window scores %v and %v against two target frames; want the same", a, b)
	}
	normal := fresh(900, "autobrr", target)
	if a, b := score(normal, near), score(normal, far); a == b {
		t.Fatalf("a normal fresh window scores %v against both target frames; want place to count", a)
	}
}

// bundled is a stored window of another app.
func bundled(s Stored, bundle, app string) Stored {
	s.App = App{Bundle: bundle, Name: app}
	return s
}

// The 2026-12-08 reboot: iTerm's display-sized window, titled with the host
// name or untitled, binds to the record whose target is its size on another
// space, not to the 587x462 record that holds the host name.
func TestBindKnownMistakeITermFollowsSizeNotTheHostnameTitle(t *testing.T) {
	hostname := bundled(Stored{Window: 375, Title: "Charless-MacBook-Air",
		Placement: Placement{Space: "S1", Frame: layout.Rect{X: 570, Y: 461, W: 587, H: 462}}, Placed: true,
		Session: thisSession - 2*86400, Binding: 70, Missed: 1}, "com.googlecode.iterm2", "iTerm2")
	display := bundled(Stored{Window: 28, Title: "spacekit — -zsh",
		Placement: Placement{Space: "S3", Frame: layout.Rect{X: 0, Y: 30, W: 2560, H: 1410}}, Placed: true,
		Session: thisSession - 86400, Binding: 71}, "com.googlecode.iterm2", "iTerm2")
	for _, title := range []string{"Charless-MacBook-Air", ""} {
		f := Seen{Binding: 900, Bundle: "com.googlecode.iterm2", Name: "iTerm2", PID: 5, Title: title,
			Placement: Placement{Space: "S1", Frame: layout.Rect{X: 0, Y: 30, W: 2560, H: 1375}}}
		got := Bind([]Seen{f}, []Stored{hostname, display}, thisSession, true, map[uint32]bool{900: true}, DefaultParams())
		if len(got) != 1 || got[900] != 28 {
			t.Fatalf("title %q: got %v, want 900->28, the record of its size", title, got)
		}
	}
}

// The 2026-12-08 reboot: LINE's untitled 604x421 login window binds to
// record 382, whose target is that size elsewhere, not to record 1, the chats
// window, though both were last bound in the same login session.
func TestBindKnownMistakeLINELoginWindowFollowsItsSize(t *testing.T) {
	line := func(win int64, title string, f layout.Rect, wid uint32) Stored {
		return bundled(Stored{Window: win, Title: title, Placement: Placement{Space: "S2", Frame: f}, Placed: true,
			Session: thisSession - 86400, Binding: wid}, "jp.naver.line.mac", "LINE")
	}
	login := line(382, "", layout.Rect{X: 588, Y: 341, W: 604, H: 421}, 117)
	chats := line(1, "LINE", layout.Rect{X: 588, Y: 341, W: 1280, H: 705}, 118)
	f := Seen{Binding: 900, Bundle: "jp.naver.line.mac", Name: "LINE", PID: 7,
		Placement: Placement{Space: "S1", Frame: layout.Rect{X: 1021, Y: 540, W: 604, H: 421}}}
	got := Bind([]Seen{f}, []Stored{chats, login}, thisSession, true, map[uint32]bool{900: true}, DefaultParams())
	if len(got) != 1 || got[900] != 382 {
		t.Fatalf("got %v, want 900->382, the login window's record", got)
	}
}

// The 2026-11-21 login: Chrome's Gmail window, read with the loading title
// "edgeplay Mail", binds to the Gmail record at its frame, not to the popup
// record that holds that title. It does so also when it comes back a few
// points off the record's frame.
func TestBindKnownMistakeGmailFollowsFrameNotTheLoadingTitle(t *testing.T) {
	gmail := left(371, "Inbox (3) - Gmail", "S1", layout.Rect{X: 0, Y: 30, W: 1280, H: 1410})
	popup := left(165, "edgeplay Mail", "S1", layout.Rect{X: 239, Y: 361, W: 800, H: 726})
	gmail.Session, popup.Session = thisSession-86400, thisSession-86400
	for _, f := range []layout.Rect{
		{X: 0, Y: 30, W: 1280, H: 1410},
		{X: 0, Y: 30, W: 1280, H: 1404}, // a few points off: outside the in-place band
	} {
		fr := fresh(900, "edgeplay Mail", f)
		fr.Space = "S1"
		got := Bind([]Seen{fr}, []Stored{popup, gmail}, thisSession, true, map[uint32]bool{900: true}, DefaultParams())
		if len(got) != 1 || got[900] != 371 {
			t.Fatalf("fresh at %v: got %v, want 900->371, the Gmail record", f, got)
		}
	}
}

// At an Air-only login an app's only fresh window, untitled, binds to its
// only candidate, which has no target in this arrangement.
func TestBindAirOnlyLoginBindsTheOnlyCandidateWithNoTargetHere(t *testing.T) {
	dell := bundled(Stored{Window: 16, Title: "WhatsApp", Session: thisSession - 86400, Binding: 16}, "net.whatsapp.WhatsApp", "WhatsApp")
	f := Seen{Binding: 900, Bundle: "net.whatsapp.WhatsApp", Name: "WhatsApp", PID: 9,
		Placement: Placement{Space: "S1", Frame: layout.Rect{X: 200, Y: 120, W: 1000, H: 700}}}
	got := Bind([]Seen{f}, []Stored{dell}, thisSession, true, map[uint32]bool{900: true}, DefaultParams())
	if len(got) != 1 || got[900] != 16 {
		t.Fatalf("got %v, want 900->16", got)
	}
}

// At an Air-only login a fresh window binds to the record with a target here,
// placed far from it, rather than to a stale record with its title and no
// target here.
func TestBindAirOnlyLoginPrefersTheRecordPlacedHereOverAStaleOne(t *testing.T) {
	here := left(1, "autobrr", "S1", layout.Rect{X: 700, Y: 400, W: 700, H: 500})
	here.Session = thisSession - 86400
	stale := elsewhere(2, "autobrr")
	stale.Session, stale.Missed = thisSession-4*86400, 3
	fr := fresh(900, "autobrr", layout.Rect{X: 0, Y: 30, W: 1470, H: 923})
	fr.Space = "S1"
	got := Bind([]Seen{fr}, []Stored{stale, here}, thisSession, true, map[uint32]bool{900: true}, DefaultParams())
	if len(got) != 1 || got[900] != 1 {
		t.Fatalf("got %v, want 900->1, the record placed here", got)
	}
}

// Each record binds at most one fresh window: two fresh windows near two
// records' targets bind each to its own, whether at the targets or a few
// points off them.
func TestBindUsesEachRecordOnce(t *testing.T) {
	st := []Stored{left(1, "", "S5", odd), left(2, "", "S5", rightHalf)}
	for _, off := range []float64{0, 10} {
		two := []Seen{fresh(900, "", at(odd, off, off, 0, 0)), fresh(901, "", at(rightHalf, -off, 0, 0, 0))}
		got := Bind(two, st, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams())
		if len(got) != 2 || got[900] != 1 || got[901] != 2 {
			t.Fatalf("%v pts off: got %v, want 900->1 901->2", off, got)
		}
	}
}

// Two fresh windows with the same evidence against two records with the
// same evidence: no telling which is which, so both are new windows.
func TestBindTwinsStayNew(t *testing.T) {
	st := []Stored{left(1, "New Tab", "S2", odd), left(2, "New Tab", "S2", odd)}
	two := []Seen{fresh(900, "New Tab", odd), fresh(901, "New Tab", odd)}
	if got := Bind(two, st, thisSession, false, map[uint32]bool{900: true, 901: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("got %v, want nothing: twins", got)
	}
}

// With more fresh windows than candidates, the best-supported fresh window
// binds and the others are new.
func TestBindMoreFreshWindowsThanCandidatesBindsTheBestSupported(t *testing.T) {
	for _, c := range []struct {
		name   string
		record Stored
		best   Seen
	}{
		{"title and frame", left(1, "autobrr", "S5", odd), fresh(900, "autobrr", odd)},
		{"near frame", left(1, "", "S5", odd), fresh(900, "", at(odd, 8, 8, 0, 0))},
	} {
		three := []Seen{c.best, fresh(901, "", rightHalf), fresh(902, "New Tab", full)}
		got := Bind(three, []Stored{c.record}, thisSession, false, map[uint32]bool{900: true, 901: true, 902: true}, DefaultParams())
		if len(got) != 1 || got[900] != 1 {
			t.Fatalf("%s: got %v, want only 900->1", c.name, got)
		}
	}
}

func TestBindNeverAcrossApps(t *testing.T) {
	chrome := left(1, "autobrr", "S5", odd)
	safari := fresh(900, "autobrr", odd)
	safari.App = App{Bundle: "com.apple.Safari", Name: "Safari"}
	if got := Bind([]Seen{safari}, []Stored{chrome}, thisSession, true, map[uint32]bool{900: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("got %v, want nothing: the record is another app's", got)
	}
}

func TestBindLiveRecordIsNotACandidate(t *testing.T) {
	open := left(1, "autobrr", "S5", odd) // bound in this login session and still listed
	if got := Bind([]Seen{fresh(900, "autobrr", odd)}, []Stored{open}, thisSession, false, map[uint32]bool{900: true, 1: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("got %v, want nothing: the record's window is live", got)
	}
}

// At an Air-only login, where no record of the app has a target here, an
// untitled fresh window and the record last bound in the previous login are
// one pairing whose advantage over a new window is exactly the margin (recency
// for no logins missed against the login's new-window score), and it binds
// beside a second fresh window that binds on its title to a record that
// missed a login, whose title two older records also hold.
func TestBindPairingThatBeatsANewWindowByExactlyTheMarginBindsBesideASecondFreshWindow(t *testing.T) {
	p := DefaultParams()
	if p.Recency[0]-p.NewLogin != p.Margin {
		t.Fatalf("fixture: recency %v against new-window %v is not the margin %v", p.Recency[0], p.NewLogin, p.Margin)
	}
	last := elsewhere(1, "Review")
	titled := elsewhere(2, "autobrr")
	titled.Session, titled.Missed = thisSession-2*86400, 1
	older := []Stored{elsewhere(3, "autobrr"), elsewhere(4, "autobrr")}
	older[0].Session, older[0].Missed = thisSession-10*86400, 3
	older[1].Session, older[1].Missed = thisSession-12*86400, 3
	st := append([]Stored{last, titled}, older...)
	two := []Seen{fresh(900, "", odd), fresh(901, "autobrr", full)}
	got := Bind(two, st, thisSession, true, map[uint32]bool{900: true, 901: true}, p)
	if len(got) != 2 || got[900] != 1 || got[901] != 2 {
		t.Fatalf("got %v, want 900->1 (advantage exactly the margin) and 901->2 (its title)", got)
	}
}

// A window its app quit with gains the carry-over ratio within 5 minutes of
// the app's relaunch: a fresh window at its frame on another space with another title,
// which is a new window against an ordinary record, binds to it.
func TestBindAWindowItsAppQuitWithGainsTheCarryOverRatio(t *testing.T) {
	pending(t)
	rec := left(1, "old title", "S2", odd)
	if got := Bind([]Seen{fresh(900, "renamed tab", odd)}, []Stored{rec}, thisSession, false, map[uint32]bool{900: true}, DefaultParams()); len(got) != 0 {
		t.Fatalf("got %v, want nothing: frame and recency alone fall short of the margin", got)
	}
	rec.QuitWith = true
	if got := Bind([]Seen{fresh(900, "renamed tab", odd)}, []Stored{rec}, thisSession, false, map[uint32]bool{900: true}, DefaultParams()); got[900] != 1 {
		t.Fatalf("got %v, want 900->1: a window its app quit with gains the carry-over ratio", got)
	}
}
