package web

import (
	"context"
	"errors"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/route"
)

// filesIssues: #55 names a file of the tree, #56 has a Paths line, #57
// names nothing in the tree.
const filesIssues = `[
{"number":55,"title":"Fix the page","body":"Change web/page.go so the title fits.","author_association":"MEMBER"},
{"number":56,"title":"Plain","body":"Paths: web/other.go","author_association":"MEMBER"},
{"number":57,"title":"Vague","body":"Make it nicer.","author_association":"MEMBER"}]`

// keptBook is the kept paths, as the database keeps them.
type keptBook struct {
	mu   sync.Mutex
	rows map[string]string // task → paths, joined by ", ", " by " who
	err  error             // answer saves with it
}

func (b *keptBook) KeepTaskPaths(_ context.Context, repo, task string, paths []string, by string, _ time.Time, _ int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if repo != "acme/app" {
		return errors.New("wrong repository " + repo)
	}
	b.rows[strings.ToLower(task)] = strings.Join(paths, ", ") + " by " + by
	return nil
}

func (b *keptBook) KeptTaskPaths(context.Context, string, int) (map[string][]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string][]string{}
	for k, v := range b.rows {
		p, _, _ := strings.Cut(v, " by ")
		out[k] = strings.Split(p, ", ")
	}
	return out, nil
}

func (b *keptBook) DropTaskPaths(context.Context, string, []string) error { return nil }

func (b *keptBook) saved() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.rows)
}

// suggestSite is taskSite with filesIssues, kept paths in a keptBook and,
// with tree set, the repository's tree in the tree cache.
func suggestSite(t *testing.T, perm string, tree bool) (*httptest.Server, *Server, *http.Client, *keptBook) {
	t.Helper()
	return suggestSiteIdeas(t, perm, config.IdeasAsk, tree)
}

// suggestSiteIdeas is suggestSite with the ideas setting ideas.
func suggestSiteIdeas(t *testing.T, perm, ideas string, tree bool) (*httptest.Server, *Server, *http.Client, *keptBook) {
	t.Helper()
	return suggestSiteIssues(t, perm, ideas, filesIssues, tree)
}

// suggestSiteIssues is suggestSiteIdeas with the issues issues.
func suggestSiteIssues(t *testing.T, perm, ideas, issues string, tree bool) (*httptest.Server, *Server, *http.Client, *keptBook) {
	t.Helper()
	srv, app, c, _ := taskSite(t, perm, issues, ideas)
	book := &keptBook{rows: map[string]string{}}
	app.Router.KeptPaths = book
	if tree {
		h := &briefHost{t: t, paths: []string{"web/page.go", "web/page_test.go", "web/other.go", "README.md"}}
		if _, ok := app.trees().Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
			t.Fatal("tree not read")
		}
	}
	return srv, app, c, book
}

// upNext is the Up next card of the live page c sees.
func upNext(t *testing.T, c *http.Client, srv *httptest.Server) string {
	t.Helper()
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	i := strings.Index(body, "<h3>Up next</h3>")
	if i < 0 {
		t.Fatalf("no Up next card:\n%s", body)
	}
	card, _, _ := strings.Cut(body[i:], "</section>")
	return card
}

// pressUseFiles posts the Use these form for task with files from origin.
func pressUseFiles(t *testing.T, c *http.Client, srv *httptest.Server, origin, task string, files ...string) (int, string) {
	t.Helper()
	return postUseFiles(t, c, srv, origin, url.Values{"task": {task}, "file": files})
}

// postUseFiles posts fields to the Use these address from origin.
func postUseFiles(t *testing.T, c *http.Client, srv *httptest.Server, origin string, fields url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app"+useFilesPath, strings.NewReader(fields.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(b))
}

// queuedPaths is task's paths in the queue.
func queuedPaths(t *testing.T, app *Server, task string) []string {
	t.Helper()
	q, err := app.Router.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range q.Tasks {
		if x.Ref == task {
			return x.Paths
		}
	}
	t.Fatalf("%s isn't queued", task)
	return nil
}

