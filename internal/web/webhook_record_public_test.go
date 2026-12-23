package web

import (
	"log/slog"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// A merge into a repository the delivery says is public is marked so the
// monthly cap leaves it out; one with no visibility, or private or
// internal, isn't (fail closed: it counts).
func TestRecordMergeMarksPublic(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		vis  string
		want bool
	}{{"public", true}, {"private", false}, {"internal", false}, {"", false}} {
		s := &Server{Events: &events.Log{}, Log: slog.New(slog.DiscardHandler), Now: time.Now}
		pr := &webhookPR{Number: 7, Merged: true}
		pr.User.Login = "builder[bot]"
		pr.Head.Ref = "feat/7"
		pr.Head.Repo, pr.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app", Visibility: c.vis}
		s.recordEvents("pull_request", "closed", "acme/app", "main", pr, nil, nil)
		list, _ := s.Events.Pending()
		got, seen := false, false
		for _, e := range list {
			if e.Kind == events.PRMerged && e.PR == 7 {
				got, seen = e.RepoPublic, true
			}
		}
		if !seen || got != c.want {
			t.Errorf("visibility %q: merge seen %v, public %v; want %v", c.vis, seen, got, c.want)
		}
	}
}

// A merge keeps the pull request's title (one line, cut) for Merged today.
func TestRecordMergeKeepsTitle(t *testing.T) {
	t.Parallel()
	s := &Server{Events: &events.Log{}, Log: slog.New(slog.DiscardHandler), Now: time.Now}
	pr := &webhookPR{Number: 9, Merged: true, Title: "Add  dark\nmode"}
	pr.User.Login = "builder[bot]"
	pr.Head.Ref = "feat/9"
	pr.Head.Repo, pr.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
	s.recordEvents("pull_request", "closed", "acme/app", "main", pr, nil, nil)
	list, _ := s.Events.Pending()
	for _, e := range list {
		if e.Kind == events.PRMerged && e.PR == 9 {
			if e.Title != "Add dark mode" {
				t.Fatalf("title %q, want %q", e.Title, "Add dark mode")
			}
			return
		}
	}
	t.Fatal("no merge event")
}
