package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// soonServer serves h as the Agents page's handler, wrapped in soon. The wait
// is over at once for the frame's own request (askedLate) or for a person's
// load (not askedLate); the other waits until the build ends.
func soonServer(t *testing.T, askedLate bool, h http.HandlerFunc) (*Server, *httptest.Server) {
	t.Helper()
	w := newWebTest(t)
	now := make(chan time.Time)
	close(now)
	w.App.rulesFlights.soons.late = func(asked bool) <-chan time.Time {
		if asked == askedLate {
			return now
		}
		return nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /r/{owner}/{name}/agents", w.App.soon(h))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return w.App, srv
}

// ask gets the page as the frame's own request does, or as a person (asked
// false), with cookie.
func askSoon(t *testing.T, srv *httptest.Server, cookie string, asked bool) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/agents", nil)
	req.Header.Set("Cookie", cookie)
	if asked {
		req.Header.Set(soonHeader, "1")
	}
	c := noFollow()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b := make([]byte, 1<<20)
	n := 0
	for {
		k, err := resp.Body.Read(b[n:])
		n += k
		if err != nil {
			break
		}
	}
	return resp.StatusCode, string(b[:n])
}

// A page whose reads don't end shows its frame, with nothing but the
// address's own repository name; the frame's request then gets the page,
// built once. Someone else's request never gets it.
func TestSlowPageShowsItsFrame(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	var built atomic.Int32
	_, srv := soonServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		built.Add(1)
		<-release
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusTeapot)
		w.Write([]byte("the page for " + r.Header.Get("Cookie"))) //nolint:errcheck
	})
	code, frame := askSoon(t, srv, "me", false)
	t.Cleanup(free) // a failed check must not leave the build waiting
	if code != http.StatusOK || !strings.Contains(frame, `data-page-soon="/r/acme/app/agents"`) || !strings.Contains(frame, "Reading…") || strings.Contains(frame, "the page for") {
		t.Fatalf("no frame: %d\n%s", code, frame)
	}
	if _, again := askSoon(t, srv, "me", false); !strings.Contains(again, "data-page-soon") {
		t.Fatalf("a reload got no frame:\n%s", again)
	}
	if _, other := askSoon(t, srv, "someone else", false); !strings.Contains(other, "data-page-soon") {
		t.Fatalf("another person got no frame:\n%s", other)
	}
	free()
	if code, page := askSoon(t, srv, "me", true); code != http.StatusTeapot || page != "the page for me" {
		t.Errorf("the frame's request got %d %q", code, page)
	}
	if code, page := askSoon(t, srv, "someone else", true); code != http.StatusTeapot || page != "the page for someone else" {
		t.Errorf("the other person's request got %d %q", code, page)
	}
	// Counted once both pages are there: a frame can answer before its
	// build has begun.
	if n := built.Load(); n != 2 {
		t.Errorf("%d builds for two people, one of whom reloaded; want 2", n)
	}
}

// While the build runs on, the frame's request answers "not yet" and the
// frame asks again; a page that panics says so instead of never ending.
func TestSlowPageStillBuildingAndBroken(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	app, srv := soonServer(t, true, func(http.ResponseWriter, *http.Request) { <-release; panic("broken") })
	if code, _ := askSoon(t, srv, "me", true); code != http.StatusAccepted {
		t.Errorf("still building: %d, want 202", code)
	}
	close(release)
	app.waitBackground()
	if code, body := askSoon(t, srv, "me", true); code != http.StatusInternalServerError || !strings.Contains(body, "Reload it") {
		t.Errorf("a broken page: %d %q", code, body)
	}
}

// Parts, posts and htmx requests are answered as before, never with a frame.
func TestSoonLeavesPartsAlone(t *testing.T) {
	t.Parallel()
	app, _ := soonServer(t, false, nil)
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/r/acme/app/agents", nil),
		httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil),
		func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/r/acme/app/agents", nil)
			r.Header.Set("HX-Request", "true")
			r.Pattern = "GET /r/{owner}/{name}/agents"
			return r
		}(),
	} {
		w := httptest.NewRecorder()
		same := false
		app.soon(func(got http.ResponseWriter, _ *http.Request) { same = got == http.ResponseWriter(w) })(w, r)
		if !same {
			t.Errorf("%s %s went through a build", r.Method, r.URL)
		}
	}
}

// pageReads counts the reads of settings at levels made for a page.
type pageReads struct {
	LevelsStore
	n *atomic.Int32
}

func (p pageReads) ReadChain(ctx context.Context, r store.Repository) (store.StoredChain, error) {
	if ctx.Value(pageChainsKey{}) != nil {
		p.n.Add(1)
	}
	return p.LevelsStore.ReadChain(ctx, r)
}

