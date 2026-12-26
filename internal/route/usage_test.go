package route

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// txClaims is a claims backend with transactions, as the database is: a
// change's Within runs before its claims are written, and an error from it
// writes nothing.
type txClaims struct {
	mu     sync.Mutex
	leases map[string]lease.Lease
}

func (b *txClaims) Change(ctx context.Context, repo string, fn func([]lease.Lease) (lease.Changes, error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var list []lease.Lease
	for _, l := range b.leases {
		if strings.EqualFold(l.Repo, repo) {
			list = append(list, l)
		}
	}
	ch, err := fn(list)
	if err != nil {
		return err
	}
	if ch.Within != nil {
		if err := ch.Within(ctx, "tx"); err != nil {
			return err
		}
	}
	for _, id := range ch.Delete {
		delete(b.leases, id)
	}
	for _, l := range ch.Put {
		b.leases[l.ID] = l
	}
	return nil
}

func (b *txClaims) Active(_ context.Context, repo string, now time.Time) ([]lease.Lease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []lease.Lease
	for _, l := range b.leases {
		if (repo == "" || strings.EqualFold(l.Repo, repo)) && l.Expires.After(now) {
			out = append(out, l)
		}
	}
	return out, nil
}

func (b *txClaims) Get(_ context.Context, id string) (lease.Lease, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l, ok := b.leases[id]
	return l, ok, nil
}

func (b *txClaims) Expire(context.Context, time.Time) ([]lease.Lease, error) { return nil, nil }

// fakeUsage is the usage limits of one repository, with one budget that
// has left free (for the work the fake reserves, whatever its kind).
type fakeUsage struct {
	mu      sync.Mutex
	limits  UsageLimits
	left    int64
	until   time.Time
	err     error // Limits fails
	failRes error // Reserve fails
	got     []Reservation
	seen    []UsageLimits // the limits each Reserve was given
}

func (u *fakeUsage) Limits(context.Context, string, time.Time) (UsageLimits, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.limits, u.err
}

func (u *fakeUsage) Reserve(_ context.Context, tx any, _ string, limits UsageLimits, w Reservation) (usage.Hold, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if tx != "tx" {
		return usage.Hold{}, false, errors.New("not the claim's transaction")
	}
	u.seen = append(u.seen, limits)
	if u.failRes != nil {
		return usage.Hold{}, false, u.failRes
	}
	full := slices.ContainsFunc(limits.Budgets, func(b BudgetLimit) bool { return b.Amount > 0 && b.Counted >= b.Amount })
	if w.HighEnd > u.left || full {
		var b usage.BudgetState
		if len(limits.Budgets) > 0 {
			b = limits.Budgets[0].BudgetState
		}
		return usage.Hold{Why: usage.WhyUsageBudget, Budget: b, Until: u.until}, true, nil
	}
	u.left -= w.HighEnd
	u.got = append(u.got, w)
	return usage.Hold{}, false, nil
}

func (u *fakeUsage) reserved() []Reservation {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]Reservation(nil), u.got...)
}

// ownBudget is the repository's own budget: amount every 5 hours, counted
// so far.
func ownBudget(amount, counted int64) BudgetLimit {
	return BudgetLimit{BudgetState: usage.BudgetState{Name: "every 5 hours", Amount: amount, Counted: counted, PaceRoom: -1, Visible: true}}
}

// estimateRows are stored builder estimates at the standard tier: high
// ends by area.
func estimateRows(high map[string]int64) []stats.EstimateRow {
	var out []stats.EstimateRow
	for area, h := range high {
		out = append(out, stats.EstimateRow{Role: usage.RoleBuilder, Tier: TierStandard, Group: stats.EstimateByArea, Area: area,
			Estimate: usage.Estimate{Median: h / 2, Low: h / 4, High: h, Confidence: usage.ConfidenceGood, Samples: 10}})
	}
	return out
}

// usageRouter is a router whose claims are in a backend with transactions,
// under the usage limits u, with stored estimates rows.
func usageRouter(t *testing.T, f *fake, u *fakeUsage, rows []stats.EstimateRow) *Router {
	t.Helper()
	r := newRouter(t, f)
	if err := r.Leases.UseBackend(&txClaims{leases: map[string]lease.Lease{}}, now); err != nil {
		t.Fatal(err)
	}
	r.Usage = u
	r.Estimates = func(context.Context, string) ([]stats.EstimateRow, error) { return rows, nil }
	return r
}

