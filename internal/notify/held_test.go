package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Most of the start budget used, and all of it, are alerts for admins,
// once a day each (#883).
func TestFromHeldBudget(t *testing.T) {
	near, ok := FromHeld("acme/app", Held{Code: "budget_near", Why: "20 of the 24 starts a day are used.", Since: t0, Used: 20, Limit: 24}, t0, links)
	if !ok || near.Kind != KindBudgetNear || near.To != Admins || near.Link != "/r/acme/app/agents?open=atonce" || near.PR != 0 {
		t.Fatalf("near = %+v, %v", near, ok)
	}
	if want := "20 of the 24 agent starts a day in acme/app are used."; near.Text != want {
		t.Errorf("near text = %q, want %q", near.Text, want)
	}
	// The same day, a later run (more starts used): the same key, so it
	// isn't repeated; the next day it is new.
	later, _ := FromHeld("acme/app", Held{Code: "budget_near", Used: 22, Limit: 24}, t0.Add(10*time.Hour), links)
	next, _ := FromHeld("acme/app", Held{Code: "budget_near", Used: 22, Limit: 24}, t0.Add(13*time.Hour), links)
	if later.Key != near.Key || next.Key == near.Key {
		t.Errorf("keys %q, %q, %q: want the first two equal and the third new", near.Key, later.Key, next.Key)
	}

	resets := t0.Add(2*time.Hour + 20*time.Minute)
	used, ok := FromHeld("acme/app", Held{Code: "budget", Why: "All 24 starts a day are used.", Since: t0, Used: 24, Limit: 24, Resets: resets}, t0, links)
	if !ok || used.Kind != KindBudgetUsedUp || used.To != Admins || used.Key == near.Key {
		t.Fatalf("used up = %+v, %v", used, ok)
	}
	if want := "All 24 agent starts a day in acme/app are used up until 8 Nov 14:20 UTC."; used.Text != want {
		t.Errorf("used up text = %q, want %q", used.Text, want)
	}
	if used.Link != "/r/acme/app/agents?open=atonce" {
		t.Errorf("used up link = %q, want Team › How much agents may do", used.Link)
	}
	// A reset that isn't known (or is past) says how it resets instead.
	unknown, _ := FromHeld("acme/app", Held{Code: "budget", Limit: 24}, t0, links)
	if !strings.Contains(unknown.Text, "are used up.") {
		t.Errorf("unknown reset text = %q", unknown.Text)
	}
	// Without a limit known, the setting is still named, not a day.
	if nolimit, _ := FromHeld("acme/app", Held{Code: "budget", Resets: resets}, t0, links); nolimit.Text != "The agent starts a day in acme/app are used up until 8 Nov 14:20 UTC." {
		t.Errorf("no limit text = %q", nolimit.Text)
	}
	if _, ok := FromHeld("acme/app", Held{Code: "budget_near"}, t0, links); ok {
		t.Error("a notice without numbers was an alert")
	}
}

// Another limit is one alert once it has held waiting work for
// LimitHeldAfter, once per hold; holds a person chose, or that another
// alert gives, aren't alerts.
func TestFromHeldLimits(t *testing.T) {
	why := "acme/app already has 1 reviewer at work (at most 1 at once, the “Reviewers at once” setting): #8 waits for one of them."
	since := t0.Add(-45 * time.Minute)
	d, ok := FromHeld("acme/app", Held{Code: "review_parallel", Role: "reviewer", Why: why, Since: since}, t0, links)
	if !ok || d.Kind != KindLimitHeld || d.To != Admins || d.Link != "/r/acme/app/agents?open=atonce" {
		t.Fatalf("draft = %+v, %v", d, ok)
	}
	if want := "Work in acme/app has waited 45 min: " + why; d.Text != want {
		t.Errorf("text = %q, want %q", d.Text, want)
	}
	// Still held later: the same key. Held again after it ended: a new one.
	again, _ := FromHeld("acme/app", Held{Code: "review_parallel", Role: "reviewer", Why: why, Since: since}, t0.Add(3*time.Hour), links)
	if again.Key != d.Key || !strings.Contains(again.Text, "has waited 3 h:") {
		t.Errorf("later = %+v, want key %q", again, d.Key)
	}
	anew, _ := FromHeld("acme/app", Held{Code: "review_parallel", Role: "reviewer", Why: why, Since: t0.Add(-time.Hour)}, t0.Add(time.Hour), links)
	if anew.Key == d.Key {
		t.Error("a new hold had the old one's key")
	}
	// The code host's limit says when it resets, as Stuck now does
	// (#1456); without a reset known, or one past, the text is the reason
	// alone.
	cwhy := "No builder can be started for acme/app: its launchers' runs hit the code host's API limit."
	ch, ok := FromHeld("acme/app", Held{Code: "code_host_limit", Role: "builder", Why: cwhy, Since: since, Resets: t0.Add(40 * time.Minute)}, t0, links)
	if want := "Work in acme/app has waited 45 min: " + cwhy + " Resets 8 Nov 12:40 UTC."; !ok || ch.Text != want {
		t.Errorf("code host text = %q, %v, want %q", ch.Text, ok, want)
	}
	for _, r := range []time.Time{{}, t0.Add(-time.Minute)} {
		if ch, _ := FromHeld("acme/app", Held{Code: "code_host_limit", Role: "builder", Why: cwhy, Since: since, Resets: r}, t0, links); ch.Text != "Work in acme/app has waited 45 min: "+cwhy {
			t.Errorf("resets %v: text = %q", r, ch.Text)
		}
	}
	// Only the code host's limit: a reviewer limit's text is unchanged.
	if rp, _ := FromHeld("acme/app", Held{Code: "review_parallel", Role: "reviewer", Why: why, Since: since, Resets: t0.Add(time.Hour)}, t0, links); strings.Contains(rp.Text, "reset") {
		t.Errorf("review_parallel text = %q", rp.Text)
	}
	for _, h := range []Held{
		{Code: "review_parallel", Role: "reviewer", Why: why, Since: t0.Add(-29 * time.Minute)}, // not long enough
		{Code: "hourly_limit", Why: "no launcher is working", Since: since},                     // no waiting work named
		{Code: "paused", Why: "Starting agents is paused.", Since: since},
		{Code: "watch_only", Why: "Watch only.", Since: since},
		{Code: "ci_not_started", Role: "builder", Why: "CI isn't starting.", Since: since},
		{Code: "main_broken", Why: "Main is broken.", Since: since},
		{Code: "no_launcher", Role: "builder", Why: "No builder can be started.", Since: since},
		{Code: "", Why: "A builder was started less than a minute ago.", Since: since},
	} {
		if d, ok := FromHeld("acme/app", h, t0, links); ok {
			t.Errorf("%+v was an alert: %+v", h, d)
		}
	}
	for _, code := range []string{"hourly_limit", "code_host_limit"} {
		if _, ok := FromHeld("acme/app", Held{Code: code, Role: "builder", Why: "x", Since: since}, t0, links); !ok {
			t.Errorf("%s holding a builder for 45 min was no alert", code)
		}
	}
}

