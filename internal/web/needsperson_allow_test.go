package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

func TestHeldTasksWaitForYou(t *testing.T) {
	t.Parallel()

	srv, _, c, _ := heldSite(t, "write")
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	waiting, _, _ := strings.Cut(body[strings.Index(body, `id="waiting"`):], "</section>")
	for _, want := range []string{
		`<h2 id="waiting-title" class="sr-only">Needs you</h2>`,
		`2 tasks wait for you to allow`,
		`#50 “CI tweak”`, "It reaches .github/workflows/ci.yml",
		`#51 “No paths”`, heldWhyNoPaths,
		`#52 “Odd paths”`, heldWhyFix, `Correct it on GitHub ↗`,
		`<input type="hidden" name="task" value="#50"><input type="hidden" name="task" value="#51"><button type="submit" class="primary">Allow all</button>`,
	} {
		if !strings.Contains(waiting, want) {
			t.Errorf("Needs you lacks %q:\n%s", want, waiting)
		}
	}
	// One filled button for the one item (#3136).
	if n := primaryButtons(body); n != 1 || strings.Count(waiting, "<form") != 1 {
		t.Errorf("%d filled buttons, %d forms, want one of each:\n%s", n, strings.Count(waiting, "<form"), waiting)
	}
	for _, not := range []string{`value="#52"`, `value="#53"`, "#53</a>", allowNeedsWrite, allowNeedsSignIn} {
		if strings.Contains(waiting, not) {
			t.Errorf("Needs you has %q:\n%s", not, waiting)
		}
	}
}

// Allow all releases every held task of the post, one allow each, saved
// as Allow saves it; a task no longer held is passed over (#4696).
func TestAllowAllReleasesEveryTask(t *testing.T) {
	t.Parallel()

	srv, app, c, book := heldSite(t, "write")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/tasks/allow", strings.NewReader(url.Values{"task": {"#50", "#51", "#52", "#99"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("allow all: %d", resp.StatusCode)
	}
	got := book.saved()
	if len(got) != 2 || got["#50"] == "" || got["#51"] == "" || got["#52"] != "" {
		t.Fatalf("saved %v, want #50 and #51 only", got)
	}
	for _, ref := range []string{"#50", "#51"} {
		if w := waitsFor(t, app, ref); w == route.NeedsPersonWaits || w == "-" {
			t.Errorf("%s after Allow all: %q, want handed out", ref, w)
		}
	}
}

// A held task whose pull request is open already still shows with Allow,
// and the press releases it (#978): claim_task refuses its files until
// then. One whose pull request asks for the same Allow shows once.
func TestHeldTaskWithOpenPullCanBeAllowed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		files string
		item  bool // on the item of held tasks, rather than the pull request's
	}{
		"its pull request leaves those files out": {`[{"filename":"web/app.ts"}]`, true},
		"its pull request changes them":           {`[{"filename":".github/workflows/ci.yml"}]`, false},
	} {
		h := &prHost{files: c.files, ci: "success", reviews: `[]`, comments: `[]`, perm: "write",
			statuses: `{"state":"pending","total_count":0}`, body: "Fixes #50", changed: 1,
			headRepo: `{"full_name":"acme/app"}`, baseRepo: `{"full_name":"acme/app"}`}
		srv, app, browser, book := taskSiteOn(t, h, "write", heldIssues, config.IdeasDecide)
		if w := waitsFor(t, app, "#50"); w != "-" {
			t.Fatalf("%s: #50 is in the queue: %q", name, w)
		}
		if _, err := app.decideMerge(context.Background(), "acme/app", 42); err != nil {
			t.Fatal(err)
		}
		_, body := get(t, browser, srv.URL+"/r/acme/app/live")
		body = html.UnescapeString(body)
		if on := strings.Contains(body, `#50 “CI tweak”`); on != c.item {
			t.Errorf("%s: on the held tasks' item %v, want %v:\n%s", name, on, c.item, body)
		}
		if n := strings.Count(body, `name="task" value="#50"`); n != 1 {
			t.Errorf("%s: %d ways to allow #50, want 1", name, n)
		}
		if !c.item {
			continue
		}
		if code, msg := pressAllow(t, browser, srv, srv.URL, "#50"); code != http.StatusSeeOther || book.saved()["#50"] == "" {
			t.Fatalf("allow: %d %q, saved %v", code, msg, book.saved())
		}
		app.forgetLive()
		if _, body := get(t, browser, srv.URL+"/r/acme/app/live"); strings.Contains(html.UnescapeString(body), `#50 “CI tweak”`) {
			t.Error("still asked for after the allow")
		}
	}
}

