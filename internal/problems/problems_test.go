package problems

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/taskform"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)} }
func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func watched(clk *clock) (*Collector, *slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	c := New(clk.now)
	return c, slog.New(c.Watch(slog.NewTextHandler(&buf, nil))), &buf
}

func crash(name string) { panic("secret of " + name) }

func TestCrashIsDueAtOnce(t *testing.T) {
	t.Parallel()
	c, log, buf := watched(newClock())
	g := &safe.Guard{Log: log}
	g.Do("digest", func() { crash("acme/app") })
	select {
	case <-c.Ready():
	default:
		t.Fatal("no signal for a crash")
	}
	ps := c.Due()
	if len(ps) != 1 {
		t.Fatalf("due = %+v, want the one crash", ps)
	}
	p := ps[0]
	if !p.Crash || p.File != "internal/problems/problems_test.go" || p.Func != "problems.crash" || p.Where != "digest" {
		t.Errorf("problem = %+v, want the function that panicked", p)
	}
	if !strings.Contains(p.Title(), "crash in crash") {
		t.Errorf("title = %q", p.Title())
	}
	if !strings.Contains(buf.String(), "secret of acme/app") {
		t.Error("the log lost the line")
	}
	if all := fmt.Sprintf("%+v", p) + p.Title() + p.Body("abc"); strings.Contains(all, "acme") || strings.Contains(all, "secret of") {
		t.Errorf("the panic's value got out: %s", all)
	}
	if len(c.Due()) != 0 {
		t.Error("due twice")
	}
}

func TestErrorIsDueTheThirdTimeInAnHour(t *testing.T) {
	t.Parallel()
	clk := newClock()
	c, log, _ := watched(clk)
	fail := func() { log.Error("saving a usage report", "err", errors.New("x")) }
	fail()
	clk.add(40 * time.Minute)
	fail()
	clk.add(40 * time.Minute) // the first is over an hour old
	fail()
	if n := len(c.Due()); n != 0 {
		t.Fatalf("%d due after 3 in 80 minutes, want 0", n)
	}
	clk.add(time.Minute)
	fail()
	ps := c.Due()
	if len(ps) != 1 || ps[0].Kind != "*errors.errorString" || ps[0].File != "internal/problems/problems_test.go" {
		t.Fatalf("due = %+v, want one", ps)
	}
}

func TestWhatIsNotAProblem(t *testing.T) {
	t.Parallel()
	c, log, _ := watched(newClock())
	for range 5 {
		log.Warn("dispatcher: slow")
		log.Info("server error")
		log.Error("next", "err", fmt.Errorf("reading: %w", context.Canceled))
		log.Warn("server error", "status", 503, "route", "GET /readyz")
	}
	if ps := c.Due(); len(ps) != 0 {
		t.Fatalf("due = %+v, want none", ps)
	}
}

func TestServerErrorsAreOneKindPerRoute(t *testing.T) {
	t.Parallel()
	c, log, _ := watched(newClock())
	for range 3 {
		log.Warn("server error", "status", 500, "route", "GET /r/{owner}/{name}/report")
		log.Warn("server error", "status", 500, "route", "GET /r/{owner}/{name}/today")
	}
	ps := c.Due()
	if len(ps) != 2 || ps[0].Title() == ps[1].Title() {
		t.Fatalf("due = %+v, want two with their own titles", ps)
	}
}

// Nothing from outside may reach the public issue, whichever attribute or
// part of a line holds it.
func TestNothingFromOutsideGetsOut(t *testing.T) {
	t.Parallel()
	c, log, _ := watched(newClock())
	log = log.With("repo", "acme/secret-app")
	for range 3 {
		log.Error("launchers: saving acme/secret-app for jo@acme.test at https://x.test/k?t=9 0123456789abcdef", "err", errors.New("jo@acme.test"),
			"login", "jo-acme", "route", "GET /r/acme?x=<jo-acme>", "job", "jo-acme\nx", "tool", "`jo-acme`")
	}
	ps := c.Due()
	if len(ps) != 1 {
		t.Fatalf("due = %+v", ps)
	}
	if !ps[0].Cut {
		t.Error("the line doesn't say that something was cut out of it")
	}
	out := fmt.Sprintf("%+v", ps[0]) + ps[0].Title() + ps[0].Body("abc") + ps[0].AgainComment("abc") + togetherBody(ps, "abc")
	for _, bad := range []string{"acme", "x.test", "0123456789abcdef"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q got out:\n%s", bad, out)
		}
	}
}

