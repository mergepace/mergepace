package checkmsg

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/message"
)

// problems is what the design's checks (message.Problems) find in m as a
// check.
func problems(name string, m message.Message) []string {
	return message.Problems(message.Entry{Name: name, Message: m, Places: []message.Place{message.PlaceCheck}})
}

// Every check the words make, with its title, status and conclusion, and
// each passes the design's checks: at most 60 characters a title, no
// engineer words outside the fold, a next step, short sentences.
func TestBuild(t *testing.T) {
	t.Parallel()

	rule := func(kind string, n int) mergerule.Outcome {
		o := mergerule.Outcome{Kind: kind}
		switch kind {
		case mergerule.People:
			o.People = n
		case mergerule.ReviewerAgent:
			o.Reviewers = n
		}
		return o
	}
	in := func(f func(*Input)) Input {
		i := Input{Head: "abc123def", Tests: TestsPassed, RuleName: "Everything else", RuleLevel: "this repository", Outcome: rule(mergerule.AgentMerges, 0)}
		f(&i)
		return i
	}
	ciWait := func(tests Tests, more func(*Input)) Input {
		return in(func(i *Input) {
			i.Outcome, i.WaitsForCI, i.Tests = rule(mergerule.Never, 0), true, tests
			if more != nil {
				more(i)
			}
		})
	}
	held := func(h Hold) Input { return in(func(i *Input) { i.Brake, i.Hold = "a saved title", h }) }
	clash := func(i *Input) { i.ConflictsWith = "main" }
	for _, c := range []struct {
		name               string
		in                 Input
		title              string
		status, conclusion string
		next               string
	}{
		{"ready, a person merges", in(func(i *Input) { i.Allowed = true }), "Ready to merge", "completed", "success", "A person with write access merges it."},
		{"ready, Mergepace merges", in(func(i *Input) { i.Allowed, i.MergesItself = true, true }), "Ready to merge", "completed", "success", "Nothing to do. Mergepace merges it."},
		{"ready, changes asked", in(func(i *Input) { i.Allowed, i.MergesItself, i.Held = true, true, true }), "Waiting: a reviewer asked for changes", "completed", "success", "The agent that built it pushes a fix"},
		{"changes asked, a reviewer must approve", in(func(i *Input) {
			i.Outcome, i.ReviewerStarts, i.ChangesAsked = rule(mergerule.ReviewerAgent, 0), true, true
		}), "Waiting: a reviewer asked for changes", "in_progress", "", "The agent that built it pushes a fix"},
		{"changes asked, no reviewer starts", in(func(i *Input) { i.Outcome, i.ChangesAsked = rule(mergerule.ReviewerAgent, 0), true }), "Waiting: a reviewer asked for changes", "in_progress", "", "The agent that built it pushes a fix"},
		{"a reviewer is reading it", in(func(i *Input) {
			i.Outcome, i.ReviewerStarts, i.ReviewerReading = rule(mergerule.ReviewerAgent, 0), true, true
		}), "Waiting: a reviewer agent is reviewing it", "in_progress", "", "when it gives its verdict"},
		{"a reviewer is reading it, none starts", in(func(i *Input) { i.Outcome, i.ReviewerReading = rule(mergerule.ReviewerAgent, 0), true }), "Waiting: a reviewer agent is reviewing it", "in_progress", "", "when it gives its verdict"},
		{"one of 2 reviewers is reading it", in(func(i *Input) { i.Outcome, i.Reviewers, i.ReviewerReading = rule(mergerule.ReviewerAgent, 2), 1, true }), "Waiting: reviewer agents, 1 of 2 approved", "in_progress", "", "when it gives its verdict"},
		{"draft", in(func(i *Input) { i.Draft = true }), "Waiting: it's still a draft", "in_progress", "", ""},
		{"tests running", ciWait(TestsRunning, nil), "Waiting: tests are running", "in_progress", "", ""},
		{"suites empty", ciWait(TestsRunning, func(i *Input) { i.NotStartedApps, i.SuiteWait = "`CI`", 10*time.Minute }), "Waiting: tests haven't started", "in_progress", "", ""},
		{"no tests yet", ciWait(TestsNone, nil), "Waiting: tests haven't started", "in_progress", "", ""},
		{"a conflict, no tests start", ciWait(TestsNone, clash), "Waiting: it conflicts with main", "in_progress", "", "Whoever built it merges `main` into its branch, fixes the conflict and pushes."},
		{"a conflict while tests run", ciWait(TestsRunning, clash), "Waiting: it conflicts with main", "in_progress", "", "fixes the conflict"},
		{"a conflict, suites empty", ciWait(TestsRunning, func(i *Input) { clash(i); i.NotStartedApps, i.SuiteWait = "`CI`", 10*time.Minute }), "Waiting: it conflicts with main", "in_progress", "", "fixes the conflict"},
		{"a conflict before the review", in(func(i *Input) { clash(i); i.Outcome, i.ReviewerStarts = rule(mergerule.ReviewerAgent, 0), true }), "Waiting: it conflicts with main", "in_progress", "", "fixes the conflict"},
		{"a conflict, ready", in(func(i *Input) { clash(i); i.Allowed, i.MergesItself = true, true }), "Waiting: it conflicts with main", "completed", "success", "fixes the conflict"},
		{"a conflict, changes asked", in(func(i *Input) { clash(i); i.Allowed, i.Held = true, true }), "Waiting: a reviewer asked for changes", "completed", "success", "The agent that built it pushes a fix"},
		{"a conflict, tests failed", ciWait(TestsFailed, clash), "Blocked: tests failed", "completed", "failure", "fixes the failure"},
		{"a conflict, tests stopped", ciWait(TestsStopped, clash), "Blocked: tests were stopped", "completed", "failure", ""},
		{"setup failed, no test ran", ciWait(TestsFailed, func(i *Input) { i.SetupStep = "Set up Go" }), "Blocked: tests didn't run", "completed", "failure", "runs the tests again"},
		{"a conflict, nobody merges", in(func(i *Input) { clash(i); i.Outcome = rule(mergerule.Never, 0) }), "Blocked: your rules say nobody merges this", "completed", "failure", ""},
		{"a conflict, 1 person", in(func(i *Input) { clash(i); i.Outcome = rule(mergerule.People, 1) }), "Needs a person: approve it", "in_progress", "", ""},
		{"a conflict, a draft", in(func(i *Input) { clash(i); i.Draft = true }), "Waiting: it's still a draft", "in_progress", "", ""},
		{"tests failed", ciWait(TestsFailed, func(i *Input) { i.FailedJob, i.FailedURL = "test", "https://ci.example/1" }), "Blocked: tests failed", "completed", "failure", ""},
		{"tests didn't finish", ciWait(TestsFailed, func(i *Input) { i.DidNotFinish = true }), "Blocked: tests didn't finish", "completed", "failure", ""},
		{"tests stopped", ciWait(TestsStopped, nil), "Blocked: tests were stopped", "completed", "failure", ""},
		{"nobody merges", in(func(i *Input) { i.Outcome = rule(mergerule.Never, 0) }), "Blocked: your rules say nobody merges this", "completed", "failure", ""},
		{"a reviewer, one starts", in(func(i *Input) { i.Outcome, i.ReviewerStarts = rule(mergerule.ReviewerAgent, 0), true }), "Waiting: a reviewer agent must approve", "in_progress", "", "Mergepace starts a reviewer agent"},
		{"a reviewer, none starts", in(func(i *Input) { i.Outcome = rule(mergerule.ReviewerAgent, 0) }), "Needs a person: start a reviewer", "in_progress", "", "A person starts a reviewer agent"},
		{"2 reviewers", in(func(i *Input) { i.Outcome, i.Reviewers, i.ReviewerStarts = rule(mergerule.ReviewerAgent, 2), 1, true }), "Waiting: reviewer agents, 1 of 2 approved", "in_progress", "", ""},
		{"1 person", in(func(i *Input) { i.Outcome = rule(mergerule.People, 1) }), "Needs a person: approve it", "in_progress", "", ""},
		{"2 people", in(func(i *Input) { i.Outcome, i.Approvals = rule(mergerule.People, 2), 1 }), "Needs a person: 1 of 2 approved", "in_progress", "", ""},
		{"alerts unread", in(func(i *Input) { i.Outcome, i.AlertsHold = rule(mergerule.People, 1), true }), "Needs a person: turn on security alerts", "in_progress", "", "An admin turns security alerts on"},
		{"alerts unread, a reviewer starts", in(func(i *Input) {
			i.Outcome, i.AlertsHold, i.ReviewerStarts = rule(mergerule.ReviewerAgent, 0), true, true
		}), "Waiting: a reviewer agent must approve", "in_progress", "", "Mergepace starts a reviewer agent"},
		{"agent checks", in(func(i *Input) { i.ChecksOnly = true }), "Waiting: the agent must report its checks", "in_progress", "", ""},
		{"rules not met", in(func(*Input) {}), "Waiting: the rules aren't met yet", "in_progress", "", ""},
		{"a hold without words", in(func(i *Input) { i.Brake = "Waiting: something" }), "Waiting: Mergepace holds it for now", "in_progress", "", ""},
		{"main broken", held(MainRed(`"ci" failed`, "14:05 UTC", false)), "Waiting: main is broken since 14:05 UTC", "in_progress", "", ""},
		{"main broken, not the fix", held(MainRed(`"ci" failed`, "14:05 UTC", true)), "Waiting: main is broken since 14:05 UTC", "in_progress", "", "Move its change"},
		{"main unread", held(MainUnread), "Can't tell: main's tests couldn't be read", "in_progress", "", ""},
		{"which first unread", held(FreshUnread), "Can't tell: which one merges first", "in_progress", "", ""},
		{"too many at once", held(FreshFull(20, 30*time.Minute)), "Waiting: too many merging here at once", "in_progress", "", ""},
		{"another first", held(FreshFirst(12, "folder internal/web")), "Waiting: #12 merges first", "in_progress", "", ""},
		{"main moved", held(FreshBase(false, "main", "folder internal/web", false)), "Waiting: tests must run with the latest main", "in_progress", "", "presses Update branch"},
		{"base moved anywhere", held(FreshBase(false, "", "", true)), "Waiting: tests must run with the latest base branch", "in_progress", "", ""},
		{"base unread", held(FreshBase(true, "main", "", false)), "Can't tell: what changed on main", "in_progress", "", ""},
		{"base unknown, unread", held(FreshBase(true, "", "", false)), "Can't tell: what changed on the base branch", "in_progress", "", ""},
		{"in a merge train", held(Train(3, "main", true)), "Waiting: being tested together with 3 others", "in_progress", "", ""},
		{"alone in a train", held(Train(0, "main", true)), "Waiting: being tested on its own", "in_progress", "", ""},
		{"smaller group", held(Train(3, "main", false)), "Waiting: being tested again in a smaller group", "in_progress", "", ""},
		{"settings unread", held(SettingsUnread), "Can't tell: the settings couldn't be read", "in_progress", "", ""},
	} {
		got := Build(c.in)
		if got.Message.Title() != c.title || got.Status != c.status || got.Conclusion != c.conclusion {
			t.Errorf("%s: %q %s %q, want %q %s %q", c.name, got.Message.Title(), got.Status, got.Conclusion, c.title, c.status, c.conclusion)
		}
		if !strings.Contains(got.Message.Next, c.next) {
			t.Errorf("%s: next %q, want %q", c.name, got.Message.Next, c.next)
		}
		if p := problems(c.name, got.Message); len(p) > 0 {
			t.Errorf("%s: %q breaks the design: %v", c.name, message.Check(got.Message).Body, p)
		}
	}
}