func smallAndBig(f *fake, bigAge time.Duration) {
	f.issues = []github.Issue{
		{Number: 20, Title: "Big", Body: "Paths: big/x.go", CreatedAt: now.Add(-bigAge)},
		{Number: 21, Title: "Small", Body: "Paths: small/y.go", CreatedAt: now.Add(-time.Hour)},
	}
	f.open = nil
}

func TestHandOutReserves(t *testing.T) {
	t.Parallel()
	f := baseFake()
	smallAndBig(f, 2*time.Hour)
	u := &fakeUsage{limits: UsageLimits{On: true, Budgets: []BudgetLimit{ownBudget(10000, 0)}}, left: 10000}
	r := usageRouter(t, f, u, estimateRows(map[string]int64{"big": 300, "small": 100}))
	res := next(t, r, "octo/builder-s-7f3c01")
	if res.Status != Assigned || res.Task.Ref != "#20" {
		t.Fatalf("got %+v, want #20", res)
	}
	got := u.reserved()
	if len(got) != 1 {
		t.Fatalf("reserved %+v, want one reservation", got)
	}
	w := got[0]
	if w.ClaimID != res.Lease.ID || w.Task != "#20" || w.Kind != usage.ReserveTask || w.HighEnd != 300 || w.Finishing ||
		w.Tier != TierStandard || w.Agent != "octo/builder-s-7f3c01" {
		t.Errorf("reservation %+v; want the claim's, #20, new work, 300 at standard, for the agent", w)
	}
	// Asking again renews it and reserves nothing more.
	if res := next(t, r, "octo/builder-s-7f3c01"); res.Status != Assigned || len(u.reserved()) != 1 {
		t.Errorf("renewal: %+v, %d reservations; want renewed, no new one", res, len(u.reserved()))
	}
	// The run's second task is checked again: it doesn't fit.
	u.mu.Lock()
	u.left, u.until = 50, time.Date(2026, 10, 31, 17, 20, 0, 0, time.UTC)
	u.limits.Budgets = []BudgetLimit{ownBudget(1000, 900)}
	u.mu.Unlock()
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	second := next(t, r, "octo/builder-s-7f3c01")
	if second.Status != Wait || second.Why != UsageBudget || second.Lease != nil {
		t.Fatalf("second task: %+v; want wait usage_budget, no claim", second)
	}
	if want := "This repository's usage budget (every 5 hours) has about 100 left; the next task needs about 100. Stop now; work starts again about 17:20 UTC."; second.Reason != want {
		t.Errorf("sentence %q, want %q", second.Reason, want)
	}
	if n := len(r.Leases.Active("acme/app", now)); n != 0 {
		t.Errorf("%d claims after a held hand-out, want none", n)
	}
}

func TestHandOutSharedBudgetSentenceHasNoAmounts(t *testing.T) {
	t.Parallel()
	f := baseFake()
	smallAndBig(f, 2*time.Hour)
	shared := BudgetLimit{BudgetState: usage.BudgetState{Level: "github.com:1", Name: "weekly", Amount: 5000000, Counted: 4900000, PaceRoom: -1}, Of: "organization acme"}
	u := &fakeUsage{limits: UsageLimits{On: true, Budgets: []BudgetLimit{shared}}, until: time.Date(2026, 10, 31, 17, 20, 0, 0, time.UTC)}
	r := usageRouter(t, f, u, estimateRows(map[string]int64{"big": 300000, "small": 100000}))
	res := next(t, r, "builder-1")
	if res.Status != Wait || res.Why != UsageBudget {
		t.Fatalf("got %+v, want wait usage_budget", res)
	}
	if want := "A shared usage budget of organization acme is nearly used. Stop now; work starts again about 17:20 UTC."; res.Reason != want {
		t.Errorf("sentence %q, want %q", res.Reason, want)
	}
	if regexp.MustCompile(`\d+k|\d+M|4900000|5000000|300000`).MatchString(res.Reason) {
		t.Errorf("a shared budget's sentence carries amounts: %q", res.Reason)
	}
	// Spread: the window, never the amounts.
	if got := paceSentence(shared, u.until); got != "A shared usage budget of organization acme is being spread over the week. Stop now; the next task can start about 17:20 UTC." {
		t.Errorf("shared pace sentence %q", got)
	}
	if got := paceSentence(ownBudget(100, 0), time.Time{}); got != "The every 5 hours budget is being spread over its window. Stop now; the next task can start once work in progress finishes." {
		t.Errorf("own pace sentence %q", got)
	}
}

