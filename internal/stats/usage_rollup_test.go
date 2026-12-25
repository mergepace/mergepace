package stats

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/usage"
)

func i64(v int64) *int64 { return &v }

func uev(m int, kind, agent, task string, pr int, detail string) Event {
	return Event{Event: events.Event{At: at(m), Repo: "acme/app", Kind: kind, Agent: agent, Task: task, PR: pr, Detail: detail}}
}

func ustart(id, role string, m int, fire string) usage.Start {
	return usage.Start{ID: id, Repo: "acme/app", Role: role, Started: at(m), CalledIn: at(m + 1), Fire: fire}
}

// urep is a final report of read tokens (1 usage each) and written (5).
func urep(id, startID, role string, m int, read, written int64) usage.StoredReport {
	return usage.StoredReport{
		Report: usage.Report{Repo: "acme/app", ReportID: id, StartID: startID, Role: role, Kind: "final",
			Tokens: usage.Tokens{Read: i64(read), Written: i64(written)}, Source: "hook"},
		ReceivedAt: at(m),
	}
}

func fl(v float64) *float64 { return &v }

// usageCase is a fixed set of events, starts and reports, and the numbers
// it must give.
type usageCase struct {
	name    string
	evs     []Event
	in      UsageInputs
	now     int
	checkFn func(t *testing.T, r UsageRows)
}

func wantPtr(t *testing.T, what string, got *float64, wantV *float64) {
	t.Helper()
	switch {
	case got == nil && wantV == nil:
	case got == nil || wantV == nil:
		t.Errorf("%s = %v, want %v", what, got, wantV)
	case *got != *wantV:
		t.Errorf("%s = %v, want %v", what, *got, *wantV)
	}
}

func wantCover(t *testing.T, what string, l UsageLine, usage float64, reported, runs int) {
	t.Helper()
	if l.Usage != usage || l.Cover.Reported != reported || l.Cover.Runs != runs {
		t.Errorf("%s = %v from %d of %d runs, want %v from %d of %d", what, l.Usage, l.Cover.Reported, l.Cover.Runs, usage, reported, runs)
	}
}

const (
	bA = "x/builder-s-aaaa000001"
	bB = "x/builder-s-bbbb000002"
	bC = "x/builder-s-cccc000003"
	bD = "x/builder-s-dddd000004"
	rV = "x/reviewer-s-eeee000005"
)

