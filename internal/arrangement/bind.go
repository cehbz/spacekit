package arrangement

import (
	"math"
	"regexp"
	"strings"
)

// Stored is a window as the store last knew it bound: a candidate for
// binding to a fresh window-server id once that binding is dead. Placement is
// its open placement in the arrangement being reconciled when Placed; a candidate
// recorded only elsewhere, or fullscreen here, offers no frame evidence.
type Stored struct {
	Window int64
	App
	Title string
	Placement
	Placed   bool   // has an open placement in the arrangement being reconciled
	Session  int64  // login session (start, unix seconds) of its latest binding; 0 if it has none
	Binding  uint32 // window-server id in that login session
	Missed   int    // logins since its latest binding in which its app had a bound window
	QuitWith bool   // one of the windows its app quit with, scored within 5 minutes of the app's relaunch
}

// Curve is a piecewise-linear log-likelihood ratio over a distance in
// points: Points sorted by distance, flat beyond either end.
type Curve []CurvePoint

// CurvePoint is one knot of a Curve: the ratio's natural log at a distance.
type CurvePoint struct{ Distance, LogRatio float64 }

// Params are the weights of the binding evidence, each a log-likelihood
// ratio in natural log units.
type Params struct {
	Size      Curve     // over the larger of the width and height differences
	Position  Curve     // over the larger edge distance; counts only while Size's term is positive
	SameSpace float64   // the fresh window is on the candidate's target space
	NoTarget  float64   // the candidate has no target in the arrangement being reconciled
	Title     float64   // the same title, scaled by how few of the app's stored windows hold it
	Recency   []float64 // per Missed count, the last for any higher
	NewLogin  float64   // a fresh window is a new window, in a login's first reconciliation
	NewOther  float64   // a fresh window is a new window, in any other reconciliation
	CarryOver float64   // the candidate is one of the windows its app quit with, within 5 minutes of the app's relaunch
	Margin    float64   // a pairing is kept when the best pairing beats the best without it by this much
}

// marginTolerance absorbs float rounding in sums that equal the margin exactly.
const marginTolerance = 1e-9

// DefaultParams are fitted to the labelled history of past bindings
// (.plans/2026-12-08-binding/research-weights.md, set B): judged by what
// followed each binding, not by what the old rules chose.
func DefaultParams() Params {
	return Params{
		Size:      Curve{{0, 1}, {40, 0}, {100, -1}, {300, -4}},
		Position:  Curve{{0, 1}, {150, 0}, {500, -1}},
		SameSpace: 1,
		NoTarget:  -4,
		Title:     4,
		Recency:   []float64{0.7, -1, -1.5, -3.6},
		NewLogin:  -0.3,
		NewOther:  2.5,
		CarryOver: 1.5,
		Margin:    1,
	}
}

// At is the curve's value at distance d: linear between knots, flat beyond
// either end.
func (c Curve) At(d float64) float64 {
	if len(c) == 0 {
		return 0
	}
	if d <= c[0].Distance {
		return c[0].LogRatio
	}
	for i := 1; i < len(c); i++ {
		if d <= c[i].Distance {
			a, b := c[i-1], c[i]
			return a.LogRatio + (b.LogRatio-a.LogRatio)*(d-a.Distance)/(b.Distance-a.Distance)
		}
	}
	return c[len(c)-1].LogRatio
}

// positionWithin is the size difference within which position counts: past
// it the windows differ in size, and where they sit says nothing more.
const positionWithin = 40

// Score is the log-odds that fresh window f is stored window c recreated,
// summed from the evidence's likelihood ratios: place against c's target in
// the arrangement being reconciled (size, position given size, same space, or
// the ratio for no target here, scaled by how many of the app's windows have
// one; none when either window is fullscreen), title (unread counts removed,
// weighted by its rarity among all, the app's stored windows), recency, and
// the carry-over ratio for one of the windows its app quit with, within 5
// minutes of its relaunch.
func Score(f Seen, c Stored, all []Stored, p Params) float64 {
	s := 0.0
	switch {
	case f.Fullscreen != "" || c.Fullscreen != "":
		// no place
	case !c.Placed:
		placed := 0
		for _, o := range all {
			if o.Placed {
				placed++
			}
		}
		if len(all) > 0 {
			s += p.NoTarget * float64(placed) / float64(len(all))
		}
	default:
		ds := math.Max(math.Abs(f.Frame.W-c.Frame.W), math.Abs(f.Frame.H-c.Frame.H))
		s += p.Size.At(ds)
		if ds <= positionWithin {
			dp := math.Max(math.Abs(f.Frame.X-c.Frame.X), math.Abs(f.Frame.Y-c.Frame.Y))
			s += p.Position.At(dp)
		}
		if f.Space == c.Space {
			s += p.SameSpace
		}
	}
	if t := bare(f.Title); t != "" && t == bare(c.Title) {
		holders := 0
		for _, o := range all {
			if bare(o.Title) == t {
				holders++
			}
		}
		s += p.Title - math.Log(float64(max(holders, 1)))
	}
	if n := len(p.Recency); n > 0 {
		s += p.Recency[min(c.Missed, n-1)]
	}
	if c.QuitWith {
		s += p.CarryOver
	}
	return s
}