func TestHandOutReservationFailureUndoesClaim(t *testing.T) {
	t.Parallel()
	f := baseFake()
	smallAndBig(f, 2*time.Hour)
	u := &fakeUsage{limits: UsageLimits{On: true}, left: 10000, failRes: errors.New("database gone")}
	r := usageRouter(t, f, u, nil)
	if _, err := r.Next(context.Background(), "acme/app", "builder-1"); err == nil {
		t.Fatal("a reservation that failed handed the task out")
	}
	if n := len(r.Leases.Active("acme/app", now)); n != 0 {
		t.Errorf("%d claims after the reservation failed, want none", n)
	}
	// Claims kept in memory can't reserve: wait, nothing granted.
	r = newRouter(t, f)
	r.Usage = &fakeUsage{limits: UsageLimits{On: true}, left: 10000}
	res := next(t, r, "builder-1")
	if res.Status != Wait || res.Lease != nil || len(r.Leases.Active("acme/app", now)) != 0 {
		t.Errorf("claims in memory under usage limits: %+v; want a wait and no claim", res)
	}
}

func TestHandOutTightBudgetSmallestFirst(t *testing.T) {
	t.Parallel()
	rows := estimateRows(map[string]int64{"big": 300, "small": 100})
	tight := UsageLimits{On: true, Budgets: []BudgetLimit{ownBudget(1000, 800)}}

	// Both ready for less than a day: the small one that fits goes first,
	// and the big one is held for the budget.
	f := baseFake()
	smallAndBig(f, 2*time.Hour)
	u := &fakeUsage{limits: tight, left: 200}
	r := usageRouter(t, f, u, rows)
	res := next(t, r, "builder-1")
	if res.Status != Assigned || res.Task.Ref != "#21" {
		t.Fatalf("got %+v, want the small #21", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#20" || res.Skipped[0].Kind != SkipBudget {
		t.Fatalf("skipped %+v, want #20 held for the budget", res.Skipped)
	}
	if h := res.Skipped[0].Held(); len(h) != 1 || h[0].Detail != "budget" {
		t.Errorf("task_held for it: %+v, want budget", h)
	}

	// The big one ready for a day or more keeps its place: it's tried
	// first, and doesn't fit.
	f = baseFake()
	smallAndBig(f, 25*time.Hour)
	u = &fakeUsage{limits: tight, left: 200}
	r = usageRouter(t, f, u, rows)
	if res := next(t, r, "builder-1"); res.Status != Wait || res.Why != UsageBudget {
		t.Errorf("an old big task: %+v; want wait usage_budget (not starved)", res)
	}

	// Without a tight budget, normal order.
	f = baseFake()
	smallAndBig(f, 2*time.Hour)
	u = &fakeUsage{limits: UsageLimits{On: true, Budgets: []BudgetLimit{ownBudget(1000, 0)}}, left: 1000}
	r = usageRouter(t, f, u, rows)
	if res := next(t, r, "builder-1"); res.Task == nil || res.Task.Ref != "#20" || len(res.Skipped) != 0 {
		t.Errorf("no tight budget: %+v; want #20 first", res)
	}
}

func TestHandOutOrderNeverCrossesPriorities(t *testing.T) {
	t.Parallel()
	h := &handOut{limits: UsageLimits{On: true, Budgets: []BudgetLimit{ownBudget(1000, 800)}}, now: now,
		rows: estimateRows(map[string]int64{"big": 300, "small": 100, "mid": 150})}
	tasks := []Task{
		{Ref: "#1", Priority: 1, Paths: []string{"big/a"}, Order: now.Add(-time.Hour)},
		{Ref: "#2", Priority: 0, Paths: []string{"mid/a"}, Order: now.Add(-time.Hour)},
		{Ref: "#3", Priority: 0, Paths: []string{"small/a"}, Order: now.Add(-time.Hour)},
		{Ref: "#4", Priority: 0, Paths: []string{"big/a"}, Order: now.Add(-time.Hour)},
	}
	got, deferred := h.order(tasks)
	var refs []string
	for _, t := range got {
		refs = append(refs, t.Ref)
	}
	if strings.Join(refs, " ") != "#1 #3 #2 #4" {
		t.Errorf("order %v, want #1 (higher priority, alone) then #3 #2 #4", refs)
	}
	if _, ok := deferred["#4"]; !ok || len(deferred) != 1 {
		t.Errorf("deferred %v, want #4 only (#1 has no smaller task beside it)", deferred)
	}
}

func TestHandOutQuietHoursAndPlanLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := baseFake()
	smallAndBig(f, 2*time.Hour)
	u := &fakeUsage{limits: UsageLimits{On: true, QuietUntil: now.Add(7 * time.Hour)}, left: 10000}
	r := usageRouter(t, f, u, nil)
	res := next(t, r, "builder-1")
	if res.Status != Wait || res.Why != QuietHours || res.Reason != "No new work until 22:00 UTC (quiet hours). Stop now." {
		t.Errorf("quiet hours from next_task: %+v", res)
	}
	res, err := r.Claim(ctx, "acme/app", "builder-1", "#21", []string{"small/y.go"})
	if err != nil || res.Status != Wait || res.Why != QuietHours || res.Task == nil || res.Task.Ref != "#21" {
		t.Errorf("quiet hours from claim_task: %+v, %v", res, err)
	}
	u.mu.Lock()
	u.limits = UsageLimits{On: true, PlanHeldUntil: now.Add(80 * time.Minute), PlanWindow: usage.FiveHourWindow}
	u.mu.Unlock()
	res = next(t, r, "builder-1")
	if res.Status != Wait || res.Why != PlanLimit || res.Reason != "Your agents' plan reported its 5-hour limit nearly used. Stop now; work starts again at 16:20 UTC." {
		t.Errorf("plan limit from next_task: %+v", res)
	}
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", "#21", []string{"small/y.go"}); res.Why != PlanLimit {
		t.Errorf("plan limit from claim_task: %+v", res)
	}
	if n := len(r.Leases.Active("acme/app", now)); n != 0 || len(u.reserved()) != 0 {
		t.Errorf("held hand-outs granted %d claims and %d reservations", n, len(u.reserved()))
	}
	// Limits that can't be read hand nothing out.
	u.mu.Lock()
	u.limits, u.err = UsageLimits{}, errors.New("database gone")
	u.mu.Unlock()
	if res := next(t, r, "builder-1"); res.Status != Wait || res.Lease != nil {
		t.Errorf("unread limits: %+v; want a wait", res)
	}
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", "#21", []string{"small/y.go"}); res.Status != Wait || res.Lease != nil {
		t.Errorf("unread limits on claim_task: %+v; want a wait", res)
	}
	// Limits not in force: as before.
	u.mu.Lock()
	u.err = nil
	u.mu.Unlock()
	if res := next(t, r, "builder-1"); res.Status != Assigned || len(u.reserved()) != 0 {
		t.Errorf("no limits in force: %+v, reserved %v", res, u.reserved())
	}
}

