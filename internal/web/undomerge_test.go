package web

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
)

// undoGitHub is a fake GitHub for "Undo this merge": sign-in, octo's
// access, the repository, merged pull request 7, the revert (GraphQL)
// and labels. writes lists every write made to the repository.
type undoGitHub struct {
	mu      sync.Mutex
	perm    string   // octo's permission
	writes  []string // "POST /graphql" or "POST /repos/…/labels <body>"
	reverts []map[string]any
}

// handler answers the fixed reads from githubtest.Routes; the revert
// (GraphQL) and every other write are recorded.
func (g *undoGitHub) handler() http.Handler {
	routes := githubtest.Routes{
		"/login/oauth/access_token":                     `{"access_token":"ghu_user","expires_in":28800}`,
		"/user":                                         `{"login":"octo","id":1}`,
		"/repos/acme/app/installation":                  `{"id":7}`,
		"/app/installations/7/access_tokens":            `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`,
		"/repos/acme/app/collaborators/octo/permission": `{"permission":"` + g.perm + `","user":{"id":1}}`,
		"/repos/acme/app":                               `{"id":101,"full_name":"acme/app","default_branch":"main","owner":{"id":5,"login":"acme"}}`,
		"/repos/acme/app/pulls/7":                       `{"number":7,"node_id":"PR_7","title":"Add   the login page","state":"closed","merged":true,"merged_at":"2026-11-26T10:00:00Z","merge_commit_sha":"ABC123DEF4560123456789ABCDEF0123456789AB"}`,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, fixed := routes[r.URL.Path]; r.Method == http.MethodGet || fixed {
			routes.ServeHTTP(w, r)
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.URL.Path == "/graphql" {
			var in struct {
				Variables map[string]any `json:"variables"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			g.writes = append(g.writes, "POST /graphql")
			g.reverts = append(g.reverts, in.Variables)
			io.WriteString(w, `{"data":{"revertPullRequest":{"revertPullRequest":{"number":51,"title":"x","headRefName":"revert-7","baseRefName":"main"}}}}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		g.writes = append(g.writes, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(b)))
		io.WriteString(w, `[]`)
	})
}

func (g *undoGitHub) snapshot() ([]string, []map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.writes...), append([]map[string]any(nil), g.reverts...)
}

// undoMergeSite is a server with sign-in and the GitHub App, octo signed in
// with perm, and pull request 7's merge saved as made by who
// (events.MergedByMergepace() and the like; "" saves no merge record).
func undoMergeSite(t *testing.T, perm, who string) (*httptest.Server, *Server, *undoGitHub, *http.Client) {
	t.Helper()
	g := &undoGitHub{perm: perm}
	gh := httptest.NewTLSServer(g.handler())
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	key := testAppKey(t)
	app.App = ghapp.New(99, key, gh.URL)
	app.App.HTTP = client.HTTP
	srv := newSite()
	t.Cleanup(srv.Close)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: srv.URL, GitHubURL: gh.URL, APIURL: gh.URL, HTTP: client.HTTP})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
	mountApp(t, srv, app)
	if who != "" {
		app.Events.Add(events.Event{At: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC), Repo: "acme/app", Kind: events.MergeRecorded, PR: 7,
			Detail: events.MergeDetail(events.Merge{Head: "abc1234", By: who, ApprovalsKnown: true, Rule: "Docs"})})
	}
	browser, _ := signIn(t, srv, "good")
	return srv, app, g, browser
}

// pressUndo posts the Undo this merge button from origin and returns the
// answer's status, where it leads and its body.
func pressUndo(t *testing.T, c *http.Client, site, origin string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/undo/7", nil)
	req.Header.Set("Origin", origin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), html.UnescapeString(string(b))
}

func getUndoMerge(t *testing.T, c *http.Client, site string) string {
	t.Helper()
	resp, err := c.Get(site + "/r/acme/app/undo/7")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page: %d\n%s", resp.StatusCode, b)
	}
	return html.UnescapeString(string(b))
}

func undoneEvents(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.KeptLonger("acme/app") {
		if e.Kind == events.MergeUndone {
			out = append(out, e)
		}
	}
	return out
}

