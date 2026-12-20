package notify

import (
	"context"
	"testing"
	"time"
)

// While away, only the urgent kinds are kept: main red (and its fix line),
// CI not starting, security findings, recovery's notices (a stuck team is
// urgent), stop-all (everything paused) unless
// the pause is away mode's own, and the notices that always go out. Every
// other kind is held. Not away, everything goes out.
func TestAwayKeeps(t *testing.T) {
	t.Parallel()
	away := Away{On: true}
	kept := []string{KindMainRed, KindMainGreen, KindCINotStarted, KindSecurity, KindPaused, KindSettingsLooser, KindAwayBack, KindRecovery}
	held := []string{KindMerged, KindClosed, KindChangesAsked, KindCIRed, KindStuck, KindCINotRun, KindOtherCheckFailed,
		KindLauncherBroken, KindLauncherFixed, KindDeployMissing, KindAgentMerged, KindSuggestionApplied, KindBudgetNear, KindBudgetUsedUp, KindLimitHeld, "a_kind_added_later"}
	for _, k := range kept {
		if !AwayKeeps(k, away) {
			t.Errorf("%s held while away", k)
		}
	}
	for _, k := range held {
		if AwayKeeps(k, away) {
			t.Errorf("%s kept while away", k)
		}
		if !AwayKeeps(k, Away{}) {
			t.Errorf("%s held while not away", k)
		}
	}
	// The pause away mode chose is a hold a person chose: it never
	// notifies.
	if AwayKeeps(KindPaused, Away{On: true, Paused: true}) {
		t.Error("away mode's own pause notified")
	}
}

// Deliver gives a kept kind to its people while away and holds the rest
// (one test per kind kept, and one held); a merge held still ends its
// follows.
func TestDeliverWhileAway(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := NewMemory()
	if err := st.SeeRepo(ctx, Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: t0.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddFollow(ctx, Follow{Person: 1, Login: "octo", Repo: "acme/app", PR: 7, Since: t0.Add(-time.Hour), Ends: t0.Add(FollowFor)}, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if fs, _ := st.Followers(ctx, "acme/app", 7, t0); len(fs) != 1 {
		t.Fatalf("followers before: %+v", fs)
	}
	r := Recipients{Away: func(repo string) Away { return Away{On: repo == "acme/app"} }}
	for i, d := range []Draft{
		{To: Writers, Item: Item{Repo: "acme/app", Kind: KindMainRed, Key: "main_red:1", Text: "red"}},
		{To: Writers, Item: Item{Repo: "acme/app", Kind: KindCINotStarted, Key: "ci:1", Text: "ci"}},
		{To: Admins, Item: Item{Repo: "acme/app", Kind: KindSecurity, Key: "sec:1", Text: "sec"}},
		{To: Writers, Item: Item{Repo: "acme/app", Kind: KindPaused, Key: "paused:1", Text: "paused"}},
	} {
		if n, err := Deliver(ctx, st, d, r, t0.Add(time.Duration(i)*time.Second)); err != nil || n != 1 {
			t.Errorf("%s: delivered %d (%v), want 1", d.Kind, n, err)
		}
	}
	for _, d := range []Draft{
		{To: Admins, Item: Item{Repo: "acme/app", Kind: KindLimitHeld, Key: "limit:1", Text: "limit"}},
		{To: Followers, Ends: true, Item: Item{Repo: "acme/app", PR: 7, Kind: KindMerged, Key: "pr_merged:7", Text: "merged"}},
	} {
		if n, err := Deliver(ctx, st, d, r, t0.Add(time.Minute)); err != nil || n != 0 {
			t.Errorf("%s: delivered %d (%v), want held", d.Kind, n, err)
		}
	}
	if fs, _ := st.Followers(ctx, "acme/app", 7, t0.Add(time.Minute)); len(fs) != 0 {
		t.Errorf("a held merge kept its follows: %+v", fs)
	}
	// Away mode's own pause is held.
	own := Recipients{Away: func(string) Away { return Away{On: true, Paused: true} }}
	if n, _ := Deliver(ctx, st, Draft{To: Writers, Item: Item{Repo: "acme/app", Kind: KindPaused, Key: "paused:2"}}, own, t0.Add(time.Minute)); n != 0 {
		t.Error("away mode's own pause was delivered")
	}
	// Another repository isn't away.
	if err := st.SeeRepo(ctx, Viewer{Person: 1, Login: "octo", Repo: "acme/web", Access: "admin", Seen: t0.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if n, _ := Deliver(ctx, st, Draft{To: Admins, Item: Item{Repo: "acme/web", Kind: KindLimitHeld, Key: "limit:1"}}, r, t0.Add(time.Minute)); n != 1 {
		t.Error("a repository not away was held")
	}
}

// When away mode ends with a stricter choice still on, admins get one
// "You're back. Looser: …" notice, once however many server copies deliver
// it; none while away, with nothing looser, or long after.
func TestAwayBackOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := NewMemory()
	for _, v := range []Viewer{
		{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: t0.Add(-time.Hour)},
		{Person: 2, Login: "dev", Repo: "acme/app", Access: "write", Seen: t0.Add(-time.Hour)},
	} {
		if err := st.SeeRepo(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	until := t0
	lines := []string{"resume new work", "agents merge again"}
	if _, ok := AwayBack("acme/app", until, lines, until.Add(-time.Second), links); ok {
		t.Error("a notice while still away")
	}
	if _, ok := AwayBack("acme/app", until, nil, until.Add(time.Hour), links); ok {
		t.Error("a notice with nothing looser")
	}
	if _, ok := AwayBack("acme/app", until, lines, until.Add(AwayBackFor), links); ok {
		t.Error("a notice long after")
	}
	d, ok := AwayBack("acme/app", until, lines, until.Add(time.Minute), links)
	if !ok || d.To != Admins || d.Kind != KindAwayBack || d.Link != "/r/acme/app" {
		t.Fatalf("draft = %+v, %v", d, ok)
	}
	if want := "You're back. Looser: resume new work / agents merge again."; d.Text != want {
		t.Errorf("text %q, want %q", d.Text, want)
	}
	if one, _ := AwayBack("acme/app", until, lines[1:], until.Add(time.Minute), links); one.Text != "You're back. Looser: agents merge again." || one.Key != d.Key {
		t.Errorf("one line: %+v", one)
	}
	// Two server copies (or a restart) deliver it: kept once, for the admin.
	for i, want := range []int{1, 0} {
		at := until.Add(time.Duration(i+1) * time.Minute)
		again, _ := AwayBack("acme/app", until, lines, at, links)
		if n, err := Deliver(ctx, st, again, Recipients{}, at); err != nil || n != want {
			t.Errorf("copy %d: delivered %d (%v), want %d", i+1, n, err, want)
		}
	}
	if items, _ := st.Items(ctx, 1, t0.Add(-time.Hour), 10); len(items) != 1 || items[0].Kind != KindAwayBack {
		t.Errorf("admin's list: %+v", items)
	}
	if items, _ := st.Items(ctx, 2, t0.Add(-time.Hour), 10); len(items) != 0 {
		t.Errorf("a writer got it: %+v", items)
	}
	// A later away mode gets its own.
	later, _ := AwayBack("acme/app", until.Add(48*time.Hour), lines, until.Add(49*time.Hour), links)
	if later.Key == d.Key {
		t.Error("a later away mode had the same key")
	}
}