// Without write access the rows show without the button, saying who can.
func TestHeldTasksWithoutWriteAccess(t *testing.T) {
	t.Parallel()

	srv, _, c, book := heldSite(t, "read")
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	if !strings.Contains(body, "It reaches .github/workflows/ci.yml") || !strings.Contains(body, allowNeedsWrite) || strings.Contains(body, `action="/r/acme/app/tasks/allow"`) {
		t.Fatalf("read access: rows without a button and who can allow expected:\n%s", body)
	}
	if code, msg := pressAllow(t, c, srv, srv.URL, "#50"); code != http.StatusForbidden || !strings.Contains(msg, "Only people with write access to acme/app can change this task") {
		t.Fatalf("read access allowed: %d %q", code, msg)
	}
	if got := book.saved(); len(got) != 0 {
		t.Fatalf("refused allow saved: %v", got)
	}
}

// Allow saves the Paths line Mergepace read, with who pressed it, and the
// task is no longer held: the next next_task hands it out.
func TestAllowReleasesTheTask(t *testing.T) {
	t.Parallel()

	srv, app, c, book := heldSite(t, "write")
	if w := waitsFor(t, app, "#50"); w != route.NeedsPersonWaits {
		t.Fatalf("#50 before: %q", w)
	}
	code, msg := pressAllow(t, c, srv, srv.URL, "#50")
	if code != http.StatusSeeOther {
		t.Fatalf("allow: %d %q", code, msg)
	}
	want := route.PathsKey([]string{".github/workflows/ci.yml"}) + " by octo"
	if got := book.saved(); len(got) != 1 || got["#50"] != want {
		t.Fatalf("saved %v, want #50: %s", got, want)
	}
	if w := waitsFor(t, app, "#50"); w == route.NeedsPersonWaits || w == "-" {
		t.Fatalf("#50 after the allow: %q, want handed out", w)
	}
	if w := waitsFor(t, app, "#51"); w != route.NeedsPersonWaits {
		t.Fatalf("#51 changed with #50's allow: %q", w)
	}
	res, err := app.Router.Next(context.Background(), "acme/app", "octo/b1")
	if err != nil || res.Task == nil || res.Task.Ref != "#50" {
		t.Fatalf("next_task after the allow: %+v %v, want #50", res, err)
	}
}

