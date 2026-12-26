package weakspot

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/watchdog"
)

var now = time.Date(2026, 12, 26, 0, 20, 0, 0, time.UTC)

// day is one count of spot in workspace ws, n days before today.
func day(ws string, n int, k Kind, what string, count int) Day {
	return Day{Workspace: ws, Repo: ws + "/app", Date: Today(now).AddDate(0, 0, -n), Spot: Spot{Kind: k, What: what},
		Count: count, Chances: 100}
}

func TestDecide(t *testing.T) {
	t.Parallel()
	const what = "idle_team"
	own := func(d Day) Day { d.Own = true; return d }
	fresh := func(d Day) Day { d.New = true; return d }
	two := day("a", 1, PromiseBroken, what, 1)
	two.Repo = "a/other"
	for name, c := range map[string]struct {
		days []Day
		why  Reason
	}{
		"three workspaces":            {[]Day{day("a", 1, PromiseBroken, what, 1), day("b", 7, PromiseBroken, what, 1), day("c", 3, PromiseBroken, what, 1)}, SharedBy3},
		"two workspaces":              {[]Day{day("a", 1, PromiseBroken, what, 9), day("b", 1, PromiseBroken, what, 9)}, Private},
		"the third was 8 days ago":    {[]Day{day("a", 1, PromiseBroken, what, 1), day("b", 1, PromiseBroken, what, 1), day("c", 8, PromiseBroken, what, 1)}, Private},
		"today isn't over":            {[]Day{day("a", 1, PromiseBroken, what, 1), day("b", 1, PromiseBroken, what, 1), day("c", 0, PromiseBroken, what, 1)}, Private},
		"two repositories, one owner": {[]Day{day("a", 1, PromiseBroken, what, 1), two, day("b", 1, PromiseBroken, what, 1)}, Private},
		"one of the three is new":     {[]Day{day("a", 1, PromiseBroken, what, 1), day("b", 1, PromiseBroken, what, 1), fresh(day("c", 1, PromiseBroken, what, 1))}, Private},
		"our own, 3 times":            {[]Day{own(day("a", 1, PromiseBroken, what, 2)), own(day("a", 2, PromiseBroken, what, 1))}, OwnWorkspace},
		"our own, twice":              {[]Day{own(day("a", 1, PromiseBroken, what, 2))}, Private},
	} {
		got := Decide(c.days, now)
		if len(got) != 1 || got[0].Why != c.why {
			t.Errorf("%s: %+v, want one spot that is %s", name, got, c.why)
		}
	}
}

func TestDecideLeavesOutWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	var days []Day
	for _, ws := range []string{"a", "b", "c"} {
		days = append(days, day(ws, 1, "made_up", "x", 5), day(ws, 1, PromiseBroken, "octo/secret-repo", 5),
			day(ws, 1, WastedRun, "budget", 5), day(ws, 1, PromiseBroken, "idle_team", 0))
	}
	if got := Decide(days, now); len(got) != 0 {
		t.Errorf("found %+v, want nothing", got)
	}
}

func TestNothingWrong(t *testing.T) {
	t.Parallel()
	var days []Day
	for n := 1; n <= 30; n++ {
		for _, ws := range []string{"a", "b", "c", "d"} {
			days = append(days, day(ws, n, PromiseBroken, "idle_team", 0), day(ws, n, WastedRun, "pace_reached", 0))
		}
	}
	if got := Decide(days, now); len(got) != 0 {
		t.Errorf("a healthy history found %+v", got)
	}
}

func TestDecideCostsMostFirst(t *testing.T) {
	t.Parallel()
	var days []Day
	for _, ws := range []string{"a", "b", "c"} {
		small, big := day(ws, 1, WastedRun, "pace_reached", 1), day(ws, 1, SteppedIn, "merged_by_hand", 1)
		big.Lost = 5 * time.Hour
		days = append(days, small, big)
	}
	got := Decide(days, now)
	if len(got) != 2 || got[0].Spot.Kind != SteppedIn || got[0].Lost != 15*time.Hour || got[0].Workspaces != 3 || got[0].Tally != (Tally{3, 300}) {
		t.Errorf("order: %+v", got)
	}
}

