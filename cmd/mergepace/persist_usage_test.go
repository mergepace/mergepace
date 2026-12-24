package main

import (
	"testing"

	"github.com/mergepace/mergepace/internal/store"
)

// Agents are told which shared budget holds them without amounts: a
// workspace budget (#805) by its kind, never another level's name.
func TestBudgetOf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		l    store.BudgetLevel
		want string
	}{
		{store.BudgetLevel{Kind: store.BudgetRepo, Key: "github.com:7"}, ""},
		{store.BudgetLevel{Kind: store.BudgetOrg, Key: "github.com:1"}, "organization github.com:1"},
		{store.BudgetLevel{Kind: store.BudgetShared, Key: "0192f0a0-0000-7000-8000-000000000001"}, "a shared budget of this repository's workspace"},
		{store.BudgetLevel{Kind: store.BudgetServer}, "this Mergepace server"},
	} {
		if got := budgetOf(c.l); got != c.want {
			t.Errorf("%s: %q; want %q", c.l.Kind, got, c.want)
		}
	}
}
