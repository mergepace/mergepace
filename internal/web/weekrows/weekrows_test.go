package weekrows

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
)

func TestRowsSayTheWeek(t *testing.T) {
	t.Parallel()
	f := Facts{Days: 7, Counted: true, Merged: 525, Ended: 530, LastWeek: 51, HasLastWeek: true, Total: 9*time.Hour + 16*time.Minute, Unit: "h",
		Steps: []ui.Segment{{Label: "Writing", Value: 0.4}, {Label: "Waiting for an agent", Value: 8.3}},
		Red:   time.Minute, Length: 7 * 24 * time.Hour, Breaks: 1, Agents: []Agent{{"b", 1}, {"a", 288}}, Others: 3,
		Usage: "about 4M", Runs: 1443, Idle: 77, Trial: "Trying a new text.", TrialState: "Trying", Advice: "Review #278 first.", Advices: 2}
	for id, want := range map[string][2]string{
		Merged:     {"525 this week, from 51 last week.", "75 a day"},
		Time:       {"Average change: 9 h 16 min, closed ones included. 8 h 18 min of it: waiting for an agent.", "Waiting for an agent"},
		Main:       {"99% of the time. It broke once.", "99%"},
		Agents:     {"a merged 288. b merged 1.", "2 worked"},
		Tokens:     {"About 4M in 7 days. 77 of 1443 runs did nothing.", "5% of runs did nothing"},
		Learned:    {"Trying a new text.", "Trying"},
		Suggestion: {"Review #278 first.", "2 to look at"},
	} {
		if line, value, _ := Say(id, f); line != want[0] || value != want[1] {
			t.Errorf("%s says %q, %q; want %q, %q", id, line, value, want[0], want[1])
		}
	}
}

// With no numbers a row says none: its line stays the feature's own.
func TestRowsWithoutNumbers(t *testing.T) {
	t.Parallel()
	for _, id := range IDs {
		if line, value, _ := Say(id, Facts{Days: 7}); line != "" || value != "" {
			t.Errorf("%s says %q, %q from nothing", id, line, value)
		}
		if _, value, _ := Say(id, Facts{Days: 7, Waiting: true}); strings.ContainsAny(value, "0123456789") {
			t.Errorf("%s gives a number while it is read: %q", id, value)
		}
	}
}

// Too few changes, and a time that isn't known, say so in the headline's
// own words (#1576).
func TestRowsWithTooFewOrNoSteps(t *testing.T) {
	t.Parallel()
	few := Facts{Days: 7, Counted: true, Ended: 4, Merged: 3, Runs: 18, Idle: 6}
	some := few
	some.Listed, some.HasListed = 14, true
	enough := few
	enough.Ended = 5
	known := enough
	known.Usual = 13 * time.Minute
	for _, c := range []struct {
		id, line, value string
		f               Facts
	}{
		{Time, "Shows after 5 finished pull requests from agents (4 so far).", "Not yet", few},
		{Time, "Shows after 5 finished pull requests from agents (4 so far).", "Not yet", some},
		{Time, "", "Not known", enough},
		{Time, "Where the time went isn't known.", "13 min usual", known},
		{Tokens, "6 of 18 runs did nothing. Shows after 5 finished pull requests from agents (4 so far).", "Not yet", few},
		{Tokens, "6 of 18 runs did nothing.", "33% of runs did nothing", enough},
		{Merged, "3 this week.", "0.4 a day", few},
	} {
		if line, value, _ := Say(c.id, c.f); line != c.line || value != c.value {
			t.Errorf("%s of %d ended says %q, %q; want %q, %q", c.id, c.f.Ended, line, value, c.line, c.value)
		}
	}
}

func TestEachPartIsInOnePanel(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for id, list := range parts {
		for _, p := range list {
			if seen[p] != "" {
				t.Errorf("%s is in %s and %s", p, seen[p], id)
			}
			seen[p] = id
		}
	}
	if got := At("/r/a/b", 7, "host-calls"); got != "/r/a/b/report?days=7&open=rp5#host-calls" {
		t.Errorf("address %q", got)
	}
	for days, want := range map[int]string{0: "/r/a/b/report", 30: "/r/a/b/report?days=30"} {
		if got := At("/r/a/b", days, "no-such-part"); got != want {
			t.Errorf("a part that is none: %q, want %q", got, want)
		}
	}
	if got := At("/r/a/b", 0, "suggestion-x"); got != "/r/a/b/report?open=rp7#suggestion-x" {
		t.Errorf("address %q", got)
	}
}

// Today and the Report say the same share of main's week: the Report's row
// takes the headline's number, not one worked out from the red time.
func TestMainShareIsTheHeadlines(t *testing.T) {
	t.Parallel()
	f := Facts{Days: 7, Counted: true, Red: 3 * time.Hour, Length: 7 * 24 * time.Hour, Breaks: 1, GreenText: "99%", Green: 0.994}
	if line, value, _ := Say(Main, f); value != "99%" || line != "99% of the time. It broke once." {
		t.Errorf("main says %q, %q", line, value)
	}
}

// Nobody can say main worked while no test ever ran on it: that isn't 100%.
func TestMainWithNoTestRun(t *testing.T) {
	t.Parallel()
	f := Facts{Days: 7, Counted: true, Length: 7 * 24 * time.Hour, GreenText: "100%", Green: 1}
	if line, value, _ := Say(Main, f); value != "100%" || line != "100% of the time. It didn't break." {
		t.Errorf("tests ran: %q, %q", line, value)
	}
	f.Untested = true
	if line, value, tone := Say(Main, f); value != "Not known" || line != "Mergepace has seen no test run on main in this period." || tone != "" {
		t.Errorf("no test ran: %q, %q, %q", line, value, tone)
	}
	f.Breaks, f.Red = 1, time.Hour // it broke, so tests did run
	if _, value, _ := Say(Main, f); value == "Not known" {
		t.Error("a main that broke has had tests")
	}
}

// While too few pull requests have ended, the headline's "Main was working"
// says how many it takes: the Report's row still says a share, its own.
func TestMainShareWithTooFewPulls(t *testing.T) {
	t.Parallel()
	h := stats.HeadlineNumbers{This: stats.HeadlinePeriod{Few: true, Ended: 3, MainGreen: 0.5}}
	text, green := MainShare(h)
	if text != "" || green != 0 {
		t.Fatalf("too few: share %q, %v", text, green)
	}
	f := Facts{Days: 7, Counted: true, Red: 3 * time.Hour, Length: 7 * 24 * time.Hour, Breaks: 1, GreenText: text, Green: green}
	if line, value, tone := Say(Main, f); value != "98%" || line != "98% of the time. It broke once." || tone != ui.ToneOK {
		t.Errorf("main says %q, %q, %q", line, value, tone)
	}
	h.This.Few = false
	if text, green := MainShare(h); text != "50%" || green != 0.5 {
		t.Errorf("enough: share %q, %v", text, green)
	}
}