func TestHandOutMainRedFixMainFirst(t *testing.T) {
	t.Parallel()
	f := baseFake()
	smallAndBig(f, 2*time.Hour)
	f.runs = redRuns()
	u := &fakeUsage{limits: UsageLimits{On: true, Budgets: []BudgetLimit{ownBudget(1000, 900)}}, left: 10000000}
	r := usageRouter(t, f, u, nil)
	// The fix-main task goes first, as a fix round: it may use the reserve.
	res := next(t, r, "builder-1")
	if res.Status != Assigned || res.Task.Ref != FixMainRef {
		t.Fatalf("got %+v, want the fix-main task", res)
	}
	if got := u.reserved(); len(got) != 1 || got[0].Kind != usage.ReserveFix || !got[0].Finishing || got[0].Task != FixMainRef {
		t.Errorf("fix-main reservation %+v; want a fix round", got)
	}
	// Everyone else gets other work as on a green main (#3939), so the
	// budget answers for it, not main.
	u.mu.Lock()
	u.left = 0
	u.mu.Unlock()
	if res := next(t, r, "builder-2"); res.Status != Wait || res.Why != UsageBudget {
		t.Errorf("another agent while main is red: %+v; want usage_budget", res)
	}
}

func TestClaimFixRoundReserves(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues = []github.Issue{{Number: 30, Title: "Fix", Body: "Paths: small/y.go"}}
	f.open = []github.PullRequest{samePull(31, "fix-30", "octo")}
	f.files = map[int][]string{31: {"small/y.go"}}
	u := &fakeUsage{limits: UsageLimits{On: true}, left: 10000000}
	r := usageRouter(t, f, u, nil)
	res, err := r.Claim(context.Background(), "acme/app", "octo/builder-1", "fix-30", []string{"small/y.go"})
	if err != nil || res.Status != Assigned || res.Own == nil {
		t.Fatalf("claim: %+v, %v", res, err)
	}
	got := u.reserved()
	if len(got) != 1 || got[0].Kind != usage.ReserveFix || !got[0].Finishing || got[0].Task != "fix-30" || got[0].ClaimID != res.Lease.ID {
		t.Errorf("fix round reservation %+v; want a fix round for the claim", got)
	}
	// A task with no pull request of its own is new work.
	f.issues = append(f.issues, github.Issue{Number: 40, Title: "New", Body: "Paths: other/z.go"})
	if res, err := r.Claim(context.Background(), "acme/app", "octo/builder-2", "#40", []string{"other/z.go"}); err != nil || res.Status != Assigned {
		t.Fatalf("claim #40: %+v, %v", res, err)
	}
	if got := u.reserved(); len(got) != 2 || got[1].Kind != usage.ReserveTask || got[1].Finishing {
		t.Errorf("new work reservation %+v", got)
	}
}

