package plans

import (
	"reflect"
	"testing"
)

var (
	free = Plan{Name: "Free", MergesPerMonth: 300}
	pro  = Plan{Name: "Pro", MergesPerMonth: 3000, Paid: true}
	team = Plan{Name: "Team", Paid: true} // no cap
)

// The workspace keeps the highest plan of its accounts; two paid plans
// follow the kept one, whatever the other changes to; when the kept one
// ends, the other paid one takes over; with no plan at all, none.
func TestKeep(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		accounts []Account
		kept     string
		want     string
		ok       bool
	}{
		{"none", nil, "", "", false},
		{"one paid, one free", []Account{{"a", free}, {"b", pro}}, "", "b", true},
		{"one paid, one free, the free kept before", []Account{{"a", free}, {"b", pro}}, "a", "b", true},
		{"two paid: no cap is the highest", []Account{{"a", pro}, {"b", team}}, "", "b", true},
		{"two paid: the kept one stays", []Account{{"a", pro}, {"b", team}}, "a", "a", true},
		{"the kept one ends, the other is paid", []Account{{"a", free}, {"b", pro}}, "a", "b", true},
		{"the kept one is gone from the workspace", []Account{{"b", pro}}, "a", "b", true},
		{"an ended plan with no cap stays below a paid one", []Account{{"a", Plan{Name: "Ended"}}, {"b", pro}}, "", "b", true},
		{"same plans: by name", []Account{{"b", free}, {"a", free}}, "", "a", true},
	} {
		got, ok := Keep(c.accounts, c.kept)
		if ok != c.ok || got.Org != c.want {
			t.Errorf("%s: Keep = %q, %v; want %q, %v", c.name, got.Org, ok, c.want, c.ok)
		}
	}
}

// A bigger cap gets a fresh grace; a renewal, a smaller cap or an end
// doesn't.
func TestBigger(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		now, old Plan
		had      bool
		want     bool
	}{
		{"first plan", free, Plan{}, false, true},
		{"bigger cap", pro, free, true, true},
		{"no cap after a cap", team, pro, true, true},
		{"renewal", pro, pro, true, false},
		{"smaller cap", free, pro, true, false},
		{"from no cap", free, team, true, false},
	} {
		if got := Bigger(c.now, c.old, c.had); got != c.want {
			t.Errorf("%s: Bigger = %v, want %v", c.name, got, c.want)
		}
	}
}

// StandingOf names the plan in use and whose it is, the account's own
// plan, and the other accounts that pay too.
func TestStandingOf(t *testing.T) {
	t.Parallel()
	accounts := []Account{{"a", pro}, {"c", team}, {"b", free}}
	got := StandingOf("b", accounts, "a")
	want := Standing{Plan: pro, Has: true, From: "a", Own: free, OwnHas: true, AlsoPaid: []string{"c"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("StandingOf = %+v\nwant %+v", got, want)
	}
	if got := StandingOf("x", nil, ""); got.Has || got.OwnHas || got.From != "" || got.AlsoPaid != nil {
		t.Fatalf("StandingOf with no plans = %+v; want none", got)
	}
}
