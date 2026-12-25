package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/store"
	mpusage "github.com/mergepace/mergepace/internal/usage"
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

type tierSaver struct{ got []string }

func (s *tierSaver) NoteTierRead(_ context.Context, repo, startID, tier, model string, _ time.Time) (bool, error) {
	s.got = append(s.got, repo+" "+startID+" "+tier+" "+model)
	return true, nil
}

// A new usage report saves the size its model says for its start's
// connection, read by the registered agent adapters (#21).
func TestNoteTierRead(t *testing.T) {
	t.Parallel()
	s := &tierSaver{}
	r := mpusage.Report{Repo: "acme/app", StartID: "s-aaaa000001", Models: []mpusage.ModelTokens{{Model: "claude-opus-4-1"}}}
	noteTierRead(context.Background(), s, r, time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC), slog.New(slog.DiscardHandler))
	if len(s.got) != 1 || s.got[0] != "acme/app s-aaaa000001 strong claude-opus-4-1" {
		t.Fatalf("saved %q", s.got)
	}
}