func TestHandOutTakeOverMovesReservation(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues = []github.Issue{{Number: 30, Title: "Fix", Body: "Paths: small/y.go"}}
	f.open = nil
	u := &fakeUsage{limits: UsageLimits{On: true}, left: 10000000}
	r := usageRouter(t, f, u, nil)
	ctx := context.Background()
	first, err := r.Claim(ctx, "acme/app", "octo/builder-a", "#30", []string{"small/y.go"})
	if err != nil || first.Status != Assigned {
		t.Fatalf("first claim: %+v, %v", first, err)
	}
	// Quiet long enough: the same owner's next session takes it over.
	r.Now = func() time.Time { return now.Add(3 * time.Hour / 2) }
	res, err := r.Claim(ctx, "acme/app", "octo/builder-b", "#30", []string{"small/y.go"})
	if err != nil || res.Status != Assigned {
		t.Fatalf("take-over: %+v, %v", res, err)
	}
	got := u.reserved()
	if len(got) != 2 || len(got[1].TakeOver) != 1 || got[1].TakeOver[0] != first.Lease.ID || got[1].ClaimID != res.Lease.ID {
		t.Errorf("take-over reservation %+v; want the old claim moved to the new one", got)
	}
}

// #315: the run_limit sentences, as the usage design words them, and the
// holds a review hand-out shares with task hand-outs.
func TestRunLimitSentences(t *testing.T) {
	t.Parallel()

	if got, want := RunLimitSentence(180, 1_000_000), "This run reached its limit (180 min / about 1M tokens). Push what you have, unless your pull request is open, give the task back with release_claim and a why that says what is left, and stop."; got != want {
		t.Errorf("with usage: %q", got)
	}
	if got := RunLimitSentence(240, 0); !strings.HasPrefix(got, "This run reached its limit (240 min).") {
		t.Errorf("minutes only: %q", got)
	}
	if got := ReviewsRunLimit(5); !strings.Contains(got, "5 reviews per run") || !strings.Contains(got, "isn't recorded") {
		t.Errorf("reviews: %q", got)
	}
	if !IsUsageCode(RunLimit) {
		t.Error("run_limit isn't a usage code")
	}

	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	if _, held := (UsageLimits{}).HeldNow(now); held {
		t.Error("no limits held")
	}
	if res, held := (UsageLimits{QuietUntil: now.Add(time.Hour)}).HeldNow(now); !held || res.Why != QuietHours || res.Status != Wait {
		t.Errorf("quiet hours: %+v", res)
	}
	if res, held := (UsageLimits{PlanHeldUntil: now.Add(time.Hour), PlanWindow: usage.FiveHourWindow}).HeldNow(now); !held || res.Why != PlanLimit {
		t.Errorf("plan limit: %+v", res)
	}
	b := BudgetLimit{BudgetState: usage.BudgetState{Level: "repo", Name: "every 5 hours", Amount: 1_000_000, Counted: 900_000, Visible: true}}
	l := UsageLimits{Budgets: []BudgetLimit{b}}
	res := l.HoldAnswer(usage.Hold{Why: usage.WhyUsageBudget, Budget: b.BudgetState, Until: now.Add(time.Hour)}, Reservation{Kind: usage.ReserveReview, HighEnd: 150_000, Finishing: true})
	if res.Why != UsageBudget || !strings.Contains(res.Reason, "has about 100k left; the next review needs about 150k") {
		t.Errorf("a review that doesn't fit: %+v", res)
	}
}

