package workerstate

import (
	"strings"
	"testing"
	"time"
)

// #1860: the computers that left are listed once for each key, with the
// later time of this copy's and the saved one; a saved one whose key waits
// here isn't; its name and start command are cleaned again; newest first.
func TestAllLeft(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	gone := []Stopped{
		{Key: "k1", Name: "Codex on here", Start: DefaultStart, At: at.Add(-time.Minute)},
		{Key: "k2", Name: "Codex on old", Start: DefaultStart, At: at.Add(-3 * time.Hour)},
	}
	saved := []Computer{
		{KeyID: "k1", Machine: "here", Agent: "codex", At: at.Add(-time.Hour)},                              // older than this copy's
		{KeyID: "k2", Machine: "new", Agent: "codex", Start: "/opt/mergepace work", At: at.Add(-time.Hour)}, // newer
		{KeyID: "k3", Machine: "build-1", Agent: "unknown", Start: "rm -rf /", At: at.Add(-2 * time.Hour)},
		{KeyID: "k4", Machine: "bad<b>", At: at.Add(-2 * time.Hour)},
		{KeyID: "waits", Machine: "w", At: at},
	}
	title := func(a string) string {
		if a == "codex" {
			return "Codex"
		}
		return ""
	}
	list := func(gone []Stopped, saved []Computer, read bool) string {
		var got []string
		for _, g := range AllLeft(gone, saved, read, func(k string) bool { return k == "waits" }, title) {
			got = append(got, g.Key+"|"+g.Name+"|"+g.Start+"|"+at.Sub(g.At).String())
		}
		return strings.Join(got, "\n")
	}
	got := list(gone, saved, true)
	want := []string{
		"k1|Codex on here|" + DefaultStart + "|1m0s",
		"k2|Codex on new|/opt/mergepace work|1h0m0s",
		"k3|The worker on build-1|" + DefaultStart + "|2h0m0s",
		"k4|The worker on badb|" + DefaultStart + "|2h0m0s",
	}
	if got != strings.Join(want, "\n") {
		t.Fatalf("left:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	// Read: one this copy remembers that the database doesn't list (it
	// waits on another copy, or its key ended) isn't listed.
	if got := list(gone, saved[2:3], true); got != "k3|The worker on build-1|"+DefaultStart+"|2h0m0s" {
		t.Fatalf("only saved ones: %s", got)
	}
	// Not read: this copy's own, as before.
	if got, want := list(gone, nil, false), "k1|Codex on here|"+DefaultStart+"|1m0s\nk2|Codex on old|"+DefaultStart+"|3h0m0s"; got != want {
		t.Fatalf("unread:\n%s\nwant:\n%s", got, want)
	}
}

// A computer is saved at most once every SaveEvery for each key; one whose
// save failed (Unsaved) is saved with its next wait; a full list still
// saves new keys.
func TestStopsSaveDue(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	var l Stops
	for _, c := range []struct {
		key  string
		d    time.Duration
		want bool
	}{
		{"k1", 0, true},
		{"k1", 30 * time.Second, false},
		{"k2", 30 * time.Second, true},
		{"k1", time.Minute, true},
		{"k1", time.Minute + time.Second, false},
	} {
		if got := l.SaveDue(c.key, at.Add(c.d)); got != c.want {
			t.Fatalf("%s at +%s: %v, want %v", c.key, c.d, got, c.want)
		}
	}
	l.Unsaved("k1")
	if !l.SaveDue("k1", at.Add(time.Minute+2*time.Second)) {
		t.Fatal("after a failed save: not due")
	}
	for i := range leftMax + 10 {
		if !l.SaveDue(strings.Repeat("x", i+1), at) {
			t.Fatalf("new key %d not due", i)
		}
	}
	if len(l.saved) > leftMax {
		t.Fatalf("%d remembered, want at most %d", len(l.saved), leftMax)
	}
}