// A failed job is quoted as outside text and its link does Next.
func TestBuildQuotesTheFailedJob(t *testing.T) {
	t.Parallel()

	got := Build(Input{Outcome: mergerule.Outcome{Kind: mergerule.Never}, WaitsForCI: true, Tests: TestsFailed,
		FailedJob: "test @octo #12", FailedURL: "https://ci.example/1"}).Message
	if !strings.HasPrefix(got.Why, "`test @\u200bocto #\u200b12` failed") || got.Action == nil || got.Action.URL != "https://ci.example/1" {
		t.Errorf("%+v", got)
	}
}

// Tests that stopped in a setup step say no test ran and quote the step
// (#894), still as a failure, never "tests failed".
func TestBuildSetupFailedNeverRan(t *testing.T) {
	t.Parallel()

	got := Build(Input{Outcome: mergerule.Outcome{Kind: mergerule.Never}, WaitsForCI: true, Tests: TestsFailed,
		FailedJob: "test", SetupStep: "Set up `Go` @octo"})
	if got.Conclusion != "failure" || got.Message.Title() != "Blocked: tests didn't run" ||
		!strings.HasPrefix(got.Message.Why, "The setup step `Set up 'Go' @\u200bocto` failed before any test ran.") || got.Message.Action != nil {
		t.Errorf("%q %+v", got.Conclusion, got.Message)
	}
}

