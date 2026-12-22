package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/helperuse"
)

func helperSetting(n int) helperuse.Suggestion {
	return helperuse.Suggestion{Repo: "Acme/App", Use: helperuse.TokenReport, Change: helperuse.Change{
		Kind: helperuse.KindSetting, Setting: "pace.max_agents", Value: float64(n),
		Numbers: []helperuse.Number{{Label: "runs that did nothing", Value: 7}},
	}}
}

// #274: a suggestion is kept waiting whatever state it is sent with, reads
// back with its change and numbers, is decided once and only by a person,
// and only in its own repository.
func TestHelperSuggestions(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	in := helperSetting(3)
	in.State = helperuse.StateApplied // Mergepace never saves one applied
	s, err := db.SaveHelperSuggestion(ctx, in, now)
	if err != nil || s.ID == 0 || s.State != helperuse.StateWaiting || s.Repo != "acme/app" || s.DecidedBy != "" {
		t.Fatalf("save: %v %+v", err, s)
	}
	list, err := db.HelperSuggestions(ctx, "ACME/app", helperuse.TokenReport, helperuse.StateWaiting, 10)
	if err != nil || len(list) != 1 || list[0].Change.Setting != "pace.max_agents" || list[0].Change.Value != float64(3) ||
		len(list[0].Change.Numbers) != 1 || list[0].Change.Numbers[0].Value != 7 || !list[0].Made.Equal(now) {
		t.Fatalf("list: %v %+v", err, list)
	}
	if other, _ := db.HelperSuggestions(ctx, "acme/app", helperuse.PromptSuggestions, helperuse.StateWaiting, 10); len(other) != 0 {
		t.Fatalf("another use lists it: %+v", other)
	}

	for _, by := range []string{"", "Mergepace", "bot[bot]"} {
		if _, err := db.DecideHelperSuggestion(ctx, "acme/app", s.ID, helperuse.StateApplied, by, now); !errors.Is(err, helperuse.ErrNotAPerson) {
			t.Fatalf("decided by %q: %v", by, err)
		}
	}
	if _, err := db.DecideHelperSuggestion(ctx, "acme/app", s.ID, helperuse.StateWaiting, "octo", now); err == nil {
		t.Fatal("decided back to waiting")
	}
	if _, err := db.DecideHelperSuggestion(ctx, "acme/web", s.ID, helperuse.StateApplied, "octo", now); !errors.Is(err, helperuse.ErrDecided) {
		t.Fatalf("decided from another repository: %v", err)
	}
	got, err := db.DecideHelperSuggestion(ctx, "Acme/App", s.ID, helperuse.StateApplied, "octo", now.Add(time.Minute))
	if err != nil || got.State != helperuse.StateApplied || got.DecidedBy != "octo" || !got.DecidedAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("apply: %v %+v", err, got)
	}
	if _, err := db.DecideHelperSuggestion(ctx, "acme/app", s.ID, helperuse.StateSkipped, "octo", now); !errors.Is(err, helperuse.ErrDecided) {
		t.Fatalf("decided twice: %v", err)
	}
	if applied, _ := db.HelperSuggestions(ctx, "acme/app", helperuse.TokenReport, helperuse.StateApplied, 10); len(applied) != 1 {
		t.Fatalf("applied: %+v", applied)
	}
}