const useFilesForm = `<form method="post" action="/r/acme/app/tasks/use-files" hx-post="/r/acme/app/tasks/use-files" hx-target="#live" hx-swap="innerHTML" hx-sync="this:drop" hx-include="#agents-seen[open] input[name=seen_open]" class="ui-act"><input type="hidden" name="task" value="`

// A task with no Paths line shows the files its text names, from the
// cached tree, with one outlined Use these button; a task with a Paths
// line, or one naming nothing in the tree, shows nothing new (#4123).
func TestSuggestedFilesOnToday(t *testing.T) {
	t.Parallel()

	srv, _, c, _ := suggestSite(t, "write", true)
	card := upNext(t, c, srv)
	row, folded, _ := strings.Cut(card, "<details")
	if !strings.Contains(row, "Suggested files: web/page.go, web/page_test.go</span>") || strings.Contains(folded, "Suggested files:") {
		t.Fatalf("the suggested files aren't on the row itself, before Details:\n%s", card)
	}
	want := useFilesForm + `#55"><input type="hidden" name="file" value="web/page.go"><input type="hidden" name="file" value="web/page_test.go"><button type="submit">Use these</button></form>`
	if !strings.Contains(card, want) {
		t.Fatalf("Up next lacks %q:\n%s", want, card)
	}
	if n := strings.Count(card, "Suggested files:"); n != 1 {
		t.Fatalf("%d suggestions, want #55's only:\n%s", n, card)
	}
	if n := strings.Count(card, useFilesForm); n != 1 {
		t.Fatalf("%d Use these buttons, want 1:\n%s", n, card)
	}
}

// A tree that can't be read: nothing is suggested, and a press says why.
func TestSuggestedFilesNeedATree(t *testing.T) {
	t.Parallel()

	srv, app, c, _ := suggestSite(t, "write", false)
	if _, ok := app.trees().Cached("acme/app"); ok {
		t.Fatal("a tree is kept before anything read one")
	}
	if card := upNext(t, c, srv); strings.Contains(card, "Suggested files:") {
		t.Fatalf("suggested without a kept tree:\n%s", card)
	}
	if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", "web/page.go", "web/page_test.go"); code != http.StatusServiceUnavailable || !strings.Contains(msg, useFilesNoTree) {
		t.Fatalf("press without a tree: %d %q", code, msg)
	}
}

// After a push the kept tree is out of date: the background read of the
// cards reads it again, once for that head, and a press works too when
// nothing is kept (#632).
func TestSuggestedFilesReadTheTreeAgain(t *testing.T) {
	t.Parallel()

	srv, app, c, book := suggestSite(t, "write", false)
	app.WaitLiveReads()
	app.waitBackground()
	host := &pickerFake{head: "h1", paths: []string{"web/page.go", "web/page_test.go", "README.md"}}
	app.pickerHost = host
	// The router reads the same cache through the site's own code host, which
	// has no tree: each look is past the wait after such a failed read.
	start, looks := time.Now(), atomic.Int64{}
	app.trees().Now = func() time.Time { return start.Add(time.Duration(looks.Add(1)) * 2 * codehost.FailTTL) }
	for range 2 {
		if d := computed(t, app); !slices.Equal(d.SuggestedFiles(0), []string{"web/page.go", "web/page_test.go"}) {
			t.Fatalf("suggested %v", d.Suggested)
		}
	}
	if n := host.trees; n != 1 {
		t.Fatalf("the tree was read %d times for one head, want 1", n)
	}
	host.head = "h2"
	app.trees().Pushed("acme/app", "refs/heads/main", "main", "h2", app.trees().Now())
	if _, ok := app.trees().Cached("acme/app"); ok {
		t.Fatal("the tree is still trusted after a push")
	}
	if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", "web/page.go", "web/page_test.go"); code != http.StatusSeeOther {
		t.Fatalf("press after a push: %d %q", code, msg)
	}
	if got := book.saved()["#55"]; !strings.HasPrefix(got, "web/page.go, web/page_test.go") {
		t.Fatalf("saved %q", got)
	}
}

