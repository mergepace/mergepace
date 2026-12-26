package notify

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stuck"
)

var t0 = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

var links = Links{
	PR:   func(repo string, pr int) string { return fmt.Sprintf("https://host/%s/pull/%d", repo, pr) },
	Repo: func(repo string) string { return "/r/" + repo },
}

// Each change on a followed pull request is one notification for its
// followers: merged, closed, changes asked, tests failed; other events
// aren't notifications.
func TestFromEvent(t *testing.T) {
	for _, c := range []struct {
		e    events.Event
		kind string
		to   Audience
		text string
		ends bool
	}{
		{events.Event{Kind: events.PRMerged, PR: 7}, KindMerged, Followers, "#7 in acme/app was merged.", true},
		{events.Event{Kind: events.PRClosed, PR: 7}, KindClosed, Followers, "#7 in acme/app was closed without merging.", true},
		{events.Event{Kind: events.Review, PR: 7, Agent: "rev", Detail: "changes_asked abc123"}, KindChangesAsked, Followers, "rev asked for changes on #7 in acme/app.", false},
		{events.Event{Kind: events.CIFailed, PR: 7, Detail: "tests"}, KindCIRed, Followers, "Tests failed on #7 in acme/app.", false},
		{events.Event{Kind: events.MainRed, Detail: "abc"}, KindMainRed, Writers, "Tests are failing on main in acme/app. Nothing merges until they pass.", false},
		{events.Event{Kind: events.PausedEverything, Agent: "octo"}, KindPaused, Writers, "octo paused everything in acme/app.", false},
		{events.Event{Kind: events.LauncherBroken, Agent: "builder"}, KindLauncherBroken, Writers, "Mergepace stopped starting agents in acme/app.", false},
		{events.Event{Kind: events.CIHoldStarted}, KindCINotStarted, Writers, "", false},
		{events.Event{Kind: events.AgentMergedInHandOut, PR: 7, Agent: "bot"}, KindAgentMerged, Writers, "An agent merged #7 in acme/app, where people merge.", false},
	} {
		c.e.Repo, c.e.At = "acme/app", t0
		d, ok := FromEvent(c.e, "head1", links)
		if !ok {
			t.Fatalf("%s: no notification", c.e.Kind)
		}
		if d.Kind != c.kind || d.To != c.to || d.Ends != c.ends || (c.text != "" && d.Text != c.text) || d.Key == "" {
			t.Errorf("%s: got %+v", c.e.Kind, d)
		}
		if c.to == Followers && d.Link != "https://host/acme/app/pull/7" {
			t.Errorf("%s: link %q", c.e.Kind, d.Link)
		}
		if c.kind == KindAgentMerged {
			if d.Link != "https://host/acme/app/pull/7" || d.PR != 7 {
				t.Errorf("%s: link %q, pr %d", c.e.Kind, d.Link, d.PR)
			}
			continue
		}
		if c.kind == KindLauncherBroken && strings.HasPrefix(d.Link, "/r/acme/app/agents") {
			continue // an alert that links to the Agents page
		}
		if c.to == Writers && (d.Link != "/r/acme/app" || d.PR != 0) {
			t.Errorf("%s: alert link %q, pr %d", c.e.Kind, d.Link, d.PR)
		}
	}
	for _, e := range []events.Event{
		{Kind: events.Review, PR: 7, Detail: "approved abc"},
		{Kind: events.CIFailed},             // not on a pull request
		{Kind: events.PRMerged},             // no number
		{Kind: events.AgentMergedInHandOut}, // no number
		{Kind: events.CIPassed, PR: 7},
		{Kind: events.ClaimGranted, Task: "#3"},
	} {
		e.Repo, e.At = "acme/app", t0
		if d, ok := FromEvent(e, "", links); ok {
			t.Errorf("%s %q: got a notification %+v", e.Kind, e.Detail, d)
		}
	}
}

