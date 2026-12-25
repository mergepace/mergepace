package problems

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/clienterr"
)

type issue struct {
	title, body string
	labels      []string
	closed      time.Time
	comments    []string
}

type fakeHost struct {
	mu      sync.Mutex
	issues  []*issue
	err     error
	openErr error
}

func (h *fakeHost) FindTitledIssue(_ context.Context, _, _, title string) (int, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.issues) - 1; i >= 0; i-- {
		if h.issues[i].title == title {
			return i + 1, h.issues[i].closed.IsZero(), h.err
		}
	}
	return 0, false, h.err
}
func (h *fakeHost) OpenIssue(_ context.Context, _, _, title, body string, labels []string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.openErr != nil {
		return 0, h.openErr
	}
	h.issues = append(h.issues, &issue{title: title, body: body, labels: labels})
	return len(h.issues), nil
}
func (h *fakeHost) AddComment(_ context.Context, _, _ string, n int, body string) error {
	h.issues[n-1].comments = append(h.issues[n-1].comments, body)
	return nil
}
func (h *fakeHost) ReopenIssue(_ context.Context, _, _ string, n int) error {
	h.issues[n-1].closed = time.Time{}
	return nil
}
func (h *fakeHost) ClosedAt(_ context.Context, _, _ string, n int) (time.Time, error) {
	return h.issues[n-1].closed, nil
}

type fakeKeys struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (k *fakeKeys) ClaimEventOnce(_ context.Context, repo, key string, _ time.Time) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.seen[key] {
		return false, nil
	}
	k.seen[key] = true
	return true, nil
}
func (k *fakeKeys) ForgetEventOnce(_ context.Context, _, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.seen, key)
	return nil
}

func setup() (*clock, *fakeHost, *fakeKeys, *Filer) {
	clk, h, k := newClock(), &fakeHost{}, &fakeKeys{seen: map[string]bool{}}
	return clk, h, k, &Filer{Repo: "acme/app", Labels: []string{"bug", "agent-ready"}, Version: "abc", Issues: h, Keys: k,
		Log: slog.New(slog.DiscardHandler), Now: clk.now, Started: clk.now()}
}

func crashed(name string) Problem {
	return Problem{Text: "panic in a handler", File: "internal/web/" + name + ".go", Func: "web." + name, Crash: true}
}

func TestOneIssuePerProblem(t *testing.T) {
	t.Parallel()
	clk, h, _, f := setup()
	ctx := context.Background()
	c, other := New(clk.now), New(clk.now) // two server copies
	c.add(crashed("a"))
	other.add(crashed("a"))
	if !f.File(ctx, c) || !f.File(ctx, other) {
		t.Fatal("not written")
	}
	clk.add(25 * time.Hour) // another day, still open
	c.add(crashed("a"))
	f.File(ctx, c)
	if len(h.issues) != 1 || len(h.issues[0].comments) != 0 {
		t.Fatalf("issues = %+v, want one with no comment", h.issues)
	}
	if got := strings.Join(h.issues[0].labels, ","); got != "bug,agent-ready" {
		t.Errorf("labels = %s", got)
	}
}

// #675 (owner, 2026-12-24): agents may take a new issue as Mergepace wrote
// it, so its exact text is kept. Every other one waits for a person, as
// before.
func TestNewIssueTextIsKeptForAgents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	many := make([]Problem, Together)
	for i := range many {
		many[i] = crashed(fmt.Sprint("f", i))
	}
	cut := crashed("a")
	cut.Text, cut.Cut = "couldn't read …", true
	for _, c := range []struct {
		name string
		ps   []Problem
		want int
	}{
		{"a crash", []Problem{crashed("a")}, 1},
		{"something from outside was cut out of it", []Problem{cut}, 0},
		{"a report anyone signed in can send", []Problem{{Text: clienterr.Message, File: "internal/clienterr/handler.go", Crash: true}}, 0},
		{"many at once", many, 0},
	} {
		clk, h, _, f := setup()
		kept := map[int]string{}
		f.Approve = func(_ context.Context, repo string, n int, body string) error {
			if repo != "acme/app" {
				t.Errorf("%s: kept for %s", c.name, repo)
			}
			kept[n] = body
			return errors.New("down") // the issue is written either way
		}
		col := New(clk.now)
		for _, p := range c.ps {
			col.add(p)
		}
		if !f.File(ctx, col) || len(h.issues) != 1 {
			t.Fatalf("%s: %d issues, want 1", c.name, len(h.issues))
		}
		if len(kept) != c.want || (c.want == 1 && kept[1] != h.issues[0].body) {
			t.Errorf("%s: kept %v, want %d", c.name, kept, c.want)
		}
		clear(kept)
		h.issues[0].closed = clk.now()
		clk.add(48 * time.Hour)
		f.Started, f.Version = clk.now(), "def"
		again := New(clk.now)
		again.add(crashed("a"))
		f.File(ctx, again)
		if c.name == "a crash" && len(kept) != 0 {
			t.Errorf("an issue opened again was kept again: %v", kept)
		}
	}
}