// A branch's name is outside text: quoted as code wherever a check says
// it (#493), a backtick or mention in it made harmless.
func TestBranchNamesQuoted(t *testing.T) {
	t.Parallel()

	odd := "rel`ease @octo"
	for name, h := range map[string]Hold{
		"moved":  FreshBase(false, odd, "folder a", false),
		"unread": FreshBase(true, odd, "", false),
		"train":  Train(2, odd, true),
		"alone":  Train(0, odd, true),
	} {
		if !strings.Contains(h.Why, "`rel'ease @\u200bocto`") || strings.Contains(h.Why+h.What, odd) {
			t.Errorf("%s: %q / %q", name, h.What, h.Why)
		}
	}
	if h := FreshBase(false, "main", "folder a", false); h.Why != "`main` has changed in folder a since the tests ran." {
		t.Errorf("main: %q", h.Why)
	}
}

// The facts list the tests, the approvals and what is asked; the fold has
// the rule, its level, the commit and the rules' words without who
// approved.
func TestFactsAndDetail(t *testing.T) {
	t.Parallel()

	who := "Approved by reviewer-a@l-9f3c (through an access key made by octo). "
	in := Input{Head: "abc123def456", Allowed: true, Held: true, Tests: TestsPassed,
		Outcome:  mergerule.Outcome{Kind: mergerule.ReviewerAgent},
		RuleName: "Everything else", RuleLevel: "this repository",
		Why: "Reviewer agent approves. " + who + "It can be merged now.", Approved: who,
		Checklist: []string{"no docs file"}}
	got := Build(in).Message
	var facts []string
	for _, f := range got.Facts {
		facts = append(facts, string(f.Mark)+" "+f.Text)
	}
	if want := "✓ Tests passed|✓ Approvals: 1 of 1|! Changes asked on the latest commit|! Reminder: no docs file"; strings.Join(facts, "|") != want {
		t.Errorf("facts %q, want %q", strings.Join(facts, "|"), want)
	}
	detail := strings.Join(got.Detail, "\n")
	for _, want := range []string{"Rule: “Everything else”, from this repository. Commit `abc123d`.", "Decided: Reviewer agent approves. It can be merged now.", "only reminds"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q:\n%s", want, detail)
		}
	}
	for _, bad := range []string{"reviewer-a", "l-9f3c", "octo"} {
		if strings.Contains(message.Check(got).Body, bad) {
			t.Errorf("the check names %q", bad)
		}
	}
	if got := Facts(Input{Tests: TestsNone, Allowed: true}); len(got) != 1 || got[0].Text != "No tests needed" {
		t.Errorf("no tests needed: %+v", got)
	}
	if got := Facts(Input{Draft: true, Outcome: mergerule.Outcome{Kind: mergerule.People, People: 2}}); len(got) != 0 {
		t.Errorf("a draft asks no approvals: %+v", got)
	}
}

