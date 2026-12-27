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
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// fakeWhy is a WhyStore with fixed events (and an error for tests that
// need one).
type fakeWhy struct {
	evs []events.Event
	err error
}

func (f fakeWhy) WhyEventsForPR(_ context.Context, repo string, pr int, _ time.Time) ([]events.Event, error) {
	return f.evs, f.err
}

func (f fakeWhy) WhyEventsForTask(_ context.Context, repo, task string, _ time.Time) ([]events.Event, error) {
	return f.evs, f.err
}

func whyPage(t *testing.T, c *http.Client, site, path string) (int, string) {
	t.Helper()
	resp, err := c.Get(site + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, html.UnescapeString(b.String())
}

func TestWhyPages(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := undoMergeSite(t, "write", "")
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	app.Why = fakeWhy{evs: []events.Event{
		{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a", Task: "#41", PR: 7},
		{At: at.Add(time.Hour), Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7},
	}}
	// #192: both addresses are the task page, with the task and its pull
	// request linked by their saved events.
	for _, path := range []string{"/r/acme/app/pr/7", "/r/acme/app/task/%2341"} {
		code, body := whyPage(t, browser, srv.URL, path)
		if code != http.StatusOK {
			t.Fatalf("%s: status %d", path, code)
		}
		for _, want := range []string{"Task #41 · Pull request #7", "What happened", "Started by octo/builder-a", "Pull request opened", `<time datetime="2026-11-26T10:00:00Z">`, ">Back to Work</a>", "For engineers"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: no %q in the page", path, want)
			}
		}
		if strings.Index(body, "Started by") > strings.Index(body, "Pull request opened") {
			t.Errorf("%s: steps are not oldest first", path)
		}
	}
}

func TestWhyPageNothingSaved(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := undoMergeSite(t, "write", "")
	app.Why = fakeWhy{}
	code, body := whyPage(t, browser, srv.URL, "/r/acme/app/pr/7")
	if code != http.StatusOK || !strings.Contains(body, "Nothing saved about it yet") || !strings.Contains(body, `href="/r/acme/app/tasks"`) || !strings.Contains(body, "<h1>A pull request with no title yet, #7</h1>") {
		t.Fatalf("empty page: %d\n%s", code, body)
	}
	settleBackground(t, app) // the page's own reads end before the server changes
	app.Why = fakeWhy{err: errors.New("db down")}
	_, body = whyPage(t, browser, srv.URL, "/r/acme/app/task/%2341")
	if !strings.Contains(body, "Couldn't read its history") || strings.Contains(body, "db down") || !strings.Contains(body, "<h1>A task with no title yet, #41</h1>") {
		t.Fatalf("read failure should be said plainly:\n%s", body)
	}
	settleBackground(t, app)
	app.Why = nil
	_, body = whyPage(t, browser, srv.URL, "/r/acme/app/pr/7")
	if !strings.Contains(body, "Can't show its history yet") {
		t.Fatalf("no database:\n%s", body)
	}
}

func TestWhyPageBadAddress(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := undoMergeSite(t, "write", "")
	app.Why = fakeWhy{}
	for _, path := range []string{"/r/acme/app/pr/0", "/r/acme/app/pr/x", "/r/acme/app/pr/-3", "/r/acme/app/task/%00"} {
		if code, _ := whyPage(t, browser, srv.URL, path); code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, code)
		}
	}
}

