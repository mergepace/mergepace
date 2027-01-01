package github

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/integration"
)

func TestHostOf(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.github.com":         "github.com",
		"https://API.GitHub.com/":        "github.com",
		"https://ghe.example.com/api/v3": "ghe.example.com",
		"http://127.0.0.1:8080":          "127.0.0.1",
		"":                               "",
		"not a url":                      "",
	} {
		if got := HostOf(in); got != want {
			t.Errorf("HostOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// With a GitHub App a repository is read by its ID with its own token: a
// private one isn't there without it.
func TestRepoByIDAsUsesTheRepositorysToken(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repositories/42" || r.Header.Get("Authorization") != "Bearer for-acme-app" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"id": 42, "full_name": "acme/app", "private": true}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), RepoToken: func(_ context.Context, owner, name string) (string, error) {
		return "for-" + owner + "-" + name, nil
	}}
	got, err := c.RepoByIDAs(context.Background(), "acme", "app", "42")
	if err != nil || !got.Private || got.FullName != "acme/app" {
		t.Fatalf("RepoByIDAs = %+v, %v", got, err)
	}
	if _, err := c.RepoByIDAs(context.Background(), "acme", "other", "42"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("another repository's token: %v, want ErrNoRepo", err)
	}
}

// RepoByID reads by ID: a missing repository is ErrNoRepo, an answer for
// another ID or without one is refused, and an id that isn't one is never
// sent.
func TestRepoByID(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch r.URL.Path {
		case "/repositories/4242":
			w.Write([]byte(`{"id": 4242, "full_name": "acme/renamed", "private": true, "owner": {"login": "acme", "id": 9}}`))
		case "/repositories/5":
			w.Write([]byte(`{"id": 6, "full_name": "acme/other"}`))
		case "/repositories/7":
			w.Write([]byte(`{"full_name": "acme/noid"}`))
		case "/repositories/8":
			http.Error(w, "boom", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()
	got, err := c.RepoByID(ctx, "4242")
	if err != nil || got.FullName != "acme/renamed" || !got.Private || got.Owner.Login != "acme" {
		t.Fatalf("RepoByID = %+v, %v", got, err)
	}
	if _, err := c.RepoByID(ctx, "99"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("missing repository: %v, want ErrNoRepo", err)
	}
	for _, id := range []string{"5", "7"} {
		if _, err := c.RepoByID(ctx, id); err == nil || errors.Is(err, ErrNoRepo) {
			t.Fatalf("id %s: %v, want a refused answer", id, err)
		}
	}
	if _, err := c.RepoByID(ctx, "8"); err == nil || errors.Is(err, ErrNoRepo) {
		t.Fatalf("server error: %v, want an error other than ErrNoRepo", err)
	}
	before := asked.Load()
	for _, id := range []string{"", "0", "-1", "12/../x", "abc"} {
		if _, err := c.RepoByID(ctx, id); !errors.Is(err, ErrNoRepo) {
			t.Fatalf("id %q: %v, want ErrNoRepo", id, err)
		}
	}
	if asked.Load() != before {
		t.Fatal("an id that isn't one was sent to GitHub")
	}
}

func TestRepoID(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app":
			w.Write([]byte(`{"id": 4242, "full_name": "acme/app", "default_branch": "main"}`))
		case "/repos/acme/noid":
			w.Write([]byte(`{"full_name": "acme/noid"}`))
		case "/repos/acme/down":
			http.Error(w, "boom", http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()
	if id, err := c.RepoID(ctx, "acme", "app"); err != nil || id != "4242" {
		t.Fatalf("RepoID = %q, %v; want 4242", id, err)
	}
	if _, err := c.RepoID(ctx, "acme", "gone"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("missing repository: %v, want ErrNoRepo", err)
	}
	if _, err := c.RepoID(ctx, "acme", "noid"); err == nil {
		t.Fatal("an answer without an ID was accepted")
	}
	if _, err := c.RepoID(ctx, "acme", "down"); err == nil || errors.Is(err, ErrNoRepo) {
		t.Fatalf("server error: %v, want an error other than ErrNoRepo", err)
	}
	if _, err := c.RepoID(ctx, "..", "x"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("bad name: %v, want ErrNoRepo", err)
	}
}

// fakeIDs is a code host whose names and IDs a test changes.
type fakeIDs struct {
	mu    sync.Mutex
	ids   map[string]string
	down  bool
	calls atomic.Int32
}

func (f *fakeIDs) fetch(_ context.Context, owner, name string) (string, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return "", errors.New("connection refused")
	}
	id, ok := f.ids[strings.ToLower(owner+"/"+name)]
	if !ok {
		return "", ErrNoRepo
	}
	return id, nil
}

func (f *fakeIDs) set(repo, id string, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id == "" {
		delete(f.ids, repo)
	} else {
		f.ids[repo] = id
	}
	f.down = down
}

func TestRepoIDsFailClosed(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	f := &fakeIDs{ids: map[string]string{"acme/app": "1"}}
	r := &RepoIDs{Fetch: f.fetch, Now: func() time.Time { return now }}
	ctx := context.Background()

	if id, err := r.Current(ctx, "Acme/App"); err != nil || id != "1" {
		t.Fatalf("Current = %q, %v; want 1", id, err)
	}
	// Kept within RepoIDTTL: no new call.
	if id, _ := r.Current(ctx, "acme/app"); id != "1" || f.calls.Load() != 1 {
		t.Fatalf("got %q after %d calls, want 1 after 1", id, f.calls.Load())
	}

	// The name is taken by a new repository: seen once the kept ID is old.
	f.set("acme/app", "2", false)
	now = now.Add(RepoIDTTL)
	if id, err := r.Current(ctx, "acme/app"); err != nil || id != "2" {
		t.Fatalf("after the name was taken: %q, %v; want 2", id, err)
	}

	// GitHub can't be reached: no ID, not the old one.
	f.set("acme/app", "2", true)
	now = now.Add(RepoIDTTL)
	if id, err := r.Current(ctx, "acme/app"); !errors.Is(err, ErrIDUnknown) || id != "" {
		t.Fatalf("code host down: %q, %v; want ErrIDUnknown", id, err)
	}

	// Deleted.
	f.set("acme/app", "", false)
	if _, err := r.Current(ctx, "acme/app"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("deleted: %v, want ErrNoRepo", err)
	}
	if _, err := r.Current(ctx, "not-a-repo"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("bad name: %v, want ErrNoRepo", err)
	}
	if _, err := (&RepoIDs{}).Current(ctx, "acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("no Fetch: %v, want ErrIDUnknown", err)
	}
}

func TestRepoIDsSetMovesARename(t *testing.T) {
	f := &fakeIDs{ids: map[string]string{}, down: true}
	r := &RepoIDs{Fetch: f.fetch}
	ctx := context.Background()
	r.Set("acme/old", "7")
	if id, err := r.Current(ctx, "acme/old"); err != nil || id != "7" {
		t.Fatalf("Current = %q, %v; want 7", id, err)
	}
	// Renamed: the old name no longer has the ID, and GitHub is down, so
	// it has none.
	r.Set("acme/new", "7")
	if id, err := r.Current(ctx, "acme/new"); err != nil || id != "7" {
		t.Fatalf("new name: %q, %v; want 7", id, err)
	}
	if _, err := r.Current(ctx, "acme/old"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("old name: %v, want ErrIDUnknown", err)
	}
	r.Forget("acme/new")
	if _, err := r.Current(ctx, "acme/new"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("forgotten: %v, want ErrIDUnknown", err)
	}
	r.Set("acme/x", "") // ignored
	if _, err := r.Current(ctx, "acme/x"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("empty ID was kept: %v", err)
	}
}

func TestRepoIDsOneFetchForManyCallers(t *testing.T) {
	t.Parallel()
	// In a synctest bubble: synctest.Wait returns once all 20 callers are
	// waiting, on the fetch or on its answer.
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		r := &RepoIDs{Fetch: func(context.Context, string, string) (string, error) {
			calls.Add(1)
			<-release
			return "9", nil
		}}
		var wg sync.WaitGroup
		errs := make(chan error, 20)
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if id, err := r.Current(context.Background(), "acme/app"); err != nil || id != "9" {
					errs <- errors.New("wrong answer")
				}
			}()
		}
		synctest.Wait()
		if n := calls.Load(); n != 1 {
			t.Fatalf("%d fetches for one name while 20 callers wait, want 1", n)
		}
		close(release)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		if n := calls.Load(); n != 1 {
			t.Fatalf("%d fetches for one name, want 1", n)
		}
	})
}

