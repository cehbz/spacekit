package skylight

import "testing"

// A failed Accessibility window list names the read that failed, and a list
// that came back empty without an AXError says so rather than "AXError 0".
func TestSubrolesErrorNamesTheFailingRead(t *testing.T) {
	for _, c := range []struct {
		axerr   int
		subrole bool
		want    string
	}{
		{-25204, false, "AXError -25204 listing the windows of pid 42"},
		{-25204, true, "AXError -25204 reading a window's subrole for pid 42"},
		{0, false, "no data listing the windows of pid 42"},
	} {
		if got := subrolesError(42, c.axerr, c.subrole).Error(); got != c.want {
			t.Errorf("subrolesError(42, %d, %v) = %q, want %q", c.axerr, c.subrole, got, c.want)
		}
	}
}
