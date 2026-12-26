package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// Every alert closes when its problem ends, and stays open while that
// can't be told (#476).
func TestOver(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	merged := Facts{Ended: map[int]time.Time{230: ago(time.Hour)}}
	for name, tc := range map[string]struct {
		it   Item
		f    Facts
		want bool
	}{
		"paused, resumed since":        {Item{Kind: KindPaused}, Facts{Paused: No}, true},
		"still paused":                 {Item{Kind: KindPaused}, Facts{Paused: Yes}, false},
		"pause not known":              {Item{Kind: KindPaused}, Facts{}, false},
		"deployed since":               {Item{Kind: KindDeployMissing, At: ago(2 * time.Hour)}, Facts{Deployed: ago(time.Hour)}, true},
		"last deploy was before it":    {Item{Kind: KindDeployMissing, At: ago(time.Hour)}, Facts{Deployed: ago(2 * time.Hour)}, false},
		"no deploy for a week":         {Item{Kind: KindDeployMissing, At: ago(time.Hour)}, Facts{Deployed: ago(8 * 24 * time.Hour), Deploys: No}, true},
		"deploys still follow":         {Item{Kind: KindDeployMissing, At: ago(time.Hour)}, Facts{Deployed: ago(2 * time.Hour), Deploys: Yes}, false},
		"deploy not known":             {Item{Kind: KindDeployMissing, At: ago(time.Hour)}, Facts{}, false},
		"CI starts again":              {Item{Kind: KindCINotStarted}, Facts{CIBlocked: No}, true},
		"CI not known":                 {Item{Kind: KindCINotStarted}, Facts{}, false},
		"yesterday's budget":           {Item{Kind: KindBudgetUsedUp, At: ago(24 * time.Hour)}, Facts{}, true},
		"today's budget":               {Item{Kind: KindBudgetNear, At: ago(23 * time.Hour)}, Facts{}, false},
		"tests failed, then merged":    {Item{Kind: KindCIRed, PR: 230, At: ago(2 * time.Hour)}, merged, true},
		"stuck, then merged":           {Item{Kind: KindStuck, PR: 230, At: ago(2 * time.Hour)}, merged, true},
		"changes asked, then merged":   {Item{Kind: KindChangesAsked, PR: 230, At: ago(2 * time.Hour)}, merged, true},
		"stuck on another":             {Item{Kind: KindStuck, PR: 231, At: ago(2 * time.Hour)}, merged, false},
		"stuck with no pull request":   {Item{Kind: KindStuck, At: ago(2 * time.Hour)}, merged, false},
		"a security finding stays":     {Item{Kind: KindSecurity, At: ago(48 * time.Hour)}, merged, false},
		"a looser change isn't over":   {Item{Kind: KindSettingsLooser, At: ago(48 * time.Hour)}, merged, false},
		"failed after it was reopened": {Item{Kind: KindCIRed, PR: 230, At: now}, merged, false},
	} {
		tc.it.Repo = "acme/app"
		if got := Over([]Item{tc.it}, now, func(string) Facts { return tc.f }); got[0] != tc.want {
			t.Errorf("%s: over %v, want %v", name, got[0], tc.want)
		}
	}
}

// Paused, resumed, paused again: only the newest pause is open, each
// repository on its own.
func TestOverOlderOfTheSameKind(t *testing.T) {
	t.Parallel()
	items := []Item{{Repo: "acme/app", Kind: KindPaused}, {Repo: "Acme/App", Kind: KindPaused}, {Repo: "acme/web", Kind: KindPaused}}
	asked := 0
	got := Over(items, time.Now(), func(string) Facts { asked++; return Facts{Paused: Yes} })
	if got[0] || !got[1] || got[2] {
		t.Errorf("over %v, want only the second", got)
	}
	if asked != 2 {
		t.Errorf("read the facts %d times for 2 repositories", asked)
	}
}