func TestRepoIDsBounded(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	r := &RepoIDs{Now: func() time.Time { return now }}
	for i := range MaxRepoIDs + 50 {
		now = now.Add(time.Millisecond)
		r.Set("acme/r"+string(rune('a'+i%26))+time.Duration(i).String(), "id"+time.Duration(i).String())
	}
	r.mu.Lock()
	n := len(r.byName)
	r.mu.Unlock()
	if n > MaxRepoIDs {
		t.Fatalf("%d names kept, want at most %d", n, MaxRepoIDs)
	}
}

func TestRepoIDsCallerGivesUp(t *testing.T) {
	release := make(chan struct{})
	r := &RepoIDs{Fetch: func(context.Context, string, string) (string, error) {
		<-release
		return "3", nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Current(ctx, "acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("cancelled: %v, want ErrIDUnknown", err)
	}
	close(release)
}

// A read from GitHub that started before a Set or Forget doesn't write its
// older answer over theirs.
func TestRepoIDsLoadDoesntOverwriteANewerSet(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	r := &RepoIDs{Fetch: func(context.Context, string, string) (string, error) {
		close(started)
		<-release
		return "1", nil // the repository that had the name before
	}}
	got := make(chan string)
	go func() {
		id, _ := r.Current(context.Background(), "acme/app")
		got <- id
	}()
	<-started
	r.Set("acme/app", "2") // a webhook: the name is another repository's now
	close(release)
	if id := <-got; id != "2" {
		t.Fatalf("Current answered %q, want 2 (the newer Set)", id)
	}
	if id, err := r.Current(context.Background(), "acme/app"); err != nil || id != "2" {
		t.Fatalf("kept: %q, %v; want 2", id, err)
	}
}

// GitHub answers for a renamed repository's old name too: reading both
// names keeps both, rather than each read dropping the other.
func TestRepoIDsOldAndNewNameBothKept(t *testing.T) {
	var calls atomic.Int32
	r := &RepoIDs{Fetch: func(context.Context, string, string) (string, error) {
		calls.Add(1)
		return "7", nil
	}}
	ctx := context.Background()
	for range 3 {
		for _, n := range []string{"acme/old", "acme/new"} {
			if id, err := r.Current(ctx, n); err != nil || id != "7" {
				t.Fatalf("%s: %q, %v", n, id, err)
			}
		}
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("%d reads from GitHub, want 2", n)
	}
}

// Names read together expire spread over the last fifth of RepoIDTTL.
func TestRepoIDsExpirySpread(t *testing.T) {
	now := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	r := &RepoIDs{Now: func() time.Time { return now }}
	exps := map[time.Time]bool{}
	for i := range 50 {
		r.Set("acme/r"+string(rune('a'+i%26))+string(rune('a'+i/26)), "id"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	for _, e := range r.byName {
		if e.exp.After(now.Add(RepoIDTTL)) || e.exp.Before(now.Add(RepoIDTTL-RepoIDTTL/5)) {
			t.Fatalf("expiry %v outside [TTL-TTL/5, TTL]", e.exp.Sub(now))
		}
		exps[e.exp] = true
	}
	if len(exps) < 2 {
		t.Fatal("every name expires at the same time")
	}
}

// "No such repository" is kept for NoRepoTTL: calls in between don't ask
// GitHub again. Set (the app was installed) ends it at once, and it never
// drops another name's ID.
func TestRepoIDsKeepsNoRepo(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	f := &fakeIDs{ids: map[string]string{"acme/app": "1"}}
	r := &RepoIDs{Fetch: f.fetch, Now: func() time.Time { return now }}
	ctx := context.Background()
	if _, err := r.Current(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := r.Current(ctx, "Acme/Gone"); !errors.Is(err, ErrNoRepo) {
			t.Fatalf("gone: %v, want ErrNoRepo", err)
		}
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("%d reads from GitHub, want 2 (app, then gone once)", got)
	}
	// The repository appears: seen once NoRepoTTL has passed.
	f.set("acme/gone", "7", false)
	if _, err := r.Current(ctx, "acme/gone"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("within NoRepoTTL: %v, want the kept ErrNoRepo", err)
	}
	now = now.Add(NoRepoTTL)
	if id, err := r.Current(ctx, "acme/gone"); err != nil || id != "7" {
		t.Fatalf("after NoRepoTTL: %q, %v; want 7", id, err)
	}
	// Set ends a kept "no such repository" at once.
	f.set("acme/new", "", false)
	if _, err := r.Current(ctx, "acme/new"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("new before install: %v", err)
	}
	r.Set("acme/new", "9")
	if id, err := r.Current(ctx, "acme/new"); err != nil || id != "9" {
		t.Fatalf("after Set: %q, %v; want 9", id, err)
	}
	if id, err := r.Current(ctx, "acme/app"); err != nil || id != "1" {
		t.Fatalf("acme/app: %q, %v; want 1 still kept", id, err)
	}
}

// Cached answers from what is kept only: it never reads GitHub, and never
// answers with an ID older than RepoIDTTL.
func TestRepoIDsCached(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	f := &fakeIDs{ids: map[string]string{"acme/app": "1"}}
	r := &RepoIDs{Fetch: f.fetch, Now: func() time.Time { return now }}
	if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("nothing kept: %v, want ErrIDUnknown", err)
	}
	if _, err := r.Current(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Current(context.Background(), "acme/gone"); !errors.Is(err, ErrNoRepo) {
		t.Fatal(err)
	}
	calls := f.calls.Load()
	if id, err := r.Cached("Acme/App"); err != nil || id != "1" {
		t.Fatalf("kept: %q, %v; want 1", id, err)
	}
	if _, err := r.Cached("acme/gone"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("kept as missing: %v, want ErrNoRepo", err)
	}
	if _, err := r.Cached("not-a-repo"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("bad name: %v, want ErrNoRepo", err)
	}
	now = now.Add(RepoIDTTL)
	if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("kept too long: %v, want ErrIDUnknown", err)
	}
	if n := f.calls.Load(); n != calls {
		t.Fatalf("Cached read GitHub %d times", n-calls)
	}
}

// The ID is read in the budget's last 5% too (urgent), so settings keep
// working then; it is still trusted only for RepoIDTTL, and a used-up limit
// still fails closed (#3119).
func TestRepoIDsReadInTheBudgetReserve(t *testing.T) {
	t.Parallel()
	clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	reset := clk.t.Add(30 * time.Minute)
	var id, left atomic.Int64
	id.Store(4242)
	left.Store(200) // 4% of 5000: only urgent calls are made
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(left.Load(), 10))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		if left.Load() == 0 {
			http.Error(w, `{"message":"API rate limit exceeded for installation ID 1."}`, http.StatusForbidden)
			return
		}
		w.Write([]byte(`{"id": ` + strconv.FormatInt(id.Load(), 10) + `, "full_name": "acme/app"}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet,
		RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}
	r := &RepoIDs{Fetch: c.RepoID, Now: clk.now}
	ctx := context.Background()

	c.GetRepo(ctx, "acme", "app") // the client learns the budget is under 5%
	var be *BudgetError
	if _, err := c.GetRepo(ctx, "acme", "app"); !errors.As(err, &be) {
		t.Fatalf("normal call under 5%%: %v, want a *BudgetError", err)
	}
	if got, err := r.Current(ctx, "acme/app"); err != nil || got != "4242" {
		t.Fatalf("Current under 5%% = %q, %v; want 4242", got, err)
	}
	// Still a normal call is refused: only the ID read is urgent.
	if _, err := c.GetRepo(ctx, "acme", "app"); !errors.As(err, &be) {
		t.Fatalf("normal call after the ID read: %v, want a *BudgetError", err)
	}

	// The name is deleted and taken by a new repository: once the kept ID
	// is RepoIDTTL old, the new one, never the old one.
	id.Store(5151)
	clk.t = clk.t.Add(RepoIDTTL)
	if got, err := r.Current(ctx, "acme/app"); err != nil || got != "5151" {
		t.Fatalf("after the name was taken = %q, %v; want 5151", got, err)
	}

	// The limit is used up: no ID, not the old one.
	left.Store(0)
	clk.t = clk.t.Add(RepoIDTTL)
	got, err := r.Current(ctx, "acme/app")
	if !errors.Is(err, ErrIDUnknown) || got != "" {
		t.Fatalf("limit used up: %q, %v; want ErrIDUnknown", got, err)
	}
	var rl *RateLimitError
	if _, err := c.GetRepo(integration.WithPriority(ctx, integration.Urgent), "acme", "app"); !errors.As(err, &rl) {
		t.Fatalf("urgent call after the limit: %v, want a *RateLimitError", err)
	}
	if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("Cached after the limit: %v, want ErrIDUnknown", err)
	}
}

// A kept ID is used for most of an hour without asking GitHub again, and
// never once RepoIDTTL has passed.
func TestRepoIDsKeptForAnHour(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	f := &fakeIDs{ids: map[string]string{"acme/app": "1"}}
	r := &RepoIDs{Fetch: f.fetch, Now: func() time.Time { return now }}
	ctx := context.Background()
	if id, err := r.Current(ctx, "acme/app"); err != nil || id != "1" {
		t.Fatalf("Current = %q, %v; want 1", id, err)
	}
	// Within the hour, less the spread of its last fifth: still kept.
	now = now.Add(time.Hour - time.Hour/5 - time.Second)
	if id, err := r.Current(ctx, "acme/app"); err != nil || id != "1" || f.calls.Load() != 1 {
		t.Fatalf("after 47m59s: %q, %v after %d calls; want 1 after 1", id, err, f.calls.Load())
	}
	if id, err := r.Cached("acme/app"); err != nil || id != "1" {
		t.Fatalf("Cached after 47m59s: %q, %v; want 1", id, err)
	}
	// An hour on: too old, read again.
	now = now.Add(time.Hour/5 + time.Second)
	if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("Cached after an hour: %v, want ErrIDUnknown", err)
	}
	f.set("acme/app", "2", false)
	if id, err := r.Current(ctx, "acme/app"); err != nil || id != "2" || f.calls.Load() != 2 {
		t.Fatalf("after an hour: %q, %v after %d calls; want 2 after 2", id, err, f.calls.Load())
	}
}

// ForgetID drops every name kept with the ID (old names of a renamed
// repository too), and nothing else.
func TestRepoIDsForgetID(t *testing.T) {
	t.Parallel()
	f := &fakeIDs{ids: map[string]string{}, down: true}
	r := &RepoIDs{Fetch: f.fetch}
	ctx := context.Background()
	r.mu.Lock()
	r.setLocked("acme/old", "acme/old", "7", false)
	r.setLocked("acme/new", "acme/new", "7", false)
	r.setLocked("acme/other", "acme/other", "8", false)
	r.mu.Unlock()
	r.ForgetID("")
	if id, err := r.Cached("acme/old"); err != nil || id != "7" {
		t.Fatalf("empty ID dropped acme/old: %q, %v", id, err)
	}
	r.ForgetID("7")
	for _, repo := range []string{"acme/old", "acme/new"} {
		if _, err := r.Current(ctx, repo); !errors.Is(err, ErrIDUnknown) {
			t.Fatalf("%s after ForgetID: %v, want ErrIDUnknown", repo, err)
		}
	}
	if id, err := r.Cached("acme/other"); err != nil || id != "8" {
		t.Fatalf("acme/other: %q, %v; want 8 kept", id, err)
	}
}

// fakeDrops is a RepoIDDropStore in memory, as the database shared by the
// server copies.
type fakeDrops struct {
	mu     sync.Mutex
	drops  []RepoIDDrop
	down   bool
	since  []time.Time // each read's since
	reads  int
	pruned time.Time
}

func (f *fakeDrops) AddRepoIDDrops(_ context.Context, drops []RepoIDDrop) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return errors.New("connection refused")
	}
	for _, d := range drops {
		d.Seq = int64(len(f.drops) + 1)
		f.drops = append(f.drops, d)
	}
	return nil
}

func (f *fakeDrops) RepoIDDropsSince(_ context.Context, since time.Time, afterSeq int64, max int) ([]RepoIDDrop, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.down {
		return nil, errors.New("connection refused")
	}
	if afterSeq == 0 {
		f.since = append(f.since, since)
	}
	var out []RepoIDDrop
	for _, d := range f.drops {
		if !d.At.Before(since) && d.Seq > afterSeq && len(out) < max {
			out = append(out, d)
		}
	}
	return out, nil
}

func (f *fakeDrops) DeleteRepoIDDropsBefore(_ context.Context, before time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruned = before
	return nil
}

func (f *fakeDrops) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

// Drop forgets here at once (names, and every name with the IDs) and
// writes the drops for the other copies; when the write fails it is still
// forgotten here and the error says so. Without Shared nothing is written.
func TestRepoIDsDrop(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	shared := &fakeDrops{}
	r := &RepoIDs{Now: func() time.Time { return now }, Shared: shared}
	ctx := context.Background()
	r.mu.Lock()
	r.setLocked("acme/old", "acme/old", "7", false)
	r.setLocked("acme/new", "acme/new", "7", false)
	r.setLocked("acme/gone", "acme/gone", "9", false)
	r.setLocked("acme/other", "acme/other", "8", false)
	r.mu.Unlock()

	if err := r.Drop(ctx, []string{"Acme/Gone", ""}, []string{"7", ""}); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"acme/old", "acme/new", "acme/gone"} {
		if _, err := r.Cached(repo); !errors.Is(err, ErrIDUnknown) {
			t.Fatalf("%s after Drop: %v, want ErrIDUnknown", repo, err)
		}
	}
	if id, err := r.Cached("acme/other"); err != nil || id != "8" {
		t.Fatalf("acme/other: %q, %v; want 8 kept", id, err)
	}
	want := []RepoIDDrop{{Seq: 1, Name: "Acme/Gone", At: now}, {Seq: 2, ID: "7", At: now}}
	if !reflect.DeepEqual(shared.drops, want) {
		t.Fatalf("written %+v, want %+v", shared.drops, want)
	}

	shared.setDown(true)
	if err := r.Drop(ctx, nil, []string{"8"}); err == nil {
		t.Fatal("Drop with the database down: no error, want one")
	}
	if _, err := r.Cached("acme/other"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("acme/other after a Drop that couldn't be shared: %v, want ErrIDUnknown (forgotten here anyway)", err)
	}
	if err := r.Drop(ctx, []string{""}, nil); err != nil {
		t.Fatalf("Drop of nothing: %v, want nil (nothing to write)", err)
	}

	alone := &RepoIDs{}
	if err := alone.Drop(ctx, []string{"acme/app"}, []string{"1"}); err != nil {
		t.Fatalf("Drop without Shared: %v", err)
	}
}

// With Shared, a kept ID older than UnsharedTTL is used only while the
// other copies' drops were read within DropSyncedFor: never before the
// first read, and not once reads fail for longer (fail closed). Without
// Shared it is kept for the hour (TestRepoIDsKeptForAnHour).
func TestRepoIDsTrustedOnlyWhileSynced(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	f := &fakeIDs{ids: map[string]string{"acme/app": "1"}}
	shared := &fakeDrops{}
	r := &RepoIDs{Fetch: f.fetch, Now: func() time.Time { return now }, Shared: shared}
	ctx := context.Background()
	if id, err := r.Current(ctx, "acme/app"); err != nil || id != "1" {
		t.Fatalf("Current = %q, %v; want 1", id, err)
	}
	// Within UnsharedTTL: used without any sync.
	now = now.Add(UnsharedTTL - time.Second)
	if id, err := r.Cached("acme/app"); err != nil || id != "1" {
		t.Fatalf("before UnsharedTTL: %q, %v; want 1", id, err)
	}
	// Past it, never synced: not used.
	now = now.Add(time.Second)
	if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("past UnsharedTTL, never synced: %v, want ErrIDUnknown", err)
	}
	// Synced: used again, for DropSyncedFor.
	if err := r.SyncDrops(ctx); err != nil {
		t.Fatal(err)
	}
	if id, err := r.Cached("acme/app"); err != nil || id != "1" {
		t.Fatalf("just synced: %q, %v; want 1", id, err)
	}
	// The database goes down: the last good sync counts for DropSyncedFor,
	// then the ID isn't used and Current reads GitHub.
	shared.setDown(true)
	now = now.Add(DropSyncedFor - time.Second)
	if err := r.SyncDrops(ctx); err == nil {
		t.Fatal("SyncDrops with the database down: no error, want one")
	}
	if id, err := r.Cached("acme/app"); err != nil || id != "1" {
		t.Fatalf("within DropSyncedFor of the last sync: %q, %v; want 1", id, err)
	}
	now = now.Add(time.Second)
	if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("sync failing for DropSyncedFor: %v, want ErrIDUnknown", err)
	}
	calls := f.calls.Load()
	if id, err := r.Current(ctx, "acme/app"); err != nil || id != "1" || f.calls.Load() != calls+1 {
		t.Fatalf("Current while unsynced: %q, %v after %d calls; want 1 read again", id, err, f.calls.Load()-calls)
	}
	// "No such repository" refuses anyway: kept for NoRepoTTL unsynced.
	if _, err := r.Current(ctx, "acme/none"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("acme/none: %v, want ErrNoRepo", err)
	}
	if _, err := r.Cached("acme/none"); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("acme/none kept: %v, want ErrNoRepo", err)
	}
}

// SyncDrops forgets what other copies dropped, each drop once; reads from
// an hour back at first, then from the last good sync less DropLookback;
// reads page after page; fails closed when there are too many.
func TestRepoIDsSyncDrops(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	now := start
	f := &fakeIDs{ids: map[string]string{"acme/app": "1", "acme/other": "8"}}
	shared := &fakeDrops{}
	r := &RepoIDs{Fetch: f.fetch, Now: func() time.Time { return now }, Shared: shared}
	other := &RepoIDs{Now: func() time.Time { return now }, Shared: shared} // another copy
	ctx := context.Background()
	for _, repo := range []string{"acme/app", "acme/other"} {
		if _, err := r.Current(ctx, repo); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.SyncDrops(ctx); err != nil {
		t.Fatal(err)
	}
	if !shared.since[0].Equal(start.Add(-RepoIDTTL)) {
		t.Fatalf("first read since %v, want an hour back", shared.since[0])
	}

	now = now.Add(time.Minute)
	if err := other.Drop(ctx, nil, []string{"1"}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if err := r.SyncDrops(ctx); err != nil {
		t.Fatal(err)
	}
	if got := shared.since[1]; !got.Equal(start.Add(-DropLookback)) {
		t.Fatalf("second read since %v, want the last sync less DropLookback", got)
	}
	if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("acme/app after the other copy dropped its ID: %v, want ErrIDUnknown", err)
	}
	if id, err := r.Cached("acme/other"); err != nil || id != "8" {
		t.Fatalf("acme/other: %q, %v; want 8 kept", id, err)
	}
	// Read again (the drop is still within the lookback): not acted on
	// twice, so the ID read since stays.
	if id, err := r.Current(ctx, "acme/app"); err != nil || id != "1" {
		t.Fatalf("read again: %q, %v; want 1", id, err)
	}
	now = now.Add(time.Second)
	if err := r.SyncDrops(ctx); err != nil {
		t.Fatal(err)
	}
	if id, err := r.Cached("acme/app"); err != nil || id != "1" {
		t.Fatalf("same drop read again: %q, %v; want 1 kept", id, err)
	}

	// Many drops: read page after page, all acted on.
	many := make([]string, dropPage+5)
	for i := range many {
		many[i] = "x" + strconv.Itoa(i)
	}
	many[len(many)-1] = "8"
	if err := other.Drop(ctx, nil, many); err != nil {
		t.Fatal(err)
	}
	reads := shared.reads
	if err := r.SyncDrops(ctx); err != nil {
		t.Fatal(err)
	}
	if shared.reads-reads != 2 {
		t.Fatalf("%d reads for %d drops, want 2", shared.reads-reads, len(many))
	}
	if _, err := r.Cached("acme/other"); !errors.Is(err, ErrIDUnknown) {
		t.Fatalf("acme/other, dropped on the second page: %v, want ErrIDUnknown", err)
	}

	// More than one sync can read: it fails, and kept IDs aren't trusted
	// past UnsharedTTL.
	too := make([]string, dropPage*maxDropPages)
	for i := range too {
		too[i] = "y" + strconv.Itoa(i)
	}
	if err := other.Drop(ctx, nil, too); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncDrops(ctx); err == nil {
		t.Fatal("SyncDrops with too many drops: no error, want one")
	}
}

// While told of drops (Listening) RunDrops waits DropBackstop, not
// DropSyncEvery, and a notice (Wake) makes it read at once; a kept ID older
// than UnsharedTTL is trusted for DropSyncedForListening after a read, and
// for DropSyncedFor again once the notices stop (#3510).
func TestRepoIDsListening(t *testing.T) {
	t.Parallel()
	// In a synctest bubble: synctest.Wait returns once RunDrops waits again,
	// and the fake clock doesn't move, so no timer fires.
	synctest.Test(t, func(t *testing.T) {
		now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		var mu sync.Mutex
		clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
		advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
		f := &fakeIDs{ids: map[string]string{"acme/app": "1"}}
		shared := &fakeDrops{}
		r := &RepoIDs{Fetch: f.fetch, Now: clock, Shared: shared}
		ctx := context.Background()
		if _, err := r.Current(ctx, "acme/app"); err != nil {
			t.Fatal(err)
		}
		advance(UnsharedTTL + time.Second)
		if err := r.SyncDrops(ctx); err != nil {
			t.Fatal(err)
		}
		// Past DropSyncedFor but within DropSyncedForListening of the read.
		advance(DropSyncedFor + time.Second)
		if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
			t.Fatalf("not listening, read %s ago: %v, want ErrIDUnknown", DropSyncedFor+time.Second, err)
		}
		r.Listening(true)
		if id, err := r.Cached("acme/app"); err != nil || id != "1" {
			t.Fatalf("listening: %q, %v; want 1", id, err)
		}
		advance(DropSyncedForListening)
		if _, err := r.Cached("acme/app"); !errors.Is(err, ErrIDUnknown) {
			t.Fatalf("listening, read too long ago: %v, want ErrIDUnknown", err)
		}

		// RunDrops: reads at start, then on Wake (not on the short timer).
		reads := func() int {
			shared.mu.Lock()
			defer shared.mu.Unlock()
			return shared.reads
		}
		run, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { r.RunDrops(run, nil); close(done) }()
		synctest.Wait()
		base := reads()
		if base < 1 {
			t.Fatal("RunDrops didn't read at start")
		}
		if err := shared.AddRepoIDDrops(ctx, []RepoIDDrop{{Name: "acme/app", At: clock()}}); err != nil {
			t.Fatal(err)
		}
		r.Wake()
		synctest.Wait()
		if got := reads(); got != base+1 {
			t.Fatalf("%d reads after a Wake, want %d", got, base+1)
		}
		cancel()
		<-done
	})
}

// #346: the creation time read with the ID is kept for Created, never
// waits, survives Set for the same ID, and is unknown without FetchCreated
// only in the sense that nothing is compared.
func TestRepoIDsCreated(t *testing.T) {
	t.Parallel()
	made := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	reads := 0
	ids := &RepoIDs{FetchCreated: func(context.Context, string, string) (string, time.Time, error) {
		reads++
		return "9", made, nil
	}}
	if _, ok := ids.Created("acme/app"); ok {
		t.Fatal("known before anything was read")
	}
	if _, err := ids.Current(context.Background(), "acme/app"); err != nil { // joins the read Created started
		t.Fatal(err)
	}
	if got, ok := ids.Created("acme/app"); !ok || !got.Equal(made) {
		t.Errorf("Created = %v, %v; want %v", got, ok, made)
	}
	ids.Set("acme/app", "9")
	if got, ok := ids.Created("acme/app"); !ok || !got.Equal(made) {
		t.Errorf("after Set for the same ID: %v, %v", got, ok)
	}
	ids.Set("acme/app", "10") // another repository now
	if _, ok := ids.Created("acme/app"); ok {
		t.Error("a new ID kept the old creation time")
	}
	plain := &RepoIDs{}
	if got, ok := plain.Created("acme/app"); !ok || !got.IsZero() {
		t.Errorf("without FetchCreated nothing is compared: %v, %v", got, ok)
	}
}

func TestHistorySinceWithoutIDs(t *testing.T) {
	t.Parallel()
	var none *RepoIDs
	if since, known := none.HistorySince("acme/app"); !since.IsZero() || !known {
		t.Errorf("no RepoIDs means nothing to cut: %v %v", since, known)
	}
}
