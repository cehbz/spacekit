package arrangement

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/cehbz/spacekit/internal/layout"
)

// joint is a 3x3 case solved by hand. Rows 0 and 1 both score highest
// against column 0, and row 2 scores highest against column 1. Taking each
// row's own best greedily gives 10+0+8 or 10+1+7 = 18. The joint optimum
// gives row 0 its second choice: r0->c1, r1->c0, r2->c2 = 9+9+7 = 25,
// and no other pairing totals 25.
var joint = [][]float64{
	{10, 9, 0},
	{9, 1, 0},
	{0, 8, 7},
}

func TestAssignJointOptimumBeatsEachRowsOwnBest(t *testing.T) {
	total, pick := assign(copyMatrix(joint))
	if total != 25 || fmt.Sprint(pick) != "[1 0 2]" {
		t.Fatalf("got total %v pick %v, want 25 [1 0 2]", total, pick)
	}
}

// Closing the optimum's cell r0->c1 leaves the best pairing without it:
// 18, from r0->c0, r1->c1, r2->c2 or r0->c0, r1->c2, r2->c1.
func TestAssignClosedCellIsNotTaken(t *testing.T) {
	m := copyMatrix(joint)
	m[0][1] = math.Inf(-1)
	total, pick := assign(m)
	if total != 18 || pick[0] == 1 {
		t.Fatalf("got total %v pick %v, want 18 with row 0 off column 1", total, pick)
	}
}

func copyMatrix(m [][]float64) [][]float64 {
	out := make([][]float64, len(m))
	for i, r := range m {
		out[i] = append([]float64(nil), r...)
	}
	return out
}

// A login with a big Chrome session: 10 fresh windows against 20 recent
// records of similar size, nearly every pairing above new-window.
func TestBindLargeLoginIsFast(t *testing.T) {
	var st []Stored
	for i := range 20 {
		s := left(int64(i+1), fmt.Sprintf("tab %d", i), "S5",
			layout.Rect{X: float64(20 * i), Y: float64(30 + 10*i), W: float64(1200 + 7*i), H: float64(800 + 5*i)})
		s.Session = thisSession - 86400
		st = append(st, s)
	}
	var fs []Seen
	live := map[uint32]bool{}
	for i := range 10 {
		fs = append(fs, fresh(uint32(900+i), "", layout.Rect{X: float64(25 * i), Y: float64(30 + 12*i), W: float64(1205 + 9*i), H: float64(803 + 6*i)}))
		live[uint32(900+i)] = true
	}
	start := time.Now()
	Bind(fs, st, thisSession, true, live, DefaultParams())
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Fatalf("Bind took %v, want under 100ms", d)
	}
}
