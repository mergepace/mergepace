package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// repoFake is a GitHub that answers the repository and its branches and
// counts each request by path and token.
type repoFake struct {
	mu    sync.Mutex
	calls map[string]int // "<path> <token>"
	fail  bool           // answer 500 while set
	hold  chan struct{}  // when set, each request waits for it to close
	in    chan struct{}  // when set, told of each request as it arrives
}

func (f *repoFake) count(path, token string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path+" "+token]
}

func (f *repoFake) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

// newSharedClient is a client against a repoFake, with a fake clock that
// advance moves.
func newSharedClient(t *testing.T) (*Client, *repoFake, func(time.Duration)) {
	t.Helper()
	f := &repoFake{calls: map[string]int{}}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls[r.URL.Path+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]++
		fail, hold, in := f.fail, f.hold, f.in
		f.mu.Unlock()
		if in != nil {
			in <- struct{}{}
		}
		if hold != nil {
			<-hold
		}
		if fail {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		if _, branch, ok := strings.Cut(r.URL.Path, "/branches/"); ok {
			fmt.Fprintf(w, `{"commit":{"sha":"sha-of-%s"}}`, branch)
			return
		}
		fmt.Fprintf(w, `{"id":7,"full_name":%q,"default_branch":"main"}`, strings.TrimPrefix(r.URL.Path, "/repos/"))
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Token: "install", Now: func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}}
	return c, f, func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
}

// Calls for the same repository at the same moment share one request,
// when the callers ask for it.
func TestSharedRepoOneReadAtOnce(t *testing.T) {
	t.Parallel()
	c, f, _ := newSharedClient(t)
	const n = 5
	f.hold, f.in = make(chan struct{}), make(chan struct{}, n)
	waiting := make(chan struct{}, n)
	c.sharedRd.onWait = func() { waiting <- struct{}{} }
	ctx := ShareRecent(context.Background())
	var wg sync.WaitGroup
	got := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := c.DefaultBranch(ctx, "o", "r")
			if err != nil {
				t.Error(err)
			}
			got[i] = b
		}()
		if i == 0 {
			<-f.in // the first read is at GitHub before the others ask
		}
	}
	var once sync.Once
	release := func() { once.Do(func() { close(f.hold) }) }
	defer release()
	for range n - 1 {
		select {
		case <-waiting:
		case <-f.in: // another request reached GitHub: not shared
			release()
			wg.Wait()
			t.Fatal("a call at the same moment made its own request")
		case <-time.After(time.Minute): // only a broken run waits this long
			t.Fatal("the other calls never waited for the read in flight")
		}
	}
	release()
	wg.Wait()
	if k := f.count("/repos/o/r", "install"); k != 1 {
		t.Fatalf("%d requests for %d calls at once, want 1", k, n)
	}
	for _, b := range got {
		if b != "main" {
			t.Fatalf("answers %v", got)
		}
	}
}

// A shared answer is used again for 15 seconds, then read again; the same
// for a branch's head.
func TestSharedRepoReusedFor15Seconds(t *testing.T) {
	t.Parallel()
	c, f, advance := newSharedClient(t)
	ctx := ShareRecent(context.Background())
	read := func() {
		t.Helper()
		if _, err := c.GetRepo(ctx, "o", "r"); err != nil {
			t.Fatal(err)
		}
		if sha, err := c.BranchHead(ctx, "o", "r", "main"); err != nil || sha != "sha-of-main" {
			t.Fatalf("head %q %v", sha, err)
		}
	}
	read()
	advance(14 * time.Second)
	read()
	if a, b := f.count("/repos/o/r", "install"), f.count("/repos/o/r/branches/main", "install"); a != 1 || b != 1 {
		t.Fatalf("within 15 seconds: %d repository and %d branch requests, want 1 each", a, b)
	}
	advance(time.Second)
	read()
	if a, b := f.count("/repos/o/r", "install"), f.count("/repos/o/r/branches/main", "install"); a != 2 || b != 2 {
		t.Fatalf("after 15 seconds: %d repository and %d branch requests, want 2 each", a, b)
	}
	// Another branch, or the same name in another repository, is its own.
	if _, err := c.BranchHead(ctx, "o", "r", "dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetRepo(ctx, "o", "other"); err != nil {
		t.Fatal(err)
	}
	if f.count("/repos/o/r/branches/dev", "install") != 1 || f.count("/repos/o/other", "install") != 1 {
		t.Fatal("another branch or repository was answered from a kept answer")
	}
}

