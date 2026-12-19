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

// graces is the saved start of each organization's grace, by "org month";
// GraceStart saves now the first time (get or start).
type graces struct {
	at    map[string]time.Time
	err   error
	asked int
}

func (g *graces) start(_ context.Context, org string, month, now time.Time) (time.Time, error) {
	g.asked++
	if g.err != nil {
		return time.Time{}, g.err
	}
	k := strings.ToLower(org) + " " + month.Format("2006-01")
	if t, ok := g.at[k]; ok {
		return t, nil
	}
	if g.at == nil {
		g.at = map[string]time.Time{}
	}
	g.at[k] = now
	return now, nil
}

var (
	capNow  = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	capEnd  = time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	capped3 = From(config.OrgLimits{MergesPerMonth: ptr(300), Orgs: map[string]config.OrgCaps{"home": {MergesUnlimited: true}}})
)

func stateAt(t *testing.T, used int, g *graces, now time.Time) CapState {
	t.Helper()
	count := &monthCount{n: map[string]int{"acme " + now.UTC().Format("2006-01"): used}}
	return capped3.StateOf(context.Background(), "Acme", now, count.read, g.start, nil)
}

func TestStateUnder(t *testing.T) {
	t.Parallel()
	g := &graces{}
	s := stateAt(t, 239, g, capNow)
	if s.Near || s.Slowed || s.Used != 239 || s.Cap != 300 || !s.MonthEnd.Equal(capEnd) || g.asked != 0 {
		t.Fatalf("239 of 300: %+v, grace read %d", s, g.asked)
	}
}

func TestStateNear(t *testing.T) {
	t.Parallel()
	if s := stateAt(t, 240, &graces{}, capNow); !s.Near || s.Slowed || !s.GraceUntil.IsZero() {
		t.Fatalf("240 of 300: %+v; want near only", s)
	}
}

func TestStateGrace(t *testing.T) {
	t.Parallel()
	started := capNow.Add(-48 * time.Hour)
	g := &graces{at: map[string]time.Time{"acme 2027-01": started}}
	s := stateAt(t, 300, g, capNow)
	if s.Slowed || !s.GraceUntil.Equal(started.AddDate(0, 0, GraceDays)) {
		t.Fatalf("2 days into the grace: %+v", s)
	}
	fresh := &graces{}
	if s := stateAt(t, 301, fresh, capNow); s.Slowed || !s.GraceUntil.Equal(capNow.AddDate(0, 0, 7)) {
		t.Fatalf("first run over the cap: %+v; want a grace starting now", s)
	}
}

func TestStateAfterGrace(t *testing.T) {
	t.Parallel()
	g := &graces{at: map[string]time.Time{"acme 2027-01": capNow.AddDate(0, 0, -7).Add(-time.Second)}}
	if s := stateAt(t, 400, g, capNow); !s.Slowed {
		t.Fatalf("7 days and a second after the grace started: %+v; want slowed", s)
	}
}

func TestStateNewMonth(t *testing.T) {
	t.Parallel()
	g := &graces{at: map[string]time.Time{"acme 2026-12": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}}
	feb := time.Date(2027, 2, 1, 0, 0, 1, 0, time.UTC)
	if s := stateAt(t, 0, g, feb); s.Slowed || s.Near || !s.GraceUntil.IsZero() {
		t.Fatalf("a new month after last month's grace: %+v", s)
	}
}

func TestStateUnread(t *testing.T) {
	t.Parallel()
	bad := &monthCount{err: errors.New("database away")}
	s := capped3.StateOf(context.Background(), "acme", capNow, bad.read, (&graces{}).start, nil)
	if !s.Unread || !s.Slowed {
		t.Fatalf("count unread: %+v; want the Low pace (fail closed), never more", s)
	}
	s = capped3.StateOf(context.Background(), "acme", capNow, nil, nil, nil)
	if !s.Unread || !s.Slowed {
		t.Fatalf("no counter: %+v", s)
	}
	g := &graces{err: errors.New("database away")}
	if s := stateAt(t, 300, g, capNow); !s.Unread || !s.Slowed {
		t.Fatalf("grace unread at the cap: %+v", s)
	}
}

func TestStateNoCap(t *testing.T) {
	t.Parallel()
	count := &monthCount{}
	if s := Default().StateOf(context.Background(), "acme", capNow, count.read, nil, nil); s != (CapState{}) || count.asked != 0 {
		t.Fatalf("no cap: %+v, read %d", s, count.asked)
	}
	if s := capped3.StateOf(context.Background(), "home", capNow, count.read, nil, nil); s != (CapState{}) || count.asked != 0 {
		t.Fatalf("unlimited in the server file: %+v, read %d", s, count.asked)
	}
}

func TestStatePlan(t *testing.T) {
	t.Parallel()
	count := &monthCount{n: map[string]int{"acme 2027-01": 500}}
	pro := func(context.Context, string) (plans.Plan, bool, error) {
		return plans.Plan{Name: "Pro", MergesPerMonth: 3000}, true, nil
	}
	if s := capped3.StateOf(context.Background(), "acme", capNow, count.read, (&graces{}).start, pro); s.Cap != 3000 || s.Near || s.Slowed {
		t.Fatalf("Pro at 500: %+v", s)
	}
	// A downgrade while over the new cap starts the grace at once.
	free := func(context.Context, string) (plans.Plan, bool, error) {
		return plans.Plan{Name: "Free", MergesPerMonth: 300}, true, nil
	}
	if s := capped3.StateOf(context.Background(), "acme", capNow, count.read, (&graces{}).start, free); s.Slowed || !s.GraceUntil.Equal(capNow.AddDate(0, 0, 7)) {
		t.Fatalf("downgraded to 300 at 500: %+v; want a grace from now", s)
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

// A plan that can't be read slows the org like an unread count, and
// starts no grace (a Team org mustn't use up its month's grace on a read
// error).
func TestStatePlanUnreadStartsNoGrace(t *testing.T) {
	t.Parallel()
	count := &monthCount{n: map[string]int{"acme 2027-01": 5000}}
	g := &graces{}
	broken := func(context.Context, string) (plans.Plan, bool, error) {
		return plans.Plan{}, false, errors.New("away")
	}
	s := capped3.StateOf(context.Background(), "acme", capNow, count.read, g.start, broken)
	if !s.Unread || !s.Slowed || g.asked != 0 {
		t.Fatalf("plan unread: %+v, grace asked %d; want unread, slowed, no grace started", s, g.asked)
	}
}

func TestUnlimited(t *testing.T) {
	t.Parallel()
	if !capped3.Unlimited("HOME") || capped3.Unlimited("acme") {
		t.Fatal("Unlimited: want home only")
	}
}