// Failing tests count once per head, whatever the number of failing runs.
func TestCIRedOncePerHead(t *testing.T) {
	a, _ := FromEvent(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 7, Detail: "lint", At: t0}, "h1", links)
	b, _ := FromEvent(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 7, Detail: "tests", At: t0.Add(time.Minute)}, "h1", links)
	c, _ := FromEvent(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 7, Detail: "tests", At: t0.Add(time.Hour)}, "h2", links)
	if a.Key != b.Key || a.Key == c.Key {
		t.Fatalf("keys %q %q %q", a.Key, b.Key, c.Key)
	}
}

// A Stuck now item about one pull request goes to its followers, once per
// kind and start; items about other things aren't notifications.
func TestFromStuck(t *testing.T) {
	it := Stuck{Kind: "review_waiting", Ref: "PR #12", Since: t0, Why: "PR #12 has waited 3 h for a review."}
	d, ok := FromStuck("acme/app", it, links)
	if !ok || d.PR != 12 || d.Kind != KindStuck || d.To != Followers || !strings.HasPrefix(d.Text, "#12 is stuck in acme/app: ") {
		t.Fatalf("got %+v %v", d, ok)
	}
	again, _ := FromStuck("acme/app", it, links)
	if again.Key != d.Key {
		t.Fatal("the same item made another key")
	}
	for _, ref := range []string{"main", "#42", "PR #12x", "", "PR #0"} {
		if _, ok := FromStuck("acme/app", Stuck{Kind: "x", Ref: ref, Since: t0}, links); ok {
			t.Errorf("ref %q made a notification", ref)
		}
	}
}

// CI that got no runner on a pull request (stuck's ci_stopped item, as
// internal/stuck words it) is its own notification: nothing was tested,
// and what to fix. Other ci_stopped items stay "is stuck".
func TestFromStuckNoRunner(t *testing.T) {
	p := stuck.PR{Number: 8, HeadPushed: t0.Add(-3 * time.Hour), TestsSince: t0.Add(-45 * time.Minute), Tests: stuck.TestsFailing, NoRunner: true}
	items := stuck.Find(stuck.Facts{Now: t0, LastAsked: t0.Add(-time.Minute), MainTests: stuck.TestsPassing, MainTestsSince: t0.Add(-10 * time.Hour), PRs: []stuck.PR{p}})
	if len(items) != 1 || items[0].Kind != stuck.CIStopped {
		t.Fatalf("stuck items: %+v", items)
	}
	if !items[0].NoRunner || items[0].OtherApp != "" {
		t.Fatalf("stuck item not marked no runner: %+v", items[0])
	}
	it := Stuck{Kind: items[0].Kind, Ref: items[0].Ref, Why: items[0].Why, Since: items[0].Since, NoRunner: items[0].NoRunner}
	d, ok := FromStuck("acme/app", it, links)
	if !ok || d.Kind != KindCINotRun || d.PR != 8 || d.To != Followers || d.Link != "https://host/acme/app/pull/8" ||
		d.Text != "Tests didn't run on #8 in acme/app: no machine was free." {
		t.Fatalf("got %+v %v", d, ok)
	}
	if again, _ := FromStuck("acme/app", it, links); again.Key != d.Key {
		t.Fatal("the same item made another key")
	}

	p.NoRunner, p.CleanupOnly = false, true
	items = stuck.Find(stuck.Facts{Now: t0, LastAsked: t0.Add(-time.Minute), MainTests: stuck.TestsPassing, MainTestsSince: t0.Add(-10 * time.Hour), PRs: []stuck.PR{p}})
	if len(items) != 1 || items[0].Kind != stuck.CIStopped {
		t.Fatalf("clean-up items: %+v", items)
	}
	d, ok = FromStuck("acme/app", Stuck{Kind: items[0].Kind, Ref: items[0].Ref, Why: items[0].Why, Since: items[0].Since}, links)
	if !ok || d.Kind != KindStuck || !strings.HasPrefix(d.Text, "#8 is stuck in acme/app: ") {
		t.Fatalf("clean-up: %+v %v", d, ok)
	}
	// Words alone don't make it one: only the item's NoRunner does.
	it.NoRunner = false
	if d, _ := FromStuck("acme/app", it, links); d.Kind != KindStuck {
		t.Fatalf("Why alone made %q", d.Kind)
	}
}

