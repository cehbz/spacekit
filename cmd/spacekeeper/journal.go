package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cehbz/spacekit/internal/arrangement"
	"github.com/cehbz/spacekit/internal/store"
)

func openStore() (*store.Store, error) {
	return store.Open(filepath.Join(dataDir(), "spacekeeper.db"))
}

// logCmd prints the latest changes and the display disturbances since the
// first of them, oldest first: one line each, and with verbose one line per
// window or app under each change.
func logCmd(last int, verbose bool) error {
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	entries, err := st.Journal(last)
	if err != nil {
		return err
	}
	// Spans that began before the first change shown are left out; their
	// end then has no began and is skipped.
	var from time.Time
	if len(entries) > 0 {
		from = entries[0].At
	}
	spans, err := st.Stream(0, from, "display burst began", "display quiet")
	if err != nil {
		return err
	}
	type line struct {
		at   time.Time
		text string
	}
	var lines []line
	for _, e := range entries {
		text := fmt.Sprintf("%s  #%-4d %-22s %s", e.At.Format("2006-01-02 15:04:05"), e.ID, e.Cause, summary(e))
		if e.Note != "" {
			text += "  (" + e.Note + ")"
		}
		if verbose {
			for _, ev := range e.Events {
				text += "\n      " + eventLine(ev)
			}
		}
		lines = append(lines, line{e.At, text})
	}
	for _, text := range spanLines(spans) {
		at, _ := time.ParseInLocation("2006-01-02 15:04:05", text[:19], time.Local)
		lines = append(lines, line{at, text})
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].at.Before(lines[j].at) })
	for _, l := range lines {
		fmt.Println(l.text)
	}
	return nil
}

// summary counts a change's events by kind, in a fixed order.
func summary(e store.Entry) string {
	counts := map[string]int{}
	for _, ev := range e.Events {
		counts[ev.Kind]++
	}
	var parts []string
	for _, k := range []string{"adopted", "bound", "dirty", "restored", "clean", "failed", "unkept", "undone", "repaired", "released", "gave up"} {
		if counts[k] > 0 {
			parts = append(parts, k+" "+strconv.Itoa(counts[k]))
		}
	}
	return strings.Join(parts, ", ")
}

// eventLine is one event of a change as log -v shows it: a window's by app
// and title with the placements the change closed and opened, an app's by
// its name with the hidden targets.
func eventLine(ev store.Event) string {
	if ev.OfApp {
		text := fmt.Sprintf("%-9s %s", ev.Kind, ev.App)
		if ev.FromHidden != nil || ev.ToHidden != nil {
			text += "  " + hiddenTarget(ev.FromHidden) + " -> " + hiddenTarget(ev.ToHidden)
		}
		return text
	}
	title := ev.Title
	if len(title) > 36 {
		title = title[:36]
	}
	text := fmt.Sprintf("%-9s %s | %s", ev.Kind, ev.App, title)
	if ev.From != nil || ev.To != nil {
		text += "  " + placement(ev.From) + " -> " + placement(ev.To)
	}
	return text
}

// hiddenTarget is a hidden target as log -v shows it.
func hiddenTarget(hidden *bool) string {
	if hidden == nil {
		return "none"
	}
	return hiddenWord(*hidden)
}

func placement(p *arrangement.Placement) string {
	if p == nil {
		return "none"
	}
	return placementText(*p)
}

// undoCmd reverts one change; the running agent restores the windows and apps
// at its next reconciliation.
func undoCmd(arg string) error {
	id, err := strconv.ParseInt(strings.TrimPrefix(arg, "#"), 10, 64)
	if err != nil {
		return fmt.Errorf("undo needs a change number from `spacekeeper log`")
	}
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	reverted, skipped, err := st.Undo(id, time.Now())
	if err != nil {
		return err
	}
	fmt.Printf("reverted %d window(s) and app(s)", reverted)
	if skipped > 0 {
		fmt.Printf(", left %d that changed again since", skipped)
	}
	fmt.Println("; the agent restores them at its next reconciliation")
	return nil
}

// dirtyCmd marks every window of the current arrangement dirty, and every app
// with a window on screen and a hidden target; the running agent restores
// them at its next reconciliation.
func dirtyCmd() error {
	s, err := readAll()
	if err != nil {
		return err
	}
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	arr, err := st.Arrangement(displaySet(s.spaces))
	if err != nil {
		return err
	}
	n, err := st.MarkAllDirty(arr, loginTime(), time.Now(), "dirty", bindings(seenWindows(s)))
	if err != nil {
		return err
	}
	fmt.Printf("%d window(s) and their apps marked dirty; the agent restores them at its next reconciliation\n", n)
	return nil
}

// eventsCmd prints the raw stream, oldest first.
func eventsCmd(last int, since string) error {
	st, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	var from time.Time
	if since != "" {
		if from, err = time.Parse(time.RFC3339, since); err != nil {
			return fmt.Errorf("-since: %w", err)
		}
	}
	rows, err := st.Stream(last, from)
	if err != nil {
		return err
	}
	for _, r := range rows {
		fmt.Printf("%s  %-22s %s\n", r.At.Format("2006-01-02 15:04:05.000"), r.Kind, r.Payload)
	}
	return nil
}

// spanLines pairs display burst began with display quiet into one line per
// span, oldest first; an unmatched began is still open.
func spanLines(rows []store.Raw) []string {
	var out []string
	var open *store.Raw
	emit := func(began store.Raw, dur string) {
		out = append(out, fmt.Sprintf("%s  display disturbance, %s", began.At.Format("2006-01-02 15:04:05"), dur))
	}
	for i := range rows {
		r := rows[i]
		switch r.Kind {
		case "display burst began":
			if open != nil {
				emit(*open, "still open")
			}
			open = &r
		case "display quiet":
			if open != nil {
				emit(*open, r.At.Sub(open.At).Round(time.Second).String())
				open = nil
			}
		}
	}
	if open != nil {
		emit(*open, "still open")
	}
	return out
}