// An admin and a person with write access undo Mergepace's merge: the
// page asks first, the press opens the host's revert with the design's
// title and body, records who pressed it, and leads to the page naming
// the revert. A second press links to the first revert.
func TestUndoMergeOpensTheRevert(t *testing.T) {
	t.Parallel()
	for _, perm := range []string{"admin", "write"} {
		t.Run(perm, func(t *testing.T) {
			t.Parallel()
			srv, app, g, c := undoMergeSite(t, perm, events.MergedByMergepace())
			page := getUndoMerge(t, c, srv.URL)
			for _, want := range []string{"#7</a>? Mergepace asks GitHub to open a pull request that reverts it. It goes through the merge rules like any change.", `class="danger">Undo this merge</button>`, ">Cancel</a>", "under rule Docs"} {
				if !strings.Contains(page, want) {
					t.Fatalf("the page doesn't say %q:\n%s", want, page)
				}
			}
			code, loc, body := pressUndo(t, c, srv.URL, srv.URL)
			if code != http.StatusSeeOther || loc != "/r/acme/app/undo/7" {
				t.Fatalf("press: %d %q\n%s", code, loc, body)
			}
			writes, reverts := g.snapshot()
			if len(writes) != 1 || writes[0] != "POST /graphql" {
				t.Fatalf("writes %q: want only the revert (labels are off)", writes)
			}
			v := reverts[0]
			if v["id"] != "PR_7" || v["title"] != "Revert #7: Add the login page" {
				t.Fatalf("revert asked as %v", v)
			}
			body, _ = v["body"].(string)
			for _, want := range []string{"Undoes #7, merged by Mergepace. octo asked for it with Undo this merge on Mergepace.", "**Next:** Mergepace merges this when its tests pass. To stop it, close it now.", "Merged by Mergepace on Thu 26 Nov, 10:00 UTC under \"Docs\"."} {
				if !strings.Contains(body, want) {
					t.Fatalf("body %q lacks %q", body, want)
				}
			}
			if got := undoneEvents(app); len(got) != 1 || got[0].Agent != "octo" || got[0].PR != 7 || got[0].Detail != "51" {
				t.Fatalf("merge_undone events %+v", got)
			}
			page = getUndoMerge(t, c, srv.URL)
			if !strings.Contains(page, "#51</a> reverts it") || !strings.Contains(page, "/acme/app/pull/51") || strings.Contains(page, "#7</a>?") {
				t.Fatalf("after the press the page doesn't name the revert:\n%s", page)
			}
			// Pressed again (an old page, another tab): one revert.
			code, loc, _ = pressUndo(t, c, srv.URL, srv.URL)
			if code != http.StatusSeeOther || loc != "/r/acme/app/undo/7" {
				t.Fatalf("second press: %d %q", code, loc)
			}
			if writes, _ := g.snapshot(); len(writes) != 1 {
				t.Fatalf("second press wrote again: %q", writes)
			}
			if got := undoneEvents(app); len(got) != 1 {
				t.Fatalf("second press recorded again: %+v", got)
			}
		})
	}
}

// Refused, with nothing written to the repository: read-only access, a
// merge Mergepace didn't make (or has no record of), a post from another
// site, and an access key.
func TestUndoMergeRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, perm, who string
		origin, bearer  string
		code            int
		says            string
	}{
		{name: "read access", perm: "read", who: events.MergedByMergepace(), code: http.StatusForbidden, says: "Only admins and people with write access to acme/app can undo a merge."},
		{name: "merged by a person", perm: "admin", who: events.MergedByPerson(), code: http.StatusConflict, says: "A person merged #7 on GitHub without Mergepace's yes, so undo it there: open #7 and revert it."},
		{name: "merged by an agent, yes not kept", perm: "admin", who: events.MergedByAgent(), code: http.StatusConflict, says: "Mergepace no longer keeps the yes it gave"},
		{name: "no record", perm: "admin", code: http.StatusConflict, says: "Mergepace has no record of merging #7"},
		{name: "cross-site", perm: "admin", who: events.MergedByMergepace(), origin: "https://evil.example", code: http.StatusForbidden, says: "sent from another site"},
		{name: "access key", perm: "admin", who: events.MergedByMergepace(), bearer: "tok", code: http.StatusForbidden, says: "Only a person on Mergepace's pages can undo a merge"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, app, g, browser := undoMergeSite(t, c.perm, c.who)
			origin := c.origin
			if origin == "" {
				origin = srv.URL
			}
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/undo/7", nil)
			req.Header.Set("Origin", origin)
			if c.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+c.bearer)
			}
			resp, err := browser.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			body := html.UnescapeString(string(b))
			if resp.StatusCode != c.code || !strings.Contains(body, c.says) {
				t.Fatalf("%d, want %d saying %q:\n%s", resp.StatusCode, c.code, c.says, body)
			}
			if writes, _ := g.snapshot(); len(writes) != 0 {
				t.Fatalf("wrote %q", writes)
			}
			if got := undoneEvents(app); len(got) != 0 {
				t.Fatalf("recorded %+v", got)
			}
		})
	}
}