// Someone who can't open the repository gets the answer its Today page gives.
func TestWhyPageAccessIsTodays(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := undoMergeSite(t, "write", "")
	app.Why = fakeWhy{evs: []events.Event{{At: time.Now(), Repo: "acme/secret", Kind: events.PROpened, PR: 7}}}
	today, todayBody := whyPage(t, browser, srv.URL, "/r/acme/secret/today")
	if today == http.StatusOK {
		t.Fatalf("Today of a repository octo can't open answered %d", today)
	}
	for _, path := range []string{"/r/acme/secret/pr/7", "/r/acme/secret/task/%2341"} {
		code, body := whyPage(t, browser, srv.URL, path)
		if code != today || strings.Contains(body, "Pull request opened") {
			t.Errorf("%s: status %d (Today: %d) or the timeline leaked", path, code, today)
		}
		if strings.Contains(todayBody, "can't open acme/secret") != strings.Contains(body, "can't open acme/secret") {
			t.Errorf("%s: not the answer Today gives", path)
		}
	}
	// Signed out: the sign-in page, as for Today.
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if code, _ := whyPage(t, plain, srv.URL, "/r/acme/app/pr/7"); code != http.StatusFound {
		t.Errorf("signed out: status %d, want a redirect to sign in", code)
	}
}

// acceptGitHub is a fake GitHub for Accept on a held task's page: sign-in,
// octo's access (perm), the repository, issue #41 with its text now (text)
// in the task list and on its own, last changed at updated (left out when
// ""), and empty answers for the router's other reads.
type acceptGitHub struct {
	mu      sync.Mutex
	perm    string
	text    string
	updated string
}

func (g *acceptGitHub) set(perm, text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.perm, g.text = perm, text
}

func (g *acceptGitHub) edit(text, updated string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.text, g.updated = text, updated
}

func (g *acceptGitHub) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		perm, text, updated := g.perm, g.text, g.updated
		g.mu.Unlock()
		body, _ := json.Marshal(text)
		if updated != "" {
			updated = `,"updated_at":"` + updated + `"`
		}
		issue := `{"number":41,"title":"Add the login page","state":"open","body":` + string(body) +
			`,"repository_url":"https://api.example/repos/acme/app","labels":[{"name":"agent-ready"}],"author_association":"MEMBER","created_at":"2026-11-26T10:00:00Z"` + updated + `}`
		githubtest.Routes{
			"/login/oauth/access_token":                     `{"access_token":"ghu_user","expires_in":28800}`,
			"/user":                                         `{"login":"octo","id":1}`,
			"/repos/acme/app/installation":                  `{"id":7}`,
			"/app/installations/7/access_tokens":            `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`,
			"/repos/acme/app/collaborators/octo/permission": `{"permission":"` + perm + `","user":{"id":1}}`,
			"/repos/acme/app":                               `{"id":101,"full_name":"acme/app","default_branch":"main","owner":{"id":5,"login":"acme"}}`,
			"/repos/acme/app/issues/41":                     issue,
			"/repos/acme/app/issues":                        "[" + issue + "]",
			"/repos/acme/app/actions/runs":                  `{"total_count":0,"workflow_runs":[]}`,
			"/repos/acme/app/pulls":                         `[]`,
		}.ServeHTTP(w, r)
	})
}

// acceptTexts is a route.TaskTextStore in memory, as the store keeps it:
// an approval ends a hold, a hold keeps the approved text.
type acceptTexts struct {
	mu       sync.Mutex
	rows     map[string]route.TaskText
	approves []string // "#41 <key> octo"
}

func (f *acceptTexts) TaskTexts(_ context.Context, _ string, tasks []string) (map[string]route.TaskText, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]route.TaskText{}
	for _, t := range tasks {
		if r, ok := f.rows[t]; ok {
			out[t] = r
		}
	}
	return out, nil
}

func (f *acceptTexts) SeenTaskTexts(_ context.Context, _ string, texts map[string]string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for t, k := range texts {
		if _, ok := f.rows[t]; !ok {
			f.rows[t] = route.TaskText{Approved: k}
		}
	}
	return nil
}

func (f *acceptTexts) ApproveTaskText(_ context.Context, _, task, key, by string, at, hostAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[task] = route.TaskText{Approved: key, ApprovedBy: by, ApprovedAt: at, ApprovedHostAt: hostAt}
	f.approves = append(f.approves, task+" "+key+" "+by)
	return nil
}

