package route

import (
	"strings"
	"testing"
	"time"
)

// #331: a flaky test's issue is fixed by a merged pull request or closed
// issue that names the test or the issue, or by its job passing on main
// for the set runs and days; nothing else, and never without an issue.
func TestFlakyFixed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	q := FlakyQuiet{Test: "TestRace/sub", Job: "test (web)", Issue: 41, Since: now.Add(-time.Hour), Runs: 1}
	pr := func(text string) *FlakyFixFact { return &FlakyFixFact{Kind: "pull request", Number: 50, Text: text} }
	for name, c := range map[string]struct {
		q    FlakyQuiet
		fix  *FlakyFixFact
		want string // a word the comment has; "" for not fixed
	}{
		"names the test":             {q, pr("fix: make TestRace/sub wait for its server"), "pull request #50 merged"},
		"names the issue":            {q, pr("Fixes #41."), "pull request #50 merged"},
		"closed issue names it":      {q, &FlakyFixFact{Kind: "issue", Number: 60, Text: "TestRace/sub was racy"}, "issue #60 was closed as done"},
		"a longer test name":         {q, pr("fix TestRace/subtest"), ""},
		"another issue number":       {q, pr("see #410 and #4"), ""},
		"another repository's issue": {q, pr("acme/web#41"), ""},
		"names nothing":              {q, pr("docs: typo"), ""},
		"the issue itself":           {q, &FlakyFixFact{Kind: "issue", Number: 41, Text: "TestRace/sub"}, ""},
		"no fact, not quiet":         {q, nil, ""},
		"quiet runs and days": {FlakyQuiet{Test: "TestRace/sub", Job: "test (web)", Issue: 41, Since: now.Add(-FlakyQuietDays * 24 * time.Hour), Runs: FlakyQuietRuns},
			nil, "hasn't failed on `main` for"},
		"runs but not the days": {FlakyQuiet{Test: "TestRace/sub", Issue: 41, Since: now.Add(-FlakyQuietDays*24*time.Hour + time.Minute), Runs: 100}, nil, ""},
		"days but not the runs": {FlakyQuiet{Test: "TestRace/sub", Issue: 41, Since: now.Add(-30 * 24 * time.Hour), Runs: FlakyQuietRuns - 1}, nil, ""},
		"no since saved":        {FlakyQuiet{Test: "TestRace/sub", Issue: 41, Runs: 100}, nil, ""},
		"no issue":              {FlakyQuiet{Test: "TestRace/sub", Since: now.Add(-30 * 24 * time.Hour), Runs: 100}, pr("TestRace/sub"), ""},
	} {
		fixed, why := FlakyFixed(c.q, c.fix, now)
		if fixed != (c.want != "") || !strings.Contains(why, c.want) {
			t.Errorf("%s: fixed %v, %q; want %q", name, fixed, why, c.want)
		}
		if fixed && !strings.Contains(why, "opens this issue again") {
			t.Errorf("%s: the comment doesn't say what happens next: %q", name, why)
		}
	}
}

// A name from the outside can't end a code span or mention anyone in the
// comment.
func TestFlakyFixedCommentIsSafe(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	q := FlakyQuiet{Test: "x`@acme/all", Job: "j`@acme/all", Issue: 3, Since: now.Add(-30 * 24 * time.Hour), Runs: FlakyQuietRuns}
	fixed, why := FlakyFixed(q, nil, now)
	if !fixed || strings.Contains(why, "@") || strings.Count(why, "`")%2 != 0 {
		t.Fatalf("comment: %v %q", fixed, why)
	}
}
