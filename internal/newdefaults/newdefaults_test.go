package newdefaults

import (
	"testing"
	"time"
)

var t0 = time.Date(2027, 1, 2, 9, 15, 0, 0, time.UTC)

// A setting on by default acts only once its repository was told: after
// Wait, at once after Keep them on, never after Turn off, and never with an
// answer Mergepace doesn't know (fail closed).
func TestReady(t *testing.T) {
	t.Parallel()
	told := Told{Setting: BranchUpdates, At: t0}
	for _, c := range []struct {
		name string
		t    Told
		ok   bool
		now  time.Time
		want bool
	}{
		{"never told", Told{}, false, t0.Add(48 * time.Hour), false},
		{"told, waiting", told, true, t0.Add(Wait - time.Second), false},
		{"told, wait over", told, true, t0.Add(Wait), true},
		{"kept at once", Told{Setting: BranchUpdates, At: t0, Answer: AnswerKept}, true, t0, true},
		{"turned off", Told{Setting: BranchUpdates, At: t0, Answer: AnswerOff}, true, t0.Add(48 * time.Hour), false},
		{"answer unknown", Told{Setting: BranchUpdates, At: t0, Answer: "maybe"}, true, t0.Add(48 * time.Hour), false},
		{"no time", Told{Setting: BranchUpdates}, true, t0, false},
	} {
		if got := Ready(c.t, c.ok, c.now); got != c.want {
			t.Errorf("%s: Ready = %v, want %v", c.name, got, c.want)
		}
	}
}

// The notice lists what nobody answered yet, for Shown, in List's order; a
// setting told later joins it with its own start time.
func TestOpenAndNotice(t *testing.T) {
	t.Parallel()
	told := []Told{{Setting: BranchUpdates, At: t0}}
	if got := Open(told, t0.Add(Shown)); len(got) != 0 {
		t.Fatalf("after %v the notice is still open: %+v", Shown, got)
	}
	if got := Open([]Told{{Setting: BranchUpdates, At: t0, Answer: AnswerKept}}, t0); len(got) != 0 {
		t.Fatalf("an answered notice is open: %+v", got)
	}
	if got := Open([]Told{{Setting: "not_a_default", At: t0}}, t0); len(got) != 0 {
		t.Fatalf("a setting that isn't listed opened a notice: %+v", got)
	}
	open := Open(told, t0.Add(time.Hour))
	if len(open) != 1 {
		t.Fatalf("open: %+v", open)
	}
	n := NoticeFor("acme/app", open, t0.Add(time.Hour))
	if n.Title != "Mergepace now does one more thing by itself in acme/app" || n.Lead != "It starts " || !n.Starts.Equal(t0.Add(Wait)) || n.Keep != "Keep it on" {
		t.Fatalf("notice: %+v", n)
	}
	if len(n.Lines) != 1 || n.Lines[0].Line != "Bring a pull request up to date with main" {
		t.Fatalf("lines: %+v", n.Lines)
	}
	if n := NoticeFor("acme/app", open, t0.Add(Wait)); !n.Starts.IsZero() || n.Lead != "" || n.Rest != "It has started. It saves your agents' work and tokens. Turn it off if you don't want it." {
		t.Fatalf("started notice: %+v", n)
	}
	if n := NoticeFor("acme/app", nil, t0); n.Title != "" {
		t.Fatalf("a notice with nothing in it: %+v", n)
	}
}

// Two waiting lines: the title counts them and the earliest start shows.
func TestNoticeCountsLines(t *testing.T) {
	t.Parallel()
	open := []Told{{Setting: BranchUpdates, At: t0.Add(time.Hour)}, {Setting: BranchUpdates, At: t0}}
	n := NoticeFor("acme/app", open, t0)
	if n.Title != "Mergepace now does two more things by itself in acme/app" || n.Lead != "They start " || n.Keep != "Keep them on" || !n.Starts.Equal(t0.Add(Wait)) {
		t.Fatalf("notice: %+v", n)
	}
	if countWord(12) != "12" {
		t.Fatalf("countWord(12) = %q", countWord(12))
	}
}

// The newest entry naming the setting decides; entries that don't name it
// say nothing.
func TestTurnedOffIn(t *testing.T) {
	t.Parallel()
	d, _ := Lookup(BranchUpdates)
	for _, c := range []struct {
		lines []string
		want  bool
	}{
		{nil, false},
		{[]string{"other settings"}, false},
		{[]string{"Agent starts a day: 20 → 30; Bring a pull request up to date with main: on → off"}, true},
		{[]string{"Bring a pull request up to date with main: off → on", "Bring a pull request up to date with main: on → off"}, false},
		{[]string{"other settings", "Bring a pull request up to date with main: on → off"}, true},
		{[]string{"Bring a pull request up to date with main: on → ???"}, true},
	} {
		if got := TurnedOffIn(c.lines, d); got != c.want {
			t.Errorf("TurnedOffIn(%q) = %v, want %v", c.lines, got, c.want)
		}
	}
	if _, ok := Lookup("nope"); ok {
		t.Fatal("Lookup found a setting that isn't listed")
	}
}