func TestManyAtOnceAreOneIssue(t *testing.T) {
	t.Parallel()
	clk, h, _, f := setup()
	c := New(clk.now)
	for i := range Together {
		c.add(crashed(fmt.Sprint("f", i)))
	}
	if !f.File(context.Background(), c) || len(h.issues) != 1 || h.issues[0].title != togetherTitle {
		t.Fatalf("issues = %+v, want the one for all", h.issues)
	}
	if len(togetherTitle) > maxTitle {
		t.Error("title too long")
	}
}

func TestAtMostTenNewADay(t *testing.T) {
	t.Parallel()
	clk, h, _, f := setup()
	for i := range MaxNewADay + 3 {
		c := New(clk.now)
		c.add(crashed(fmt.Sprint("f", i)))
		f.File(context.Background(), c)
	}
	if len(h.issues) != MaxNewADay {
		t.Fatalf("%d issues, want %d", len(h.issues), MaxNewADay)
	}
}

// #578: the issue is written through the shared writer
// (apperrors.FileIssue): an issue that couldn't be opened gives the day's
// room back, so a failed write never uses up one of the day's issues.
func TestFailedOpenGivesTheDayBack(t *testing.T) {
	t.Parallel()
	clk, h, k, f := setup()
	h.openErr = errors.New("down")
	c := New(clk.now)
	c.add(crashed("a"))
	if f.File(context.Background(), c) {
		t.Fatal("a failed open counts as written")
	}
	for key := range k.seen {
		if strings.HasPrefix(key, "problem-") {
			t.Errorf("the day's room %q was kept after the open failed", key)
		}
	}
	h.openErr = nil
	clk.add(time.Minute)
	if !f.File(context.Background(), c) || len(h.issues) != 1 {
		t.Fatalf("%d issues after the host came back, want 1", len(h.issues))
	}
}

// A closed issue opens again only for a server that can hold the fix.
func TestClosedIssueOpensAgainOnANewerServer(t *testing.T) {
	t.Parallel()
	clk, h, _, f := setup()
	ctx := context.Background()
	c := New(clk.now)
	c.add(crashed("a"))
	f.File(ctx, c)
	clk.add(time.Hour)
	h.issues[0].closed = clk.now()
	clk.add(time.Hour)
	c.add(crashed("a"))
	f.File(ctx, c)
	if h.issues[0].closed.IsZero() {
		t.Fatal("opened again by the server that was running before the fix")
	}
	f.Version, f.Started = "def", clk.now() // the next deploy, the same day
	c.add(crashed("a"))
	f.File(ctx, c)
	if !h.issues[0].closed.IsZero() || len(h.issues[0].comments) != 1 || len(h.issues) != 1 {
		t.Fatalf("issue = %+v, want it open again with one comment", h.issues[0])
	}
}

func TestFailedWriteIsTriedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, k := &fakeHost{err: errors.New("down")}, &fakeKeys{seen: map[string]bool{}}
		f := &Filer{Repo: "acme/app", Issues: h, Keys: k, Log: slog.New(slog.DiscardHandler), Now: time.Now, Started: time.Now()}
		c := New(time.Now)
		ctx, cancel := context.WithCancel(t.Context())
		go f.Run(ctx, c)
		c.add(crashed("a"))
		time.Sleep(2 * gather)
		synctest.Wait()
		h.mu.Lock()
		if len(h.issues) != 0 {
			t.Error("written while the host was down")
		}
		h.err = nil
		h.mu.Unlock()
		time.Sleep(2 * retry)
		synctest.Wait()
		if len(h.issues) != 1 {
			t.Errorf("%d issues after the host came back, want 1", len(h.issues))
		}
		cancel()
		synctest.Wait()
	})
}

