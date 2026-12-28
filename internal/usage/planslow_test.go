package usage

import (
	"testing"
	"time"
)

func TestPlanSlowHoldsNew(t *testing.T) {
	t.Parallel()
	soon := budgetNow.Add(time.Hour)
	for _, c := range []struct {
		name    string
		slow    PlanSlow
		big     bool
		percent int
	}{
		{"nothing nearly used", PlanSlow{}, true, 0},
		{"80% holds a big task", PlanSlow{Big: soon}, true, SlowPercent},
		{"80% leaves the others", PlanSlow{Big: soon}, false, 0},
		{"90% holds every new task", PlanSlow{Big: soon, New: soon}, false, FinishPercent},
		{"a window that reset holds nothing", PlanSlow{Big: budgetNow, New: budgetNow}, true, 0},
	} {
		until, percent, held := c.slow.HoldsNew(c.big, budgetNow)
		if percent != c.percent || held != (c.percent > 0) || held && !until.Equal(soon) {
			t.Errorf("%s: %v %d %v", c.name, until, percent, held)
		}
	}
}

// The limit is learned from the tokens used before earlier stops: 80% and 90%
// of the middle one, each run counted once, for the account that stopped.
func TestLearnedSlowFor(t *testing.T) {
	t.Parallel()
	read := func(run, login string, ago time.Duration, total float64) Reading {
		return Reading{Run: run, Login: login, At: budgetNow.Add(-ago), Total: total}
	}
	first := budgetNow.Add(-2 * time.Hour).Add(5 * time.Hour)
	for _, c := range []struct {
		name     string
		learned  Learned
		list     []Reading
		big, new bool
	}{
		{"below 80%", Learned{Login: "octo", Limits: []float64{1000}}, []Reading{read("a", "octo", 2*time.Hour, 790)}, false, false},
		{"from 80%", Learned{Login: "octo", Limits: []float64{1000}}, []Reading{read("a", "Octo", 2*time.Hour, 500), read("b", "octo", time.Hour, 300)}, true, false},
		{"from 90%", Learned{Login: "octo", Limits: []float64{1000}}, []Reading{read("a", "octo", 2*time.Hour, 900)}, true, true},
		{"a run counts once", Learned{Login: "octo", Limits: []float64{1000}}, []Reading{read("a", "octo", 2*time.Hour, 400), read("a", "octo", time.Hour, 700)}, false, false},
		{"another account's runs", Learned{Login: "octo", Limits: []float64{1000}}, []Reading{read("a", "lead", 2*time.Hour, 990)}, false, false},
		{"older than the window", Learned{Login: "octo", Limits: []float64{1000}}, []Reading{read("a", "octo", 6*time.Hour, 990)}, false, false},
		{"used before the reset", Learned{Login: "octo", Limits: []float64{1000}, ResetAt: budgetNow.Add(-time.Hour)}, []Reading{read("a", "octo", 2*time.Hour, 990)}, false, false},
		{"the middle of three stops", Learned{Login: "octo", Limits: []float64{5000, 100, 1000}}, []Reading{read("a", "octo", 2*time.Hour, 850)}, true, false},
		{"nothing used before any stop", Learned{Login: "octo", Limits: []float64{0}}, []Reading{read("a", "octo", 2*time.Hour, 990)}, false, false},
	} {
		got := c.learned.SlowFor(c.list, budgetNow)
		var want PlanSlow
		if c.big {
			want.Big = first
		}
		if c.new {
			want.New = first
		}
		if got != want {
			t.Errorf("%s: %+v, want %+v", c.name, got, want)
		}
	}
	if got := (PlanSlow{Big: budgetNow}).Later(PlanSlow{Big: first, New: budgetNow}); got != (PlanSlow{Big: first, New: budgetNow}) {
		t.Errorf("the later of two: %+v", got)
	}
}