// An answer is shared only between calls with the same access: one
// person's never reaches another, nor the installation's, nor theirs the
// installation.
func TestSharedRepoOnlySameAccess(t *testing.T) {
	t.Parallel()
	c, f, _ := newSharedClient(t)
	base := ShareRecent(context.Background())
	for _, ctx := range []context.Context{
		base,
		c.AsPerson(base, "alice", "tok-alice"),
		c.AsPerson(base, "bob", "tok-bob"),
		c.AsPerson(base, "alice", "tok-alice-2"), // a new token is new access
	} {
		for range 2 {
			if _, err := c.GetRepo(ctx, "o", "r"); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tok := range []string{"install", "tok-alice", "tok-bob", "tok-alice-2"} {
		if k := f.count("/repos/o/r", tok); k != 1 {
			t.Errorf("%s: %d requests, want 1 (its own read, shared with itself only)", tok, k)
		}
	}
}

// Without the mark every call reads GitHub, kept answer or not: merges and
// approvals ask with no mark, access checks drop it (asInstallation), and
// ReadFresh drops it for any caller.
func TestSharedRepoFreshWithoutTheMark(t *testing.T) {
	t.Parallel()
	c, f, _ := newSharedClient(t)
	marked := ShareRecent(context.Background())
	if _, err := c.GetRepo(marked, "o", "r"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.BranchHead(marked, "o", "r", "main"); err != nil {
		t.Fatal(err)
	}
	for name, ctx := range map[string]context.Context{
		"merge or approval (no mark)": context.Background(),
		"access check":                asInstallation(c.AsPerson(marked, "alice", "tok-alice")),
		"ReadFresh":                   ReadFresh(marked),
	} {
		before, head := f.count("/repos/o/r", "install"), f.count("/repos/o/r/branches/main", "install")
		if _, err := c.GetRepo(ctx, "o", "r"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.BranchHead(ctx, "o", "r", "main"); err != nil {
			t.Fatal(err)
		}
		if f.count("/repos/o/r", "install") != before+1 || f.count("/repos/o/r/branches/main", "install") != head+1 {
			t.Errorf("%s: answered from a shared answer, want a fresh read", name)
		}
	}
	if sharing(asInstallation(marked)) || sharing(ReadFresh(marked)) || sharing(context.Background()) || !sharing(marked) {
		t.Fatal("the mark is where it shouldn't be, or missing")
	}
}

// A failed read isn't kept: the next call reads again.
func TestSharedRepoFailureNotKept(t *testing.T) {
	t.Parallel()
	c, f, _ := newSharedClient(t)
	ctx := ShareRecent(context.Background())
	f.fail = true
	if _, err := c.GetRepo(ctx, "o", "r"); err == nil {
		t.Fatal("a failing GitHub answered")
	}
	f.mu.Lock()
	f.fail = false
	f.mu.Unlock()
	failed := f.total()
	r, err := c.GetRepo(ctx, "o", "r")
	if err != nil || r.DefaultBranch != "main" {
		t.Fatalf("after the failure: %+v %v", r, err)
	}
	if f.total() != failed+1 {
		t.Fatalf("%d requests after the failure, want 1", f.total()-failed)
	}
}

// An event that says the repository changed drops its answers, for every
// access; a push drops only its branch's head. A read in flight when the
// event comes isn't kept.
func TestSharedRepoForgetOnEvent(t *testing.T) {
	t.Parallel()
	c, f, _ := newSharedClient(t)
	ctx := ShareRecent(context.Background())
	alice := c.AsPerson(ctx, "alice", "tok-alice")
	readAll := func() {
		t.Helper()
		for _, cx := range []context.Context{ctx, alice} {
			if _, err := c.GetRepo(cx, "o", "r"); err != nil {
				t.Fatal(err)
			}
		}
		for _, b := range []string{"main", "dev"} {
			if _, err := c.BranchHead(ctx, "o", "r", b); err != nil {
				t.Fatal(err)
			}
		}
	}
	readAll()
	c.ForgetShared("O", "R", "dev") // a push to dev; names in any case
	readAll()
	if f.count("/repos/o/r/branches/dev", "install") != 2 || f.count("/repos/o/r/branches/main", "install") != 1 || f.count("/repos/o/r", "install") != 1 {
		t.Fatal("a push didn't drop only its branch's head")
	}
	c.ForgetShared("o", "r", "")
	readAll()
	if f.count("/repos/o/r", "install") != 2 || f.count("/repos/o/r", "tok-alice") != 2 || f.count("/repos/o/r/branches/main", "install") != 2 {
		t.Fatal("a repository event didn't drop every answer about it")
	}

	// In flight: the event comes while GitHub answers.
	c.ForgetShared("o", "r", "")
	release := make(chan struct{})
	f.mu.Lock()
	f.hold, f.in = release, make(chan struct{}, 1)
	in := f.in
	f.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := c.GetRepo(ctx, "o", "r"); err != nil {
			t.Error(err)
		}
	}()
	<-in
	c.ForgetShared("o", "r", "")
	f.mu.Lock()
	f.hold, f.in = nil, nil
	f.mu.Unlock()
	close(release)
	<-done
	before := f.count("/repos/o/r", "install")
	if _, err := c.GetRepo(ctx, "o", "r"); err != nil {
		t.Fatal(err)
	}
	if f.count("/repos/o/r", "install") != before+1 {
		t.Fatal("a read in flight when the repository changed was kept")
	}
}

// The memory used is bounded: one owner keeps at most its share of the
// answers.
func TestSharedRepoBounded(t *testing.T) {
	t.Parallel()
	c, _, _ := newSharedClient(t)
	ctx := ShareRecent(context.Background())
	for i := range sharedShare + 20 {
		if _, err := c.GetRepo(ctx, "o", fmt.Sprintf("r%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	c.sharedRd.mu.Lock()
	n := c.sharedRd.kept.Len()
	c.sharedRd.mu.Unlock()
	if n > sharedShare {
		t.Fatalf("%d answers kept for one owner, want at most %d", n, sharedShare)
	}
}

// A call waiting on a read whose own caller gave up reads for itself
// instead of getting that caller's error.
func TestSharedRepoWaiterOutlivesTheFirstCaller(t *testing.T) {
	t.Parallel()
	c, f, _ := newSharedClient(t)
	release := make(chan struct{})
	f.hold, f.in = release, make(chan struct{}, 2)
	waiting := make(chan struct{}, 1)
	c.sharedRd.onWait = func() { waiting <- struct{}{} }
	first, cancel := context.WithCancel(ShareRecent(context.Background()))
	firstDone := make(chan error, 1)
	go func() {
		_, err := c.GetRepo(first, "o", "r")
		firstDone <- err
	}()
	<-f.in
	second := make(chan error, 1)
	go func() {
		r, err := c.GetRepo(ShareRecent(context.Background()), "o", "r")
		if err == nil && r.DefaultBranch != "main" {
			err = fmt.Errorf("answer %+v", r)
		}
		second <- err
	}()
	<-waiting
	cancel()
	if err := <-firstDone; err == nil {
		t.Fatal("the first caller gave up but got an answer")
	}
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	defer let()
	select {
	case <-f.in: // the second caller's own read
	case err := <-second:
		t.Fatalf("the waiting call got %v without reading for itself", err)
	case <-time.After(time.Minute): // only a broken run waits this long
		t.Fatal("the waiting call never read for itself")
	}
	let()
	if err := <-second; err != nil {
		t.Fatalf("the waiting call got %v, want its own answer", err)
	}
}

// A server without a GitHub client drops nothing, and doesn't stop.
func TestSharedRepoForgetOnNilClient(t *testing.T) {
	t.Parallel()
	var c *Client
	c.ForgetShared("o", "r", "")
}