// Use these keeps the files Mergepace suggested, with who pressed it; the
// task routes with them and shows no suggestion any more.
func TestUseTheseKeepsTheFiles(t *testing.T) {
	t.Parallel()

	srv, app, c, book := suggestSite(t, "write", true)
	if p := queuedPaths(t, app, "#55"); len(p) != 0 {
		t.Fatalf("#55 before: %v", p)
	}
	code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", "web/page.go", "web/page_test.go")
	if code != http.StatusSeeOther {
		t.Fatalf("use these: %d %q", code, msg)
	}
	if got := book.saved(); len(got) != 1 || got["#55"] != "web/page.go, web/page_test.go by octo" {
		t.Fatalf("saved %v", got)
	}
	if p := queuedPaths(t, app, "#55"); !slices.Equal(p, []string{"web/page.go", "web/page_test.go"}) {
		t.Fatalf("#55 after: %v", p)
	}
	card := upNext(t, c, srv)
	if strings.Contains(card, "Suggested files:") || !strings.Contains(card, "Files: web/page.go, web/page_test.go") {
		t.Fatalf("after Use these:\n%s", card)
	}
}

// Every press that can't be checked, isn't for a task with no Paths line,
// doesn't match the suggestion or can't be saved is refused, and nothing
// is kept.
func TestUseTheseRefusals(t *testing.T) {
	t.Parallel()

	srv, app, c, book := suggestSite(t, "write", true)
	files := []string{"web/page.go", "web/page_test.go"}
	for _, tc := range []struct {
		name, origin, task string
		files              []string
		code               int
		says               string
	}{
		{"cross-site", "https://evil.example", "#55", files, http.StatusForbidden, ""},
		{"has a Paths line", srv.URL, "#56", []string{"web/other.go"}, http.StatusConflict, useFilesGone},
		{"no such task", srv.URL, "#99", files, http.StatusConflict, useFilesGone},
		{"no task", srv.URL, "", files, http.StatusConflict, useFilesGone},
		{"other files", srv.URL, "#55", []string{"web/page.go", ".github/workflows/ci.yml"}, http.StatusConflict, useFilesChanged},
		{"part of them", srv.URL, "#55", files[:1], http.StatusConflict, useFilesChanged},
		{"no files", srv.URL, "#55", nil, http.StatusConflict, useFilesChanged},
		{"nothing suggested", srv.URL, "#57", nil, http.StatusConflict, useFilesChanged},
	} {
		code, msg := pressUseFiles(t, c, srv, tc.origin, tc.task, tc.files...)
		if code != tc.code || !strings.Contains(msg, tc.says) {
			t.Errorf("%s: %d %q, want %d %q", tc.name, code, msg, tc.code, tc.says)
		}
	}
	// A key, not a person.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app"+useFilesPath, strings.NewReader("task=%2355&file=web%2Fpage.go&file=web%2Fpage_test.go"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Authorization", "Bearer tok")
	if resp, err := c.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("with a key: %v %v", resp, err)
	}
	// Signed out: the pages ask to sign in first.
	if code, msg := pressUseFiles(t, srv.Client(), srv, srv.URL, "#55", files...); code != http.StatusUnauthorized || !strings.Contains(msg, "sign in") {
		t.Errorf("signed out: %d %q", code, msg)
	}
	// The save fails.
	book.mu.Lock()
	book.err = errors.New("db down")
	book.mu.Unlock()
	if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", files...); code != http.StatusServiceUnavailable || !strings.Contains(msg, useFilesNotSaved) {
		t.Errorf("save fails: %d %q", code, msg)
	}
	// No database: no button, and the press is refused.
	app.Router.KeptPaths = nil
	if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", files...); code != http.StatusServiceUnavailable || !strings.Contains(msg, useFilesNoDB) {
		t.Errorf("no database: %d %q", code, msg)
	}
	app.liveRefreshed(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), "acme/app")
	if card := upNext(t, c, srv); strings.Contains(card, useFilesForm) {
		t.Errorf("no database: the page shows the button:\n%s", card)
	}
	if got := book.saved(); len(got) != 0 {
		t.Fatalf("refused presses saved: %v", got)
	}
	if p := queuedPaths(t, app, "#55"); len(p) != 0 {
		t.Fatalf("#55 after refusals: %v", p)
	}
}

