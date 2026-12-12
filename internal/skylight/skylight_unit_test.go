package skylight

import (
	"errors"
	"testing"
)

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

// AppKit's hide and unhide return NO for a request they sent on macOS
// 27.2.1, so a NO is sent, a YES is the error that says the check may have
// been fixed, and a pid no running app has is ErrNoApp.
func TestAppHiddenResultCountsAppKitsNoAsSent(t *testing.T) {
	if err := appHiddenResult(42, appKitNo); err != nil {
		t.Errorf("appHiddenResult(42, NO) = %v, want nil", err)
	}
	if err := appHiddenResult(42, appKitYes); !errors.Is(err, ErrAppKitYes) {
		t.Errorf("appHiddenResult(42, YES) = %v, want ErrAppKitYes", err)
	}
	if err := appHiddenResult(42, noRunningApp); !errors.Is(err, ErrNoApp) {
		t.Errorf("appHiddenResult(42, no app) = %v, want ErrNoApp", err)
	}
}
