package branchclean

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

var now = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

// ready is a branch every fact says may go.
func ready() Facts {
	return Facts{Branch: codehost.Branch{Name: "feat/12-x", Head: "abc"}, Task: 12, Issue: "closed",
		From: No, Into: No, Claimed: No, LastPush: now.Add(-8 * 24 * time.Hour)}
}

// A branch goes only when every fact says so; each fact alone keeps it, and
// so does each fact left unread.
func TestDecide(t *testing.T) {
	t.Parallel()
	week := 7 * 24 * time.Hour
	if ok, why := Decide(ready(), week, now); !ok || why != WhyDelete {
		t.Fatalf("every fact says it may go: %v %s", ok, why)
	}
	for name, tc := range map[string]struct {
		change func(*Facts)
		why    Why
	}{
		"the default branch":       {func(f *Facts) { f.Default = true }, WhyDefault},
		"a protected branch":       {func(f *Facts) { f.Branch.Protected = true }, WhyProtected},
		"a person's branch":        {func(f *Facts) { f.Task = 0 }, WhyNotAgent},
		"its issue is open":        {func(f *Facts) { f.Issue = "open" }, WhyIssueOpen},
		"an open pull from it":     {func(f *Facts) { f.From = Yes }, WhyFrom},
		"an open pull into it":     {func(f *Facts) { f.Into = Yes }, WhyInto},
		"a live claim":             {func(f *Facts) { f.Claimed = Yes }, WhyClaimed},
		"pushed within the wait":   {func(f *Facts) { f.LastPush = now.Add(-6 * 24 * time.Hour) }, WhyRecent},
		"issue unread":             {func(f *Facts) { f.Issue = "" }, WhyUnread},
		"issue in another state":   {func(f *Facts) { f.Issue = "deleted" }, WhyUnread},
		"open pulls unread (from)": {func(f *Facts) { f.From = Unread }, WhyUnread},
		"open pulls unread (into)": {func(f *Facts) { f.Into = Unread }, WhyUnread},
		"claims unread":            {func(f *Facts) { f.Claimed = Unread }, WhyUnread},
		"last push unread":         {func(f *Facts) { f.LastPush = time.Time{} }, WhyUnread},
	} {
		f := ready()
		tc.change(&f)
		if ok, why := Decide(f, week, now); ok || why != tc.why {
			t.Errorf("%s: %v %q, want kept (%q)", name, ok, why, tc.why)
		}
	}
	if ok, _ := Decide(ready(), 0, now); ok {
		t.Error("no wait (the setting off) deleted a branch")
	}
}

// Agent branches are those the repository's branch name pattern makes,
// with -2, -3, … when the name was taken; Mergepace's own and a person's
// aren't.
func TestMatcher(t *testing.T) {
	t.Parallel()
	def := NewMatcher("")
	for branch, want := range map[string]int{
		"feat/1647-delete-agents-leftover":   1647,
		"feat/1647-delete-agents-leftover-2": 1647,
		"fix/12-x-3":                         12,
		"docs/7":                             7,
		"main":                               0,
		"someone/try-things":                 0,
		"mergepace/saved/issue-12/20261227-0f3c00000000": 0,
		"mergepace/12-train":                             0,
		"feat/0-x":                                       0,
		"feat/12-x/more":                                 0,
		"Feat/12-x":                                      0,
	} {
		if got := def.Task(branch); got != want {
			t.Errorf("default pattern, %q: %d, want %d", branch, got, want)
		}
	}
	own := NewMatcher("agent/{issue}/{slug}")
	if own.Task("agent/12/fix-login") != 12 || own.Task("feat/12-fix-login") != 0 {
		t.Error("a repository's own pattern isn't followed")
	}
	if NewMatcher("{bad").Task("feat/12-x") != 12 {
		t.Error("a pattern that can't be used isn't read as the default")
	}
	if both := NewMatcher("{type}/{issue}-{task}"); both.Task("feat/12-12") != 12 || both.Task("feat/12-13") != 0 {
		t.Error("numbers that disagree made an agent's branch")
	}
	if (Matcher{}).Task("feat/12-x") != 0 {
		t.Error("the zero Matcher matched")
	}
}
