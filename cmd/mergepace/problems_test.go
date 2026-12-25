package main

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/problems"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// The git host's issue writer is what the server gives the reports: when it
// stops fitting, they would be off with only a log line.
var _ problems.Issues = github.IssueWriter{}

// #544: issues for server errors are on only with a repository; without the
// GitHub App or the database one line says what is missing.
func TestProblemsFrom(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, repo string
		on         bool
		says       string
	}{
		{"unset", "", false, ""},
		{"not a repository", "acme", false, "must be a repository"},
		{"set", " acme/app ", true, ""},
	} {
		var buf bytes.Buffer
		p := problemsFrom(func(string) string { return c.repo }, time.Now, slog.New(slog.NewTextHandler(&buf, nil)))
		if on := p.repo != ""; on != c.on || p.seen == nil {
			t.Errorf("%s: on %v, want %v", c.name, on, c.on)
		}
		if got := buf.String(); (c.says == "") != (got == "") || !strings.Contains(got, c.says) {
			t.Errorf("%s: logged %q, want %q", c.name, got, c.says)
		}
		p.start(context.Background(), nil, nil, "", nil, operatorTold{})
		if c.on && !strings.Contains(buf.String(), "need the GitHub App and the database") {
			t.Errorf("%s: no line says what is missing: %q", c.name, buf.String())
		}
		p.watch.Error("still logged")
		if !strings.Contains(buf.String(), "still logged") {
			t.Errorf("%s: the log lost a line", c.name)
		}
	}
}

type keptTexts struct {
	route.TaskTextStore
	got []string
}

func (k *keptTexts) ApproveTaskText(_ context.Context, repo, task, key, by string, _, hostAt time.Time) error {
	k.got = append(k.got, repo, task, key, by, hostAt.Format(time.DateOnly))
	return nil
}

// #675: a new issue's text is kept as Mergepace's own words, never as a
// person's approval, for exactly that text.
func TestOwnIssueText(t *testing.T) {
	t.Parallel()
	k := &keptTexts{}
	if err := ownIssueText(k, time.Now)(context.Background(), "acme/app", 12, "Why: x"); err != nil {
		t.Fatal(err)
	}
	want := []string{"acme/app", "#12", route.TextKey("Why: x"), route.OwnTaskText, "0001-01-01"}
	if !slices.Equal(k.got, want) {
		t.Errorf("kept %q, want %q", k.got, want)
	}
}

// #736: the errors are counted without a repository, and a case that can't
// be saved without the database says so and wakes nothing.
func TestErrorsAreCountedWithoutARepository(t *testing.T) {
	t.Parallel()
	p := problemsFrom(func(string) string { return "" }, time.Now, slog.New(slog.DiscardHandler))
	if p.repo != "" || p.seen == nil {
		t.Fatalf("repo %q, collector %v: want no issues but errors counted", p.repo, p.seen)
	}
	woke := false
	e := errorCases{conn: func() *store.DB { return nil }, wake: func() { woke = true }}
	if _, _, err := e.SawServerError(context.Background(), "k", "t", "v", time.Now()); err == nil || woke {
		t.Fatalf("no database: err %v, woke %v", err, woke)
	}
	keepErrorCases(nil, e.conn, duework.Requests, slog.New(slog.DiscardHandler))(context.Background()) // returns at once
}

// The git host's issue writer is what the tasks from a team's errors go to
// where app_errors.tasks_in is issues, and its client takes a label off.
var (
	_ apperrors.IssueHost   = github.IssueWriter{}
	_ apperrors.IssueLabels = (*github.Client)(nil)
)

type listTasks struct{ got []string }

func (l *listTasks) PutErrorTask(_ context.Context, _ string, t apperrors.Task) error {
	l.got = append(l.got, t.Ref)
	return nil
}

type issuesHost struct{ opened []string }

func (h *issuesHost) FindTitledIssue(context.Context, string, string, string) (int, bool, error) {
	return 0, false, nil
}
func (h *issuesHost) OpenIssue(_ context.Context, _, _, title, _ string, _ []string) (int, error) {
	h.opened = append(h.opened, title)
	return len(h.opened), nil
}
func (h *issuesHost) AddComment(context.Context, string, string, int, string) error { return nil }
func (h *issuesHost) ReopenIssue(context.Context, string, string, int) error        { return nil }
func (h *issuesHost) ClosedAt(context.Context, string, string, int) (time.Time, error) {
	return time.Time{}, nil
}

// #578: a task goes to issues only where app_errors.tasks_in in force says
// issues and the code host can write them; anything else (list, a value
// that can't be read, no connection) keeps it on Mergepace's own list.
func TestErrorTasksGoWhereTasksInSays(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, in string
		host     bool
		issue    bool
	}{
		{"issues", config.AppErrorsIssues, true, true},
		{"issues, no code host", config.AppErrorsIssues, false, false},
		{"list", config.AppErrorsList, true, false},
		{"can't be read", "", true, false},
	} {
		list, host := &listTasks{}, &issuesHost{}
		e := errorTasksIn{list: list, in: func(string) string { return c.in }}
		if c.host {
			e.issues.Host = host
		}
		if err := e.PutErrorTask(context.Background(), "acme/app", apperrors.Task{Ref: "err-1", Title: "Fix the error", By: apperrors.FixBy}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := len(host.opened) == 1; got != c.issue || len(list.got) == 1 == c.issue {
			t.Errorf("%s: issues %v, list %v; want an issue %v", c.name, host.opened, list.got, c.issue)
		}
	}
}
