package weakspot

import (
	"testing"
	"time"
)

var now = time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)

func day(ws, repo string, ago, count int, s Spot) Day {
	return Day{Workspace: ws, Repo: repo, Date: now.AddDate(0, 0, -ago), Spot: s,
		Count: count, Chances: 100, Lost: time.Hour}
}

var spot = Spot{PromiseBroken, "stuck_claim"}

func TestDecide(t *testing.T) {
	t.Parallel()
	own := map[string]bool{"own": true}
	cases := []struct {
		name string
		days []Day
		own  map[string]bool
		want Reason
		ws   int
	}{
		{"3 workspaces", []Day{day("a", "r", 1, 1, spot), day("b", "r", 2, 1, spot), day("c", "r", 3, 1, spot)}, nil, SharedBy3, 3},
		{"2 workspaces", []Day{day("a", "r", 1, 1, spot), day("b", "r", 2, 1, spot)}, nil, Private, 2},
		{"3 with one 8 days ago", []Day{day("a", "r", 1, 1, spot), day("b", "r", 2, 1, spot), day("c", "r", 8, 1, spot)}, nil, Private, 2},
		{"own 3 times", []Day{day("own", "r", 1, 3, spot)}, own, OwnWorkspace, 1},
		{"own twice", []Day{day("own", "r", 1, 2, spot)}, own, Private, 1},
		{"two repos is one workspace", []Day{day("a", "r1", 1, 1, spot), day("a", "r2", 1, 1, spot), day("b", "r", 1, 1, spot)}, nil, Private, 2},
		{"today is not a whole day", []Day{day("a", "r", 1, 1, spot), day("b", "r", 1, 1, spot), day("c", "r", 0, 1, spot)}, nil, Private, 2},
	}
	for _, c := range cases {
		got := Decide(c.days, c.own, now)
		if len(got) != 1 || got[0].Why != c.want || got[0].Workspaces != c.ws {
			t.Errorf("%s: got %+v, want %s in %d", c.name, got, c.want, c.ws)
		}
	}
}

func TestDecideLeavesOutUnknown(t *testing.T) {
	t.Parallel()
	var days []Day
	for _, s := range []Spot{
		{"made_up_kind", "x"},
		{PromiseBroken, "has spaces and outside text"},
		{PromiseBroken, ""},
		{WastedRun, "paused"},
		{WastedRun, "quiet_hours"},
	} {
		for _, w := range []string{"a", "b", "c", "d"} {
			days = append(days, day(w, "r", 1, 5, s))
		}
	}
	if got := Decide(days, nil, now); len(got) != 0 {
		t.Fatalf("counted what it doesn't know: %+v", got)
	}
}

func TestDecideOrderAndProposal(t *testing.T) {
	t.Parallel()
	cheap, dear := Spot{SlowPage, "/a"}, Spot{WrongDefault, "claim_minutes"}
	var days []Day
	for _, w := range []string{"a", "b", "c"} {
		days = append(days, day(w, "r", 1, 1, cheap))
		d := day(w, "r", 1, 1, dear)
		d.Lost = 5 * time.Hour
		days = append(days, d)
	}
	got := Decide(days, nil, now)
	if len(got) != 2 || got[0].Spot != dear || !got[0].Proposal || got[1].Proposal {
		t.Fatalf("got %+v", got)
	}
}

func TestPick(t *testing.T) {
	t.Parallel()
	f := func(w Reason) Found { return Found{Why: w} }
	found := []Found{f(SharedBy3), f(Private), f(OwnWorkspace), f(SharedBy3), f(SharedBy3)}
	for _, c := range []struct{ today, open, want int }{
		{0, 0, 3}, {2, 0, 1}, {3, 0, 0}, {0, 9, 1}, {0, 10, 0}, {0, 12, 0}, {5, 0, 0},
	} {
		if got := Pick(found, c.today, c.open); len(got) != c.want {
			t.Errorf("today %d open %d: got %d, want %d", c.today, c.open, len(got), c.want)
		}
	}
	for _, p := range Pick(found, 0, 0) {
		if p.Why == Private {
			t.Error("picked a private spot")
		}
	}
}

func TestVerdict(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		before, after Tally
		want          Result
	}{
		{Tally{40, 100}, Tally{20, 100}, Helped},
		{Tally{40, 100}, Tally{21, 100}, NoChange},
		{Tally{40, 29}, Tally{1, 100}, TooLittle},
		{Tally{40, 100}, Tally{1, 29}, TooLittle},
		{Tally{0, 100}, Tally{0, 100}, NoChange},
		{Tally{40, 100}, Tally{40, 200}, Helped}, // same count, twice the chances
	} {
		if got := Verdict(c.before, c.after); got != c.want {
			t.Errorf("%+v: got %s, want %s", c, got, c.want)
		}
	}
}

func TestNothingWrong(t *testing.T) {
	t.Parallel()
	var days []Day
	for ago := 1; ago <= 30; ago++ {
		for _, w := range []string{"a", "b", "c", "own"} {
			for _, k := range []Kind{PromiseBroken, SteppedIn, WastedRun, SlowPage} {
				d := day(w, "r", ago, 0, Spot{k, "x"})
				d.Lost = 0
				days = append(days, d)
			}
		}
	}
	if got := Decide(days, map[string]bool{"own": true}, now); len(got) != 0 {
		t.Fatalf("found %+v in a healthy history", got)
	}
}