// #1028: Merging has many rows that need the repository's settings
// at levels: they are read once for the page, and again for the next one.
func TestPageReadsItsSettingsOnce(t *testing.T) {
	t.Parallel()
	srv, app, _, hl, c := undoSite(t)
	var n atomic.Int32
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return pageReads{hl, &n} })
	for page := int32(1); page <= 2; page++ {
		app.LevelsChanged() // nothing kept from before
		if code, b := get(t, c, srv.URL+"/r/acme/app/merging"); code != http.StatusOK {
			t.Fatalf("Merging: %d\n%s", code, b)
		}
		if got := n.Load(); got != page {
			t.Fatalf("%d reads after %d pages", got, page)
		}
	}
	app.WaitRulesReads()
}

// A part that changes the settings it was given changes them for itself
// alone, a failed read is asked again, and outside a page every read is its
// own.
func TestPageSettingsAreEachPartsOwn(t *testing.T) {
	t.Parallel()
	repo := store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}
	db := &fakeLevels{version: 1, fail: true, repo: &store.StoredLevel{Level: levels.Level{Ref: levelsRepo, Settings: map[levels.Setting]levels.Entry{}}}}
	k := keptChains{LevelsStore: db}
	now := time.Now()
	ctx := onePageChains(context.Background(), func() time.Time { return now })
	if _, err := k.ReadChain(ctx, repo); err == nil {
		t.Fatal("a failed read answered")
	}
	db.fail = false
	first, err := k.ReadChain(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	first.Repo.Level.Ref.Name = "changed"
	first.Repo.Level.Settings[levels.AgentRules] = levels.Entry{}
	for range 2 {
		again, err := k.ReadChain(ctx, repo)
		if err != nil || again.Repo.Level.Ref.Name != "acme/app" || len(again.Repo.Level.Settings) != 0 {
			t.Fatalf("another part's change is seen: %+v %v", again.Repo, err)
		}
		again.Repo.Level.Settings[levels.AgentRules] = levels.Entry{}
	}
	if db.chainReads != 2 {
		t.Fatalf("%d reads for one page, want the failed one and one more", db.chainReads)
	}
	now = now.Add(levelsCheckEvery) // a page still being built then asks again
	if _, _ = k.ReadChain(ctx, repo); db.chainReads != 3 {
		t.Fatalf("%d reads after levelsCheckEvery", db.chainReads)
	}
	_, _ = k.ReadChain(context.Background(), repo)
	_, _ = k.ReadChain(context.Background(), repo)
	if db.chainReads != 5 {
		t.Fatalf("%d reads: outside a page each asks", db.chainReads)
	}
}

// A page being built uses the owner it knows, however old, and one read
// behind it brings it up to date; anything else waits for the read.
func TestPageDoesNotWaitForTheOwner(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = w.Write([]byte(`{"id":9,"full_name":"acme/app","owner":{"login":"renamed","id":5}}`))
	}))
	t.Cleanup(gh.Close)
	s := &Server{GitHub: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, Now: time.Now, Log: slog.New(slog.DiscardHandler)}
	old := store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}
	s.levels.mu.Lock()
	s.levels.ownerCache().Put("acme/app", levelsOwner{repo: old, at: time.Now().Add(-2 * levelsOwnerFor)})
	s.levels.mu.Unlock()
	rid := repoIDRead{byID: true, host: "github.com", id: "9"}
	got, err := s.levelsRepo(onePageChains(context.Background(), time.Now), "acme/app", rid) // the host answers nobody yet
	if err != nil || got != old {
		t.Fatalf("page got %+v %v", got, err)
	}
	close(release)
	if got, err := s.levelsRepo(context.Background(), "acme/app", rid); err != nil || got.OwnerLogin != "renamed" {
		t.Fatalf("outside a page: %+v %v", got, err)
	}
	// Another repository under the name: never the owner kept.
	if _, err := s.levelsRepo(onePageChains(context.Background(), time.Now), "acme/app", repoIDRead{byID: true, host: "github.com", id: "10"}); err == nil {
		t.Fatal("the owner of another repository's ID was used")
	}
}

// A page that says what a press left is built for that press: the plain page
// somebody's other tab is building never answers in its place.
func TestSoonLeavesAnAnswerAlone(t *testing.T) {
	t.Parallel()
	app, _ := soonServer(t, false, nil)
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app/agents?open=atonce", nil)
	r = r.WithContext(context.WithValue(r.Context(), panelResultKey{}, panels.Result{Problem: "Nothing was saved: no."}))
	r.Pattern = "GET /r/{owner}/{name}/agents"
	w := httptest.NewRecorder()
	same := false
	app.soon(func(got http.ResponseWriter, _ *http.Request) { same = got == http.ResponseWriter(w) })(w, r)
	if !same {
		t.Error("the answer to a press went through a build others can join")
	}
}
