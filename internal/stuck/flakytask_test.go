package stuck

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

func TestFlakyItemLinksToOpenTask(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	ev := func(detail string) events.Event {
		return events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.Flaky, Detail: detail}
	}
	f := Facts{Now: now, Repo: "acme/app",
		Events: []events.Event{ev("aaa111 test :: TestRace"), ev("bbb222 test :: TestOther"), ev("ccc333 lint")},
		FlakyTasks: []FlakyTask{
			{Ref: "#9", Title: "Flaky test: TestRaceCondition on start"}, // longer name: not a match
			{Ref: "#12", Title: "Fix flaky testrace (again)", URL: "https://example.test/12"},
			{Ref: "#13", Title: "Polish the linting page"}, // "lint" inside a word: no match
		}}
	got := map[string]Item{}
	for _, it := range Find(f) {
		got[it.Ref] = it
	}
	r := got["TestRace"]
	if r.Kind != FlakyTest || r.Fix != "Being fixed: #12" || r.Copy != "" || r.Link != "https://example.test/12" {
		t.Fatalf("linked item = %+v", r)
	}
	for _, name := range []string{"TestOther", "lint"} {
		if it := got[name]; it.Link != "" || it.Copy == "" {
			t.Fatalf("%s should still offer a copy: %+v", name, it)
		}
	}
}

func TestTaskForFailsClosed(t *testing.T) {
	t.Parallel()
	tasks := []FlakyTask{{Ref: "#1", Title: "a b ab"}}
	for _, name := range []string{"", "  ", "ab", "zzzz"} {
		if _, ok := taskFor(tasks, name); ok {
			t.Fatalf("%q matched", name)
		}
	}
}