// Only checks from other apps failed (stuck's other-app ci_stopped item):
// its own notification, naming the app, not "is stuck" (#1376).
func TestFromStuckOtherApp(t *testing.T) {
	p := stuck.PR{Number: 8, HeadPushed: t0.Add(-3 * time.Hour), TestsSince: t0.Add(-45 * time.Minute), Tests: stuck.TestsFailing, OtherApp: "Cloudflare Pages"}
	items := stuck.Find(stuck.Facts{Now: t0, LastAsked: t0.Add(-time.Minute), MainTests: stuck.TestsPassing, MainTestsSince: t0.Add(-10 * time.Hour), PRs: []stuck.PR{p}})
	if len(items) != 1 || items[0].Kind != stuck.CIStopped || items[0].OtherApp != "Cloudflare Pages" || items[0].NoRunner {
		t.Fatalf("stuck items: %+v", items)
	}
	it := Stuck{Kind: items[0].Kind, Ref: items[0].Ref, Why: items[0].Why, Since: items[0].Since, OtherApp: items[0].OtherApp}
	d, ok := FromStuck("acme/app", it, links)
	if !ok || d.Kind != KindOtherCheckFailed || d.PR != 8 || d.To != Followers || d.Link != "https://host/acme/app/pull/8" ||
		d.Text != "A check from Cloudflare Pages failed on #8 in acme/app. Mergepace can't fix it." {
		t.Fatalf("got %+v %v", d, ok)
	}
	if again, _ := FromStuck("acme/app", it, links); again.Key != d.Key {
		t.Fatal("the same item made another key")
	}
	// An app's name is cleaned like any outside text.
	it.OtherApp = "Evil\nApp"
	if d, _ := FromStuck("acme/app", it, links); strings.Contains(d.Text, "\n") {
		t.Fatalf("text %q", d.Text)
	}
}

// A launcher that stopped is named by its roles and says what to do: no
// ID, kind or host.
func TestLauncherBrokenPlainWords(t *testing.T) {
	t.Parallel()
	e := events.Event{Repo: "acme/app", At: t0, Kind: events.LauncherBroken, Launcher: "l-ac8512e1fad4",
		Detail: "l-ac8512e1fad4 (claude_code_task reviewer, api.anthropic.com): Its last 3 starts never called Mergepace."}
	d, ok := FromEvent(e, "", links)
	want := "The reviewer agent stopped starting in acme/app."
	if !ok || d.Text != want || d.Link != "/r/acme/app/agents?open=connections#launcher-l-ac8512e1fad4" {
		t.Fatalf("got %q (%q), want %q", d.Text, d.Link, want)
	}
	for _, bad := range []string{"l-ac85", "claude_code", "anthropic.com"} {
		if strings.Contains(d.Text, bad) {
			t.Errorf("%q in %q", bad, d.Text)
		}
	}
	e.Kind, e.Detail = events.LauncherFixed, "l-ac8512e1fad4 (claude_code_task builder+reviewer, api.anthropic.com): its Test start called Mergepace."
	if d, _ := FromEvent(e, "", links); d.Text != "The builder and reviewer agent starts again in acme/app." || d.Kind != KindLauncherFixed {
		t.Fatalf("fixed: %+v", d)
	}
}

