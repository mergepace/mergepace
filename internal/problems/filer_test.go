package problems

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type issue struct {
	title, body string
	labels      []string
	closed      time.Time
	comments    []string
}

type fakeHost struct {
	mu     sync.Mutex
	issues []*issue
	err    error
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
