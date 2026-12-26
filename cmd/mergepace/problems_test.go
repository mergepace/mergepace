package main

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/operator"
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
	keepErrorCases(nil, e.conn, operatorTold{}, slog.New(slog.DiscardHandler))(context.Background()) // returns at once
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

// onceDue is due work in memory: each server-wide job is due until its
// first run ends.
type onceDue struct {
	mu   sync.Mutex
	done map[string]bool
}

func (o *onceDue) SyncDueWork(context.Context, string, []string, time.Time) (int64, int64, error) {
	return 0, 0, nil
}
func (o *onceDue) WakeDueWork(context.Context, string, string, time.Time) error { return nil }
func (o *onceDue) DueWork(_ context.Context, jobs []string, now time.Time, _ int) (out []store.DuePair, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, j := range jobs {
		if !o.done[j] {
			out = append(out, store.DuePair{Job: j, Next: now})
		}
	}
	return out, nil
}
func (o *onceDue) TakeDueWork(context.Context, string, string, string, time.Time, time.Time) (bool, int, error) {
	return true, 0, nil
}
func (o *onceDue) DoneDueWork(_ context.Context, job, _, _ string, _, _ time.Time, _ int) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.done[job] = true
	return true, nil
}

// The operator's error cases and the error fixes have no loop of their own:
// the scheduler's loop runs them, only when they are marked for it
// (duework.Job.Loop).
func TestKeptJobsRunInAlwaysMode(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	for name, keep := range map[string]func(due *duework.Scheduler, ran func()) func(context.Context){
		"error cases": func(due *duework.Scheduler, ran func()) func(context.Context) {
			return keepErrorCases(due, func() *store.DB { ran(); return nil }, operatorTold{}, log)
		},
		"error fixes": func(due *duework.Scheduler, ran func()) func(context.Context) {
			return keepJob(due, jobErrorFixes, func(context.Context, time.Time) (time.Time, error) { ran(); return time.Time{}, nil }, log)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				due, err := duework.New(&onceDue{done: map[string]bool{}}, duework.Options{Holder: "copy-a", Now: time.Now, Log: log})
				if err != nil {
					t.Fatal(err)
				}
				var runs atomic.Int32
				ctx, cancel := context.WithCancel(t.Context())
				var on sync.WaitGroup
				on.Go(func() { keep(due, func() { runs.Add(1) })(ctx) })
				on.Go(func() { due.Loop(ctx, 1, nil) })
				time.Sleep(time.Minute)
				synctest.Wait()
				cancel()
				on.Wait()
				if n := runs.Load(); n != 1 {
					t.Fatalf("%d runs in a minute, want 1", n)
				}
			})
		})
	}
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

// noErrorCases is a database with no open error case.
type noErrorCases struct{}

func (noErrorCases) OpenErrorCases(context.Context) ([]operator.ErrorCase, error) { return nil, nil }
func (noErrorCases) CloseErrorCase(context.Context, int64, string, time.Time) (bool, error) {
	return false, nil
}

// highConns is connections at 90% for a while: the case opens on the
// running version.
type highConns struct{ opened []string }

func (*highConns) ReadConnUse(context.Context) (operator.ConnUse, error) {
	return operator.ConnUse{InUse: 9, Most: 10}, nil
}
func (*highConns) MarkConnOver(_ context.Context, now time.Time) (time.Time, error) {
	return now.Add(-time.Hour), nil
}
func (*highConns) ClearConnOver(context.Context) error { return nil }
func (h *highConns) OpenConnCase(_ context.Context, title string, _ time.Time) (int64, bool, error) {
	h.opened = append(h.opened, title)
	return 1, true, nil
}
func (*highConns) CloseConnCase(context.Context, string, time.Time) (bool, error) { return false, nil }

// #1208: the server cases' job reads the connections on each look, and
// with no error case open it still looks again at the connections' pace
// instead of sleeping until a new case wakes it.
func TestServerCasesPassWatchesConnections(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	h := &highConns{}
	next, err := serverCasesPass(context.Background(), noErrorCases{}, h, "v2", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.opened) != 1 {
		t.Fatalf("opened %v, want the case about connections", h.opened)
	}
	if !next.Equal(now.Add(operator.ConnLook)) {
		t.Fatalf("next %v, want a look in %v", next, operator.ConnLook)
	}
}
