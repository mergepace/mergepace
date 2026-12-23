package stuck

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// Tests that only ever failed in one run are one item; fewer than three, or
// tests from different runs, stay one each (#479).
func TestFlakyTogether(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	names := func(n int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("TestCase%02d", i+1))
		}
		return out
	}
	ev := func(ago int, commit, job string, tests ...string) events.Event {
		return events.Event{At: now.Add(-time.Duration(ago) * time.Hour), Repo: "acme/app", Kind: events.Flaky, Detail: events.FlakyDetail(commit, job, tests)}
	}
	var apart []events.Event
	for i, n := range names(8) {
		apart = append(apart, ev(8-i, fmt.Sprintf("c%d", i), "test", n))
	}
	each := func(n int) (out []FlakyTask) {
		for i, name := range names(n) {
			out = append(out, FlakyTask{Ref: fmt.Sprintf("#%d", i+1), Title: "Flaky test: " + name})
		}
		return out
	}
	for name, tc := range map[string]struct {
		evs   []events.Event
		tasks []FlakyTask
		refs  []string
		fix   string // in the first item's Fix
	}{
		"8 in one run":         {[]events.Event{ev(1, "aaa", "test (web-1)", names(8)...)}, nil, []string{"8 tests in test (web-1)"}, "8 tests failed together in test (web-1)"},
		"2 in one run":         {[]events.Event{ev(1, "aaa", "test", names(2)...)}, nil, []string{"TestCase01", "TestCase02"}, "Flaky test: TestCase01"},
		"8 from 8 runs":        {apart, nil, names(8), "Flaky test: TestCase01"},
		"one failed twice":     {[]events.Event{ev(1, "aaa", "test", names(4)...), ev(2, "bbb", "test", "TestCase01")}, nil, []string{"3 tests in test", "TestCase01"}, "3 tests failed together"},
		"their issue is open":  {[]events.Event{ev(1, "aaa", "test", names(3)...)}, []FlakyTask{{Ref: "#8", Title: "Flaky test: something"}, {Ref: "#9", Title: "Flaky tests: test"}}, []string{"3 tests in test"}, "Being fixed: #9"},
		"each has a task":      {[]events.Event{ev(1, "aaa", "test", names(3)...)}, each(3), []string{"3 tests in test"}, "Being fixed: #1, #2 and #3"},
		"only two have a task": {[]events.Event{ev(1, "aaa", "test", names(3)...)}, each(2), []string{"3 tests in test"}, "Copy this task"},
	} {
		got := Find(Facts{Now: now, Repo: "acme/app", Events: tc.evs, FlakyTasks: tc.tasks})
		var refs []string
		for _, it := range got {
			refs = append(refs, it.Ref)
		}
		if strings.Join(refs, "|") != strings.Join(tc.refs, "|") {
			t.Errorf("%s: items %q, want %q", name, refs, tc.refs)
			continue
		}
		if !strings.Contains(got[0].Fix, tc.fix) {
			t.Errorf("%s: fix %q, want %q in it", name, got[0].Fix, tc.fix)
		}
	}
}

// A long list is named up to a limit, and says how many more there are.
func TestFlakyTogetherLongList(t *testing.T) {
	t.Parallel()
	var g []*flakyUnit
	for i := range 25 {
		g = append(g, &flakyUnit{name: fmt.Sprintf("Test%02d", i), job: "test"})
	}
	it := flakyGroupItem(g, nil)
	if !strings.Contains(it.Why, "Test19 and 5 more") || strings.Contains(it.Why, "Test20") || len(it.Refs) != 25 {
		t.Errorf("item %+v", it)
	}
}