// Read-only people see the question without the button.
func TestUndoPageReadOnly(t *testing.T) {
	t.Parallel()
	srv, _, _, c := undoMergeSite(t, "read", events.MergedByMergepace())
	page := getUndoMerge(t, c, srv.URL)
	if strings.Contains(page, `class="danger">Undo this merge</button>`) || !strings.Contains(page, "Only admins and people with write access to acme/app can undo a merge.") {
		t.Fatalf("read-only page:\n%s", page)
	}
}

// noRevertHost is a code host without codehost.Reverter.
type noRevertHost struct{ codehost.Host }

func (noRevertHost) Info() codehost.Info { return codehost.Info{Title: "Forge"} }

// A code host that can't revert says so in plain words, and nothing is
// written.
func TestUndoMergeHostWithoutRevert(t *testing.T) {
	t.Parallel()
	srv, app, g, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	app.RevertHost = noRevertHost{}
	code, _, body := pressUndo(t, c, srv.URL, srv.URL)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Forge can't undo a merge from Mergepace yet. Revert it on Forge.") {
		t.Fatalf("%d\n%s", code, body)
	}
	if writes, _ := g.snapshot(); len(writes) != 0 {
		t.Fatalf("wrote %q", writes)
	}
	if got := undoneEvents(app); len(got) != 0 {
		t.Fatalf("recorded %+v", got)
	}
}

// Where labels are switched on, the revert gets the mergepace-revert
// label; that is the only other write.
func TestUndoMergeLabelsWhereOn(t *testing.T) {
	t.Parallel()
	srv, app, g, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	app.RepoFiles = fakeRepoFiles{file: "tasks:\n  create_label: true\n", found: true}
	if code, _, body := pressUndo(t, c, srv.URL, srv.URL); code != http.StatusSeeOther {
		t.Fatalf("%d\n%s", code, body)
	}
	writes, _ := g.snapshot()
	if len(writes) != 2 || writes[0] != "POST /graphql" || !strings.HasPrefix(writes[1], "POST /repos/acme/app/issues/51/labels ") || !strings.Contains(writes[1], `"mergepace-revert"`) {
		t.Fatalf("writes %q", writes)
	}
}

// A merge whose rule wasn't kept says so in the body, and without sign-in
// the body names "someone on the pages".
func TestUndoBodyWithoutRule(t *testing.T) {
	t.Parallel()
	if got := undoBody(7, &undoView{Merged: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)}, undoAskedBy("someone on the pages")); !strings.Contains(got, "under \"not kept\".") || !strings.Contains(got, "someone on the pages asked for it with Undo this merge") {
		t.Fatalf("body %q", got)
	}
}

// Where Mergepace merges the revert by itself, its text says so and how
// to stop it; where people merge, it keeps asking them to (#1806). Both
// for a press and for the revert after main broke.
func TestUndoBodySaysWhoMerges(t *testing.T) {
	t.Parallel()
	for _, by := range []string{undoAskedBy("octo"), ""} {
		people := undoBody(7, &undoView{}, by)
		if strings.Contains(people, undoMergesNext) || !strings.Contains(people, "**Next:** merge this to") {
			t.Errorf("people merge (by %q): %q", by, people)
		}
		itself := undoBody(7, &undoView{MergesItself: true}, by)
		if !strings.Contains(itself, "**Next:** "+undoMergesNext) || strings.Contains(itself, "merge this to") {
			t.Errorf("Mergepace merges (by %q): %q", by, itself)
		}
	}
}