func TestKindsAreBounded(t *testing.T) {
	t.Parallel()
	clk := newClock()
	c := New(clk.now)
	for i := range maxKinds + 50 {
		c.add(Problem{Text: fmt.Sprint(i)})
	}
	if n := len(c.kinds); n != maxKinds {
		t.Fatalf("%d kinds kept, want %d", n, maxKinds)
	}
	clk.add(2 * Window)
	c.add(Problem{Text: "new"})
	if n := len(c.kinds); n != 1 {
		t.Fatalf("%d kinds kept after they went old, want 1", n)
	}
}

func TestTitleFitsAndStays(t *testing.T) {
	t.Parallel()
	p := Problem{Text: strings.Repeat("a long line ", 20), File: "internal/web/x.go", Func: "web.x"}
	if n := len([]rune(p.Title())); n > maxTitle {
		t.Errorf("title is %d characters: %q", n, p.Title())
	}
	q := p
	q.Count, q.Stack, q.Kind = 9, []string{"internal/web/x.go:99 web.x"}, "*x"
	if p.Title() != q.Title() {
		t.Error("the title changed with the count, the lines or the error's type")
	}
}

func TestBodyNamesTheFilesToChange(t *testing.T) {
	t.Parallel()
	b := Problem{Text: "saving", File: "internal/web/usage.go", Func: "web.(*Server).save", Count: 3}.Body("abc123")
	if !strings.Contains(b, "\nPaths: internal/web/usage.go, internal/web/usage_test.go\n") {
		t.Errorf("no Paths line:\n%s", b)
	}
	if !strings.Contains(b, "Version: `abc123`") {
		t.Error("no version")
	}
}

// Every line in Warnings is one the server really writes: a reworded one
// would stop making issues without a word.
func TestWarningsAreStillLogged(t *testing.T) {
	t.Parallel()
	var src strings.Builder
	err := filepath.WalkDir("../web", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		src.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range Warnings {
		// Warn("…" or WarnContext(ctx, "…": the second carries the request ID.
		if !strings.Contains(src.String(), `Warn("`+w+`"`) && !strings.Contains(src.String(), `WarnContext(ctx, "`+w+`"`) {
			t.Errorf("no code logs %q any more: change it here too", w)
		}
	}
}

// Server error issues are tasks in the one layout: the task reader finds
// their Done when and files, and the small line is last.
func TestIssuesAreTasksInTheOneLayout(t *testing.T) {
	t.Parallel()
	one := Problem{Text: "saving", File: "internal/web/usage.go", Func: "web.(*Server).save", Count: 3}
	for name, b := range map[string]string{
		"one":      one.Body("abc123"),
		"together": togetherBody([]Problem{one, {Text: "reading", Count: 2}}, "abc123"),
	} {
		form := taskform.Read(b)
		if len(form.DoneWhen) != 1 {
			t.Errorf("%s: Done when read as %q:\n%s", name, form.DoneWhen, b)
		}
		if !strings.HasSuffix(b, "</sub>") || !strings.Contains(b, "\n\nDone when:\n- [ ] ") {
			t.Errorf("%s: not the layout:\n%s", name, b)
		}
	}
	if got := strings.Join(taskform.Read(one.Body("abc123")).PathNames(), ","); got != "internal/web/usage.go,internal/web/usage_test.go" {
		t.Errorf("files read as %q", got)
	}
}