// The alert reaches the repository's admins only, once however often it
// is delivered.
func TestFromHeldDeliversToAdminsOnce(t *testing.T) {
	ctx := context.Background()
	st := NewMemory()
	for i, access := range []string{"admin", "write", "read"} {
		if err := st.SeeRepo(ctx, Viewer{Person: int64(i + 1), Login: access, Repo: "acme/app", Access: access, Seen: t0.Add(-time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	d, _ := FromHeld("acme/app", Held{Code: "budget_near", Used: 20, Limit: 24}, t0, links)
	for i := 0; i < 2; i++ {
		if _, err := Deliver(ctx, st, d, Recipients{}, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	for person, want := range map[int64]int{1: 1, 2: 0, 3: 0} {
		items, err := st.Items(ctx, person, t0.Add(-time.Hour), 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != want {
			t.Errorf("person %d: %d items, want %d", person, len(items), want)
		}
	}
}

// No notification line names "today": the start budget counts the last
// 24 hours, not a calendar day, and a notification is read later (#3332).
// Each reset in one carries its day, even on now's day in UTC, so it
// still reads right the next day.
func TestHeldTextsNameNoDay(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	resets := time.Date(2026, 11, 21, 14, 20, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	for _, h := range []Held{
		{Code: "budget_near", Used: 20, Limit: 24},
		{Code: "budget", Used: 24, Limit: 24, Resets: resets},
		{Code: "budget", Resets: resets},
		{Code: "budget", Limit: 24},
		{Code: "code_host_limit", Role: "builder", Why: "No builder can be started.", Since: since, Resets: resets},
	} {
		d, ok := FromHeld("acme/app", h, now, links)
		if !ok {
			t.Fatalf("%+v: no alert", h)
		}
		if strings.Contains(strings.ToLower(d.Text), "today") {
			t.Errorf("%+v: text names today: %q", h, d.Text)
		}
		if !h.Resets.IsZero() && !strings.Contains(d.Text, " 21 Nov 14:20 UTC") {
			t.Errorf("%+v: text = %q, want the reset with its day, 21 Nov 14:20 UTC", h, d.Text)
		}
	}
}

// ResetAt says the time in UTC, with the day when it isn't now's day in
// UTC (#1456).
func TestResetAt(t *testing.T) {
	now := time.Date(2026, 11, 6, 23, 30, 0, 0, time.FixedZone("EST", -5*3600)) // 7 Nov 04:30 UTC
	for d, want := range map[time.Duration]string{
		20 * time.Minute: "04:50 UTC",
		-5 * time.Hour:   "6 Nov 23:30 UTC",
		20 * time.Hour:   "8 Nov 00:30 UTC",
	} {
		if got := ResetAt(now.Add(d), now); got != want {
			t.Errorf("ResetAt(now%+v) = %q, want %q", d, got, want)
		}
	}
}

// "Most agents at once" holding waiting work for LimitHeldAfter is an
// alert for admins, like the other limits a repository sets.
func TestFromHeldMostAgents(t *testing.T) {
	why := "acme/app has as many agents working or starting as “Most agents at once” allows (3): the free task waits for one of them to finish."
	h := Held{Code: "most_agents", Role: "builder", Why: why, Since: t0.Add(-45 * time.Minute)}
	d, ok := FromHeld("acme/app", h, t0, links)
	if !ok || d.Kind != KindLimitHeld || d.To != Admins {
		t.Fatalf("draft = %+v, %v", d, ok)
	}
	if want := "Work in acme/app has waited 45 min: " + why; d.Text != want {
		t.Errorf("text = %q, want %q", d.Text, want)
	}
	h.Since = t0.Add(-10 * time.Minute)
	if _, ok := FromHeld("acme/app", h, t0, links); ok {
		t.Error("an alert before 30 minutes")
	}
}