func TestUsageRollup(t *testing.T) {
	t.Parallel()
	tiers := map[string]string{"s-aaaa000001": "light", "s-bbbb000002": "light", "s-cccc000003": "strong", "s-dddd000004": "strong", "s-eeee000005": "standard"}
	cases := []usageCase{
		{name: "one merged task, one review, reported", now: 600,
			evs: []Event{
				uev(2, events.ClaimGranted, bA, "#1", 0, ""),
				uev(30, events.PROpened, "", "#1", 10, "agent b1"),
				uev(40, events.Review, "rev", "", 10, "approved abc"),
				uev(41, events.CanMerge, rV, "", 10, "yes"),
				uev(42, events.Approved, rV, "", 10, "abc"),
				uev(90, events.PRMerged, "", "#1", 10, ""),
			},
			in: UsageInputs{
				Starts:  []usage.Start{ustart("s-aaaa000001", "builder", 0, ""), ustart("s-eeee000005", "reviewer", 35, "")},
				Reports: []usage.StoredReport{urep("r1", "s-aaaa000001", "builder", 60, 1000, 100), urep("r2", "s-eeee000005", "reviewer", 60, 300, 0)},
				Tiers:   tiers,
			},
			checkFn: func(t *testing.T, r UsageRows) {
				wantCover(t, "total", r.Numbers.Total, 1800, 2, 2)
				wantCover(t, "building", r.Numbers.ByRole[UsageBuilding], 1500, 1, 1)
				wantCover(t, "reviewing", r.Numbers.ByRole[UsageReviewing], 300, 1, 1)
				wantCover(t, "light", r.Numbers.ByTier["light"], 1500, 1, 1)
				wantCover(t, "standard", r.Numbers.ByTier["standard"], 300, 1, 1)
				wantCover(t, "agent", r.Numbers.ByAgent["x/builder"], 1500, 1, 1)
				// The pull request's usage: builder plus review.
				m := r.Numbers.Merged
				if m.Merged != 1 || m.Counted != 1 {
					t.Fatalf("merged %d counted %d, want 1 and 1", m.Merged, m.Counted)
				}
				wantPtr(t, "average", m.Average, fl(1800))
				wantPtr(t, "median", m.Median, fl(1800))
				if len(r.Pulls) != 1 || r.Pulls[0].Usage == nil || *r.Pulls[0].Usage != 1800 || *r.Pulls[0].ReviewUsage != 300 || r.Pulls[0].ReviewRounds != 1 {
					t.Errorf("pull rows = %+v", r.Pulls)
				}
				if len(r.Tasks) != 1 || r.Tasks[0].Usage == nil || *r.Tasks[0].Usage != 1500 || r.Tasks[0].Seconds == nil || *r.Tasks[0].Seconds != 88*60 {
					t.Errorf("task rows = %+v", r.Tasks)
				}
				if r.Runs[0].Usage == nil || *r.Runs[0].Usage != 1500 || r.Runs[0].Status != usage.StatusReported {
					t.Errorf("run row = %+v", r.Runs[0])
				}
				tn := r.Numbers.Tiers["light"]
				if tn.Tasks != 1 || tn.Merged != 1 || tn.MergedShare == nil || *tn.MergedShare != 1 || tn.ReviewRounds == nil || *tn.ReviewRounds != 1 ||
					tn.UsagePerMerged == nil || *tn.UsagePerMerged != 1800 || tn.MedianToMerge == nil || *tn.MedianToMerge != 88*time.Minute {
					t.Errorf("light tier = %+v", tn)
				}
				if r.Numbers.ReviewsWrong != (ReviewsWrong{Approved: 1}) {
					t.Errorf("reviews wrong = %+v", r.Numbers.ReviewsWrong)
				}
			}},
		{name: "a run not known is counted in M and never added as 0", now: 600,
			evs: []Event{
				uev(2, events.ClaimGranted, bA, "#1", 0, ""),
				uev(110, events.ClaimGranted, bB, "#2", 0, ""),
			},
			in: UsageInputs{
				Starts:  []usage.Start{ustart("s-aaaa000001", "builder", 0, ""), ustart("s-bbbb000002", "builder", 100, "")},
				Reports: []usage.StoredReport{urep("r1", "s-aaaa000001", "builder", 60, 1000, 0)},
				Tiers:   tiers,
			},
			checkFn: func(t *testing.T, r UsageRows) {
				wantCover(t, "total", r.Numbers.Total, 1000, 1, 2)
				var nk *UsageRunRow
				for i := range r.Runs {
					if r.Runs[i].Run == "s-bbbb000002" {
						nk = &r.Runs[i]
					}
				}
				if nk == nil || nk.Usage != nil || nk.Status != usage.StatusNotKnown {
					t.Fatalf("not known run = %+v", nk)
				}
				var sum float64
				var rep, unk int
				for _, d := range r.Days {
					rep += d.RunsReported
					unk += d.RunsNotKnown
					if d.Usage != nil {
						sum += *d.Usage
					}
				}
				if sum != 1000 || rep != 1 || unk != 1 {
					t.Errorf("days: usage %v, %d reported, %d not known; want 1000, 1, 1", sum, rep, unk)
				}
				wantCover(t, "given back", r.Numbers.Thrown[ThrownGivenBack], 0, 0, 0)
			}},
		{name: "given back, ran out, a redone task, a duplicate and a run that did nothing", now: 900,
			evs: []Event{
				// #2 given back by a run not known; #5 claim ran out (reported).
				uev(2, events.ClaimGranted, bB, "#2", 0, ""),
				uev(20, events.ClaimReleased, bB, "#2", 0, ""),
				uev(2, events.ClaimGranted, bA, "#5", 0, ""),
				uev(130, events.ClaimExpired, bA, "#5", 0, ""),
				// #3: first pull request closed, then redone and merged.
				uev(3, events.ClaimGranted, bC, "#3", 0, ""),
				uev(30, events.PROpened, "", "#3", 11, "agent b3"),
				uev(40, events.PRClosed, "", "#3", 11, ""),
				uev(100, events.ClaimGranted, bD, "#3", 0, ""),
				uev(130, events.PROpened, "", "#3", 12, "agent b3b"),
				uev(150, events.PRMerged, "", "#3", 12, ""),
			},
			in: UsageInputs{
				Starts: []usage.Start{ustart("s-aaaa000001", "builder", 0, ""), ustart("s-bbbb000002", "builder", 0, ""),
					ustart("s-cccc000003", "builder", 0, ""), ustart("s-dddd000004", "builder", 98, "")},
				Reports: []usage.StoredReport{urep("r1", "s-aaaa000001", "builder", 140, 400, 0), urep("r3", "s-cccc000003", "builder", 60, 200, 0),
					urep("r4", "s-dddd000004", "builder", 160, 600, 0)},
				Tiers: tiers,
			},
			checkFn: func(t *testing.T, r UsageRows) {
				wantCover(t, "ran out", r.Numbers.Thrown[ThrownRanOut], 400, 1, 1)
				wantCover(t, "given back", r.Numbers.Thrown[ThrownGivenBack], 0, 0, 1)
				// #3's usage (200 + 600) is split across its two rounds.
				red := r.Numbers.Thrown[ThrownRedone]
				if red.Cover.Reported != 1 || red.Usage <= 0 || red.Usage >= 800 {
					t.Errorf("redone = %+v, want some of the 800", red)
				}
				m := r.Numbers.Merged
				if m.Merged != 1 || m.Counted != 1 || m.Average == nil || *m.Average != 800 {
					t.Errorf("merged = %+v, want one pull request with 800 (both attempts)", m)
				}
				var round1, round2 *UsageTaskRow
				for i := range r.Tasks {
					if r.Tasks[i].Task == "#3" && r.Tasks[i].Round == 1 {
						round1 = &r.Tasks[i]
					}
					if r.Tasks[i].Task == "#3" && r.Tasks[i].Round == 2 {
						round2 = &r.Tasks[i]
					}
				}
				if round1 == nil || round2 == nil || !round1.SetAside || round1.ThrownKind != ThrownRedone || round2.SetAside {
					t.Fatalf("#3 rounds = %+v and %+v", round1, round2)
				}
				if *round1.Usage+*round2.Usage != 800 {
					t.Errorf("rounds add up to %v, want 800", *round1.Usage+*round2.Usage)
				}
			}},
		{name: "duplicate work: two pull requests for one task at once", now: 900,
			evs: []Event{
				uev(3, events.ClaimGranted, bC, "#7", 0, ""),
				uev(30, events.PROpened, "", "#7", 20, "agent a"),
				uev(35, events.PROpened, "", "#7", 21, "agent b"),
				uev(60, events.PRMerged, "", "#7", 20, ""),
				uev(61, events.PRClosed, "", "#7", 21, ""),
			},
			in: UsageInputs{
				Starts:  []usage.Start{ustart("s-cccc000003", "builder", 0, "")},
				Reports: []usage.StoredReport{urep("r3", "s-cccc000003", "builder", 70, 500, 0)},
				Tiers:   tiers,
			},
			checkFn: func(t *testing.T, r UsageRows) {
				d := r.Numbers.Thrown[ThrownDuplicate]
				if d.Cover.Reported != 1 || d.Usage <= 0 {
					t.Errorf("duplicate = %+v", d)
				}
				if _, ok := r.Numbers.Thrown[ThrownClosed]; ok {
					t.Errorf("a duplicate also counted as closed: %+v", r.Numbers.Thrown)
				}
			}},
		{name: "a closed pull request with no redo", now: 900,
			evs: []Event{
				uev(3, events.ClaimGranted, bC, "#8", 0, ""),
				uev(30, events.PROpened, "", "#8", 30, "agent a"),
				uev(60, events.PRClosed, "", "#8", 30, ""),
			},
			in: UsageInputs{
				Starts:  []usage.Start{ustart("s-cccc000003", "builder", 0, "")},
				Reports: []usage.StoredReport{urep("r3", "s-cccc000003", "builder", 70, 500, 0)},
			},
			checkFn: func(t *testing.T, r UsageRows) {
				wantCover(t, "closed", r.Numbers.Thrown[ThrownClosed], 500, 1, 1)
				if r.Numbers.Merged.Merged != 0 || r.Numbers.Merged.Average != nil {
					t.Errorf("merged = %+v, want none and no average", r.Numbers.Merged)
				}
			}},
		{name: "a run that did nothing", now: 900,
			evs: []Event{uev(3, events.TaskAsked, bA, "", 0, "no_free_task")},
			in: UsageInputs{
				Starts:  []usage.Start{ustart("s-aaaa000001", "builder", 0, ""), ustart("s-bbbb000002", "builder", 0, "")},
				Reports: []usage.StoredReport{urep("r1", "s-aaaa000001", "builder", 70, 250, 0)},
			},
			checkFn: func(t *testing.T, r UsageRows) {
				wantCover(t, "idle", r.Numbers.Thrown[ThrownIdle], 250, 1, 2) // one run reported, one not known
				wantCover(t, "role", r.Numbers.ByRole[UsageDidNothing], 250, 1, 2)
			}},
		{name: "planner usage per task written, and its tasks", now: 900,
			evs: []Event{
				uev(1, events.TaskSeen, "", "#1", 0, ""), uev(1, events.TaskSeen, "", "#2", 0, ""), uev(1, events.TaskSeen, "", "#2", 0, ""),
				uev(2, events.TaskQuestion, "", "#2", 0, "set"),
				uev(3, events.IssueClosed, "", "#1", 0, "duplicate"),
				uev(4, events.IssueClosed, "", "#2", 0, "not_planned"),
			},
			in: UsageInputs{
				Starts:  []usage.Start{ustart("s-aaaa000001", "builder", 0, ""), ustart("s-bbbb000002", "builder", 0, "")},
				Reports: []usage.StoredReport{urep("r1", "s-aaaa000001", "planner", 70, 600, 0), urep("r2", "s-bbbb000002", "planner", 70, 0, 0)},
			},
			checkFn: func(t *testing.T, r UsageRows) {
				p := r.Numbers.Planner
				if p.TasksWritten != 2 || p.NeededQuestion != 1 || p.ClosedNoPR != 2 || p.Duplicates != 1 {
					t.Errorf("planner = %+v", p)
				}
				wantPtr(t, "per task", p.PerTask, fl(300))
				wantCover(t, "planning", r.Numbers.ByRole[UsagePlanning], 600, 2, 2)
			}},
		{name: "limits hit by code and hour, and a plan limit", now: 900,
			evs: []Event{
				uev(10, events.StartHeld, "builder", "#1", 0, "budget"),
				uev(70, events.StartHeld, "builder", "#2", 0, "budget"),
				uev(80, events.TaskAsked, bA, "", 0, "usage_budget"),
				uev(81, events.TaskAsked, bA, "", 0, "no_free_task"),
			},
			in: UsageInputs{
				Starts: []usage.Start{ustart("s-aaaa000001", "builder", 0, "limited"), ustart("s-bbbb000002", "builder", 0, "")},
				Reports: []usage.StoredReport{func() usage.StoredReport {
					r := urep("r2", "s-bbbb000002", "builder", 70, 10, 0)
					r.End = "plan_limit"
					return r
				}()},
			},
			checkFn: func(t *testing.T, r UsageRows) {
				l := r.Numbers.Limits
				var b [24]int
				b[9], b[10] = 1, 1 // 09:10 and 10:10 UTC
				var u [24]int
				u[10] = 1
				if l.Limited != 1 || l.PlanLimits != 1 || l.Holds["budget"] != b || l.Holds["usage_budget"] != u || len(l.Holds) != 3 {
					t.Errorf("limits = %+v", l)
				}
			}},
		{name: "a review later wrong, by a revert within 30 days", now: 900,
			evs: []Event{
				uev(10, events.Approved, rV, "", 10, "abc"),
				uev(50, events.PRMerged, "", "#1", 10, ""),
				uev(600, events.PRReverts, "", "", 40, "10"),
				uev(20, events.Approved, rV, "", 11, "def"),
			},
			in: UsageInputs{},
			checkFn: func(t *testing.T, r UsageRows) {
				if r.Numbers.ReviewsWrong != (ReviewsWrong{Approved: 2, Wrong: 1}) {
					t.Errorf("reviews wrong = %+v", r.Numbers.ReviewsWrong)
				}
			}},
		{name: "a review later wrong, by a revert 10 days after it, outside the refresh's own events", now: 20000,
			evs: []Event{},
			in: UsageInputs{Wider: []Event{
				uev(10, events.Approved, rV, "", 10, "abc"),
				uev(10*24*60+10, events.PRReverts, "", "", 40, "10"),
				uev(20, events.Approved, rV, "", 11, "def"),
				uev(10, events.Approved, rV, "", 12, "old"), // the same event as the first, once
			}},
			checkFn: func(t *testing.T, r UsageRows) {
				if r.Numbers.ReviewsWrong != (ReviewsWrong{Approved: 3, Wrong: 1}) {
					t.Errorf("reviews wrong = %+v, want 3 approved and 1 wrong", r.Numbers.ReviewsWrong)
				}
			}},
		{name: "a review approved over 30 days ago isn't counted", now: 50 * 24 * 60,
			in: UsageInputs{Wider: []Event{uev(10, events.Approved, rV, "", 10, "abc")}},
			checkFn: func(t *testing.T, r UsageRows) {
				if r.Numbers.ReviewsWrong != (ReviewsWrong{}) {
					t.Errorf("reviews wrong = %+v, want none", r.Numbers.ReviewsWrong)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for i := range c.evs {
				c.evs[i].ID = int64(i + 1)
			}
			c.checkFn(t, UsageRollup("acme/app", c.evs, c.in, at(c.now)))
		})
	}
}

// fakeUsage records what the worker reads and writes for usage.
type fakeUsage struct {
	in       UsageInputs
	failRead error
	since    time.Time
	saved    []UsageRows
}

func (f *fakeUsage) UsageInputs(_ context.Context, _ string, since time.Time) (UsageInputs, error) {
	f.since = since
	return f.in, f.failRead
}

func (f *fakeUsage) SaveUsage(_ context.Context, rows UsageRows) error {
	f.saved = append(f.saved, rows)
	return nil
}

func TestWorkerRollsUpUsage(t *testing.T) {
	t.Parallel()
	store := &fakeStore{evs: map[string][]Event{"acme/app": {uev(-60*24, events.ClaimGranted, bA, "#1", 0, "")}}}
	store.evs["acme/app"][0].At = wnow.Add(-time.Hour)
	store.evs["acme/app"][0].ID = 1
	w, _ := newWorker(store)
	fu := &fakeUsage{in: UsageInputs{
		Starts:  []usage.Start{{ID: "s-aaaa000001", Repo: "acme/app", Role: "builder", Started: wnow.Add(-2 * time.Hour), CalledIn: wnow.Add(-119 * time.Minute)}},
		Reports: []usage.StoredReport{{Report: usage.Report{Repo: "acme/app", ReportID: "r1", StartID: "s-aaaa000001", Kind: "final", Tokens: usage.Tokens{Read: i64(70)}}, ReceivedAt: wnow.Add(-time.Minute)}},
	}}
	w.Usage = fu
	if err := w.Refresh(context.Background(), "acme/app", wnow); err != nil {
		t.Fatal(err)
	}
	if len(store.saved) != 1 || len(fu.saved) != 1 {
		t.Fatalf("saved %d stats and %d usage rows, want 1 and 1", len(store.saved), len(fu.saved))
	}
	if want := usageFrom(wnow).Add(-RunLimit); !fu.since.Equal(want) {
		t.Errorf("starts read since %v, want %v", fu.since, want)
	}
	got := fu.saved[0]
	if got.Repo != "acme/app" || !got.To.Equal(wnow) || got.Numbers.Total.Usage != 70 || got.Numbers.Total.Cover != (UsageCover{1, 1}) {
		t.Errorf("usage rows = %+v", got)
	}

	// A read that fails fails the refresh, and writes no usage.
	fu.failRead = errors.New("boom")
	fu.saved = nil
	if err := w.Refresh(context.Background(), "acme/app", wnow); err == nil || len(fu.saved) != 0 {
		t.Errorf("refresh with a failing usage read gave %v and wrote %d usage rows", err, len(fu.saved))
	}
}

// A task taken 5 days before the period that merges in it is a row of this
// refresh, merged, with its seconds and usage, for the store to save.
func TestUsageRollupLongTaskMergedInPeriod(t *testing.T) {
	t.Parallel()
	day := 24 * 60
	mergedAt := 5*day + 90
	r := UsageRollup("acme/app", []Event{
		uev(2, events.ClaimGranted, bA, "#1", 0, ""),
		uev(30, events.PROpened, "", "#1", 10, "agent b1"),
		uev(mergedAt, events.PRMerged, "", "#1", 10, ""),
	}, UsageInputs{
		Starts:  []usage.Start{ustart("s-aaaa000001", "builder", 0, "")},
		Reports: []usage.StoredReport{urep("r1", "s-aaaa000001", "builder", 60, 1000, 100)},
		Tiers:   map[string]string{"s-aaaa000001": "light"},
	}, at(mergedAt+60))
	if len(r.Tasks) != 1 {
		t.Fatalf("task rows = %+v, want the long task", r.Tasks)
	}
	k := r.Tasks[0]
	if !k.Taken.Before(r.From) || !k.Merged || k.Seconds == nil || *k.Seconds != int64(mergedAt-2)*60 || k.Usage == nil || *k.Usage != 1500 {
		t.Errorf("task row = %+v, want taken before %v, merged, %d seconds, usage 1500", k, r.From, (mergedAt-2)*60)
	}
}

// In a real refresh the events are only the last 48 hours and the claim of a
// task taken days ago is in the wider ones: its row is still written, merged.
func TestUsageRollupLongTaskClaimOnlyInWider(t *testing.T) {
	t.Parallel()
	day := 24 * 60
	mergedAt := 5*day + 90
	claim := uev(2, events.ClaimGranted, bA, "#1", 0, "")
	opened := uev(30, events.PROpened, "", "#1", 10, "agent b1")
	merged := uev(mergedAt, events.PRMerged, "", "#1", 10, "")
	r := UsageRollup("acme/app", []Event{merged}, UsageInputs{
		Starts:  []usage.Start{ustart("s-aaaa000001", "builder", 0, "")},
		Reports: []usage.StoredReport{urep("r1", "s-aaaa000001", "builder", 60, 1000, 100)},
		Wider:   []Event{claim, opened, merged},
	}, at(mergedAt+60))
	if len(r.Tasks) != 1 {
		t.Fatalf("task rows = %+v, want the long task", r.Tasks)
	}
	if k := r.Tasks[0]; !k.Merged || k.Seconds == nil || *k.Seconds != int64(mergedAt-2)*60 {
		t.Errorf("task row = %+v, want merged in %d seconds", k, (mergedAt-2)*60)
	}
}

// A task's own tier files its rows: a light agent's start taking a strong
// task, and a self-run agent with no launcher start at all.
func TestUsageRollupTaskTierFilesTheRound(t *testing.T) {
	t.Parallel()
	evs := []Event{
		uev(2, events.ClaimGranted, bA, "#1", 0, "tier strong"),
		uev(30, events.PROpened, "", "#1", 10, "agent b1"),
		uev(90, events.PRMerged, "", "#1", 10, ""),
	}
	in := UsageInputs{
		Starts:  []usage.Start{ustart("s-aaaa000001", "builder", 0, "")},
		Reports: []usage.StoredReport{urep("r1", "s-aaaa000001", "builder", 60, 1000, 100)},
		Tiers:   map[string]string{"s-aaaa000001": "light"},
	}
	if r := UsageRollup("acme/app", evs, in, at(120)); len(r.Tasks) != 1 || r.Tasks[0].Tier != "light" {
		t.Fatalf("without task tiers: %+v, want the agent's tier (light)", r.Tasks)
	}
	in.TaskTiers = TaskTiersFrom(evs)
	r := UsageRollup("acme/app", evs, in, at(120))
	if len(r.Tasks) != 1 || r.Tasks[0].Tier != "strong" || !r.Tasks[0].Merged {
		t.Fatalf("task rows = %+v, want #1 merged under strong", r.Tasks)
	}

	// No launcher start (an agent a person runs): the round still files
	// under the task's tier, which it had no way to get before.
	r = UsageRollup("acme/app", evs, UsageInputs{}, at(120))
	if len(r.Tasks) != 1 || r.Tasks[0].Tier != "" {
		t.Fatalf("no start, no task tiers: %+v, want no tier", r.Tasks)
	}
	r = UsageRollup("acme/app", evs, UsageInputs{TaskTiers: in.TaskTiers}, at(120))
	if len(r.Tasks) != 1 || r.Tasks[0].Tier != "strong" || !r.Tasks[0].Merged {
		t.Fatalf("no start: task rows = %+v, want #1 merged under strong", r.Tasks)
	}
}

func TestTierDetail(t *testing.T) {
	t.Parallel()
	e := usage.Estimate{Median: 5, Low: 5, High: 9, Group: 1, Confidence: usage.ConfidenceGood}
	for _, detail := range []string{"", "from a", "from a; branch b"} {
		d := EstimateDetail(TierDetail(detail, "strong"), e)
		_, rest, ok := CutEstimate(d)
		tier, rest, tok := CutTier(rest)
		if !ok || !tok || tier != "strong" || rest != detail {
			t.Errorf("%q: got tier %q (%v), rest %q", d, tier, tok, rest)
		}
	}
	if got := TierDetail("from a", "huge"); got != "from a" {
		t.Errorf("unknown tier written: %q", got)
	}
	for _, old := range []string{"", "from a", "from a; tier huge", "tier ", "from tier strong"} {
		if tier, rest, ok := CutTier(old); ok || rest != old || tier != "" {
			t.Errorf("CutTier(%q) = %q, %q, %v; want none", old, tier, rest, ok)
		}
	}
	evs := []Event{
		uev(5, events.ClaimGranted, bA, "#2", 0, "tier light"),
		uev(1, events.ClaimGranted, bA, "#2", 0, "from x; tier strong"),
		uev(3, events.ClaimGranted, bA, "#3", 0, "from y"),
	}
	if got := TaskTiersFrom(evs); len(got) != 1 || got["#2"] != "strong" {
		t.Errorf("TaskTiersFrom = %v, want only #2 strong (its first claim)", got)
	}
	shown := ShownOn([]UsageTaskRow{{Task: "#2", Round: 1, Taken: at(1)}, {Task: "#3", Round: 1, Taken: at(3)}}, evs)
	if shown[0].Tier != "strong" || shown[1].Tier != "" {
		t.Errorf("ShownOn tiers = %q, %q; want strong and none", shown[0].Tier, shown[1].Tier)
	}
}

// A revert Mergepace opened as a pull request ("Undo this merge", or by
// itself after main broke) counts as undone, as one merged by hand does
// (#960).
func TestLaterWrongCountsRevertsMergepaceOpened(t *testing.T) {
	t.Parallel()
	l := laterWrong([]events.Event{
		{At: at(1), Kind: events.MergeUndone, PR: 21, Detail: "30"},
		{At: at(2), Kind: events.AutoReverted, PR: 22, Detail: "31"},
		{At: at(3), Kind: events.PRReverts, PR: 40, Detail: "23"},
		{At: at(4), Kind: events.MergeUndone, PR: 0, Detail: "32"},
	})
	for _, n := range []int{21, 22, 23} {
		if !l.reverted[n] {
			t.Errorf("#%d not counted as undone", n)
		}
	}
	if len(l.reverted) != 3 {
		t.Errorf("reverted = %v", l.reverted)
	}
}