// Fold pairs each problem with its fix and folds repeats; a problem still
// open shows once, with how often it failed.
func TestFoldPairsProblemsWithFixes(t *testing.T) {
	t.Parallel()
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	red := func(h int) Item {
		return Item{Repo: "acme/app", Kind: KindMainRed, Text: "Tests are failing on main in acme/app.", At: at(h), Key: fmt.Sprint("main_red:", h)}
	}
	green := func(h int) Item {
		return Item{Repo: "acme/app", Kind: KindMainGreen, Text: "Tests pass again on main in acme/app.", At: at(h), Key: fmt.Sprint("main_green:", h)}
	}
	other := Item{Repo: "acme/app", Kind: KindMerged, Text: "#7 in acme/app was merged.", At: at(4), PR: 7}
	// newest first: fixed three times over
	items := []Item{green(6), red(5), other, green(3), red(2), green(1), red(0)}
	items[3].New = true
	got := Fold(items)
	if len(got) != 2 || got[0].Text != "Tests failed on main in acme/app 4 times, each fixed." && got[0].Text != "Tests failed on main in acme/app 3 times, each fixed." {
		t.Fatalf("fixed: %+v", got)
	}
	if got[0].Text != "Tests failed on main in acme/app 3 times, each fixed." || !got[0].New || got[1].Kind != KindMerged || got[0].At != at(6) {
		t.Fatalf("fixed: %+v", got)
	}
	// still open: one line, says how often
	got = Fold([]Item{red(5), green(3), red(2), red(0)})
	if len(got) != 1 || got[0].At != at(5) || !strings.HasSuffix(got[0].Text, "It has failed 3 times lately.") {
		t.Fatalf("open: %+v", got)
	}
	// one failure, fixed
	if got = Fold([]Item{green(3), red(2)}); len(got) != 1 || got[0].Text != "Tests failed on main in acme/app and pass again." {
		t.Fatalf("one: %+v", got)
	}
	// another repository is its own problem
	b := red(4)
	b.Repo = "acme/other"
	if got = Fold([]Item{green(6), b, red(2)}); len(got) != 2 {
		t.Fatalf("repos: %+v", got)
	}
	// a single open problem is left as it is
	if got = Fold([]Item{red(1)}); len(got) != 1 || got[0].Text != red(1).Text {
		t.Fatalf("single: %+v", got)
	}
}

// The count is of unread lines of the folded list, the same as the page.
func TestUnreadCountsFoldedLines(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := NewMemory()
	now := t0.Add(48 * time.Hour)
	var items []Item
	for i := 0; i < 5; i++ {
		items = append(items, Item{Person: 1, Repo: "acme/app", Kind: KindMainRed, Text: "Tests are failing on main in acme/app.", At: t0.Add(time.Duration(i) * time.Hour), Key: fmt.Sprint("main_red:", i)})
	}
	items = append(items, Item{Person: 1, Repo: "acme/app", Kind: KindMainGreen, Text: "ok", At: t0.Add(10 * time.Hour), Key: "main_green:1"})
	if _, err := m.AddItems(ctx, items); err != nil {
		t.Fatal(err)
	}
	if n, err := Unread(ctx, m, 1, now); err != nil || n != 1 {
		t.Fatalf("unread %d, %v; want 1 (five failures and the fix are one line)", n, err)
	}
	if err := m.MarkRead(ctx, 1, now); err != nil {
		t.Fatal(err)
	}
	if n, _ := Unread(ctx, m, 1, now); n != 0 {
		t.Fatalf("unread after marking read: %d", n)
	}
}