// A conflict is among the facts, whatever else holds the head, with the
// branch's name quoted as outside text: nothing in it links or notifies.
func TestConflictNamesTheBranch(t *testing.T) {
	t.Parallel()

	in := Input{ConflictsWith: "release/@octo-#12-" + strings.Repeat("x", 80), Tests: TestsNone, WaitsForCI: true, Outcome: mergerule.Outcome{Kind: mergerule.Never}}
	got := Build(in).Message
	if n := len([]rune(got.Title())); n > MaxTitle || !strings.HasPrefix(got.Title(), "Waiting: it conflicts with release/@\u200bocto") {
		t.Errorf("title %q is %d long", got.Title(), n)
	}
	last := got.Facts[len(got.Facts)-1]
	if last.Mark != '!' || !strings.HasPrefix(last.Text, "Conflicts with `release/@\u200bocto-#\u200b12") {
		t.Errorf("facts %+v", got.Facts)
	}
	for _, text := range []string{got.Title(), got.Why, got.Next, last.Text} {
		if strings.Contains(text, "@octo") || strings.Contains(text, "#12") {
			t.Errorf("%q could notify or link", text)
		}
	}
	if p := problems("a conflict with a long branch", got); len(p) > 0 {
		t.Errorf("breaks the design: %v", p)
	}
	for _, f := range Facts(Input{Tests: TestsPassed}) {
		if strings.Contains(f.Text, "onflict") {
			t.Errorf("no conflict, but %+v", f)
		}
	}
}

// Why a head is ready names who approved by role only, and the tests.
func TestReadyWhy(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		o      mergerule.Outcome
		passed bool
		want   string
	}{
		{mergerule.Outcome{Kind: mergerule.AgentMerges}, true, "Tests passed, and your rules ask for no review here."},
		{mergerule.Outcome{Kind: mergerule.AgentMerges}, false, "No tests are needed for these files, and your rules ask for no review here."},
		{mergerule.Outcome{Kind: mergerule.ReviewerAgent}, true, "It has the approval it needs and tests passed."},
		{mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}, true, "It has the 2 approvals it needs and tests passed."},
		{mergerule.Outcome{Kind: mergerule.People, People: 2}, true, "2 people approved it and tests passed."},
	} {
		if got := ReadyWhy(c.o, c.passed); got != c.want {
			t.Errorf("%+v %v: %q, want %q", c.o, c.passed, got, c.want)
		}
	}
}