// Over htmx the press answers with the card naming the revert, not a
// redirect or a whole page.
func TestUndoMergeOverHTMX(t *testing.T) {
	t.Parallel()
	srv, _, g, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/undo/7", nil)
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(b)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="undo"`) || !strings.Contains(body, "#51</a> reverts it") || strings.Contains(body, "<html") {
		t.Fatalf("%d\n%s", resp.StatusCode, body)
	}
	if writes, _ := g.snapshot(); len(writes) != 1 {
		t.Fatalf("writes %q", writes)
	}
}

// With sign-in on, a press from someone not signed in is refused and
// nothing is written.
func TestUndoMergeSignedOut(t *testing.T) {
	t.Parallel()
	srv, app, g, _ := undoMergeSite(t, "admin", events.MergedByMergepace())
	code, _, body := pressUndo(t, &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, srv.URL, srv.URL)
	if code != http.StatusUnauthorized {
		t.Fatalf("%d, want 401\n%s", code, body)
	}
	if writes, _ := g.snapshot(); len(writes) != 0 {
		t.Fatalf("wrote %q", writes)
	}
	if got := undoneEvents(app); len(got) != 0 {
		t.Fatalf("recorded %+v", got)
	}
}

// The press reads in plain words in what happened: who pressed it, or
// "Someone" without sign-in (never "An agent").
func TestEventTextMergeUndone(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct{ agent, want string }{
		{"octo", "octo undid #7: #51 reverts it"},
		{"", "Someone undid #7: #51 reverts it"},
	} {
		if got := eventTextAt(events.Event{Kind: events.MergeUndone, PR: 7, Agent: c.agent, Detail: "51"}, now); got != c.want {
			t.Fatalf("%q: got %q, want %q", c.agent, got, c.want)
		}
	}
}

// The undo page leads back to the why page.
func TestUndoPageLinksToWhy(t *testing.T) {
	t.Parallel()
	srv, _, _, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	if page := getUndoMerge(t, c, srv.URL); !strings.Contains(page, `<a href="/r/acme/app/pr/7">Why it merged</a>`) {
		t.Fatalf("no link to the why page:\n%s", page)
	}
}

// memAutoReverts is an AutoRevertStore in memory, shared by the "copies"
// of a test; err makes Take fail.
type memAutoReverts struct {
	mu      sync.Mutex
	err     error
	taken   map[string]bool
	prs     map[string]int
	reverts map[string]int
}

func (m *memAutoReverts) TakeAutoRevert(_ context.Context, repoKey, commit string, pr int, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return false, m.err
	}
	k := repoKey + "|" + commit
	if m.taken[k] {
		return false, nil
	}
	if m.taken == nil {
		m.taken, m.prs, m.reverts = map[string]bool{}, map[string]int{}, map[string]int{}
	}
	m.taken[k], m.prs[k] = true, pr
	return true, nil
}

func (m *memAutoReverts) SetAutoRevert(_ context.Context, repoKey, commit string, revert int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reverts[repoKey+"|"+commit] = revert
	return nil
}

func (m *memAutoReverts) AutoRevertOf(_ context.Context, repoKey, commit string) (int, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return 0, 0, m.err
	}
	k := repoKey + "|" + commit
	if !m.taken[k] {
		return 0, 0, nil
	}
	return m.prs[k], m.reverts[k], nil
}

// #5392: with saved reverts the button takes the merge commit there, so
// the automatic revert (this or another server copy) that came first is
// the only revert: a press opens none and the page names it.
func TestUndoMergeAfterAutoRevert(t *testing.T) {
	t.Parallel()
	srv, app, g, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	store := &memAutoReverts{}
	app.AutoReverts = store
	key := autoRevertKey(app.revertHost(), "101")
	if first, err := store.TakeAutoRevert(context.Background(), key, "abc123def456", 7, time.Now()); err != nil || !first {
		t.Fatalf("take: %v %v", first, err)
	}
	// The other copy took it but its revert isn't recorded here yet.
	code, _, body := pressUndo(t, c, srv.URL, srv.URL)
	if code != http.StatusConflict || !strings.Contains(body, "Mergepace already tried to undo #7") {
		t.Fatalf("press: %d\n%s", code, body)
	}
	// Once the other copy's revert is known, the page names it.
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.AutoReverted, PR: 7, Detail: "60"})
	code, loc, _ := pressUndo(t, c, srv.URL, srv.URL)
	if code != http.StatusSeeOther || loc != "/r/acme/app/undo/7" {
		t.Fatalf("second press: %d %q", code, loc)
	}
	if page := getUndoMerge(t, c, srv.URL); !strings.Contains(page, "#60</a> reverts it") {
		t.Fatalf("the page doesn't name the first revert:\n%s", page)
	}
	if writes, _ := g.snapshot(); len(writes) != 0 {
		t.Fatalf("writes %q: want none", writes)
	}
}

// #5392: a press that took the commit first leaves the automatic revert
// nothing to open, and the revert's number is saved.
func TestAutoRevertAfterUndoMerge(t *testing.T) {
	t.Parallel()
	srv, app, g, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	store := &memAutoReverts{}
	app.AutoReverts = store
	on := true
	app.Config.Merge.AutoRevert = &on
	if code, _, body := pressUndo(t, c, srv.URL, srv.URL); code != http.StatusSeeOther {
		t.Fatalf("press: %d\n%s", code, body)
	}
	if got := store.reverts[autoRevertKey(app.revertHost(), "101")+"|abc123def456"]; got != 51 {
		t.Fatalf("saved revert %d, want 51", got)
	}
	t0 := time.Date(2026, 11, 26, 10, 5, 0, 0, time.UTC)
	app.Events.Add(events.Event{At: t0.Add(-time.Hour), Repo: "acme/app", Kind: events.MainGreen, Detail: "000000000000"})
	red := events.Event{At: t0, Repo: "acme/app", Kind: events.MainRed, PR: 7, Detail: "abc123def456"}
	app.Events.Add(red)
	app.autoRevert(context.Background(), "acme/app", red)
	if writes, _ := g.snapshot(); len(writes) != 1 {
		t.Fatalf("writes %q: want only the press's revert", writes)
	}
}

// #5392: saved reverts that can't answer refuse the press and say what
// to do next; nothing is opened.
func TestUndoMergeSavedRevertsDown(t *testing.T) {
	t.Parallel()
	srv, app, g, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	app.AutoReverts = &memAutoReverts{err: errors.New("database down")}
	code, _, body := pressUndo(t, c, srv.URL, srv.URL)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute") {
		t.Fatalf("press: %d\n%s", code, body)
	}
	if writes, _ := g.snapshot(); len(writes) != 0 {
		t.Fatalf("writes %q: want none", writes)
	}
	if got := undoneEvents(app); len(got) != 0 {
		t.Fatalf("merge_undone events %+v", got)
	}
}

// A press whose revert the host fails to open keeps the take (a lost answer
// may have opened it): the words say so, and a second press doesn't promise
// a revert will show.
func TestUndoMergeHostFailsThenSecondPress(t *testing.T) {
	t.Parallel()
	srv, app, _, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	app.AutoReverts = &memAutoReverts{}
	app.RevertHost = failRevertHost{app.revertHost()}
	code, _, body := pressUndo(t, c, srv.URL, srv.URL)
	if code != http.StatusBadGateway || !strings.Contains(body, "can't tell whether the revert of #7 was opened") || strings.Contains(body, "nothing was undone") {
		t.Fatalf("first press: %d\n%s", code, body)
	}
	code, _, body = pressUndo(t, c, srv.URL, srv.URL)
	if code != http.StatusConflict || !strings.Contains(body, "If none shows, revert #7") || strings.Contains(body, "already undoing") {
		t.Fatalf("second press: %d\n%s", code, body)
	}
}

// failRevertHost's revert fails as if the answer was lost.
type failRevertHost struct{ codehost.Host }

func (failRevertHost) RevertChange(context.Context, string, int, string, string) (codehost.Change, error) {
	return codehost.Change{}, errors.New("connection reset")
}

// The code host's name (stuck work's lines, the undo page) comes from the
// connected host's Info, and from the default name when none is connected.
func TestHostTitleAndBillingHint(t *testing.T) {
	t.Parallel()
	s := &Server{RevertHost: noRevertHost{}}
	if got := s.hostTitle(); got != "Forge" {
		t.Errorf("title = %q, want Forge", got)
	}
	if got := s.hostBillingHint(); got != "" {
		t.Errorf("billing hint = %q, want none", got)
	}
	if got := (&Server{}).hostTitle(); got != hostName {
		t.Errorf("no host: title = %q, want %q", got, hostName)
	}
}

// undoPlainHost is a code host that opens revert #51 and has no labels;
// undoLabelHost is the same and records each label it is asked for.
type undoPlainHost struct {
	codehost.Host
}

func (undoPlainHost) Info() codehost.Info {
	return codehost.Info{ID: "forge", Kind: "forge", Title: "Forge"}
}

func (undoPlainHost) Repo(_ context.Context, path string) (codehost.Repo, error) {
	return codehost.Repo{ID: "101", Path: path, DefaultBranch: "main"}, nil
}

func (undoPlainHost) RevertChange(context.Context, string, int, string, string) (codehost.Change, error) {
	return codehost.Change{Number: 51}, nil
}

type undoLabelHost struct {
	undoPlainHost
	mu    sync.Mutex
	calls []string
}

func (h *undoLabelHost) AddChangeLabel(_ context.Context, repoID string, number int, label string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, repoID+" #"+strconv.Itoa(number)+" "+label)
	return nil
}

// With labels on and a code host that has them, Undo labels the revert
// through that host, by its repository ID, and never through GitHub's
// labels endpoint.
func TestUndoMergeLabelsThroughCodeHost(t *testing.T) {
	t.Parallel()
	srv, app, g, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	app.RepoFiles = fakeRepoFiles{file: "tasks:\n  create_label: true\n", found: true}
	h := &undoLabelHost{}
	app.RevertHost = h
	if code, _, body := pressUndo(t, c, srv.URL, srv.URL); code != http.StatusSeeOther {
		t.Fatalf("%d\n%s", code, body)
	}
	h.mu.Lock()
	calls := append([]string(nil), h.calls...)
	h.mu.Unlock()
	if len(calls) != 1 || calls[0] != "101 #51 mergepace-revert" {
		t.Fatalf("label calls %q", calls)
	}
	if writes, _ := g.snapshot(); len(writes) != 0 {
		t.Fatalf("GitHub was written to: %q", writes)
	}
}

// With labels on and a code host without them, the revert still opens and
// nothing calls GitHub's labels.
func TestUndoMergeNoLabelsOnHostWithout(t *testing.T) {
	t.Parallel()
	srv, app, g, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	app.RepoFiles = fakeRepoFiles{file: "tasks:\n  create_label: true\n", found: true}
	app.RevertHost = undoPlainHost{}
	if code, _, body := pressUndo(t, c, srv.URL, srv.URL); code != http.StatusSeeOther {
		t.Fatalf("%d\n%s", code, body)
	}
	if writes, _ := g.snapshot(); len(writes) != 0 {
		t.Fatalf("GitHub was written to: %q", writes)
	}
	if got := undoneEvents(app); len(got) != 1 {
		t.Fatalf("recorded %+v", got)
	}
}

// On a task's page Undo this merge asks where it was pressed (one page,
// with Undo this merge and Cancel), instead of opening a second page with
// the same card.
func TestUndoMergeAsksOnTheTaskPage(t *testing.T) {
	t.Parallel()
	srv, _, _, c := undoMergeSite(t, "admin", events.MergedByMergepace())
	_, page := get(t, c, srv.URL+"/r/acme/app/pr/7")
	if !strings.Contains(page, `href="/r/acme/app/pr/7?undo=1#task-action"`) || strings.Contains(page, `href="/r/acme/app/undo/7"`) {
		t.Fatalf("the button doesn't ask in place:\n%s", page)
	}
	_, page = get(t, c, srv.URL+"/r/acme/app/pr/7?undo=1")
	for _, want := range []string{`action="/r/acme/app/undo/7"`, ">Undo this merge</button>", `href="/r/acme/app/pr/7">Cancel</a>`} {
		if !strings.Contains(page, want) {
			t.Fatalf("the question lacks %q:\n%s", want, page)
		}
	}
}
