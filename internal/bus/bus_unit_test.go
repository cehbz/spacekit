package bus

import "testing"

// A subscriber's first dropped event is reported to Fail, once.
func TestFirstDropIsReportedToFail(t *testing.T) {
	b := New()
	var lines []string
	b.Fail = func(line string) { lines = append(lines, line) }
	b.Subscribe("slow")
	for i := 0; i < Depth+3; i++ {
		b.Publish(moved(uint32(i)))
	}
	if want := "bus: slow fell 4096 events behind; dropping"; len(lines) != 1 || lines[0] != want {
		t.Fatalf("Fail got %q, want one %q", lines, want)
	}
}