// #274: bounded: past MaxWaiting the oldest waiting drop, and applied or
// skipped rows older than KeepDecided go as new ones are saved.
func TestHelperSuggestionsBounded(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	old, err := db.SaveHelperSuggestion(ctx, helperSetting(0), now.Add(-helperuse.KeepDecided-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DecideHelperSuggestion(ctx, "acme/app", old.ID, helperuse.StateSkipped, "octo", now.Add(-helperuse.KeepDecided-time.Hour)); err != nil {
		t.Fatal(err)
	}
	recent, _ := db.SaveHelperSuggestion(ctx, helperSetting(0), now.Add(-time.Hour))
	if _, err := db.DecideHelperSuggestion(ctx, "acme/app", recent.ID, helperuse.StateSkipped, "octo", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= helperuse.MaxWaiting+2; i++ {
		if _, err := db.SaveHelperSuggestion(ctx, helperSetting(i), now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	waiting, err := db.HelperSuggestions(ctx, "acme/app", helperuse.TokenReport, helperuse.StateWaiting, 100)
	if err != nil || len(waiting) != helperuse.MaxWaiting {
		t.Fatalf("waiting: %v, %d kept", err, len(waiting))
	}
	if first, last := waiting[0].Change.Value, waiting[len(waiting)-1].Change.Value; first != float64(helperuse.MaxWaiting+2) || last != float64(3) {
		t.Fatalf("kept %v to %v, want the newest", first, last)
	}
	skipped, _ := db.HelperSuggestions(ctx, "acme/app", helperuse.TokenReport, helperuse.StateSkipped, 100)
	if len(skipped) != 1 || skipped[0].ID != recent.ID {
		t.Fatalf("skipped kept: %+v, want only the recent one", skipped)
	}
	// A use made once per pull request keeps more, and all of them are read back.
	for i := 1; i <= helperuse.MaxWaitingEach+2; i++ {
		sum := helperuse.Suggestion{Repo: "acme/app", Use: helperuse.ApproverSummary, State: helperuse.StateWaiting, Made: now,
			Change: helperuse.Change{Kind: helperuse.KindSummary, Target: fmt.Sprintf("#%d", i), Lines: []string{"Small change."}}}
		if _, err := db.SaveHelperSuggestion(ctx, sum, now); err != nil {
			t.Fatal(err)
		}
	}
	if sums, err := db.HelperSuggestions(ctx, "acme/app", helperuse.ApproverSummary, helperuse.StateWaiting, helperuse.MaxWaitingEach); err != nil || len(sums) != helperuse.MaxWaitingEach {
		t.Fatalf("summaries: %v, %d kept", err, len(sums))
	}
	// Too long to keep.
	big := helperSetting(1)
	big.Change.Value = fmt.Sprintf("%070000d", 1)
	if _, err := db.SaveHelperSuggestion(ctx, big, now); !errors.Is(err, ErrHelperChangeTooLong) {
		t.Fatalf("too long: %v", err)
	}
}

// #274: a weekly use's last run is saved per repository and use, moves
// only forwards, and survives as a row of its own.
func TestHelperRuns(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	if _, found, err := db.LastHelperRun(ctx, "acme/app", helperuse.TokenReport); err != nil || found {
		t.Fatalf("never ran: found=%v err=%v", found, err)
	}
	if err := db.MarkHelperRun(ctx, "Acme/App", helperuse.TokenReport, now); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkHelperRun(ctx, "acme/app", helperuse.TokenReport, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if at, found, err := db.LastHelperRun(ctx, "ACME/app", helperuse.TokenReport); err != nil || !found || !at.Equal(now) {
		t.Fatalf("last run: %v %v %v, want %v", at, found, err, now)
	}
	if err := db.MarkHelperRun(ctx, "acme/app", helperuse.TokenReport, now.Add(helperuse.Week)); err != nil {
		t.Fatal(err)
	}
	if at, _, _ := db.LastHelperRun(ctx, "acme/app", helperuse.TokenReport); !at.Equal(now.Add(helperuse.Week)) {
		t.Fatalf("a later run: %v", at)
	}
	for _, other := range []struct {
		repo string
		use  helperuse.Use
	}{{"acme/web", helperuse.TokenReport}, {"acme/app", helperuse.PromptSuggestions}} {
		if _, found, _ := db.LastHelperRun(ctx, other.repo, other.use); found {
			t.Errorf("%s %s: found another's run", other.repo, other.use)
		}
	}
	if err := db.MarkHelperRun(ctx, "acme/app", "reviews", now); err == nil {
		t.Fatal("an unknown use's run saved")
	}
	// Runs aren't suggestions.
	for _, st := range []helperuse.State{helperuse.StateWaiting, helperuse.StateApplied, helperuse.StateSkipped} {
		if l, _ := db.HelperSuggestions(ctx, "acme/app", helperuse.TokenReport, st, 10); len(l) != 0 {
			t.Fatalf("%s lists a run: %+v", st, l)
		}
	}
}
