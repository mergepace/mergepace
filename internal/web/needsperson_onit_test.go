package web

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stuck"
)

// onItFixture is a repository where Mergepace is dealing with everything: an
// abandoned draft it starts a builder for, new work that waits, tests with a
// task, and a helper's note about the first two.
func onItFixture(now time.Time) liveData {
	item := func(kind, ref, fix string) stuckLine {
		return stuckLine{Item: stuck.Item{Kind: kind, Ref: ref, Since: now.Add(-time.Hour), Why: "Why.", Fix: fix}}
	}
	d := liveData{Repo: "acme/app", Top: &overviewCard{Tone: "warn", Title: "4 things need you", Facts: factsNeeds}}
	d.Stuck = []stuckLine{
		item(stuck.AbandonedDraft, "PR #7", "Nothing to do: Mergepace starts a builder to continue this pull request."),
		item(stuck.Held, "acme/app", "Nothing to do: more agents would only wait to merge."),
		item(stuck.FlakyTest, "8 tests in test", "Being fixed: #42"),
	}
	d.Recovery = &recoveryNeed{Helper: "the hosted model", Cause: "No agent is working.", Action: "ask_person",
		Stuck: recoveryStuckOf("abandoned_draft@PR #7,held@")}
	d.agoWords(now)
	return d
}

func TestNeedsLeavesOutWhatMergepaceIsOn(t *testing.T) {
	t.Parallel()
	d := onItFixture(time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC))
	n := d.Needs()
	if len(n.All) != 0 || len(n.OnIt) != 3 {
		t.Fatalf("needs %d, on it %d, want 0 and 3", len(n.All), len(n.OnIt))
	}
	for _, r := range n.OnIt {
		if r.Pill == nil || r.Pill.Text != "On it" || r.Action != nil && r.Action.Primary {
			t.Errorf("%q: pill %+v, action %+v", r.Title, r.Pill, r.Action)
		}
	}
	if !slices.ContainsFunc(n.OnIt, func(r uiRow) bool { return r.Title == "New work waits" }) {
		t.Errorf("no work held by itself: %+v", n.OnIt)
	}
	if a := d.Answer(); a.Title != "Nothing needs you" {
		t.Errorf("answer = %q", a.Title)
	}
	if got := needLinesOf(d); len(got) != 0 {
		t.Errorf("the pill counts %d", len(got))
	}
	if got := d.stuckNeedsYou(); got != 0 {
		t.Errorf("the digest counts %d", got)
	}
	if tasks, pulls := workStuck(d.Stuck); len(tasks)+len(pulls) != 0 {
		t.Errorf("red on the board: %v %v", tasks, pulls)
	}
	if f := d.FirstNeed(); f != nil {
		t.Errorf("the banner names %+v", f)
	}
}

// What a person can do counts, even beside things Mergepace is on.
func TestNeedsKeepsWhatAPersonCanDo(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		edit func(*liveData)
		want string // on the one item that counts
	}{
		"the draft stays abandoned too long": {func(d *liveData) {
			d.Stuck[0].Since = now.Add(-5 * time.Hour)
			d.Recovery = nil
		}, "Finish or close"},
		"a task set aside": {func(d *liveData) {
			d.Stuck[1].SetAside, d.Stuck[1].Rounds = "#40", 3
			d.Recovery = nil
		}, "#40"},
		"the helper's note says only a person can": {func(d *liveData) { d.Recovery.Person = "A person has to look." }, "No agent is working."},
		"the helper paused a connection":           {func(d *liveData) { d.Recovery.Undo = "l-1" }, "No agent is working."},
		"the note is about something else too": {func(d *liveData) {
			d.Recovery.Stuck = append(d.Recovery.Stuck, recoveryStuck{Kind: stuck.NoAgent})
		}, "No agent is working."},
	} {
		d := onItFixture(now)
		c.edit(&d)
		d.agoWords(now)
		n := d.Needs()
		if len(n.All) != 1 || !strings.Contains(n.All[0].Title+n.All[0].Line, c.want) {
			t.Errorf("%s: needs %+v", name, n.All)
		}
	}
}

// Today shows what Mergepace is on, folded, so nothing is out of sight.
func TestTodayShowsWhatMergepaceIsOn(t *testing.T) {
	t.Parallel()
	d := onItFixture(time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC))
	var b strings.Builder
	if err := newWebTest(t).App.pageTemplates("repo").ExecuteTemplate(&b, "livebody", d); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	for _, want := range []string{`id="needs-on-it"`, "Mergepace is on it: 3 things", "What needs you next shows up here.", "Finish or close #7"} {
		if !strings.Contains(body, want) {
			t.Errorf("Today lacks %q", want)
		}
	}
	if strings.Contains(body, `class="today-need-rows"`) {
		t.Error("Today lists something as needing a person")
	}
}

// Tests that failed at random only report: they fold with the suggestions,
// name themselves and when they last failed, and no count has them.
func TestRandomFailuresAreNoRush(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app", Top: &overviewCard{Tone: "warn", Title: "2 things need you", Facts: factsNeeds}, Stuck: stuckLines(changeLinks{}, "acme/app", []stuck.Item{
		{Kind: stuck.FlakyTest, Ref: "3 tests in test", Refs: []string{"TestA", "TestB", "TestC"}, Since: now.Add(-14 * time.Hour), Why: "Why.", Fix: "Copy this task.", Copy: "task"},
		{Kind: stuck.FlakyTest, Ref: "TestRace", Since: now.Add(-14 * time.Hour), Why: "Why.", Fix: "Copy this task.", Copy: "task"},
	})}
	d.agoWords(now)
	n := d.Needs()
	if len(n.All) != 0 || len(n.OnIt) != 0 || len(n.Suggestions) != 2 {
		t.Fatalf("needs %d, on it %d, suggestions %d; want 0, 0, 2", len(n.All), len(n.OnIt), len(n.Suggestions))
	}
	if got := n.Suggestions[0]; got.Title != "Fix a random test failure: TestA and 2 more tests failed together" || !strings.HasPrefix(string(got.LineHTML), "Last failed ") || got.Action == nil || got.Action.Copy == "" {
		t.Errorf("row %+v", got)
	}
	if a := d.Answer(); a.Title != "Nothing needs you" {
		t.Errorf("answer = %q", a.Title)
	}
	tasks, pulls := workStuck(d.Stuck)
	if n := len(needLinesOf(d)) + d.stuckNeedsYou() + len(tasks) + len(pulls); n != 0 {
		t.Errorf("the pill, the digest and Work count %d", n)
	}
	if f := d.FirstNeed(); f != nil {
		t.Errorf("the banner names %+v", f)
	}
}
