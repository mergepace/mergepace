package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// principleSecret is an added line's text the checks match: it must never
// show in a check, a log or a saved row.
const principleSecret = "LINE-TEXT-NEVER-KEPT"

// principleFiles is #42's files answer: web/app.go adds two lines, one
// with net/http and one with the secret-looking text.
var principleFiles = `[{"filename":"web/app.go","status":"modified","additions":2,"deletions":0,"changes":2,` +
	`"patch":"@@ -1 +1,3 @@\n a\n+import \"net/http\"\n+SECRET-` + principleSecret + `"}]`

// memPrinciples is an in-memory PrincipleResultStore and
// PrincipleReviewStore that counts saves.
type memPrinciples struct {
	mu    sync.Mutex
	rows  map[string]principleRow
	saves int
	// reviews and reviewSaves are the reviewer answers kept (#5528).
	reviews     map[string]principleRow
	reviewSaves int
}

func (m *memPrinciples) SavePrincipleReviewAnswers(_ context.Context, repo string, pr int, head, version string, answers []store.PrincipleResult, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reviews == nil {
		m.reviews = map[string]principleRow{}
	}
	m.reviews[m.key(repo, pr, head)] = principleRow{version, append([]store.PrincipleResult(nil), answers...)}
	m.reviewSaves++
	return nil
}

func (m *memPrinciples) PrincipleReviewAnswers(_ context.Context, repo string, pr int, head string) (string, []store.PrincipleResult, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.reviews[m.key(repo, pr, head)]
	return r.version, r.results, ok, nil
}

func (m *memPrinciples) reviewed(repo string, pr int, head string) (principleRow, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reviews[m.key(repo, pr, head)], m.reviewSaves
}

type principleRow struct {
	version string
	results []store.PrincipleResult
}

func (m *memPrinciples) key(repo string, pr int, head string) string {
	return strings.ToLower(repo) + "#" + itoa(pr) + "@" + head
}

func (m *memPrinciples) SavePrincipleResults(_ context.Context, repo string, pr int, head, version string, results []store.PrincipleResult, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]principleRow{}
	}
	m.rows[m.key(repo, pr, head)] = principleRow{version, append([]store.PrincipleResult(nil), results...)}
	m.saves++
	return nil
}

func (m *memPrinciples) PrincipleResults(_ context.Context, repo string, pr int, head string) (string, []store.PrincipleResult, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[m.key(repo, pr, head)]
	return r.version, r.results, ok, nil
}

func (m *memPrinciples) dump() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, _ := json.Marshal(m.rows)
	var all []store.PrincipleResult
	for _, r := range m.rows {
		all = append(all, r.results...)
	}
	b2, _ := json.Marshal(all)
	return string(b) + string(b2)
}

// principleSite is checkSite whose GitHub records each check run's summary
// (summaries) and counts the reads of #42's files list, with the given
// repository principles, the saved results in db and logs in logs.
func principleSite(t *testing.T, blocks []agentrules.Block) (app *Server, h *prHost, db *memPrinciples, summaries func() []string, logs *bytes.Buffer) {
	t.Helper()
	_, app, h = mergeSite(t)
	app.App = ghapp.New(99, testAppKey(t), "http://unused.invalid")
	logs = &bytes.Buffer{}
	var logMu sync.Mutex
	app.Log = slog.New(slog.NewTextHandler(lockedWriter{&logMu, logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.files = principleFiles
	var mu sync.Mutex
	var sums []string
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/app/commits/abc123/check-runs" && r.URL.Query().Get("check_name") != "":
			io.WriteString(w, `{"check_runs":[]}`)
			return
		case r.URL.Path == "/repos/acme/app/check-runs" || r.URL.Path == "/repos/acme/app/check-runs/77":
			body, _ := io.ReadAll(r.Body)
			var run struct {
				Output struct{ Summary string }
			}
			json.Unmarshal(body, &run)
			mu.Lock()
			sums = append(sums, run.Output.Summary)
			mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		h.serve(w, r)
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
	app.GitHub.HTTP = githubtest.HTTP(gh)
	db = &memPrinciples{}
	app.KeepPrincipleResults(db)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules = blocks }); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	return app, h, db, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sums...)
	}, logs
}

func rulePrinciple(id, title, when string, c principles.Check) agentrules.Block {
	return agentrules.Block{Title: title, Text: "Say what it means.",
		Principle: agentrules.Principle{ID: id, CheckedBy: agentrules.ByRule, WhenFails: when, Check: &c}}
}