func TestWrongDefaultNeedsHalf(t *testing.T) {
	t.Parallel()
	same := []Day{day("a", 1, WrongDefault, "review_parallel up", 1), day("b", 1, WrongDefault, "review_parallel up", 1), day("c", 1, WrongDefault, "review_parallel up", 1)}
	split := append(slices.Clone(same), day("d", 1, WrongDefault, "review_parallel down", 1), day("e", 1, WrongDefault, "review_parallel down", 1),
		day("f", 1, WrongDefault, "review_parallel down", 1), day("g", 1, WrongDefault, "review_parallel down", 1))
	if got := Decide(same, now); len(got) != 1 || got[0].Why != SharedBy3 || !got[0].Proposal {
		t.Errorf("3 of 3 up: %+v", got)
	}
	for _, f := range Decide(split, now) {
		if f.Spot.What == "review_parallel up" {
			t.Errorf("3 of 7 up isn't half: %+v", f)
		}
	}
	mine := day("a", 1, WrongDefault, "review_parallel up", 3)
	mine.Own = true
	if got := Decide([]Day{mine}, now); len(got) != 0 {
		t.Errorf("one workspace says nothing about a default: %+v", got)
	}
}

func TestTypesNeedThreeWorkspaces(t *testing.T) {
	t.Parallel()
	var days []Day
	for i, ws := range []string{"a", "b", "c"} {
		d := day(ws, 1, PromiseBroken, "idle_team", 1)
		d.Types = []string{"no_tests"}
		if i == 0 {
			d.Types = append(d.Types, "Rust")
		}
		days = append(days, d)
	}
	if got := Decide(days, now); len(got) != 1 || !slices.Equal(got[0].Types, []string{"no_tests"}) {
		t.Errorf("types: %+v, want only the one all three share", got)
	}
}

func TestPick(t *testing.T) {
	t.Parallel()
	var found []Found
	for _, w := range []string{"idle_team", "merge_stop_stale", "approved_not_merged", "starts_found_nothing"} {
		found = append(found, Found{Spot: Spot{PromiseBroken, w}, Why: SharedBy3})
	}
	found = append(found, Found{Spot: Spot{PromiseBroken, "failing_no_fixer"}, Why: Private})
	for name, c := range map[string]struct{ today, open, want int }{
		"3 a day": {0, 0, 3}, "one opened today": {1, 0, 2}, "9 open": {0, 9, 1}, "10 open": {0, 10, 0}, "3 today": {3, 3, 0},
	} {
		if got := Pick(found, c.today, c.open); len(got) != c.want {
			t.Errorf("%s: %d, want %d", name, len(got), c.want)
		}
	}
}

func TestVerdict(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before, after Tally
		want          Result
	}{
		"half":           {Tally{40, 100}, Tally{20, 100}, Helped},
		"just over half": {Tally{40, 100}, Tally{21, 100}, NoChange},
		"few before":     {Tally{10, 29}, Tally{0, 100}, TooLittle},
		"few after":      {Tally{40, 100}, Tally{0, 29}, TooLittle},
		"as a share":     {Tally{40, 100}, Tally{40, 400}, Helped},
		"worse":          {Tally{10, 100}, Tally{50, 100}, NoChange},
		"none before":    {Tally{0, 100}, Tally{0, 100}, TooLittle},
	} {
		if got := Verdict(c.before, c.after); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
	if got := Down(Tally{40, 100}, Tally{10, 100}); got != 75 {
		t.Errorf("down %d%%, want 75", got)
	}
}

// Every kind has words, and every what a kind knows has its own.
func TestWords(t *testing.T) {
	t.Parallel()
	seen := map[string]Spot{}
	for _, k := range Kinds() {
		whats := Whats(k)
		if len(whats) == 0 {
			whats = []string{Examples()[k]}
		}
		for _, w := range whats {
			s := Spot{k, w}
			if !Known(s) {
				t.Errorf("%v isn't known", s)
			}
			title, line := Words(s)
			if title == "" || line == "" || strings.Contains(title+line, string(k)) {
				t.Errorf("%v reads %q, %q", s, title, line)
			}
			if o, ok := seen[title]; ok {
				t.Errorf("%v and %v share the title %q", s, o, title)
			}
			seen[title] = s
		}
	}
	for _, i := range []watchdog.Invariant{watchdog.IdleTeam, watchdog.UnnamedHold, watchdog.ApprovedNotMerged, watchdog.MergeStopStale, watchdog.StartsFoundNothing, watchdog.FailingNoFixer} {
		if !Known(Spot{PromiseBroken, string(i)}) {
			t.Errorf("the check %s has no words", i)
		}
	}
}

func TestKnownRefusesNames(t *testing.T) {
	t.Parallel()
	for _, s := range []Spot{{PressFailed, "POST /r/octo/app/settings 422"}, {PressFailed, "POST /r/{owner}/{name} 500 x"}, {SlowPage, "GET /r/{owner}/{name}?q=a"},
		{WrongDefault, "review_parallel 7"}, {NoEffect, "octo app"}, {WorseRelease, "made_up x"}} {
		if Known(s) {
			t.Errorf("%v is kept, though it may hold a name or a value", s)
		}
	}
}
