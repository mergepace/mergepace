package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
)

// Home answers at once from saved data (#6276): the person's saved list
// and the saved rows, with their age, while the git host never answers.

// memRepoLists is a RepoListStore in memory, shared by server copies as the
// database is. As the database, a save never replaces a list read later.
type memRepoLists struct {
	mu sync.Mutex
	m  map[string]memRepoList
}

type memRepoList struct {
	repos []string
	at    time.Time
}

func (m *memRepoLists) SaveRepoList(_ context.Context, key string, repos []string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.m[key]; ok && old.at.After(at) {
		return nil
	}
	if m.m == nil {
		m.m = map[string]memRepoList{}
	}
	m.m[key] = memRepoList{slices.Clone(repos), at}
	return nil
}

func (m *memRepoLists) RepoList(_ context.Context, key string) ([]string, time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.m[key]
	return slices.Clone(l.repos), l.at, ok, nil
}

func (m *memRepoLists) DeleteRepoList(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.m, key)
	return nil
}

func (m *memRepoLists) get(key string) ([]string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.m[key]
	return l.repos, ok
}

// homeFastSite is a signed-in server copy with nothing in memory, the saved
// stores given, and a git host that never answers: the person's list (held
// until release) and every other read of the host (the router's, the
// GitHub App's) hang until the test ends.
func homeFastSite(t *testing.T, lists *memRepoLists, snaps *MemoryPageSnaps) (srv *httptest.Server, app *Server, c *http.Client, key string, held *heldList, answer func()) {
	t.Helper()
	srv, app, _, c = signedInMergeSite(t)
	stop := make(chan struct{})
	never := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
		http.Error(w, "gone", http.StatusServiceUnavailable)
	}))
	t.Cleanup(never.Close)
	held = &heldList{release: make(chan struct{})}
	var stopOnce, releaseOnce sync.Once
	answer = func() { stopOnce.Do(func() { close(stop) }) }
	t.Cleanup(func() {
		answer()
		releaseOnce.Do(func() {
			select {
			case <-held.release:
			default:
				close(held.release)
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := app.WaitBackground(ctx); err != nil {
			t.Errorf("background work didn't finish: %v", err)
		}
	})

	hang := &github.Client{BaseURL: never.URL, HTTP: githubtest.HTTP(never)}
	app.Router.Src = hang
	pk := testAppKey(t)
	app.App = ghapp.New(99, pk, never.URL)
	app.App.HTTP = hang.HTTP
	app.frameAfterFn = firedAfter
	app.orgLast.rulesAfter = firedAfter // the Rules column waits on the host, and its wait has run out
	app.KeepPageSnaps(snaps)
	app.KeepRepoLists(lists)
	app.setListRepos(held.list)
	key, ok := app.repoListKey(requestAs(t, srv, c))
	if !ok {
		t.Fatal("no list key for the signed-in person")
	}
	return srv, app, c, key, held, answer
}

// saveHomeRow saves repo's row on Home as a copy read it at at, with one
// "Needs you" line.
func saveHomeRow(t *testing.T, snaps *MemoryPageSnaps, repo, line string, at time.Time) {
	t.Helper()
	b, err := encodeHome(homeRowData{Name: repo, Link: repoPath(repo), Going: goingOK, Tone: toneGreen, Agents: "1",
		Needs: "1", Setup: "Done", HasData: true, NeedsN: 1, AgentsN: 1,
		Lines: []homeNeed{{Text: line, Link: repoPath(repo)}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := snaps.SavePageSnap(context.Background(), repo, "home", b, at); err != nil {
		t.Fatal(err)
	}
}

// fetch gets u and returns its status and body, failing the test when no
// answer comes before the test's own deadline: only a broken run gets
// there (the git host never answers).
func fetch(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	type answer struct {
		code int
		body string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		resp, err := c.Get(u)
		if err != nil {
			done <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		done <- answer{code: resp.StatusCode, body: string(b)}
	}()
	select {
	case a := <-done:
		if a.err != nil {
			t.Fatal(a.err)
		}
		return a.code, a.body
	case <-time.After(time.Minute):
		t.Fatalf("%s waited for the git host", u)
		return 0, ""
	}
}

// A new server copy (nothing in memory) answers a signed-in person's first
// Home visit from the database while the git host never answers: the saved
// list, the saved rows and how old they are, asking again soon by itself.
func TestHomeAnswersFromSavedListWhileHostHangs(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, _ := homeFastSite(t, lists, snaps)
	at := time.Now().Add(-3 * time.Minute)
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app", "acme/web"}, at); err != nil {
		t.Fatal(err)
	}
	saveHomeRow(t, snaps, "acme/app", "Saved line of acme/app", at)
	saveHomeRow(t, snaps, "acme/web", "Saved line of acme/web", at)
	app.mu.Lock()
	inMemory := len(app.repoLists)
	app.mu.Unlock()
	if inMemory != 0 {
		t.Fatalf("the copy starts with %d lists in memory, want none", inMemory)
	}

	code, body := fetch(t, c, srv.URL+"/")
	if code != http.StatusOK {
		t.Fatalf("Home = %d\n%.800s", code, body)
	}
	for _, want := range []string{`href="/r/acme/app"`, `href="/r/acme/web"`, "Checking you can still open each one",
		`datetime="` + at.UTC().Format(time.RFC3339) + `"`, `hx-trigger="load delay:3s"`} {
		if !strings.Contains(body, want) {
			t.Errorf("Home doesn't show %q", want)
		}
	}
	// Until the read confirms the list, names only (fail closed).
	for _, not := range []string{"Saved line of acme/app", "Saved line of acme/web", "Needs you, in every repository"} {
		if strings.Contains(body, not) {
			t.Errorf("Home shows %q before the read confirmed the list", not)
		}
	}
	if strings.Contains(body, "Reading your repositories") {
		t.Error("Home says it is reading with a saved list")
	}
	if n := held.calls.Load(); n != 1 {
		t.Errorf("the list was read %d times behind the page, want 1", n)
	}
}

// A repository dropped from the refreshed list leaves the page as soon as
// the read ends, the saved list is replaced, and another person (who has
// no saved list) never sees the first one's: they get the frame and
// "Reading your repositories…" at once, then their own list.
func TestHomeDropsRepositoryTheReadLeavesOut(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	at := time.Now().Add(-3 * time.Minute)
	if err := lists.SaveRepoList(context.Background(), "u424242", []string{"acme/secret", "acme/other"}, at); err != nil {
		t.Fatal(err)
	}
	saveHomeRow(t, snaps, "acme/secret", "Saved line of acme/secret", at)

	// Nothing saved for this person: the frame and Reading, at once.
	code, body := fetch(t, c, srv.URL+"/")
	if code != http.StatusOK || !strings.Contains(body, "Reading your repositories…") || !strings.Contains(body, `hx-get="/home/part"`) {
		t.Fatalf("a new account's Home = %d, want the frame and Reading asking again\n%.1500s", code, body)
	}
	if strings.Contains(body, "acme/secret") || strings.Contains(body, "Welcome to Mergepace") {
		t.Errorf("while reading, Home shows another person's list or the welcome:\n%.1500s", body)
	}
	if _, body := fetch(t, c, srv.URL+"/home/part"); !strings.Contains(body, "Reading your repositories…") {
		t.Errorf("the part while reading:\n%.800s", body)
	}

	// The read ends: the list is kept and saved. From here the host
	// answers (with an error), so the reads behind the pages end.
	answer()
	held.repos = []string{"acme/app", "acme/web"}
	close(held.release)
	settleBackground(t, app)
	if got, _ := lists.get(key); !slices.Equal(got, []string{"acme/app", "acme/web"}) {
		t.Fatalf("saved list = %v", got)
	}
	if _, body := fetch(t, c, srv.URL+"/home/part"); !strings.Contains(body, "acme/web") || strings.Contains(body, "Reading your repositories") {
		t.Fatalf("after the read, the part:\n%.800s", body)
	}

	// A new copy starts from the saved list; its read drops acme/web.
	app.mu.Lock()
	app.repoLists = nil
	app.mu.Unlock()
	saveHomeRow(t, snaps, "acme/web", "Saved line of acme/web", time.Now())
	again := &heldList{release: make(chan struct{}), repos: []string{"acme/app"}}
	app.setListRepos(again.list)
	if _, body := fetch(t, c, srv.URL+"/"); !strings.Contains(body, `href="/r/acme/web"`) ||
		strings.Contains(body, "Saved line of acme/web") || strings.Contains(body, "Numbers for the last 7 days") {
		t.Fatalf("before the read, Home must show the saved names only:\n%.1500s", body)
	}
	close(again.release)
	settleBackground(t, app)
	_, body = fetch(t, c, srv.URL+"/home/part")
	if strings.Contains(body, "acme/web") {
		t.Errorf("a repository the read dropped still shows:\n%.1500s", body)
	}
	if !strings.Contains(body, "acme/app") {
		t.Errorf("the part lost the repository still listed:\n%.800s", body)
	}
	if got, _ := lists.get(key); !slices.Equal(got, []string{"acme/app"}) {
		t.Errorf("saved list after the drop = %v", got)
	}

	// Signing out deletes the saved list.
	app.forgetRepoList(requestAs(t, srv, c))
	if _, ok := lists.get(key); ok {
		t.Error("the saved list stayed after signing out")
	}
}

// A read of the list that fails confirms nothing: Home keeps showing the
// saved names only, never their rows.
func TestHomeSavedListStaysNamesWhenReadFails(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, _, answer := homeFastSite(t, lists, snaps)
	answer()
	app.setListRepos(func(context.Context, *http.Request) ([]string, error) { return nil, errors.New("host down") })
	at := time.Now().Add(-time.Hour)
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/gone"}, at); err != nil {
		t.Fatal(err)
	}
	saveHomeRow(t, snaps, "acme/gone", "Saved line of acme/gone", at)
	fetch(t, c, srv.URL+"/")
	settleBackground(t, app)
	_, body := fetch(t, c, srv.URL+"/home/part")
	if !strings.Contains(body, `href="/r/acme/gone"`) || strings.Contains(body, "Saved line of acme/gone") {
		t.Errorf("after a failed read, the part:\n%.1500s", body)
	}
}

// A saved list older than it may be is never shown: the person waits for
// the read (Reading), never for a list that old.
func TestHomeIgnoresSavedListTooOld(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, _, c, key, _, _ := homeFastSite(t, lists, snaps)
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/gone"}, time.Now().Add(-repoListSavedFor-time.Minute)); err != nil {
		t.Fatal(err)
	}
	_, body := fetch(t, c, srv.URL+"/")
	if strings.Contains(body, "acme/gone") || !strings.Contains(body, "Reading your repositories…") {
		t.Errorf("Home with a list too old:\n%.1500s", body)
	}
}

// Once the first run is done, a Home visit counts nothing against Setup
// (setupTab) on the request: the first run's "seen done" answers.
func TestHomeFirstRunDoneCountsNoSetup(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, _, answer := homeFastSite(t, lists, snaps)
	app.Setup = &fakeSetup{ok: true, checked: time.Now()}
	if !app.firstRunOn() {
		t.Fatal("the first run is off")
	}
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app", "acme/web"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	app.firstLabels.noteDone("acme/app")
	code, body := fetch(t, c, srv.URL+"/")
	if code != http.StatusOK || strings.Contains(body, `id="first-run"`) {
		t.Fatalf("Home = %d with the first run done:\n%.800s", code, body)
	}
	if n := app.firstLabels.leftReads.Load(); n != 0 {
		t.Errorf("Home counted Setup %d times with the first run done, want 0", n)
	}
	// Not done: the first run shows, as ever (it asks the host whether
	// the person may create the label, so the host answers here).
	answer()
	app.firstLabels.mu.Lock()
	app.firstLabels.finished = nil
	app.firstLabels.mu.Unlock()
	if _, body := fetch(t, c, srv.URL+"/"); !strings.Contains(body, `id="first-run"`) {
		t.Errorf("the first run doesn't show while it isn't done:\n%.800s", body)
	}
}