type fakeCases struct {
	mu    sync.Mutex
	open  map[string]int64 // the open case of each kind
	saved []string         // the kind of each sighting
	opens int
	err   error
}

func (c *fakeCases) SawServerError(_ context.Context, key, _, _ string, _ time.Time) (int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, false, c.err
	}
	c.saved = append(c.saved, key)
	if id, ok := c.open[key]; ok {
		return id, false, nil
	}
	c.opens++
	c.open[key] = int64(c.opens)
	return int64(c.opens), true, nil
}

// Each kind makes one case, seen again it moves on, and with no repository
// (no issues) the cases are still made.
func TestEachKindMakesOneCase(t *testing.T) {
	t.Parallel()
	for _, withIssues := range []bool{true, false} {
		clk, h, _, f := setup()
		cs := &fakeCases{open: map[string]int64{}}
		f.Cases = cs
		if !withIssues {
			f.Issues, f.Keys = nil, nil
		}
		c := New(clk.now)
		c.add(crashed("a"))
		c.add(crashed("b"))
		if !f.File(context.Background(), c) {
			t.Fatal("not written")
		}
		clk.add(25 * time.Hour)
		c.add(crashed("a"))
		f.File(context.Background(), c)
		if cs.opens != 2 || len(cs.saved) != 3 {
			t.Errorf("issues %v: %d cases opened, %d sightings; want 2 and 3", withIssues, cs.opens, len(cs.saved))
		}
		if want := map[bool]int{true: 2, false: 0}[withIssues]; len(h.issues) != want {
			t.Errorf("issues %v: %d issues, want %d", withIssues, len(h.issues), want)
		}
	}
}

// A case that couldn't be saved never stops the issue, and an issue that
// couldn't be opened never stops the case; each is tried again.
func TestCaseAndIssueDontStopEachOther(t *testing.T) {
	t.Parallel()
	clk, h, _, f := setup()
	cs := &fakeCases{open: map[string]int64{}, err: errors.New("db down")}
	f.Cases = cs
	c := New(clk.now)
	c.add(crashed("a"))
	if f.File(context.Background(), c) || len(h.issues) != 1 {
		t.Fatalf("case down: ok or %d issues, want a retry and 1 issue", len(h.issues))
	}
	cs.mu.Lock()
	cs.err = nil
	cs.mu.Unlock()
	if !f.File(context.Background(), c) || cs.opens != 1 || len(h.issues) != 1 {
		t.Fatalf("retry: %d cases, %d issues, want 1 and 1", cs.opens, len(h.issues))
	}

	clk2, h2, _, f2 := setup()
	cs2 := &fakeCases{open: map[string]int64{}}
	f2.Cases, h2.err = cs2, errors.New("host down")
	c2 := New(clk2.now)
	c2.add(crashed("b"))
	if f2.File(context.Background(), c2) || cs2.opens != 1 {
		t.Fatalf("issue down: %d cases, want the case saved and a retry", cs2.opens)
	}
}

// A background job that keeps failing makes a case through the error line
// the scheduler already logs, one for each job.
func TestStoppedJobMakesACase(t *testing.T) {
	t.Parallel()
	clk, _, _, f := setup()
	cs := &fakeCases{open: map[string]int64{}}
	f.Cases, f.Issues, f.Keys = cs, nil, nil
	c := New(clk.now)
	log := slog.New(c.Watch(slog.NewTextHandler(io.Discard, nil)))
	for range Often {
		log.Error("background job keeps failing; it doesn't work until its cause is fixed", "job", "digest", "repo", "acme/app", "failures", 5, "err", errors.New("boom"))
		log.Error("background job keeps failing; it doesn't work until its cause is fixed", "job", "sweep", "repo", "acme/app", "failures", 5, "err", errors.New("boom"))
	}
	if !f.File(context.Background(), c) || cs.opens != 2 {
		t.Fatalf("%d cases for two stopped jobs, want 2 (%v)", cs.opens, cs.saved)
	}
}