// principleBlocks: a passing one, a Warn that fails, a Block merge that
// fails, a Warn regular expression that fails, an Advise one and a
// reviewer-checked one (neither listed).
func principleBlocks() []agentrules.Block {
	return []agentrules.Block{
		rulePrinciple("p1", "Docs stay put", agentrules.Warn, principles.Check{Kind: principles.Touches, Paths: []string{"docs/**"}}),
		rulePrinciple("p2", "Small pull requests", agentrules.Warn, principles.Check{Kind: principles.MaxLines, Max: 1}),
		rulePrinciple("p3", "Outside calls through internal/integration", agentrules.BlockMerge, principles.Check{Kind: principles.AddsPattern, Pattern: "net/http"}),
		rulePrinciple("p4", "No secrets", agentrules.Warn, principles.Check{Kind: principles.AddsPattern, Pattern: "SECRET-[A-Z-]+", Regexp: true}),
		rulePrinciple("p5", "Only advice", agentrules.Advise, principles.Check{Kind: principles.MaxFiles, Max: 1}),
		{Title: "Clean code", Text: "Clear names.", Principle: agentrules.Principle{ID: "p6", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge}},
		{Title: "Docs with integrations", Text: "Docs too.", Principle: agentrules.Principle{ID: "p7", CheckedBy: agentrules.ByRule, WhenFails: agentrules.BlockMerge,
			Check: &principles.Check{Kind: principles.CodeWithoutDocs, Paths: []string{"docs/**"}}, AppliesTo: []string{"internal/integration/**"}}},
	}
}

func run42(t *testing.T, app *Server) {
	t.Helper()
	q := app.queue()
	q.mu.Lock()
	q.force.Put(checkKey("acme/app", 42), true)
	q.mu.Unlock()
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("not posted (wait %v)", wait)
	}
}

func lastOf(t *testing.T, list []string) string {
	t.Helper()
	if len(list) == 0 {
		t.Fatal("nothing posted")
	}
	return list[len(list)-1]
}

// A pass, a Warn and a Block merge each get their line; the failing Block
// merge makes the check a failure. Advise principles aren't listed, a
// reviewer-checked one waits for review, and the matched text shows nowhere: not in the check, a
// log or a saved row.
func TestPrinciplesOnTheCheck(t *testing.T) {
	t.Parallel()
	app, h, db, sums, logs := principleSite(t, principleBlocks())
	run42(t, app)
	if got := lastOf(t, posted(h)); got != "POST completed failure Blocked: fails “Outside calls through internal/integration”" {
		t.Fatalf("posted %q", got)
	}
	sum := lastOf(t, sums())
	for _, want := range []string{
		"**Principles:**\n- ✓ Docs stay put\n",
		"- ⚠ Small pull requests: 2 lines (most 1)",
		"- ✗ Outside calls through internal/integration: `net/http` added in web/app.go:2",
		"- ⚠ No secrets: Added in web/app.go:3",
		"- … Clean code: waiting for review",
		"- ✓ Docs with integrations: not touched",
	} {
		if !strings.Contains(sum, want) {
			t.Errorf("summary misses %q:\n%s", want, sum)
		}
	}
	if strings.Contains(sum, "Only advice") {
		t.Errorf("an Advise principle is listed:\n%s", sum)
	}
	for what, text := range map[string]string{"check": sum, "logs": logs.String(), "saved rows": db.dump()} {
		if strings.Contains(text, principleSecret) {
			t.Errorf("the %s hold the matched text", what)
		}
	}
	if db.saves != 1 {
		t.Fatalf("saves %d, want 1", db.saves)
	}
	// Mergepace doesn't keep a decision that lets it merge.
	if ans, _, ok := app.keptDecision("acme/app", 42); !ok || ans.Allowed {
		t.Fatalf("kept decision allows merging: %+v %v", ans.Allowed, ok)
	}
}

// With a public address the principle lines go in the fold, before the
// links to the pull request's page and the rules, which stay last.
func TestPrinciplesKeepTheLinksLast(t *testing.T) {
	t.Parallel()
	app, _, _, sums, _ := principleSite(t, principleBlocks())
	withPublicURL(t, app)
	run42(t, app)
	sum := lastOf(t, sums())
	why := " · [See the rules](https://merge.example/r/acme/app/merging)"
	if !strings.HasSuffix(sum, why) || !strings.Contains(sum, "](https://merge.example/r/acme/app/pr/42)") {
		t.Fatalf("summary doesn't end with the links:\n%s", sum)
	}
	if i := strings.Index(sum, "**Principles:**"); i < 0 || i > strings.Index(sum, "</details>") || i < strings.Index(sum, "<details>") {
		t.Fatalf("principles aren't before the links:\n%s", sum)
	}
	if strings.Count(sum, "[See the rules](") != 1 {
		t.Fatalf("links repeated:\n%s", sum)
	}
}

