package stats

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

func TestFlaky(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	flaky := func(h, pr int, commit, job string, tests ...string) events.Event {
		return events.Event{Kind: events.Flaky, At: at(h), PR: pr, Detail: events.FlakyDetail(commit, job, tests)}
	}
	evs := []events.Event{
		// TestA fails on two commits of main (red for 2 h and 1 h) and one pull request.
		{Kind: events.MainRed, At: at(50), Detail: "aaaaaaaaaaaa"},
		flaky(48, 0, "aaaaaaaaaaaa", "test", "TestA", "TestB"),
		{Kind: events.MainGreen, At: at(48) /* 2 h after the red */, Detail: "aaaaaaaaaaaa"},
		{Kind: events.MainRed, At: at(31), Detail: "bbbbbbbbbbbb"},
		flaky(30, 0, "bbbbbbbbbbbb", "test", "TestA"),
		{Kind: events.MainFixed, At: at(30)},
		flaky(20, 7, "cccccccccccc", "test", "TestA"),
		// A job with no test names, still red now.
		{Kind: events.MainRed, At: at(3), Detail: "dddddddddddd"},
		flaky(2, 0, "dddddddddddd", "lint"),
		// Too old, and in the future: not counted.
		flaky(24*8, 0, "eeeeeeeeeeee", "test", "TestOld"),
	}
	// Any order.
	evs[0], evs[len(evs)-1] = evs[len(evs)-1], evs[0]

	got := Flaky(evs, now)
	if got.Total != 3 || got.Main != 3 || got.PRs != 1 {
		t.Fatalf("Total/Main/PRs = %d/%d/%d, want 3/3/1: %+v", got.Total, got.Main, got.PRs, got)
	}
	// Commit aaaa counts once however many tests failed on it: 2 h + 1 h + 3 h (still red).
	if got.Held != 6*time.Hour {
		t.Errorf("Held = %v, want 6h", got.Held)
	}
	a := got.Tests[0]
	if a.Name != "TestA" || a.Commits != 3 || a.Main != 2 || a.PRs != 1 || a.Held != 3*time.Hour || a.JobOnly {
		t.Errorf("first = %+v, want TestA on 3 commits (2 main, 1 pull request), held 3h", a)
	}
	var job *FlakyTest
	for i := range got.Tests {
		if got.Tests[i].Name == "lint" {
			job = &got.Tests[i]
		}
	}
	if job == nil || !job.JobOnly || job.Held != 3*time.Hour {
		t.Errorf("lint = %+v, want job only, held 3h", job)
	}
}

func TestFlakyCapsRows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	var evs []events.Event
	for i := range 15 {
		evs = append(evs, events.Event{Kind: events.Flaky, At: now.Add(-time.Hour), PR: 1,
			Detail: events.FlakyDetail("c"+strings.Repeat("0", 5)+string(rune('a'+i)), "job", []string{"Test" + string(rune('A'+i))})})
	}
	got := Flaky(evs, now)
	if got.Total != 15 || len(got.Tests) != MaxFlakyRows {
		t.Errorf("Total %d, rows %d; want 15 and %d", got.Total, len(got.Tests), MaxFlakyRows)
	}
}

func TestFlakyTestRule(t *testing.T) {
	t.Parallel()
	test := FlakyTest{Name: "TestX", Commits: 5, Main: 4, PRs: 1, Held: 2 * time.Hour}
	s := only(t, SuggestInput{Flaky: []FlakyTest{{Name: "TestY", Commits: 4}, test}}, SuggestFlakyTest)
	if want := "Test TestX failed 5 times and passed on re-run: fix it, it held up merging for 2 h this week."; s.Sentence != want {
		t.Errorf("sentence = %q, want %q", s.Sentence, want)
	}
	if s.DocLink != DocFlakyTests || s.Anchor != "" || s.HostLink != "" || s.Kind != KindAsk {
		t.Errorf("link = %+v, want only the guide", s)
	}
	none(t, SuggestInput{Flaky: []FlakyTest{{Name: "TestX", Commits: 2, Held: time.Hour}}}) // under 3
	job := only(t, SuggestInput{Flaky: []FlakyTest{{Name: "lint", JobOnly: true, Commits: 3}}}, SuggestFlakyTest)
	if !strings.HasPrefix(job.Sentence, "CI job lint failed 3 times") || strings.Contains(job.Sentence, "held") ||
		job.Numbers[0].Label != "CI job (matched by job only)" {
		t.Errorf("job-only suggestion = %+v", job)
	}
}
