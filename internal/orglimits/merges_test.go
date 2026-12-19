package orglimits

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/plans"
)

// monthCount is a saved count of merges per lower-case organization and
// month, for MonthHeld; asked counts the reads.
type monthCount struct {
	n     map[string]int // "org 2026-12"
	err   error
	asked int
}

func (m *monthCount) read(_ context.Context, org string, month time.Time) (int, error) {
	m.asked++
	if m.err != nil {
		return 0, m.err
	}
	return m.n[strings.ToLower(org)+" "+month.Format("2006-01")], nil
}

// #90: the monthly merge cap. Unset, nothing is read and nothing is held;
// under it nothing is held; at or above it new work is held with the cap's
// sentence until the month ends; an organization the server file or a plan
// provider uncaps is never held; the next month counts from its own merges.
func TestMonthHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 23, 0, 0, 0, time.FixedZone("EST", -5*3600)) // 19 Dec 04:00 UTC
	end := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	count := &monthCount{n: map[string]int{"acme 2026-12": 3, "big 2026-12": 9, "free 2026-12": 50, "paid 2026-12": 50}}
	capped := From(config.OrgLimits{MergesPerMonth: ptr(3), Orgs: map[string]config.OrgCaps{
		"Big":  {MergesPerMonth: ptr(10)},
		"Free": {MergesUnlimited: true},
	}})

	// No cap set: behaves exactly as today, with nothing read.
	if h, held := Default().MonthHeld(ctx, "acme/app", now, count.read, nil); held || h != (MonthHold{}) || count.asked != 0 {
		t.Fatalf("no cap: %+v %v, read %d times", h, held, count.asked)
	}
	if got := Default().MergesPerMonth("acme"); got != 0 {
		t.Fatalf("no cap: %d", got)
	}

	// At the cap: held until the month ends, the cap named.
	h, held := capped.MonthHeld(ctx, "ACME/app", now, count.read, nil)
	want := "ACME merged the 3 agent pull requests this server allows each organization a month: new work waits until 1 Jan 00:00 UTC (reviews, fixes and merges go on), or ask whoever runs this server for more."
	if !held || h.Why != want || !h.Until.Equal(end) {
		t.Fatalf("at the cap: %+v %v", h, held)
	}
	// Under its own higher cap.
	if _, held := capped.MonthHeld(ctx, "big/app", now, count.read, nil); held {
		t.Fatal("big under its own cap of 10: held")
	}
	// Uncapped by the server file: never held, nothing read.
	before := count.asked
	if _, held := capped.MonthHeld(ctx, "free/app", now, count.read, nil); held || count.asked != before {
		t.Fatalf("free uncapped by the server file: held %v, read %d", held, count.asked-before)
	}
	// Uncapped by a plan provider; its error counts as capped.
	provider := func(_ context.Context, org string) (bool, error) {
		if org == "broken" {
			return true, errors.New("provider away")
		}
		return strings.EqualFold(org, "paid"), nil
	}
	if _, held := capped.MonthHeld(ctx, "paid/app", now, count.read, provider); held {
		t.Fatal("paid uncapped by the provider: held")
	}
	if _, held := capped.MonthHeld(ctx, "acme/app", now, count.read, provider); !held {
		t.Fatal("acme, not uncapped by the provider: not held")
	}
	count.n["broken 2026-12"] = 3
	if _, held := capped.MonthHeld(ctx, "broken/app", now, count.read, provider); !held {
		t.Fatal("the provider's error uncapped broken: want it held (fail closed)")
	}
	// Under the cap: nothing held.
	if _, held := capped.MonthHeld(ctx, "other/app", now, count.read, nil); held {
		t.Fatal("other with no merges: held")
	}
	// The month rolls over: January counts from its own merges.
	jan := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, held := capped.MonthHeld(ctx, "acme/app", jan, count.read, nil); held {
		t.Fatal("acme in January with December's merges: held")
	}
	count.n["acme 2027-01"] = 3
	if h, held := capped.MonthHeld(ctx, "acme/app", jan, count.read, nil); !held || !h.Until.Equal(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("acme at the cap in January: %+v %v", h, held)
	}
	// A count that can't be read holds it (fail closed), with no end.
	bad := &monthCount{err: errors.New("database away")}
	if h, held := capped.MonthHeld(ctx, "acme/app", now, bad.read, nil); !held || !h.Until.IsZero() || !strings.Contains(h.Why, "couldn't read") {
		t.Fatalf("count unread: %+v %v", h, held)
	}
	if _, held := capped.MonthHeld(ctx, "acme/app", now, nil, nil); !held {
		t.Fatal("no counter: want held (fail closed)")
	}
	// A repository with no owner names no organization.
	if _, held := capped.MonthHeld(ctx, "noowner", now, count.read, nil); held {
		t.Fatal("no owner: held")
	}
}

// MonthOf and MonthEnd are calendar months in UTC, whatever t's zone.
func TestMonthOf(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 20, 0, 0, 0, time.FixedZone("EST", -5*3600)) // 1 Jan 01:00 UTC
	if got := MonthOf(at); !got.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("MonthOf: %v", got)
	}
	if got := MonthEnd(at); !got.Equal(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("MonthEnd: %v", got)
	}
	if got := MonthFullText("acme", 1, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)); !strings.Contains(got, "the 1 agent pull request this server") {
		t.Errorf("one: %q", got)
	}
}

func TestMergesPerMonthFromPlan(t *testing.T) {
	t.Parallel()
	n := 300
	l := From(config.OrgLimits{MergesPerMonth: &n, Orgs: map[string]config.OrgCaps{"home": {MergesUnlimited: true}}})
	for _, c := range []struct {
		org  string
		plan plans.Plan
		has  bool
		want int
	}{
		{"acme", plans.Plan{}, false, 300},
		{"acme", plans.Plan{Name: "Pro", MergesPerMonth: 3000}, true, 3000},
		{"acme", plans.Plan{Name: "Team"}, true, 0},
		{"home", plans.Plan{Name: "Free", MergesPerMonth: 300}, true, 0},
	} {
		if got := l.CapOf(c.org, c.plan, c.has); got != c.want {
			t.Errorf("CapOf(%s, %+v, %v) = %d, want %d", c.org, c.plan, c.has, got, c.want)
		}
	}
}