// Warn never changes the check: a failing Warn principle leaves the rules'
// own verdict, and only adds its line.
func TestPrincipleWarnKeepsTheVerdict(t *testing.T) {
	t.Parallel()
	app, h, _, sums, _ := principleSite(t, principleBlocks()[:2])
	run42(t, app)
	if got := lastOf(t, posted(h)); got != "POST in_progress  Needs a person: start a reviewer" {
		t.Fatalf("posted %q", got)
	}
	if sum := lastOf(t, sums()); !strings.Contains(sum, "- ⚠ Small pull requests: 2 lines (most 1)") {
		t.Fatalf("summary:\n%s", sum)
	}
}

// A principle on the task's files finds the task as the merge rules do: an
// agent's pull request is one by its claim, on any branch, and the task is
// one of any source.
func TestPrincipleOutsidePathsByClaim(t *testing.T) {
	t.Parallel()
	for task, ref := range map[string]string{"#12": "fix/12-app", "LIN-482": "LIN-482"} {
		app, h, _, sums, _ := principleSite(t, []agentrules.Block{
			rulePrinciple("p1", "Stay in the task's files", agentrules.Warn, principles.Check{Kind: principles.OutsidePaths})})
		h.mu.Lock()
		h.ref, h.author, h.body = ref, "mallory", "Fixes "+task
		h.mu.Unlock()
		claimed := []events.Event{{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: task, Paths: events.ClaimPaths([]string{"docs/**"})}}
		app.Events.Add(claimed[0])
		app.FirstTaskClaim = savedFirstClaims(claimed, false)
		run42(t, app)
		if sum := lastOf(t, sums()); !strings.Contains(sum, "- ⚠ Stay in the task's files") || !strings.Contains(sum, "web/app.go") {
			t.Errorf("%s on %s:\n%s", task, ref, sum)
		}
	}
}

// Under Watch only the check stays neutral and says what Mergepace would
// do, with the principles' lines.
func TestPrinciplesWatchOnly(t *testing.T) {
	t.Parallel()
	app, h, _, sums, _ := principleSite(t, principleBlocks())
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	run42(t, app)
	if got := lastOf(t, posted(h)); got != "POST completed neutral Watching only: it would wait" {
		t.Fatalf("posted %q", got)
	}
	if sum := lastOf(t, sums()); !strings.Contains(sum, "- ✗ Outside calls through internal/integration: `net/http` added in web/app.go:2") {
		t.Fatalf("summary:\n%s", sum)
	}
}

// Whether the repository is public is read once and kept: two checks with
// organization principles make one GetRepo; a repository webhook (a
// visibility change) makes the next check read it again and see the new
// answer; the title says the rules for agents, not principles, couldn't be
// read.
func TestPrinciplesPublicReadOnce(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	var private atomic.Bool
	private.Store(true)
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app" {
			reads.Add(1)
			fmt.Fprintf(w, `{"full_name":"acme/app","private":%v}`, private.Load())
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(gh.Close)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	rules := []agentrules.Rule{{From: agentrules.From{Level: agentrules.LevelOrganization, Name: "fabrikam"}}}
	ctx := context.Background()
	if app.principlesPublic(ctx, "acme/app", rules) || app.principlesPublic(ctx, "acme/app", rules) {
		t.Fatal("a private repository counted as public")
	}
	if reads.Load() != 1 {
		t.Fatalf("GetRepo called %d times for two checks, want 1", reads.Load())
	}
	private.Store(false)
	body := `{"action":"publicized","repository":{"full_name":"acme/app"}}`
	if code := deliver(t, srv.URL, "repository", body, sign("s3cret", body)); code >= 300 {
		t.Fatalf("delivery got %d", code)
	}
	if !app.principlesPublic(ctx, "acme/app", rules) || reads.Load() != 2 {
		t.Fatalf("the visibility change wasn't seen (reads %d)", reads.Load())
	}
	// Repository principles alone never read it.
	if app.principlesPublic(ctx, "acme/other", []agentrules.Rule{{From: agentrules.From{Level: agentrules.LevelRepository}}}) || reads.Load() != 2 {
		t.Fatal("read the repository without an organization principle")
	}
}

// visibilityDB is a VisibilityStore in memory, shared by server copies
// as the database is; saves counts each save.
type visibilityDB struct {
	mu    sync.Mutex
	rows  map[string]store.RepoVisibility
	saves int
}

func (d *visibilityDB) SaveRepoVisibility(_ context.Context, repo string, private bool, at time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.saves++
	if d.rows == nil {
		d.rows = map[string]store.RepoVisibility{}
	}
	key := strings.ToLower(repo)
	if old, ok := d.rows[key]; !ok || old.At.Before(at) {
		d.rows[key] = store.RepoVisibility{Private: private, At: at}
	}
	return nil
}

func (d *visibilityDB) SavedPrivate(_ context.Context, repos []string) (map[string]store.RepoVisibility, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]store.RepoVisibility{}
	for _, r := range repos {
		if v, ok := d.rows[strings.ToLower(r)]; ok {
			out[strings.ToLower(r)] = v
		}
	}
	return out, nil
}

