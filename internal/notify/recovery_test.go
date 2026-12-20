package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Recovery's notice goes to the repository's admins, in Mergepace's own
// words (the stuck refs and what Mergepace did), and leads to the
// repository's page, where the Needs-you item shows the helper's cause.
func TestRecoveryDraft(t *testing.T) {
	t.Parallel()
	d, ok := Recovery("acme/app", "main_red@main,w:behind_main@PR #12", []string{"main", "PR #12"}, "brought PR #12 up to date with its base branch", t0, links)
	if !ok || d.To != Admins || d.Kind != KindRecovery || d.Link != "/r/acme/app" || !d.Happened.Equal(t0) {
		t.Fatalf("draft = %+v, %v", d, ok)
	}
	want := "Work is stuck in acme/app (main, PR #12). Mergepace brought PR #12 up to date with its base branch. Open Mergepace to see why."
	if d.Text != want {
		t.Errorf("text %q, want %q", d.Text, want)
	}
	// Nothing done: it only says what is stuck.
	told, _ := Recovery("acme/app", "main_red@main", []string{"main"}, "", t0, links)
	if told.Text != "Work is stuck in acme/app (main). Open Mergepace to see why." {
		t.Errorf("told: %q", told.Text)
	}
	// One notice per set of stuck things: the same set has the same key,
	// another set (in any case) another.
	if again, _ := Recovery("ACME/app", "main_red@main,w:behind_main@PR #12", nil, "", t0.Add(time.Hour), links); again.Key != d.Key {
		t.Errorf("same set, keys %q and %q", again.Key, d.Key)
	}
	if other, _ := Recovery("acme/app", "main_red@main", nil, "", t0, links); other.Key == d.Key {
		t.Error("another set had the same key")
	}
	if strings.Contains(d.Key, " ") || len(d.Key) > 60 {
		t.Errorf("key %q", d.Key)
	}
	// Many refs: the first few, then how many more.
	many, _ := Recovery("acme/app", "k", []string{"PR #1", "PR #2", "PR #3", "PR #4", "PR #5", "PR #6", "PR #7"}, "", t0, links)
	if !strings.Contains(many.Text, "(PR #1, PR #2, PR #3, PR #4, PR #5 and 2 more)") {
		t.Errorf("many: %q", many.Text)
	}
	for _, bad := range []struct{ repo, key string }{{"", "k"}, {"acme/app", ""}} {
		if _, ok := Recovery(bad.repo, bad.key, nil, "", t0, links); ok {
			t.Errorf("a draft for %+v", bad)
		}
	}
	if _, ok := Recovery("acme/app", "k", nil, "", time.Time{}, links); ok {
		t.Error("a draft with no time")
	}
}

// Recovery's notices are kept while away (a stuck team is urgent) and
// given once per admin, however many server copies deliver it.
func TestRecoveryDeliveredOnceWhileAway(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := adminAndWriter(t)
	r := Recipients{Away: func(string) Away { return Away{On: true} }}
	d, _ := Recovery("acme/app", "main_red@main", []string{"main"}, "", t0, links)
	for i, want := range []int{1, 0} {
		if n, err := Deliver(ctx, st, d, r, t0.Add(time.Duration(i)*time.Minute)); err != nil || n != want {
			t.Errorf("copy %d: delivered %d (%v), want %d", i+1, n, err, want)
		}
	}
	if items, _ := st.Items(ctx, 2, t0.Add(-time.Hour), 10); len(items) != 0 {
		t.Errorf("a writer got it: %+v", items)
	}
}

// Recovery notices that arrive within RecoveryFoldFor of each other show as
// one line, the newest, naming every repository; one further apart stays
// its own line.
func TestFoldRecovery(t *testing.T) {
	t.Parallel()
	item := func(repo string, at time.Time, isNew bool) Item {
		d, _ := Recovery(repo, "main_red@main", []string{"main"}, "", at, links)
		d.At, d.New = at, isNew
		return d.Item
	}
	items := []Item{ // newest first
		item("acme/web", t0.Add(30*time.Minute), false),
		{Repo: "acme/app", Kind: KindMerged, Text: "merged", At: t0.Add(25 * time.Minute)},
		item("acme/api", t0.Add(22*time.Minute), true),
		item("acme/app", t0.Add(21*time.Minute), false),
		item("acme/old", t0, false),
	}
	got := Fold(items)
	if len(got) != 3 {
		t.Fatalf("folded to %d lines: %+v", len(got), got)
	}
	if want := "Work is stuck in 3 repositories: acme/web, acme/api, acme/app. Open Mergepace to see why."; got[0].Text != want || got[0].Repo != "acme/web" || !got[0].New {
		t.Errorf("folded line %+v, want text %q and New", got[0], want)
	}
	if got[1].Kind != KindMerged || got[2].Repo != "acme/old" || got[2].Text != items[4].Text {
		t.Errorf("the rest: %+v", got[1:])
	}
	// Alone, a notice keeps its own words.
	if one := Fold(items[4:]); len(one) != 1 || one[0].Text != items[4].Text {
		t.Errorf("alone: %+v", one)
	}
}

// adminAndWriter is a store where acme/app was seen an hour before t0 by
// its admin (person 1) and a writer (person 2).
func adminAndWriter(t *testing.T) *Memory {
	t.Helper()
	st := NewMemory()
	for _, v := range []Viewer{
		{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: t0.Add(-time.Hour)},
		{Person: 2, Login: "dev", Repo: "acme/app", Access: "write", Seen: t0.Add(-time.Hour)},
	} {
		if err := st.SeeRepo(context.Background(), v); err != nil {
			t.Fatal(err)
		}
	}
	return st
}
