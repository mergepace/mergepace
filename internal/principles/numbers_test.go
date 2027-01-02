package principles

import "testing"

func TestNumberIn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text  string
		kind  Kind
		n     int
		count Count
	}{
		{"Keep a pull request to 400 changed lines or fewer. Split bigger work.", MaxLines, 400, OneNumber},
		{"Keep a pull request to 50 changed lines or fewer.", MaxLines, 50, OneNumber},
		{"At most 1,000 lines in a change.", MaxLines, 1000, OneNumber},
		{"A 50-line change at most.", MaxLines, 50, OneNumber},
		{"Change at most 400 lines in 20 files at once.", MaxLines, 400, OneNumber},
		{"Change at most 400 lines in 20 files at once.", MaxFiles, 20, OneNumber},
		{"Keep to 400 lines, or 50 lines in risky folders.", MaxLines, 0, SeveralNumbers},
		{"400 lines, yes 400 lines.", MaxLines, 400, OneNumber},
		{"Keep changes small.", MaxLines, 0, NoNumber},
		{"Touch 20 files.", MaxLines, 0, NoNumber},
		{"Change 1 file at a time.", MaxFiles, 1, OneNumber},
		{"Touch 20 files.", AddsPattern, 0, NoNumber},
		{"Keep to 99999999999999999999 lines.", MaxLines, 0, SeveralNumbers},
	} {
		n, got := NumberIn(c.text, c.kind)
		if n != c.n || got != c.count {
			t.Errorf("NumberIn(%q, %s) = %d, %d; want %d, %d", c.text, c.kind, n, got, c.n, c.count)
		}
	}
}

func TestUnit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		k    Kind
		n    int
		want string
	}{{MaxLines, 400, "400 lines"}, {MaxFiles, 1, "1 file"}, {MaxFiles, 20, "20 files"}, {Touches, 3, ""}} {
		if got := Unit(c.k, c.n); got != c.want {
			t.Errorf("Unit(%s, %d) = %q, want %q", c.k, c.n, got, c.want)
		}
	}
}

func TestNumberAsk(t *testing.T) {
	t.Parallel()
	c := &Check{Kind: MaxLines, Max: 400}
	const old = "Keep a pull request to 400 changed lines or fewer."
	for _, tc := range []struct {
		name, text string
		saved      *Check
		sent       int
		n          int
		ask        bool
	}{
		{"changed", "Keep a pull request to 50 changed lines or fewer.", c, 400, 50, true},
		{"same", old, c, 400, 0, false},
		{"several", "Keep to 50 lines, or 20 lines in risky folders.", c, 400, 0, false},
		{"none", "Keep pull requests small.", c, 400, 0, false},
		{"number edited too", "Keep to 50 lines.", c, 50, 0, false},
		{"no check", "Keep to 50 lines.", nil, 0, 0, false},
		{"no number kind", "Keep to 50 lines.", &Check{Kind: Touches}, 0, 0, false},
		{"files", "Change at most 5 files.", &Check{Kind: MaxFiles, Max: 20}, 20, 5, true},
		{"lines text for files check", "Keep to 50 lines.", &Check{Kind: MaxFiles, Max: 20}, 20, 0, false},
	} {
		n, ask := NumberAsk(tc.saved, old, tc.text, tc.sent)
		if n != tc.n && ask || ask != tc.ask {
			t.Errorf("%s: NumberAsk = %d, %v; want %d, %v", tc.name, n, ask, tc.n, tc.ask)
		}
	}
	if _, ask := NumberAsk(c, "Keep to 50 lines.", "Keep to 50 lines. Split it.", 400); ask {
		t.Error("words that always said 50 asked again")
	}
}