// deploy_missing is an alert for writers, once per commit, in Mergepace's
// own words with the branch and the short commit; it needs a repository
// and a commit.
func TestDeployMissing(t *testing.T) {
	t.Parallel()
	d, ok := DeployMissing("acme/app", "main", "ABCDEF0123456789", links)
	if !ok || d.To != Writers || d.Kind != KindDeployMissing || d.Link != "/r/acme/app" || d.PR != 0 || !d.Happened.IsZero() {
		t.Fatalf("draft: %+v %v", d, ok)
	}
	if want := "The latest commit on main in acme/app isn't deployed yet. Check your deploy."; d.Text != want {
		t.Fatalf("text: %q", d.Text)
	}
	if d.Key != "deploy_missing:abcdef012345" {
		t.Fatalf("key: %q", d.Key)
	}
	if again, _ := DeployMissing("acme/app", "main", "abcdef0123456789", links); again.Key != d.Key {
		t.Fatal("the same commit got another key")
	}
	if other, _ := DeployMissing("acme/app", "main", "fedcba9876543210", links); other.Key == d.Key {
		t.Fatal("another commit got the same key")
	}
	if odd, _ := DeployMissing("acme/app", " rel\nease ", "abc", links); !strings.Contains(odd.Text, "on rel ease in") {
		t.Fatalf("branch not on one line: %q", odd.Text)
	}
	if _, ok := DeployMissing("acme/app", "main", " ", links); ok {
		t.Fatal("no commit: a draft")
	}
	if _, ok := DeployMissing("", "main", "abc", links); ok {
		t.Fatal("no repository: a draft")
	}
}

// #2926: the fix-main flow's "main passes again" ends the failing line even
// when no main_green was recorded; with a main_green it adds no second line.
func TestMainFixedEndsFailingLine(t *testing.T) {
	t.Parallel()
	red := events.Event{Repo: "acme/app", At: t0, Kind: events.MainRed, Detail: "c1"}
	fixed := events.Event{Repo: "acme/app", At: t0.Add(time.Hour), Kind: events.MainFixed, Detail: "tests pass on main again"}
	if !MainFixedAlone([]events.Event{fixed, red}, 0) {
		t.Fatal("main_fixed alone should count")
	}
	green := events.Event{Repo: "acme/app", At: t0.Add(time.Hour), Kind: events.MainGreen, Detail: "c2"}
	if MainFixedAlone([]events.Event{fixed, green, red}, 0) {
		t.Fatal("main_fixed beside a main_green is a repeat")
	}
	// A main_green from a later, separate break doesn't hide this fix.
	red2 := events.Event{Repo: "acme/app", At: t0.Add(2 * time.Hour), Kind: events.MainRed, Detail: "c3"}
	green2 := events.Event{Repo: "acme/app", At: t0.Add(3 * time.Hour), Kind: events.MainGreen, Detail: "c4"}
	if !MainFixedAlone([]events.Event{green2, red2, fixed, red}, 2) {
		t.Fatal("a later break's main_green hid the fix")
	}
	var items []Item
	for _, e := range []events.Event{fixed, red} { // newest first
		d, ok := FromEvent(e, "", links)
		if !ok {
			t.Fatalf("no draft for %s", e.Kind)
		}
		it := d.Item
		it.New = true
		items = append(items, it)
	}
	got := Fold(items)
	if len(got) != 1 || got[0].Kind != KindMainGreen || got[0].Text != "Tests failed on main in acme/app and pass again." {
		t.Fatalf("failing → passing: %+v", got)
	}
}

// Lines kept from before launchers were named by their roles show no ID,
// kind or host.
func TestFoldScrubsOldLauncherText(t *testing.T) {
	t.Parallel()
	old := Item{Repo: "acme/app", Kind: KindLauncherBroken, Key: "launcher_broken:l-1a:x",
		Text: "l-ac8512e1fad4 (claude_code_task reviewer, api.anthropic.com) stopped starting in acme/app."}
	got := Fold([]Item{old})
	if len(got) != 1 || got[0].Text != "the reviewer agent stopped starting in acme/app." {
		t.Fatalf("got %+v", got)
	}
	for _, bad := range []string{"l-ac85", "claude_code", "anthropic.com"} {
		if strings.Contains(got[0].Text, bad) {
			t.Errorf("%q in %q", bad, got[0].Text)
		}
	}
}

