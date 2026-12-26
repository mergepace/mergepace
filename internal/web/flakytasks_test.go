package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// #67: Stuck's flaky-test items take their linked task from the router's
// saved list and never read the git host for it: with nothing read yet, the
// item still offers the copy.
func TestStuckFlakyTestNeedsNoTaskRead(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	now := time.Now()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Flaky, At: now.Add(-time.Hour), Detail: "aaa111 test :: TestRace"})
	if got := flakyTasksOf(app.Router, "acme/app"); len(got) != 0 {
		t.Fatalf("tasks before any read: %+v", got)
	}
	items := app.stuckNow(context.Background(), "acme/app", route.Status{}, nil)
	for _, it := range items {
		if it.Ref == "TestRace" {
			if it.Copy == "" || it.Link != "" {
				t.Fatalf("item with no open task = %+v, want a task to copy", it)
			}
			return
		}
	}
	t.Fatalf("no flaky item in %+v", items)
}

// #67: a flaky-test item's task link reaches its row, and only a web address
// does (task links are outside text).
func TestStuckLinesFlakyTestLink(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ link, want string }{
		{"https://example.com/issues/12", "https://example.com/issues/12"},
		{"http://example.com/issues/12", "http://example.com/issues/12"},
		{"javascript:alert(1)", ""},
		{"", ""},
	} {
		items := []stuck.Item{{Kind: stuck.FlakyTest, Ref: "TestRace", Link: tc.link}}
		got := stuckLines(changeLinks{}, "acme/app", items)
		if len(got) != 1 || got[0].URL != tc.want {
			t.Errorf("link %q: row = %+v, want URL %q", tc.link, got, tc.want)
		}
	}
}