// Bind pairs fresh windows with the stored windows they recreate. A stored
// window is a candidate for a fresh one of the same app unless its binding in
// this login session (session, its start in unix seconds) is live, since the
// window server reuses ids across logins. Per app, the fresh windows and the
// candidates are paired one to one to maximize the summed Score, with "new
// window" open to every fresh window at p.NewLogin in a login's first reconciliation
// (login) and p.NewOther otherwise; a pairing is kept only when the best
// pairing beats the best pairing without it by p.Margin, which weighs both the
// fresh window's alternatives and the record's other suitors. Each is an
// assignment problem: solved once for the best pairing and once more per
// paired record with that pairing closed. The result maps a fresh window's id
// to the stored window.
func Bind(fresh []Seen, stored []Stored, session int64, login bool, live map[uint32]bool, p Params) map[uint32]int64 {
	newScore := p.NewOther
	if login {
		newScore = p.NewLogin
	}
	byApp := map[string][]Stored{}
	for _, o := range stored {
		k := o.App.key()
		byApp[k] = append(byApp[k], o)
	}
	freshByApp := map[string][]Seen{}
	for _, f := range fresh {
		k := f.App.key()
		freshByApp[k] = append(freshByApp[k], f)
	}
	out := make(map[uint32]int64)
	for k, fs := range freshByApp {
		all := byApp[k]
		var cands []Stored
		for _, o := range all {
			if !(o.Session == session && live[o.Binding]) {
				cands = append(cands, o)
			}
		}
		// score[i]: fresh window i against each candidate, then against one
		// new-window column per fresh window, all at newScore. A pairing that
		// does not beat new-window is closed: it is never in the best pairing,
		// since a new-window column is always open to that fresh window.
		cols := len(cands) + len(fs)
		score := make([][]float64, len(fs))
		for i, f := range fs {
			row := make([]float64, cols)
			for j, c := range cands {
				row[j] = math.Inf(-1)
				if s := Score(f, c, all, p); s > newScore {
					row[j] = s
				}
			}
			for j := len(cands); j < cols; j++ {
				row[j] = newScore
			}
			score[i] = row
		}
		best, pick := assign(score)
		for i, j := range pick {
			if j >= len(cands) {
				continue
			}
			s := score[i][j]
			score[i][j] = math.Inf(-1)
			without, _ := assign(score)
			score[i][j] = s
			if best-without >= p.Margin-marginTolerance {
				out[fs[i].Binding] = cands[j].Window
			}
		}
	}
	return out
}

// assign returns the best total over one-to-one pairings of the rows of
// score with its columns, and the column each row took. A cell at -Inf is
// closed. The rows must be no more than the columns, and every row must be
// able to take an open column in some pairing; Bind's new-window columns
// ensure both. It is the Hungarian method on costs -score, O(rows² columns).
func assign(score [][]float64) (float64, []int) {
	n := len(score)
	if n == 0 {
		return 0, nil
	}
	m := len(score[0])
	// 1-based: row[j] is the row holding column j, 0 for none; column 0 is
	// the free row's start.
	u := make([]float64, n+1)
	v := make([]float64, m+1)
	row := make([]int, m+1)
	way := make([]int, m+1)
	minv := make([]float64, m+1)
	used := make([]bool, m+1)
	for i := 1; i <= n; i++ {
		row[0] = i
		j0 := 0
		for j := range minv {
			minv[j], used[j] = math.Inf(1), false
		}
		for row[j0] != 0 {
			used[j0] = true
			i0, delta, j1 := row[j0], math.Inf(1), 0
			for j := 1; j <= m; j++ {
				if used[j] {
					continue
				}
				if c := score[i0-1][j-1]; !math.IsInf(c, -1) {
					if cur := -c - u[i0] - v[j]; cur < minv[j] {
						minv[j], way[j] = cur, j0
					}
				}
				if minv[j] < delta {
					delta, j1 = minv[j], j
				}
			}
			if j1 == 0 {
				panic("arrangement: assign: a row has no open column")
			}
			for j := 0; j <= m; j++ {
				if used[j] {
					u[row[j]] += delta
					v[j] -= delta
				} else {
					minv[j] -= delta
				}
			}
			j0 = j1
		}
		for j0 != 0 {
			j1 := way[j0]
			row[j0] = row[j1]
			j0 = j1
		}
	}
	pick := make([]int, n)
	total := 0.0
	for j := 1; j <= m; j++ {
		if row[j] != 0 {
			pick[row[j]-1] = j - 1
			total += score[row[j]-1][j-1]
		}
	}
	return total, pick
}

// count is an unread count in a title, "(3) " or "(6/0) ", which apps change
// between login sessions.
var count = regexp.MustCompile(`\(\d+(/\d+)?\) ?`)

// bare is a title without its unread counts.
func bare(title string) string {
	return strings.TrimSpace(count.ReplaceAllString(title, ""))
}