// A head the rules can't be applied to says why and what to do.
func TestUndecided(t *testing.T) {
	t.Parallel()

	for why, title := range map[UndecidedWhy]string{
		TooManyReviews: "Can't tell: too many reviews to read",
		TooManyClaims:  "Can't tell: who built it",
		NoDatabase:     "Can't tell: Mergepace's database is down",
		UndecidedOther: "Can't tell: whether this can merge",
	} {
		m := Undecided(why, "abc123def", "It can't be read.")
		if m.Title() != title || strings.Join(m.Detail, " ") != "Commit `abc123d`. Decided: It can't be read." {
			t.Errorf("%d: %q %q", why, m.Title(), m.Detail)
		}
		if p := problems(title, m); len(p) > 0 {
			t.Errorf("%s breaks the design: %v", title, p)
		}
	}
	if got := RulesChanged.Title(); got != "Waiting: rules changed, checking again" {
		t.Errorf("rules changed: %q", got)
	}
	if p := problems("rules changed", RulesChanged); len(p) > 0 {
		t.Errorf("rules changed breaks the design: %v", p)
	}
}

// The pause is a field of its own, not cut from another title: paused with
// another hold, the title is the pause's and the other hold's reason
// follows in the text.
func TestPausedKeepsTheOtherHold(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	red := MainRed(`"ci" failed`, "09:00 UTC", false)
	h := Paused(time.Time{}, now, red)
	if h.Title() != "Needs a person: merging is paused" || h.Why != "Someone with write access paused this repository, so nothing merges. "+red.Why {
		t.Errorf("no end: %+v", h)
	}
	h = Paused(now.Add(3*time.Hour), now, Hold{})
	if h.Title() != "Waiting: merging is paused until 13:00 UTC" || h.Next != "Nothing to do. Merging starts again at 13:00 UTC." {
		t.Errorf("until: %+v", h)
	}
	for _, h := range []Hold{Paused(time.Time{}, now, red), Paused(now.Add(time.Hour), now, Hold{})} {
		if p := problems(h.Title(), h.Message()); len(p) > 0 {
			t.Errorf("%s breaks the design: %v", h.Title(), p)
		}
	}
}

// A long name is cut, so the title stays within 60 characters and keeps
// its state and reason.
func TestFitTitle(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("Every change comes with a test ", 4)
	got := message.Message{State: message.Blocked, What: FitTitle(message.Blocked, "fails “%s”", long)}.Title()
	if n := len([]rune(got)); n > MaxTitle || !strings.HasPrefix(got, "Blocked: fails “Every change") || !strings.HasSuffix(got, "…”") {
		t.Errorf("%q (%d characters)", got, n)
	}
	if got := FitTitle(message.Blocked, "fails “%s”", "Short"); got != "fails “Short”" {
		t.Errorf("short: %q", got)
	}
	if got := FreshBase(false, strings.Repeat("release-", 10), "folder a", false).Title(); len([]rune(got)) > MaxTitle {
		t.Errorf("a long branch: %q", got)
	}
}

// The link to the pull request's page says what it explains.
func TestLinkLabel(t *testing.T) {
	t.Parallel()

	for st, want := range map[message.State]string{
		message.Waiting: "Why it waits", message.NeedsPerson: "Why it waits", message.CantTell: "Why it waits",
		message.Blocked: "Why it's blocked", message.Ready: "See it on Mergepace", message.WatchingOnly: "See it on Mergepace",
	} {
		if got := LinkLabel(st); got != want {
			t.Errorf("%s: %q, want %q", st, got, want)
		}
	}
}

// A check held by a rule that waits for a review says whether Mergepace
// starts the reviewer, or what to do so that one comes.
func TestPrinciplesSayWhoStartsTheReviewer(t *testing.T) {
	t.Parallel()
	for starts, want := range map[bool]string{true: "Mergepace starts a reviewer", false: "an admin adds an agent that reviews on the Agents page"} {
		for _, waiting := range [][]string{{"Clean code"}, {"Clean code", "Docs in step"}} {
			var c Check
			ApplyPrinciples(&c, Principles{Holds: true, Text: "lines", Waiting: waiting, ReviewerStarts: starts})
			if got := c.Message.Next; !strings.Contains(got, want) {
				t.Errorf("starts %v, %d waiting: %s", starts, len(waiting), got)
			}
		}
	}
}
