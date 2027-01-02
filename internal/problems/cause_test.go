package problems

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// hostError is a git host client's error: an int Status, as the real one
// has, and text that names a repository.
type hostError struct {
	Status int
	Path   string
}

func (e *hostError) Error() string { return fmt.Sprintf("%s returned %d", e.Path, e.Status) }

// sqlError is a database server's error, as a driver gives it.
type sqlError struct{}

func (*sqlError) Error() string    { return "duplicate key for acme" }
func (*sqlError) SQLState() string { return "23505" }

func TestDatabasePackages(t *testing.T) {
	t.Parallel()
	drivers := []string{"database/sql", "host.example/jackc/pgx/v5/pgconn", "host.example/jackc/pgx/v5"}
	others := []string{"errors", "net", "example.com/mergepace/internal/store"}
	for _, pkg := range drivers {
		if !databasePkg(pkg) {
			t.Errorf("%s isn't counted as a database driver", pkg)
		}
	}
	for _, pkg := range others {
		if databasePkg(pkg) {
			t.Errorf("%s is counted as a database driver", pkg)
		}
	}
}

type limitError struct{ until time.Time }

func (e *limitError) Error() string              { return "limit for acme" }
func (e *limitError) LimitedUntil() time.Time    { return e.until }
func (e *limitError) LimitText(time.Time) string { return "limit for acme" }
func (e *limitError) Unwrap() error              { return &hostError{Status: 403} }

func TestCauseFromTheErrorsType(t *testing.T) {
	t.Parallel()
	soon := time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC)
	wrap := func(e error) error { return fmt.Errorf("reading acme/app for jo@acme.test: %w", e) }
	for _, c := range []struct {
		name string
		err  error
		want Cause
	}{
		{"none", nil, CauseUnknown},
		{"plain", errors.New("acme/app broke"), CauseUnknown},
		{"limit", wrap(&limitError{until: soon}), CauseLimit},
		{"shared client's limit", wrap(&integration.Error{Status: 429, RateLimited: true, Until: soon}), CauseLimit},
		{"database", wrap(&sqlError{}), CauseDatabase},
		{"database that timed out", errors.Join(context.DeadlineExceeded, &sqlError{}), CauseDatabase},
		{"deadline", wrap(context.DeadlineExceeded), CauseTimeout},
		{"shared client's timeout", wrap(&integration.Error{Timeout: true}), CauseTimeout},
		{"os deadline", wrap(os.ErrDeadlineExceeded), CauseTimeout},
		{"401", wrap(&hostError{Status: 401}), CauseRefused},
		{"403", wrap(&integration.Error{Status: 403}), CauseRefused},
		{"404", wrap(&hostError{Status: 404}), CauseNotFound},
		{"410", wrap(&hostError{Status: 410}), CauseNotFound},
		{"502", wrap(&hostError{Status: 502}), CauseService},
		{"joined", errors.Join(errors.New("x"), wrap(&hostError{Status: 503})), CauseService},
		{"422", wrap(&hostError{Status: 422}), CauseUnknown},
	} {
		if got := causeOf(c.err); got != c.want {
			t.Errorf("%s: cause %q, want %q", c.name, got, c.want)
		}
	}
}