// Without write access the suggestion shows without the button, and the
// press is refused; so is one while GitHub can't say.
func TestUseTheseNeedsWriteAccess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		perm string
		code int
		says string
	}{
		{"read", http.StatusForbidden, "Only people with write access"},
		{"outage", http.StatusServiceUnavailable, "check your access with GitHub"},
	} {
		srv, _, c, book := suggestSite(t, tc.perm, true)
		if tc.perm == "read" {
			if card := upNext(t, c, srv); !strings.Contains(card, "Suggested files:") || strings.Contains(card, useFilesForm) {
				t.Errorf("read access: want the suggestion without a button:\n%s", card)
			}
		}
		if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", "web/page.go", "web/page_test.go"); code != tc.code || !strings.Contains(msg, tc.says) {
			t.Errorf("%s: %d %q, want %d %q", tc.perm, code, msg, tc.code, tc.says)
		}
		if got := book.saved(); len(got) != 0 {
			t.Errorf("%s: saved %v", tc.perm, got)
		}
	}
}

// With sign-in off, whoever may open the pages may use a suggestion, as
// for the repository's other page changes; never without a place to keep
// it.
func TestUseTheseWithoutSignIn(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil)
	s := &Server{Router: &route.Router{}}
	if s.mayUseFiles(context.Background(), req, "acme/app") {
		t.Fatal("may use files with nowhere to keep them")
	}
	s.Router.KeptPaths = &keptBook{rows: map[string]string{}}
	if !s.mayUseFiles(context.Background(), req, "acme/app") {
		t.Fatal("sign-in off: may not use files")
	}
}

// With ideas at decide, #55 is held for having no Paths line, and kept
// files would release it as Allow does: so Use these on it asks what
// Allow asks. Signed in with write access, it's released; without
// sign-in, the button doesn't show, the press is refused and the task
// stays held, even though the pages let anyone else change things there
// (launch design, "Ideas without the owner").
func TestUseTheseOnAHeldTask(t *testing.T) {
	t.Parallel()

	files := []string{"web/page.go", "web/page_test.go"}
	t.Run("signed in", func(t *testing.T) {
		t.Parallel()
		srv, app, c, book := suggestSiteIdeas(t, "write", config.IdeasDecide, true)
		if w := waitsFor(t, app, "#55"); w != route.NeedsPersonWaits {
			t.Fatalf("#55 before: waits for %q, want held", w)
		}
		if card := upNext(t, c, srv); !strings.Contains(card, useFilesForm+"#55") {
			t.Fatalf("no Use these on the held task:\n%s", card)
		}
		if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", files...); code != http.StatusSeeOther {
			t.Fatalf("use these: %d %q", code, msg)
		}
		if got := book.saved(); got["#55"] != "web/page.go, web/page_test.go by octo" {
			t.Fatalf("saved %v", got)
		}
		if w := waitsFor(t, app, "#55"); w != "" {
			t.Fatalf("#55 after: waits for %q, want released", w)
		}
	})
	t.Run("sign-in off", func(t *testing.T) {
		t.Parallel()
		srv, app, _, book := suggestSiteIdeas(t, "write", config.IdeasDecide, true)
		app.Auth = nil
		mountApp(t, srv, app)
		c := srv.Client()
		card := upNext(t, c, srv)
		if !strings.Contains(card, "Suggested files:") || strings.Contains(card, useFilesForm) {
			t.Fatalf("sign-in off: want the suggestion without a button:\n%s", card)
		}
		if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", files...); code != http.StatusForbidden || !strings.Contains(msg, "needs sign-in with GitHub") {
			t.Fatalf("sign-in off: %d %q", code, msg)
		}
		if got := book.saved(); len(got) != 0 {
			t.Fatalf("saved without sign-in: %v", got)
		}
		if w := waitsFor(t, app, "#55"); w != route.NeedsPersonWaits {
			t.Fatalf("#55 after the refusal: waits for %q, want held", w)
		}
	})
	t.Run("read access", func(t *testing.T) {
		t.Parallel()
		srv, app, c, book := suggestSiteIdeas(t, "read", config.IdeasDecide, true)
		if code, _ := pressUseFiles(t, c, srv, srv.URL, "#55", files...); code != http.StatusForbidden {
			t.Fatalf("read access: %d", code)
		}
		if got := book.saved(); len(got) != 0 {
			t.Fatalf("saved with read access: %v", got)
		}
		if w := waitsFor(t, app, "#55"); w != route.NeedsPersonWaits {
			t.Fatalf("#55 after the refusal: waits for %q, want held", w)
		}
	})
}