// Every Allow that can't be checked, isn't for a held task or can't be
// saved is refused, and nothing is saved.
func TestAllowRefusals(t *testing.T) {
	t.Parallel()

	srv, app, c, book := heldSite(t, "write")
	for _, tc := range []struct {
		name, origin, task string
		code               int
		says               string
	}{
		{"cross-site", "https://evil.example", "#50", http.StatusForbidden, ""},
		{"Paths line can't be read", srv.URL, "#52", http.StatusConflict, "allowing it wouldn't release it"},
		{"not held", srv.URL, "#53", http.StatusConflict, "isn't waiting to be allowed"},
		{"no such task", srv.URL, "#99", http.StatusConflict, "isn't waiting to be allowed"},
		{"no task", srv.URL, "", http.StatusConflict, "isn't waiting to be allowed"},
	} {
		code, msg := pressAllow(t, c, srv, tc.origin, tc.task)
		if code != tc.code || !strings.Contains(msg, tc.says) {
			t.Errorf("%s: %d %q, want %d %q", tc.name, code, msg, tc.code, tc.says)
		}
	}
	// A key, not a person.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/tasks/allow", strings.NewReader("task=%2350"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Authorization", "Bearer tok")
	if resp, err := c.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("with a key: %v %v", resp, err)
	}
	// The save fails.
	book.mu.Lock()
	book.err = errors.New("db down")
	book.mu.Unlock()
	if code, msg := pressAllow(t, c, srv, srv.URL, "#50"); code != http.StatusServiceUnavailable || !strings.Contains(msg, "stays held") {
		t.Errorf("save fails: %d %q", code, msg)
	}
	// No database at all: the page says so instead of the button.
	app.AllowTask = nil
	if code, msg := pressAllow(t, c, srv, srv.URL, "#50"); code != http.StatusServiceUnavailable || !strings.Contains(msg, "no database") {
		t.Errorf("no database: %d %q", code, msg)
	}
	if _, body := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(body, allowForm) || !strings.Contains(html.UnescapeString(body), allowNoDatabase) {
		t.Errorf("no database: the page shows a button or doesn't say why not:\n%s", body)
	}
	if got := book.saved(); len(got) != 0 {
		t.Fatalf("refused allows saved: %v", got)
	}
	if w := waitsFor(t, app, "#50"); w != route.NeedsPersonWaits {
		t.Fatalf("#50 after refusals: %q", w)
	}
}

// GitHub can't say whether the person has write access: refused, never
// allowed from an older answer.
func TestAllowAccessOutage(t *testing.T) {
	t.Parallel()

	srv, _, c, book := heldSite(t, "outage")
	if code, msg := pressAllow(t, c, srv, srv.URL, "#50"); code != http.StatusServiceUnavailable || !strings.Contains(msg, "check your access with GitHub") {
		t.Fatalf("outage: %d %q", code, msg)
	}
	if got := book.saved(); len(got) != 0 {
		t.Fatalf("allow saved during an outage: %v", got)
	}
}

// Without sign-in with GitHub no one can allow: the page says so, and the
// form is refused.
func TestAllowNeedsSignIn(t *testing.T) {
	t.Parallel()

	app := overviewServer(t)
	book := &allowBook{keys: map[string]string{}, by: map[string]string{}}
	app.AllowTask = book.allow
	req := httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil)
	if may, note := app.allowShown(context.Background(), req, "acme/app"); may || note != allowNeedsSignIn {
		t.Fatalf("without sign-in: %v %q", may, note)
	}
	srv := serveApp(t, app)
	if code, msg := pressAllow(t, srv.Client(), srv, srv.URL, "#50"); code != http.StatusForbidden || !strings.Contains(msg, "Changing this task needs sign-in with GitHub") {
		t.Fatalf("without sign-in: %d %q", code, msg)
	}
	if got := book.saved(); len(got) != 0 {
		t.Fatalf("saved without sign-in: %v", got)
	}
}