// #3131: a looser change reaches every admin (the one who made it too), and
// not people with only write access; a stricter change sends no draft;
// Keep it clears it for one admin only; several looser changes to one
// setting show as one notice, the newest.
func TestSettingsLooserEveryAdminKeepClearsOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := NewMemory()
	t0 := time.Date(2026, 11, 20, 15, 2, 0, 0, time.UTC)
	for _, v := range []Viewer{
		{Person: 1, Login: "maker", Repo: "acme/app", Access: "admin", Seen: t0},
		{Person: 2, Login: "other", Repo: "acme/app", Access: "admin", Seen: t0},
		{Person: 3, Login: "dev", Repo: "acme/app", Access: "write", Seen: t0},
	} {
		if err := st.SeeRepo(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	l := Links{Repo: func(r string) string { return "/r/" + r }}
	send := func(change string, at time.Time) {
		t.Helper()
		d, ok := SettingsLooser("acme/app", "maker", "Agent starts a day", change, at, l)
		if !ok {
			t.Fatal("no draft")
		}
		if n, err := Deliver(ctx, st, d, Recipients{}, at.Add(time.Second)); err != nil || n != 2 {
			t.Fatalf("delivered to %d (%v), want the 2 admins", n, err)
		}
	}
	send("Agent starts a day: 200 → 1,000", t0.Add(time.Minute))
	list := func(p int64) []Item {
		t.Helper()
		items, err := List(ctx, st, p, 100, t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	got := list(1)
	if len(got) != 1 || got[0].Kind != KindSettingsLooser || got[0].Link != "/settings?repo=acme/app&open=changes" ||
		got[0].Text != "maker made this looser in acme/app: Agent starts a day: 200 → 1,000." {
		t.Fatalf("maker's list: %+v", got)
	}
	if len(list(3)) != 0 {
		t.Fatal("a person with write access got a looser notice")
	}
	// Another looser change to the same setting before anyone looks: one
	// notice, the newest.
	send("Agent starts a day: 1,000 → 5,000", t0.Add(2*time.Minute))
	if got := list(2); len(got) != 1 || !strings.Contains(got[0].Text, "1,000 → 5,000") {
		t.Fatalf("two changes to one setting: %+v", got)
	}
	// Keep it clears it for the maker only.
	ok, err := Keep(ctx, st, 1, list(1)[0].ID, t0.Add(time.Hour))
	if err != nil || !ok {
		t.Fatalf("Keep: %v, %v", ok, err)
	}
	if got := list(1); len(got) != 0 {
		t.Fatalf("kept, but still listed for the maker: %+v", got)
	}
	if got := list(2); len(got) != 1 {
		t.Fatalf("Keep it cleared it for the other admin: %+v", got)
	}
	if n, _ := Unread(ctx, st, 1, t0.Add(time.Hour)); n != 0 {
		t.Fatalf("the marker counts as unread: %d", n)
	}
	// A newer looser change comes back as a new notice.
	d, _ := SettingsLooser("acme/app", "maker", "Agent starts a day", "Agent starts a day: 5,000 → 9,000", t0.Add(2*time.Hour), l)
	if _, err := Deliver(ctx, st, d, Recipients{}, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := list(1); len(got) != 1 {
		t.Fatalf("a new change after Keep it: %+v", got)
	}
	// Someone else's notice can't be kept by id.
	if ok, _ := Keep(ctx, st, 3, list(2)[0].ID, t0.Add(3*time.Hour)); ok {
		t.Fatal("kept a notice that isn't theirs")
	}
}

// A looser change that isn't a saved setting leads to where it is undone,
// not to Recent changes, which can't undo it (#4708).
func TestSettingsLooserAtLeadsToWhereItIsUndone(t *testing.T) {
	t.Parallel()
	l := Links{Repo: func(r string) string { return "/r/" + r }}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct{ undoAt, want string }{
		{"", "/settings?repo=acme/app&open=changes"},
		{"/setup#setup-admin_bypass", "/settings?repo=acme/app&open=setup#setup-admin_bypass"},
		{"https://evil.example/", "/settings?repo=acme/app&open=changes"}, // only a path on this page
	} {
		d, ok := SettingsLooserAt("acme/app", "maker", "Admins can merge", "Admins can merge: no → yes", c.undoAt, at, l)
		if !ok || d.Item.Link != c.want {
			t.Errorf("undoAt %q: link %q (%v), want %q", c.undoAt, d.Item.Link, ok, c.want)
		}
	}
}

func TestSettingsLooserToTakesOnlyAbsoluteLinks(t *testing.T) {
	t.Parallel()
	l := Links{Repo: func(r string) string { return "/r/" + r }}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct{ link, want string }{
		{"https://code.example/acme/app/settings/rules", "https://code.example/acme/app/settings/rules"},
		{"javascript:alert(1)", "/settings?repo=acme/app&open=changes"},
		{"/setup", "/settings?repo=acme/app&open=changes"},
	} {
		d, ok := SettingsLooserTo("acme/app", "maker", "Admins can merge", "Admins can merge: no → yes", c.link, at, l)
		if !ok || d.Item.Link != c.want {
			t.Errorf("link %q: got %q (%v), want %q", c.link, d.Item.Link, ok, c.want)
		}
	}
}

// #5352: a security finding's notice goes to the repository's admins only
// (asked now, so a stored admin who lost it gets nothing), once per finding
// however often it is delivered, and says only "Security finding in
// <repo>: open Mergepace", leading to the Security page.
func TestSecurityFindingAdminsOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := NewMemory()
	t0 := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	for _, v := range []Viewer{
		{Person: 1, Login: "admin", Repo: "acme/app", Access: "admin", Seen: t0},
		{Person: 2, Login: "dev", Repo: "acme/app", Access: "write", Seen: t0},
		{Person: 3, Login: "maint", Repo: "acme/app", Access: "maintain", Seen: t0},
		{Person: 4, Login: "was-admin", Repo: "acme/app", Access: "admin", Seen: t0},
		{Person: 5, Login: "reader", Repo: "acme/app", Access: "read", Seen: t0},
		{Person: 6, Login: "elsewhere", Repo: "acme/other", Access: "admin", Seen: t0},
	} {
		if err := st.SeeRepo(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	// Access asked now: was-admin isn't one any more.
	r := Recipients{Access: func(_ context.Context, v Viewer) (string, error) {
		if v.Login == "was-admin" {
			return "write", nil
		}
		return v.Access, nil
	}}
	at := t0.Add(time.Minute)
	d, ok := SecurityFinding("acme/app", "F1ndingID", at, links)
	if !ok {
		t.Fatal("no draft")
	}
	if d.Text != "A security reviewer found something in acme/app. Open it to read more." || d.Link != "/r/acme/app/security" || d.To != Admins || d.Kind != KindSecurity {
		t.Fatalf("draft: %+v", d)
	}
	for range 2 { // a second delivery (another server copy) adds nothing
		if _, err := Deliver(ctx, st, d, r, at); err != nil {
			t.Fatal(err)
		}
	}
	for p := int64(1); p <= 6; p++ {
		items, err := List(ctx, st, p, 100, at.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if p == 1 {
			if len(items) != 1 || items[0].Text != d.Text || items[0].Link != "/r/acme/app/security" {
				t.Fatalf("the admin's list: %+v", items)
			}
			continue
		}
		if len(items) != 0 {
			t.Errorf("person %d isn't an admin of acme/app but got %+v", p, items)
		}
	}
	// Nothing to make it from: no draft.
	for _, bad := range []struct {
		repo, id string
		at       time.Time
	}{{"", "F1", at}, {"acme/app", "", at}, {"acme/app", "a:b", at}, {"acme/app", "F1", time.Time{}}} {
		if _, ok := SecurityFinding(bad.repo, bad.id, bad.at, links); ok {
			t.Errorf("a draft from %+v", bad)
		}
	}
}