// historyMerges is a MergedFileStore with a fixed merge history (or an
// error): only MergedFiles is used by suggested files.
type historyMerges struct {
	MergedFileStore
	merges []pathsuggest.Merge
	err    error
}

func (h historyMerges) MergedFiles(context.Context, string) ([]pathsuggest.Merge, error) {
	return h.merges, h.err
}

// pageMerges is n merges that each changed web/page.go and web/other.go.
func pageMerges(n int) []pathsuggest.Merge {
	var out []pathsuggest.Merge
	for i := range n {
		out = append(out, pathsuggest.Merge{Number: 100 + i, Files: []string{"web/page.go", "web/other.go"}})
	}
	return out
}

// Files that changed with a suggested file in enough saved merges are
// suggested too, text's picks first; Use these keeps the same list (#6233).
func TestSuggestedFilesAddHistory(t *testing.T) {
	t.Parallel()

	srv, app, c, book := suggestSite(t, "write", true)
	app.MergedFiles = historyMerges{merges: pageMerges(5)}
	card := upNext(t, c, srv)
	if !strings.Contains(card, "Suggested files: web/page.go, web/page_test.go, web/other.go</span>") {
		t.Fatalf("Up next lacks the history's file:\n%s", card)
	}
	// The list shown before history existed is no longer what is suggested.
	if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", "web/page.go", "web/page_test.go"); code != http.StatusConflict || !strings.Contains(msg, useFilesChanged) {
		t.Fatalf("press with the text-only list: %d %q", code, msg)
	}
	if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", "web/page.go", "web/page_test.go", "web/other.go"); code != http.StatusSeeOther {
		t.Fatalf("use these: %d %q", code, msg)
	}
	if got := book.saved()["#55"]; got != "web/page.go, web/page_test.go, web/other.go by octo" {
		t.Fatalf("saved %q", got)
	}
	// A task with a Paths line (#56) is never changed.
	if p := queuedPaths(t, app, "#56"); !slices.Equal(p, []string{"web/other.go"}) {
		t.Fatalf("#56 paths: %v", p)
	}
}

// Below the thresholds, with no saved merges, with no store or when the
// store fails, the suggestion is exactly the text-only one.
func TestSuggestedFilesHistoryFallsBack(t *testing.T) {
	t.Parallel()

	for name, store := range map[string]MergedFileStore{
		"too few merges": historyMerges{merges: pageMerges(pathsuggest.MinChanges - 1)},
		"no merges":      historyMerges{},
		"store error":    historyMerges{err: errors.New("db down")},
		"no store":       nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, app, c, book := suggestSite(t, "write", true)
			app.MergedFiles = store
			if card := upNext(t, c, srv); !strings.Contains(card, "Suggested files: web/page.go, web/page_test.go</span>") {
				t.Fatalf("not the text-only suggestion:\n%s", card)
			}
			if code, msg := pressUseFiles(t, c, srv, srv.URL, "#55", "web/page.go", "web/page_test.go"); code != http.StatusSeeOther {
				t.Fatalf("use these: %d %q", code, msg)
			}
			if got := book.saved()["#55"]; got != "web/page.go, web/page_test.go by octo" {
				t.Fatalf("saved %q", got)
			}
		})
	}
}