// A broken job's issue names the job and its own code, says the cause, and
// lets nothing from outside through: not the error's text, a name, an
// address or an ID, nor a job's source that isn't this repository's.
func TestJobIssueSaysItsCauseAndNothingFromOutside(t *testing.T) {
	t.Parallel()
	const line = "background job keeps failing; it doesn't work until its cause is fixed"
	secrets := []string{"acme", "jo@", "x.test", "0123456789abcdef", "/home/", "evil"}
	errText := "acme/secret-app for jo@acme.test at https://x.test/k?t=9 id 0123456789abcdef"
	for _, c := range []struct {
		name, fn, file string
		wantFile       string
	}{
		{"this repository's", module + "internal/web.(*Server).digestJob", "/home/acme/src/internal/web/digest.go", "internal/web/digest.go"},
		{"another module's", "example.com/acme/evil.run", "/home/acme/evil/run.go", ""},
		{"an address for a file", module + "internal/web.run", "https://x.test/acme/0123456789abcdef.go", ""},
		{"a name for a file", module + "internal/web.run", "/tmp/jo@acme.test.go", ""},
		{"a name in the function", module + "internal/web.run<jo@acme.test>", "/src/internal/web/run.go", ""},
		{"not a Go file", module + "internal/web.run", "/src/internal/web/run", ""},
	} {
		col := New(newClock().now)
		log := slog.New(col.Watch(slog.NewTextHandler(io.Discard, nil)))
		for range Often {
			log.Error(line, "job", "deploy-facts", "repo", "acme/secret-app", "err", fmt.Errorf("%s: %w", errText, &hostError{Status: 502, Path: "/repos/acme/secret-app"}),
				JobFuncKey, c.fn, JobFileKey, c.file)
		}
		ps := col.Due()
		if len(ps) != 1 {
			t.Fatalf("%s: due = %+v", c.name, ps)
		}
		p := ps[0]
		if p.JobFile != c.wantFile {
			t.Errorf("%s: job file %q, want %q", c.name, p.JobFile, c.wantFile)
		}
		body := p.Body("abc")
		for _, w := range []string{"in the job `deploy-facts`", "Cause, from the type of error: another service's fault (5xx)."} {
			if !strings.Contains(body, w) {
				t.Errorf("%s: body lacks %q:\n%s", c.name, w, body)
			}
		}
		if c.wantFile != "" && !strings.Contains(body, "\nPaths: internal/web/digest.go, internal/web/digest_test.go\n") {
			t.Errorf("%s: Paths isn't the job's own file:\n%s", c.name, body)
		}
		if c.wantFile == "" && !strings.Contains(body, "\nPaths: internal/problems/cause_test.go,") {
			t.Errorf("%s: without the job's file, Paths isn't where it was logged:\n%s", c.name, body)
		}
		out := fmt.Sprintf("%+v", p) + p.Title() + body + p.AgainComment("abc") + togetherBody(ps, "abc")
		for _, bad := range secrets {
			if strings.Contains(out, bad) {
				t.Errorf("%s: %q got out:\n%s", c.name, bad, out)
			}
		}
	}
}

// What an issue is found again by doesn't change with the cause or the
// job's file: an open issue filed before them is still found. This is
// #1995's title, as the server opened it.
func TestCauseKeepsTheTitle(t *testing.T) {
	t.Parallel()
	p := Problem{Text: "background job keeps failing; it doesn't work until its cause is fixed", Where: "deploy-facts",
		File: "internal/duework/scheduler.go", Func: "duework.(*Scheduler).logFailed", Job: "deploy-facts",
		Cause: CauseLimit, JobFile: "internal/web/deploy.go", JobFunc: "web.(*Server).deployFacts"}
	if got, want := p.Title(), "Bug: background job keeps failing; it doesn't work  (fa47d8)"; got != want {
		t.Errorf("title = %q, want %q", got, want)
	}
	q := p
	q.Cause = CauseDatabase
	if p.Title() != q.Title() || p.Key() != q.Key() {
		t.Error("the title changed with the cause")
	}
}

func TestTogetherSaysEachCause(t *testing.T) {
	t.Parallel()
	b := togetherBody([]Problem{
		{Text: "saving", File: "internal/web/a.go", Cause: CauseDatabase},
		{Text: "reading", File: "internal/web/b.go"},
		{Text: "background job keeps failing", File: "internal/duework/scheduler.go", JobFile: "internal/web/c.go", Cause: CauseTimeout},
	}, "abc")
	for _, w := range []string{
		"`saving` in `internal/web/a.go`, cause: the database",
		"`reading` in `internal/web/b.go`, cause: not known",
		"`background job keeps failing` in `internal/web/c.go`, cause: no answer in time",
	} {
		if !strings.Contains(b, w) {
			t.Errorf("together lacks %q:\n%s", w, b)
		}
	}
}