func (d *visibilityDB) ForgetRepoVisibility(_ context.Context, repos []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range repos {
		delete(d.rows, strings.ToLower(r))
	}
	return nil
}

func (d *visibilityDB) saved(repo string) (store.RepoVisibility, bool, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.rows[repo]
	return v, ok, d.saves
}

// #1756: whether a repository is private is saved from each read, once
// while it doesn't change, and a new server copy counts the same public
// repositories from what was saved; one never learned counts as public. A
// saved "private" opens nothing: the checks still ask the code host, and
// one that can't be read isn't private.
func TestVisibilitySavedForNewCopy(t *testing.T) {
	t.Parallel()
	db := &visibilityDB{}
	newCopy := func() *Server {
		t.Helper()
		gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "down", http.StatusInternalServerError)
		}))
		t.Cleanup(gh.Close)
		app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		app.KeepVisibility(db)
		return app
	}
	repos := []string{"acme/app", "Acme/Site", "acme/new"}
	first := newCopy()
	first.keepRepoFacts("acme/app", true, 5)
	first.keepRepoFacts("acme/app", true, 5) // the same answer: not saved again
	first.keepVisibility("acme/site", false)
	settleBackground(t, first)
	if _, _, saves := db.saved("acme/app"); saves != 2 {
		t.Fatalf("%d saves for two repositories, want 2", saves)
	}
	if n := publicCount(t.Context(), first, repos); n != 2 {
		t.Fatalf("first copy: %d public, want 2 (acme/site, and acme/new never learned)", n)
	}

	second := newCopy()
	if n := publicCount(t.Context(), second, repos); n != 2 {
		t.Fatalf("new copy: %d public, want 2 as before", n)
	}
	// Saved for pages only: the checks know nothing of it and ask.
	if _, ok := second.knownPrivate("acme/app"); ok {
		t.Fatal("a saved answer was used as a kept one")
	}
	if isPrivate(t.Context(), second, "acme/app") {
		t.Fatal("a saved private answer counted for a check the code host couldn't answer")
	}

	// Changed: saved at once, and the newer answer wins on both copies.
	first.keepRepoFacts("acme/app", false, 5)
	settleBackground(t, first)
	if v, _, _ := db.saved("acme/app"); v.Private {
		t.Fatal("the changed answer wasn't saved")
	}
	for name, s := range map[string]*Server{"first": first, "second": second} {
		if n := publicCount(t.Context(), s, repos); n != 3 {
			t.Fatalf("%s copy after the change: %d public, want 3", name, n)
		}
	}
}

// #1756: a repository webhook's visibility is saved (the checks still read
// it again), and a repository deleted, or the app removed from it, loses
// its saved answer.
func TestVisibilityWebhookSavesAndForgets(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	app.WebhookSecret = "s3cret"
	app.Launch.Store = newOrgReposDB(5, "acme/zero", "acme/one")
	db := &visibilityDB{}
	app.KeepVisibility(db)
	deliverOK := func(event, body string) {
		t.Helper()
		if code := deliver(t, srv.URL, event, body, sign("s3cret", body)); code >= 300 {
			t.Fatalf("%s delivery got %d", event, code)
		}
		settleBackground(t, app)
	}
	for _, repo := range []string{"acme/zero", "acme/one"} {
		deliverOK("repository", `{"action":"privatized","repository":{"full_name":"`+repo+`","private":true}}`)
		if v, ok, _ := db.saved(repo); !ok || !v.Private {
			t.Fatalf("%s: the webhook's answer wasn't saved: %+v %v", repo, v, ok)
		}
	}
	if _, ok := app.knownPrivate("acme/zero"); ok {
		t.Fatal("a webhook's answer was kept for the checks")
	}
	deliverOK("repository", `{"action":"publicized","repository":{"full_name":"acme/zero","private":false}}`)
	if v, _, _ := db.saved("acme/zero"); v.Private {
		t.Fatal("the newer answer didn't replace the older one")
	}
	// A delivery that doesn't say it changes nothing.
	deliverOK("repository", `{"action":"edited","repository":{"full_name":"acme/zero"}}`)
	if v, ok, _ := db.saved("acme/zero"); !ok || v.Private {
		t.Fatalf("a delivery without the visibility changed it: %+v %v", v, ok)
	}

	deliverOK("repository", `{"action":"deleted","repository":{"full_name":"acme/one","private":true}}`)
	if v, ok, _ := db.saved("acme/one"); ok {
		t.Fatalf("a deleted repository's answer is still saved: %+v", v)
	}
	deliverOK("installation_repositories", `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/zero"}]}`)
	if v, ok, _ := db.saved("acme/zero"); ok {
		t.Fatalf("a removed repository's answer is still saved: %+v", v)
	}
}