// The limit was raised after it was used up: the newer alert says how much of
// the new limit is used, and the older one is no longer true.
func TestOverBudgetRaised(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	items := []Item{{Repo: "acme/app", Kind: KindBudgetNear, At: now.Add(-time.Hour)}, {Repo: "acme/app", Kind: KindBudgetUsedUp, At: now.Add(-7 * time.Hour)},
		{Repo: "acme/web", Kind: KindBudgetUsedUp, At: now.Add(-7 * time.Hour)}}
	if got := Over(items, now, func(string) Facts { return Facts{} }); got[0] || !got[1] || got[2] {
		t.Errorf("over %v, want only the second", got)
	}
}

func TestEndedPulls(t *testing.T) {
	t.Parallel()
	at := func(m int) time.Time { return time.Date(2026, 12, 23, 12, m, 0, 0, time.UTC) }
	got := EndedPulls([]events.Event{
		{Kind: events.PRMerged, PR: 1, At: at(5)},
		{Kind: events.PRReopened, PR: 2, At: at(9)}, {Kind: events.PRClosed, PR: 2, At: at(5)},
		{Kind: events.PRClosed, PR: 3, At: at(5)}, {Kind: events.PRReopened, PR: 3, At: at(4)},
		{Kind: events.PROpened, PR: 4, At: at(5)},
	})
	if len(got) != 2 || !got[1].Equal(at(5)) || !got[3].Equal(at(5)) {
		t.Fatalf("got %v, want 1 and 3", got)
	}
}

// Your own "Looser:" change never asks you; another admin's does.
func TestOwnLooser(t *testing.T) {
	t.Parallel()
	d, ok := SettingsLooser("acme/app", "Octo", "Agent starts a day", "Agent starts a day: 24 → 1,000", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), Links{})
	if !ok {
		t.Fatal("no draft")
	}
	for login, want := range map[string]bool{"octo": true, "Octo": true, "oct": false, "dev": false, "": false} {
		if got := OwnLooser(d.Item, login); got != want {
			t.Errorf("%q: %v, want %v", login, got, want)
		}
	}
	if other := (Item{Kind: KindPaused, Text: d.Text}); OwnLooser(other, "octo") {
		t.Error("another kind of alert counts as a looser change")
	}
}

// Each wording of the notice counts, those saved before it changed
// included. A login too long to be shown whole never matches: it could be
// another admin's, whose notice must keep asking.
func TestOwnLooserWordings(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	const change = "Agent starts a day: 24 → 1,000"
	short, _ := SettingsLooser("acme/app", "octo", "Agent starts a day", change, at, Links{})
	noRoom, _ := SettingsLooser("acme/"+strings.Repeat("a", 45), "octo", "Agent starts a day", change, at, Links{})
	cut, _ := SettingsLooser("acme/app", strings.Repeat("o", 30), "Agent starts a day", change, at, Links{})
	saved := Item{Repo: "acme/app", Kind: KindSettingsLooser, At: at, Text: "Looser: octo " + change + " (1 Dec 09:00 UTC)."}
	for _, tc := range []struct {
		name, login string
		it          Item
		want        bool
	}{
		{"change named", "octo", short.Item, true},
		{"no room for the change", "octo", noRoom.Item, true},
		{"saved before", "octo", saved, true},
		{"saved before, another admin", "oct", saved, false},
		{"login cut in the text", strings.Repeat("o", 30), cut.Item, false},
		{"another login with the same start", strings.Repeat("o", 19), cut.Item, false},
	} {
		if got := OwnLooser(tc.it, tc.login); got != tc.want {
			t.Errorf("%s: %v, want %v (%q)", tc.name, got, tc.want, tc.it.Text)
		}
	}
}

// HideKept shows one notice for each setting and person who changed it: the
// newest of each. One person's change never stands in for another's.
func TestHideKeptByWhoChangedIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var items []Item // newest first
	for i, who := range []string{"bo", "Ann", "ann", "bo"} {
		d, ok := SettingsLooser("acme/app", who, "Agent starts a day", "Agent starts a day: 1 → 2", at.Add(-time.Duration(i)*time.Minute), Links{})
		if !ok {
			t.Fatal("no draft")
		}
		items = append(items, d.Item)
	}
	if got := HideKept(items); len(got) != 2 || got[0].Key != items[0].Key || got[1].Key != items[1].Key {
		t.Errorf("shown %+v, want the newest of each person", got)
	}
}