func (f *acceptTexts) HoldTaskText(_ context.Context, _, task, by string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.rows[task]
	r.Held, r.EditedBy = true, by
	f.rows[task] = r
	return nil
}

func (f *acceptTexts) saved() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.approves...)
}

// acceptTextAt is when #41's text last changed on the fake git host, days
// behind the server's clock.
const acceptTextAt = "2026-11-26T11:00:00Z"

// acceptSite is a server with sign-in and the GitHub App, octo signed in
// with perm, the router reading the fake GitHub, and task #41 approved as
// "Do it.\nPaths: a/**" and then edited by mallory to text.
func acceptSite(t *testing.T, perm, text string) (*httptest.Server, *Server, *acceptGitHub, *acceptTexts, *http.Client) {
	t.Helper()
	g := &acceptGitHub{perm: perm, text: text, updated: acceptTextAt}
	gh := httptest.NewTLSServer(g.handler())
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	key := testAppKey(t)
	app.App = ghapp.New(99, key, gh.URL)
	app.App.HTTP = client.HTTP
	texts := &acceptTexts{rows: map[string]route.TaskText{
		"#41": {Approved: route.TextKey("Do it.\nPaths: a/**"), Held: true, EditedBy: "mallory"},
	}}
	leases, _ := lease.Open("")
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now, TaskTexts: texts, Log: slog.New(slog.DiscardHandler)}
	app.Why = fakeWhy{}
	srv := newSite()
	t.Cleanup(srv.Close)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: srv.URL, GitHubURL: gh.URL, APIURL: gh.URL, HTTP: client.HTTP})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
	mountApp(t, srv, app)
	browser, _ := signIn(t, srv, "good")
	return srv, app, g, texts, browser
}

// pressAccept posts Accept with the text's key from origin (over htmx
// with hx) and returns the answer's status and its page.
func pressAccept(t *testing.T, c *http.Client, site, origin, key string, hx ...bool) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/task/%2341", strings.NewReader(url.Values{"text": {key}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	if len(hx) > 0 && hx[0] {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(b))
}

// rawPage is the page at url as sent, not unescaped.
func rawPage(t *testing.T, c *http.Client, url string) string {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// nextTask is what next_task hands builder-1 in acme/app now: the task,
// or "held" when #41 is skipped as edited after it was labelled.
func nextTask(t *testing.T, app *Server) string {
	t.Helper()
	res, err := app.Router.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task != nil {
		return res.Task.Ref
	}
	for _, sk := range res.Skipped {
		if sk.Task == "#41" && sk.Kind == route.SkipEditedAfterLabel {
			return "held"
		}
	}
	t.Fatalf("next_task: %s %s %+v", res.Why, res.Reason, res.Skipped)
	return ""
}

// A held task's page says who edited it, shows its text now as outside
// text and gives a person with write access one Accept; pressing it saves
// that text as approved under their login, records task_accepted, answers
// on the same page with the task released, and next_task hands it out.
func TestWhyTaskAcceptReleasesAHeldTask(t *testing.T) {
	t.Parallel()
	text := "Do it.\nPaths: a/** b/**\n<script>alert(1)</script>"
	srv, app, _, texts, browser := acceptSite(t, "write", text)
	if got := nextTask(t, app); got != "held" {
		t.Fatalf("next_task handed out %q while #41 is held", got)
	}
	code, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/%2341/held")
	for _, want := range []string{
		"Edited by mallory after it was labelled; a maintainer re-adds the label, or presses Accept on this page, to use it.",
		"outside text", "Paths: a/** b/**", ">Accept</button>", route.TextKey(text),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("held page: no %q in it", want)
		}
	}
	if code != http.StatusOK {
		t.Fatalf("held page: %d", code)
	}
	if raw := rawPage(t, browser, srv.URL+"/r/acme/app/task/%2341/held"); strings.Contains(raw, "<script>alert(1)") || !strings.Contains(raw, "&lt;script&gt;alert(1)") {
		t.Fatal("held page: the task's text isn't escaped")
	}
	code, body = pressAccept(t, browser, srv.URL, srv.URL, route.TextKey(text))
	if code != http.StatusOK || !strings.Contains(body, "Accepted: Mergepace hands #41 out again") || strings.Contains(body, ">Accept</button>") {
		t.Fatalf("accept: %d\n%s", code, body)
	}
	if got, want := texts.saved(), []string{"#41 " + route.TextKey(text) + " octo"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("saved %q, want %q", got, want)
	}
	var accepted []events.Event
	for _, e := range app.Events.Recent("acme/app", 50) {
		if e.Kind == events.TaskAccepted {
			accepted = append(accepted, e)
		}
	}
	if len(accepted) != 1 || accepted[0].Task != "#41" || accepted[0].Agent != "octo" || accepted[0].Detail != "" || !events.IsAudit(events.TaskAccepted) {
		t.Fatalf("task_accepted events %+v", accepted)
	}
	if got := nextTask(t, app); got != "#41" {
		t.Fatalf("next_task handed out %q after Accept, want #41", got)
	}
	// The page no longer shows the hold; a second press changes nothing.
	if _, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/%2341/held"); strings.Contains(body, "Edited by") {
		t.Fatalf("released page still shows the hold:\n%s", body)
	}
	if code, body := pressAccept(t, browser, srv.URL, srv.URL, route.TextKey(text)); code != http.StatusOK || !strings.Contains(body, "#41 isn't held") || len(texts.saved()) != 1 {
		t.Fatalf("second press: %d, %d saves\n%s", code, len(texts.saved()), body)
	}
}

