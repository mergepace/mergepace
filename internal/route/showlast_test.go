package route

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// holdPulls holds the open pull request list read while hold is set, and
// counts those reads.
type holdPulls struct {
	*fake
	mu      sync.Mutex
	hold    chan struct{}
	entered chan struct{}
	reads   int
}

func (h *holdPulls) OpenPulls(ctx context.Context, o, n string) ([]github.PullRequest, error) {
	h.mu.Lock()
	h.reads++
	hold, open := h.hold, slices.Clone(h.fake.open)
	h.mu.Unlock()
	if hold != nil {
		h.entered <- struct{}{}
		<-hold
	}
	return open, nil
}

func (f *holdPulls) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}

func prs(st Status) []int {
	var out []int
	for _, f := range st.InFlight {
		out = append(out, f.PR)
	}
	return out
}

// within fails the test when fn hasn't returned long after it should have:
// it waited for a read that is held.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s waited for the read held in flight", what)
	}
}

// After a webhook, pages (ShowLast) get the last snapshot at once while
// one fresh read runs behind, however many ask; OnRebuilt is told once
// when it is in, and the next page shows it. A decision (Fresh) still
// waits for that read.
func TestShowLastServesLastWhileRebuilding(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.open = []github.PullRequest{pull(7, "aaa", now.Add(-time.Hour))}
	f.files[8] = []string{"web/x.ts"}
	h := &holdPulls{fake: f, entered: make(chan struct{}, 8)}
	r := newRouter(t, f)
	r.Src = h
	var mu sync.Mutex
	var told []string
	r.OnRebuilt(func(repo string) { mu.Lock(); told = append(told, repo); mu.Unlock() })
	page := ShowLast(context.Background())
	if _, err := r.Status(page, "acme/app"); err != nil { // the first read: waited for
		t.Fatal(err)
	}

	h.mu.Lock()
	f.open = append(f.open, pull(8, "bbb", now))
	h.hold = make(chan struct{})
	h.mu.Unlock()
	r.Invalidate("acme/app") // a webhook
	within(t, "a page after a webhook", func() {
		for range 10 {
			st, err := r.Status(page, "acme/app")
			if err != nil {
				t.Error(err)
				return
			}
			if got := prs(st); !slices.Equal(got, []int{7}) {
				t.Errorf("page during the read shows %v, want the last snapshot's [7]", got)
			}
		}
	})
	<-h.entered // the one read, held

	decided := make(chan []int, 1)
	go func() {
		st, err := r.Status(Fresh(context.Background()), "acme/app")
		if err != nil {
			t.Error(err)
		}
		decided <- prs(st)
	}()
	close(h.hold)
	if got := <-decided; !slices.Equal(got, []int{7, 8}) {
		t.Fatalf("a decision after the webhook got %v, want the fresh read's [7 8]", got)
	}
	r.WaitReads()
	h.mu.Lock()
	reads := h.reads
	h.mu.Unlock()
	if reads != 2 {
		t.Fatalf("%d reads of the open list, want 2: the first and one after the webhook for all ten pages and the decision", reads)
	}
	mu.Lock()
	if !slices.Equal(told, []string{"acme/app"}) {
		t.Fatalf("OnRebuilt told %v, want acme/app once", told)
	}
	mu.Unlock()
	st, err := r.Status(page, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if got := prs(st); !slices.Equal(got, []int{7, 8}) {
		t.Fatalf("page after the read shows %v, want [7 8]", got)
	}
}

// Without ShowLast a page after a webhook still waits for the fresh read,
// as before; with no snapshot yet, a ShowLast page waits too.
func TestShowLastOnlyWithASnapshot(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.open = []github.PullRequest{pull(7, "aaa", now.Add(-time.Hour))}
	r := newRouter(t, f)
	st, err := r.Status(ShowLast(context.Background()), "acme/app")
	if err != nil || !slices.Equal(prs(st), []int{7}) {
		t.Fatalf("first page: %v, %v; want [7] read and waited for", prs(st), err)
	}
	f.files[8] = []string{"web/x.ts"}
	f.open = append(f.open, pull(8, "bbb", now))
	r.Invalidate("acme/app")
	st, err = r.Status(context.Background(), "acme/app")
	if err != nil || !slices.Equal(prs(st), []int{7, 8}) {
		t.Fatalf("plain view after a webhook: %v, %v; want the fresh [7 8]", prs(st), err)
	}
}

// barrierFiles answers PullFiles only once want reads are in flight at the
// same time, so reading them one by one never gets past the first.
type barrierFiles struct {
	*fake
	want   int
	mu     sync.Mutex
	in     int
	ready  chan struct{}
	failOn int
	calls  int
}

func (b *barrierFiles) PullFiles(ctx context.Context, o, n string, num int) ([]string, error) {
	b.mu.Lock()
	b.calls++
	b.in++
	if b.in == b.want {
		close(b.ready)
	}
	b.mu.Unlock()
	select {
	case <-b.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(30 * time.Second):
		return nil, errors.New("files read one pull request at a time")
	}
	if num == b.failOn {
		return nil, errors.New("host down")
	}
	return b.fake.PullFiles(ctx, o, n, num)
}

// A rebuild reads several pull requests' files at once (filesAtOnce), with
// the same files per pull request, in the same order, as one by one; a
// read that fails fails the snapshot.
func TestRebuildReadsFilesConcurrently(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.open = nil
	f.files = map[int][]string{}
	var want [][]string
	for n := 1; n <= 9; n++ {
		f.open = append(f.open, pull(n, "sha"+strconv.Itoa(n), now.Add(-time.Hour)))
		f.files[n] = []string{"dir" + strconv.Itoa(n) + "/a.go", "dir" + strconv.Itoa(n) + "/b.go"}
		want = append(want, f.files[n])
	}
	b := &barrierFiles{fake: f, want: filesAtOnce, ready: make(chan struct{})}
	r := newRouter(t, f)
	r.Src = b
	st, err := r.Status(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	var got [][]string
	for i, fl := range st.InFlight {
		if fl.PR != i+1 {
			t.Fatalf("in flight %d is PR #%d, want #%d: the open list's order", i, fl.PR, i+1)
		}
		got = append(got, fl.Paths)
	}
	if !slices.EqualFunc(got, want, slices.Equal[[]string]) || b.calls != 9 {
		t.Fatalf("files %v from %d reads; want %v from 9", got, b.calls, want)
	}

	f2 := baseFake()
	f2.open, f2.files = f.open, f.files
	b2 := &barrierFiles{fake: f2, want: filesAtOnce, ready: make(chan struct{}), failOn: 3}
	r2 := newRouter(t, f2)
	r2.Src = b2
	if _, err := r2.Status(context.Background(), "acme/app"); err == nil {
		t.Fatal("a pull request's files couldn't be read, and the snapshot was built anyway")
	}
}
