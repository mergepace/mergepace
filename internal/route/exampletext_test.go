package route

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

func TestHasExampleText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"on its own line", ExampleMark + "\n\nDone when: it works.\n", true},
		{"after other lines, with spaces", "Hello\n  " + ExampleMark + "  \nPaths: a", true},
		{"edited away", "Fix the login button.\n\nDone when: it opens.", false},
		{"only part of the line", "Note: " + ExampleMark, false},
		{"empty", "", false},
	} {
		if got := HasExampleText(c.body); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// A task that still holds the example text isn't handed out, and the next
// one is; the queue says what it waits for. Edited, it goes out again.
func TestExampleTextTaskIsNotHandedOut(t *testing.T) {
	t.Parallel()
	router := func(body string) *Router {
		f := &fake{
			issues: []github.Issue{
				{Number: 40, Title: "One", Body: body + "\nPaths: a/x.go", CreatedAt: now.Add(-3 * time.Minute)},
				{Number: 41, Title: "Two", Body: "Paths: b/x.go", CreatedAt: now.Add(-2 * time.Minute)},
			},
			recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
		}
		r := newRouter(t, f)
		r.Log = slog.New(slog.DiscardHandler)
		return r
	}
	r := router(ExampleMark)
	res := next(t, r, "builder-1")
	if res.Status != Assigned || res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("got %+v, want #41 handed out instead", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#40" || res.Skipped[0].Kind != SkipExampleText || res.Skipped[0].With != ExampleTextSays() {
		t.Fatalf("skips: %+v", res.Skipped)
	}
	q, err := router(ExampleMark).Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if q.Ready != 1 {
		t.Fatalf("%d ready, want 1 (%+v)", q.Ready, q.Tasks)
	}
	for _, x := range q.Tasks {
		if held := x.WaitsFor == ExampleTextWaits; held != (x.Ref == "#40") {
			t.Fatalf("%s waits for %q", x.Ref, x.WaitsFor)
		}
	}
	res = next(t, router("Fix the login button."), "builder-1")
	if res.Task == nil || res.Task.Ref != "#40" {
		t.Fatalf("edited: got %+v, want #40", res)
	}
}