// Without write access there is no Accept, the line says who can accept
// it, and a press is refused with nothing saved; so is a press forged from
// another site, one with an access key, and one for a text that changed
// since the page was shown (which shows the new text instead).
func TestWhyTaskAcceptRefused(t *testing.T) {
	t.Parallel()
	text := "Do it.\nPaths: a/** b/**"
	{
		srv, app, _, texts, browser := acceptSite(t, "read", text)
		code, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/%2341/held")
		if code != http.StatusOK || strings.Contains(body, ">Accept</button>") || !strings.Contains(body, "Only people with write access to acme/app can accept it") {
			t.Fatalf("reader's page: %d\n%s", code, body)
		}
		if code, body := pressAccept(t, browser, srv.URL, srv.URL, route.TextKey(text)); code != http.StatusForbidden || !strings.Contains(body, "Only people with write access") {
			t.Fatalf("reader's press: %d\n%s", code, body)
		}
		if got := texts.saved(); len(got) != 0 || nextTask(t, app) != "held" {
			t.Fatalf("a reader's press saved %q, or released #41", got)
		}
	}
	srv, app, g, texts, browser := acceptSite(t, "write", text)
	if code, _ := pressAccept(t, browser, srv.URL, "https://evil.example", route.TextKey(text)); code != http.StatusForbidden {
		t.Fatalf("forged press: %d, want 403", code)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/task/%2341", strings.NewReader("text="+route.TextKey(text)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer mp_x")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode < 400 {
		t.Fatalf("press with an access key: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if code, _ := pressAccept(t, plain, srv.URL, srv.URL, route.TextKey(text)); code == http.StatusOK {
		t.Fatalf("signed-out press answered %d", code)
	}
	// The text changed after the page showed it: the new text is shown,
	// never accepted unseen.
	g.set("write", text+"\nAfter: #9")
	code, body := pressAccept(t, browser, srv.URL, srv.URL, route.TextKey(text))
	if code != http.StatusConflict || !strings.Contains(body, "Its text changed since you opened this page") || !strings.Contains(body, "After: #9") || !strings.Contains(body, ">Accept</button>") {
		t.Fatalf("stale press: %d\n%s", code, body)
	}
	// Over htmx only the held part comes back, swapped in place.
	code, body = pressAccept(t, browser, srv.URL, srv.URL, route.TextKey(text), true)
	if strings.Contains(body, "<html") || !strings.HasPrefix(strings.TrimSpace(body), `<section class="mp-section task-action ask" id="held"`) || !strings.Contains(body, "Its text changed since you opened this page") {
		t.Fatalf("stale press over htmx: %d\n%s", code, body)
	}
	if got := texts.saved(); len(got) != 0 {
		t.Fatalf("a refused press saved %q", got)
	}
	if got := nextTask(t, app); got != "held" {
		t.Fatalf("next_task handed out %q, #41 is still held", got)
	}
	for _, e := range app.Events.Recent("acme/app", 50) {
		if e.Kind == events.TaskAccepted {
			t.Fatalf("a refused press recorded %+v", e)
		}
	}
}

// Accept saves the git host's time of the text accepted, and the router
// compares the listed task's time with that one, not with the press (the
// server's clock, here days ahead of the git host's): an outside edit
// right after Accept, whose delivery never came, keeps the task held
// (#5503).
func TestWhyTaskAcceptKeepsTheHostTime(t *testing.T) {
	t.Parallel()
	text := "Do it.\nPaths: a/**, b/**"
	srv, app, g, texts, browser := acceptSite(t, "write", text)
	if code, body := pressAccept(t, browser, srv.URL, srv.URL, route.TextKey(text)); code != http.StatusOK {
		t.Fatalf("accept: %d\n%s", code, body)
	}
	host, _ := time.Parse(time.RFC3339, acceptTextAt)
	texts.mu.Lock()
	row := texts.rows["#41"]
	texts.mu.Unlock()
	if !row.ApprovedHostAt.Equal(host) || row.ApprovedBy != "octo" || !row.ApprovedAt.After(host.Add(time.Hour)) {
		t.Fatalf("saved %+v, want the git host's time %v and the press's", row, host)
	}
	// Someone edits it 30 seconds later by the git host's clock, long
	// before the press by the server's; no delivery comes.
	g.edit(text+"\nPaths: .github/**", host.Add(30*time.Second).Format(time.RFC3339))
	app.Router.Changed("acme/app", route.Change{Tasks: true})
	if got := nextTask(t, app); got != "held" {
		t.Fatalf("next_task handed out %q after an outside edit following Accept", got)
	}
}

// Without the git host's time of the text, Accept saves nothing and the
// task stays held (fail closed, #5503).
func TestWhyTaskAcceptWithoutHostTime(t *testing.T) {
	t.Parallel()
	text := "Do it."
	srv, app, g, texts, browser := acceptSite(t, "write", text)
	g.edit(text, "")
	code, body := pressAccept(t, browser, srv.URL, srv.URL, route.TextKey(text))
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "couldn't read #41") {
		t.Fatalf("press without a time: %d\n%s", code, body)
	}
	if got := texts.saved(); len(got) != 0 || nextTask(t, app) != "held" {
		t.Fatalf("a press without a time saved %q, or released #41", got)
	}
}

// Without sign-in on the server there is no Accept: the line says a
// maintainer re-adds the label, and a press is refused.
func TestWhyTaskAcceptNeedsSignIn(t *testing.T) {
	t.Parallel()
	text := "Do it."
	srv, app, _, texts, browser := acceptSite(t, "write", text)
	app.Auth = nil
	app.UIToken = ""
	// Without a password the pages answer only at localhost.
	local := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	code, body := whyPage(t, browser, local, "/r/acme/app/task/%2341/held")
	if code != http.StatusOK || strings.Contains(body, ">Accept</button>") || !strings.Contains(body, "Accept needs sign-in with GitHub") {
		t.Fatalf("page without sign-in: %d\n%s", code, body)
	}
	if code, _ := pressAccept(t, browser, local, local, route.TextKey(text)); code != http.StatusForbidden || len(texts.saved()) != 0 {
		t.Fatalf("press without sign-in: %d, saved %q", code, texts.saved())
	}
}