func TestHeldRows(t *testing.T) {
	t.Parallel()

	q := []route.Queued{
		{Task: route.Task{Ref: "#1", Number: 1, Title: "a", Paths: []string{".mergepace.yml"}}, WaitsFor: route.NeedsPersonWaits},
		{Task: route.Task{Ref: "#2", Number: 2, Title: "b"}, WaitsFor: route.NeedsPersonWaits},
		{Task: route.Task{Ref: "#3", Number: 3, Title: "c", Paths: []string{"x"}}, WaitsFor: route.NeedsFixWaits},
		{Task: route.Task{Ref: "#4", Number: 4, Paths: []string{"y.go"}}, WaitsFor: "PR #9"},
		{Task: route.Task{Ref: "#5", Number: 5, Paths: []string{"z.go"}}},
		{Task: route.Task{Ref: "LIN-7", Title: "d", URL: "https://tracker.example/LIN-7"}, WaitsFor: route.NeedsPersonWaits},
	}
	got := heldRows(changeLinks{Web: "https://github.com"}, "acme/app", q)
	want := []heldRow{
		{Ref: "#1", Title: "a", Link: "https://github.com/acme/app/issues/1", Why: heldWhyFiles},
		{Ref: "#2", Title: "b", Link: "https://github.com/acme/app/issues/2", Why: heldWhyNoPaths},
		{Ref: "#3", Title: "c", Link: "https://github.com/acme/app/issues/3", Why: heldWhyFix, Fix: true},
		{Ref: "LIN-7", Title: "d", Link: "https://tracker.example/LIN-7", Why: heldWhyNoPaths},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("row %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// With script (#2983): Allow answers with the live cards only: the task is
// no longer waiting in them, or the problem is said above them (200,
// nothing saved). Without script it redirects (TestAllowReleasesTheTask).
func TestAllowAnswersTheLiveCards(t *testing.T) {
	t.Parallel()

	srv, _, c, book := heldSite(t, "write")
	allow := func(task string) string {
		t.Helper()
		code, hdr, body := postHX(t, c, srv.URL, "/r/acme/app/tasks/allow", url.Values{"task": {task}})
		if code != http.StatusOK || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("answer %d, Cache-Control %q:\n%s", code, hdr.Get("Cache-Control"), body)
		}
		if strings.Contains(body, "<html") || strings.Contains(body, `class="tabs"`) || !strings.Contains(body, `id="waiting-title"`) {
			t.Fatalf("not the live cards alone:\n%s", body)
		}
		return body
	}
	body := allow("#99")
	if !strings.Contains(body, "That task isn&#39;t waiting to be allowed any more") || !strings.Contains(body, `class="error card error-card"`) || len(book.saved()) != 0 {
		t.Fatalf("a task that isn't held:\n%s", body)
	}
	if !strings.Contains(body, `name="task" value="#50"`) {
		t.Fatalf("#50's Allow gone after a refusal:\n%s", body)
	}
	body = allow("#50")
	if strings.Contains(body, `name="task" value="#50"`) || strings.Contains(body, "error-card") || len(book.saved()) != 1 {
		t.Fatalf("#50 still waiting after Allow, or a problem shown:\n%s", body)
	}
	if !strings.Contains(body, `name="task" value="#51"`) {
		t.Fatalf("#51's Allow gone with #50's:\n%s", body)
	}
}

// The in-place answer (htmx) to an Allow for a task that isn't held any more
// has no "Reload" sentence, as it already shows the cards as they are; the
// answer without script keeps it (#3455).
func TestAllowNotHeldAnswerWording(t *testing.T) {
	t.Parallel()

	srv, _, c, _ := heldSite(t, "write")
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app/tasks/allow", url.Values{"task": {"#53"}})
	body = html.UnescapeString(body)
	if code != http.StatusOK || !strings.Contains(body, "isn't waiting to be allowed any more.") || strings.Contains(body, "Reload") {
		t.Fatalf("in-place answer %d:\n%s", code, body)
	}
	if _, msg := pressAllow(t, c, srv, srv.URL, "#53"); !strings.Contains(msg, "Reload Today to see what still waits.") {
		t.Fatalf("no-script answer lost its wording: %q", msg)
	}
}

// The Agents seen here card stays open after Accept when it was open (the
// page sends seen_open then), and stays closed when it was closed (#3455).
func TestAcceptKeepsAgentsSeenOpen(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"builder-x", "builder-y"} {
		if _, err := app.SeenAgents.Note(context.Background(), "acme/app", agents.Sighting{Name: n}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		agent string
		v     url.Values
		open  bool
	}{
		{"builder-x", url.Values{"seen_open": {"1"}}, true},
		{"builder-y", url.Values{}, false},
	} {
		tc.v.Set("agent", tc.agent)
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app/agents/accept", tc.v)
		if code != http.StatusOK || !strings.Contains(body, `id="agents-seen"`) {
			t.Fatalf("%s: %d\n%s", tc.agent, code, body)
		}
		if got := strings.Contains(body, `id="agents-seen" open`); got != tc.open {
			t.Fatalf("%s: card open = %v, want %v\n%s", tc.agent, got, tc.open, body)
		}
	}
}

// A full budget that only tells people shows one line in Waiting for you;
// a full one that holds, one that isn't full and one that is no longer full
// (a new window) show none, and nothing is read when no budget only tells.

func TestHandOutAgainNotShownWithoutSignIn(t *testing.T) {
	t.Parallel()

	app := overviewServer(t)
	d := liveData{Repo: "acme/app", Stuck: stuckLines(changeLinks{}, "acme/app", []stuck.Item{{Kind: stuck.Held, Why: dispatch.ReviewRoundsWhy("#40", 3, 812)}})}
	app.liveForViewer(context.Background(), httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil), &d)
	if d.CanHandOut {
		t.Fatal("hand it out again offered without sign-in")
	}
}

// repo_status's held lines name the file behind each hold (#4696).
func TestHeldTaskLinesNameTheFile(t *testing.T) {
	t.Parallel()
	got := heldTaskLines([]heldRow{
		{Ref: "#50", Why: heldWhyFiles, File: "docs/AGENTS.md"},
		{Ref: "#51", Why: heldWhyNoPaths},
		{Ref: "#52", Fix: true},
	})
	if len(got) != 3 || !strings.Contains(got[0], "#50") || !strings.Contains(got[0], "it reaches docs/AGENTS.md") ||
		!strings.Contains(got[1], "it has no Paths line") || !strings.Contains(got[2], "can't be read") {
		t.Fatalf("held lines: %q", got)
	}
}

// giveBackBook is route.GiveBackStore in memory: the claims given back
// per task, as the database keeps them. err, when set, fails every call.

// deepHeldIssues has more free tasks than route.MaxQueue ahead of the one
// held for a person (#356): the held one is #90, the free ones #60 on.
func deepHeldIssues() string {
	var parts []string
	for i := 0; i < route.MaxQueue+5; i++ {
		parts = append(parts, fmt.Sprintf(`{"number":%d,"title":"Free %d","body":"Paths: web/f%d.ts","author_association":"MEMBER"}`, 60+i, i, i))
	}
	parts = append(parts, `{"number":90,"title":"CI tweak","body":"Paths: .github/workflows/ci.yml","author_association":"MEMBER"}`)
	return "[" + strings.Join(parts, ",") + "]"
}

// A held task past the first route.MaxQueue free ones is shown under
// Needs you, Allow releases it (also by POST /tasks/allow), and its task
// page offers Allow (#356).
func TestHeldTaskPastTheQueueCutCanBeAllowed(t *testing.T) {
	t.Parallel()

	srv, app, c, book := taskSite(t, "write", deepHeldIssues(), config.IdeasDecide)
	q, err := app.Router.Queue(t.Context(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	at := -1
	for i, task := range q.Tasks {
		if task.Ref == "#90" {
			at = i
		}
	}
	if at < route.MaxQueue {
		t.Fatalf("#90 is at %d of %d, want it past the first %d", at, len(q.Tasks), route.MaxQueue)
	}
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	if !strings.Contains(body, `<h2 id="waiting-title" class="sr-only">Needs you</h2>`) || !strings.Contains(body, `value="#90"`) {
		t.Fatalf("Needs you lacks #90's Allow:\n%s", body)
	}
	_, page := get(t, c, srv.URL+"/r/acme/app/task/%2390")
	page = html.UnescapeString(page)
	if strings.Contains(page, taskNoNews) || !strings.Contains(page, `value="#90"`) {
		t.Fatalf("task page lacks Allow:\n%s", page)
	}
	if code, msg := pressAllow(t, c, srv, srv.URL, "#90"); code != http.StatusSeeOther {
		t.Fatalf("allow: %d %q", code, msg)
	}
	if got := book.saved(); len(got) != 1 || got["#90"] == "" {
		t.Fatalf("saved %v, want #90", got)
	}
}
