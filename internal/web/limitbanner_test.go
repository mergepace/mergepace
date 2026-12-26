package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
)

// heldLimits makes app's dispatcher say the start budget is used up,
// "Reviewers at once" has held a review for 45 minutes, a launcher's
// hourly limit has held a builder as long, and a pause holds work.
func heldLimits(app *Server, now time.Time) {
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{
			{Why: "Today's 24 starts are used up.", Since: now.Add(-time.Hour), Code: dispatch.HoldBudget, Used: 24, Limit: 24, Resets: now.Add(2 * time.Hour)},
			{Why: "acme/app already has 2 reviewers at work (at most 2 at once, the “Reviewers at once” setting): #8 waits for one of them.",
				Since: now.Add(-45 * time.Minute), Code: dispatch.HoldReviewParallel, Role: dispatch.RoleReviewer, PR: 8},
			{Why: "Every builder launcher is near its hourly limit.", Since: now.Add(-45 * time.Minute), Code: dispatch.HoldHourlyLimit, Role: dispatch.RoleBuilder},
			{Why: "Starting agents is paused for acme/app.", Since: now.Add(-3 * time.Hour), Code: dispatch.HoldPaused},
		}
	}
}

// The Overview shows the limits holding work back as banners (#883), the
// same as the admins' notifications: one line saying what holds, and for
// admins "Change on Team" linking to the one home of limits (#2996, #3136);
// no select and no "Raise the limit"; nothing for a pause.
func TestOverviewLimitBanners(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	heldLimits(app, time.Now())
	code, body := get(t, noFollow(), site.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("page: %d", code)
	}
	for _, want := range []string{
		"All 24 agent starts a day in acme/app are used up until ",
		"Work in acme/app has waited 45 min: acme/app already has 2 reviewers at work",
		"Every builder launcher is near its hourly limit. Fix or resume the connection on the Team page.",
	} {
		if !strings.Contains(body, html.EscapeString(want)) && !strings.Contains(body, want) {
			t.Errorf("page doesn't show %q", want)
		}
	}
	for _, not := range []string{"Raise the limit", `<select name="daily_starts">`, `name="review_parallel"`, `action="/r/acme/app/settings"`,
		html.EscapeString("To allow more, raise"), "Starting agents is paused"} {
		if strings.Contains(body, not) {
			t.Errorf("page shows %q", not)
		}
	}
	// The budget's and the reviewers' banners link to Agents; the launcher's
	// has its own fix, not a number to change.
	if n := strings.Count(body, `<a class="button" href="/r/acme/app/agents?open=atonce">Change on Team</a>`); n != 2 {
		t.Errorf("%d “Change on Team” links in the banners, want 2 (the budget and the reviewers)", n)
	}
}

// People who aren't admins see the banners without "Change on Team": the
// budget's text says where an admin raises it, and the reviewers' its fix.
func TestLimitBannersNotAdmin(t *testing.T) {
	t.Parallel()

	_, app := settingsSite(t)
	heldLimits(app, time.Now())
	got := app.limitBanners(context.Background(), "acme/app", false)
	if len(got) != 3 {
		t.Fatalf("banners: %+v", got)
	}
	for _, b := range got {
		if b.Change {
			t.Errorf("%q offers Change on Team to someone who isn't an admin", b.Text)
		}
	}
	if !strings.HasSuffix(got[0].Text, "To allow more, raise “Agent starts a day” on Team › How much agents may do.") {
		t.Errorf("budget text = %q", got[0].Text)
	}
	if !strings.HasSuffix(got[1].Detail, "Wait for a reviewer to finish, or pick a larger “How much agents may do” on the Team page for more reviewers at once.") {
		t.Errorf("reviewers text = %q", got[1].Text)
	}
}

// Raising "Reviewers at once" (the Agents page posts it) shows the "Looser:" line first
// and saves only on "Use it"; a stale version or a value out of range
// saves nothing.
func TestRaiseReviewersAtOnce(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	ctx := context.Background()
	cfg, rev, ok := app.usageNow(ctx, "acme/app")
	if !ok || rev != 2 {
		t.Fatalf("reviewers now: %d, %v", rev, ok)
	}
	send := func(value, version string, confirm bool) (*http.Response, string) {
		v := url.Values{"repo": {"acme/app"}, "action": {setReviewers}, "review_parallel": {value}, "v": {version}}
		if confirm {
			v.Set("confirm", "1")
		}
		return sendForm(t, c, site.URL, v)
	}
	version := limitVersion(setReviewers, cfg, rev)
	resp, body := send("4", version, false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: up to 4 reviewers at once, instead of 2.") ||
		!strings.Contains(body, `name="review_parallel" value="4"`) {
		t.Fatalf("raise: %d\n%s", resp.StatusCode, body)
	}
	if _, rev, _ := app.usageNow(ctx, "acme/app"); rev != 2 {
		t.Fatalf("saved before Use it: %d", rev)
	}
	// The budget's version isn't this setting's: it is stale.
	if resp, _ := send("4", setVersion(cfg), true); resp.StatusCode != http.StatusConflict {
		t.Fatalf("other version: %d", resp.StatusCode)
	}
	for _, v := range []string{"0", "51", "x", ""} {
		if resp, body := send(v, version, true); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Reviewers at once must be from 1 to 50") {
			t.Fatalf("value %q: %d", v, resp.StatusCode)
		}
	}
	resp, _ = send("4", version, true)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/rules?saved=set#set-for-you" {
		t.Fatalf("Use it: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	cfg, rev, _ = app.usageNow(ctx, "acme/app")
	if rev != 4 || cfg.Pace.DailyStarts != 24 {
		t.Fatalf("after: reviewers %d, starts %d", rev, cfg.Pace.DailyStarts)
	}
	// The same again changes nothing; a lower value is stricter: no
	// "Looser:" line, saved at once.
	if resp, _ := send("4", limitVersion(setReviewers, cfg, rev), false); resp.Header.Get("Location") != "/r/acme/app/rules?saved=set&unchanged=1#set-for-you" {
		t.Fatalf("again: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := send("1", limitVersion(setReviewers, cfg, rev), false); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("lower: %d", resp.StatusCode)
	}
	if _, rev, _ := app.usageNow(ctx, "acme/app"); rev != 1 {
		t.Fatalf("lowered to %d, want 1", rev)
	}
}

func TestHigherPicks(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		now, most int
		want      []int
	}{
		{24, 1000, []int{48, 96}},
		{5, 1000, []int{12, 24, 48, 96}},
		{96, 1000, []int{192}},
		{700, 1000, []int{1000}},
		{1000, 1000, nil},
		{50, 60, []int{60}},
	} {
		if got := higherPicks(c.now, budgetPicks, c.most); !slices.Equal(got, c.want) {
			t.Errorf("higherPicks(%d, %d) = %v, want %v", c.now, c.most, got, c.want)
		}
	}
}

// A hold on agents or reviewers shows one short line, with the long words
// and what to do folded under it (docs/design/messages, "Work").
func TestLimitBannerIsOneShortLine(t *testing.T) {
	t.Parallel()

	_, app := settingsSite(t)
	mostAgentsHeld(app, time.Now().Add(-45*time.Minute))
	got := app.limitBanners(context.Background(), "acme/app", false)
	if len(got) != 1 {
		t.Fatalf("banners: %+v", got)
	}
	if want := "Waiting for a free agent: all of them are working."; got[0].Text != want {
		t.Errorf("text = %q, want %q", got[0].Text, want)
	}
	if !strings.Contains(got[0].Detail, "Most agents at once") {
		t.Errorf("detail = %q", got[0].Detail)
	}
}