// #315: a review hand-out reserves one review at the asking agent's tier:
// the stored estimate's high end, or the fixed default.
func TestReviewReservation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	r := &Router{Now: func() time.Time { return now }}
	w := r.ReviewReservation(context.Background(), "acme/app", "rev-s-00000000a1", 8)
	def := usage.EstimateFor(usage.Features{Role: usage.RoleReview, Tier: TierStandard}, nil, now).High
	if w.Kind != usage.ReserveReview || w.PR != 8 || !w.Finishing || w.Tier != TierStandard || w.HighEnd != def || def <= 0 {
		t.Fatalf("default: %+v (default %d)", w, def)
	}
	r.Estimates = func(context.Context, string) ([]stats.EstimateRow, error) {
		return []stats.EstimateRow{{Role: usage.RoleReview, Tier: TierStandard, Group: stats.EstimateByTier, Estimate: usage.Estimate{High: 77_000}}}, nil
	}
	if w := r.ReviewReservation(context.Background(), "acme/app", "rev-s-00000000a1", 8); w.HighEnd != 77_000 {
		t.Fatalf("stored estimate: %+v", w)
	}
}

// A full budget that only tells people ("only tell me") holds no hand-out
// and isn't in what the claim reserves against; one that holds, or whose
// value can't be read, still does.
func TestHandOutNotifyBudgetDoesntHold(t *testing.T) {
	t.Parallel()
	chainOf := func(reached string) []store.ReserveBudget {
		return []store.ReserveBudget{{Budget: usage.ChainBudget{Budget: settings.Budget{Reached: reached}}}}
	}
	for _, c := range []struct {
		reached  string
		assigned bool
	}{
		{settings.ReachedNotify, true},
		{settings.ReachedHold, false},
		{"", false},
		{"unreadable", false},
	} {
		t.Run(c.reached, func(t *testing.T) {
			t.Parallel()
			f := baseFake()
			smallAndBig(f, 2*time.Hour)
			u := &fakeUsage{limits: UsageLimits{On: true, Budgets: []BudgetLimit{ownBudget(1000, 1000)}, Chain: chainOf(c.reached)},
				left: 1_000_000, until: time.Date(2026, 10, 31, 17, 20, 0, 0, time.UTC)}
			r := usageRouter(t, f, u, estimateRows(map[string]int64{"big": 300, "small": 100}))
			res := next(t, r, "octo/builder-s-7f3c01")
			if got := res.Status == Assigned; got != c.assigned {
				t.Fatalf("reached %q: %+v; want assigned %v", c.reached, res, c.assigned)
			}
			if !c.assigned {
				if res.Why != UsageBudget {
					t.Errorf("reached %q: why %q, want usage_budget", c.reached, res.Why)
				}
				return
			}
			if len(u.seen) != 1 || len(u.seen[0].Chain) != 0 || len(u.seen[0].Budgets) != 0 {
				t.Errorf("reserved against %+v, want no budget", u.seen)
			}
		})
	}
}

func TestHoldingNeedsBudgetsAndChainOneForOne(t *testing.T) {
	t.Parallel()
	notify := []store.ReserveBudget{{Budget: usage.ChainBudget{Budget: settings.Budget{Reached: settings.ReachedNotify}}}}
	l := UsageLimits{On: true, Budgets: []BudgetLimit{ownBudget(10, 10), ownBudget(10, 10)}, Chain: notify}
	if got := l.Holding(); len(got.Budgets) != 2 {
		t.Errorf("a chain that doesn't match the budgets left some out: %+v", got.Budgets)
	}
}
