package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

func TestSettingsTierLabels(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `value="agent-strong"`) || !strings.Contains(body, `value="agent-light"`) || !strings.Contains(body, "<code>agent-strong</code> label") {
		t.Fatalf("default tier labels not shown:\n%s", body)
	}
	f := goodForm()
	f.Set("strong_label", "big")
	f.Set("light_label", "small")
	if resp, _ := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if c := app.Settings.Config("acme/app"); c.Tasks.StrongLabel != "big" || c.Tasks.LightLabel != "small" {
		t.Fatalf("saved tier labels: %q, %q", c.Tasks.StrongLabel, c.Tasks.LightLabel)
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, "<code>big</code> label") || !strings.Contains(body, "<code>small</code> label") {
		t.Fatalf("the task-tiers sentence doesn't name the repository's labels:\n%s", body)
	}
	f.Set("light_label", "Big")
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "strong and light labels must differ") {
		t.Fatalf("same labels: %d", resp.StatusCode)
	}
}

// Saving urgent_label on the Settings page makes an issue with that label
// show the "Urgent" tag in Up next.
func TestUrgentLabelShowsInUpNext(t *testing.T) {
	t.Parallel()

	host := fakeHost(t)
	t.Cleanup(host.Close)
	proxy := githubtest.Proxy(host)
	front := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/issues" {
			// The urgent label is read as its own list.
			if r.URL.Query().Get("labels") == "urgent" {
				io.WriteString(w, `[{"number":5,"title":"API","body":"Paths: api/openapi.yaml","author_association":"MEMBER"}]`)
				return
			}
			io.WriteString(w, `[{"number":5,"title":"API","body":"Paths: api/openapi.yaml","author_association":"MEMBER"},{"number":6,"title":"Web","body":"Paths: web/**","author_association":"MEMBER"}]`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	client := &github.Client{BaseURL: front.URL, HTTP: githubtest.HTTP(front)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Settings = &settings.Store{Base: cfg}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, ConfigFor: byName(app.Settings), Now: time.Now}
	srv := serveApp(t, app)
	c := noFollow()

	form := goodForm()
	form.Set("urgent_label", "urgent")
	if resp, body := sendForm(t, c, srv.URL, form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
	code, body := get(t, c, srv.URL+"/r/acme/app/live")
	if code != http.StatusOK || strings.Count(body, `<span class="ui-pill warn">Urgent</span>`) != 1 {
		t.Fatalf("Up next after saving urgent_label: %d, want one Urgent tag\n%s", code, body)
	}
}

// After a failed settings save the Rules tab still shows whether GitHub
// enforces the check.
func TestFailedSaveShowsRequireState(t *testing.T) {
	t.Parallel()

	srv, _, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write" // not an admin: the save is refused
	h.mu.Unlock()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/settings", strings.NewReader(url.Values{"action": {"save"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "It isn&#39;t required yet") && !strings.Contains(string(b), "It isn't required yet") {
		t.Fatalf("failed save: %d, want 403 with the require state:\n%s", resp.StatusCode, b)
	}
}

// The question label: shown only when the repository has its own (empty
// keeps the server's, and its later changes), and saved like the other
// labels; renaming it, clearing it back to the server's, or "Use the
// defaults" while the repository has its own shows "Looser:" first and
// saves nothing until "Use it" sends those exact lines back.
func TestSettingsQuestionLabel(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<select id="question_label" name="question_label" form="rules-form"><option value="" selected>`) {
		t.Fatalf("the server's question label filled in:\n%s", body)
	}
	// Saved without a change (the field as shown): saved at once, no
	// "Looser:", and the server's label isn't stored on the repository.
	f := goodForm()
	f.Set("question_label", "")
	if resp, _ := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save unchanged: %d", resp.StatusCode)
	}
	if st, ok := app.Settings.Get("acme/app"); !ok || st.QuestionLabel != "" {
		t.Fatalf("saved question label %q (saved %v), want empty: the server's", st.QuestionLabel, ok)
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<select id="question_label" name="question_label" form="rules-form"><option value="" selected>`) {
		t.Fatal("the server's question label filled in after a save")
	}
	// A later change on the server reaches the repository.
	settleBackground(t, app)
	app.Settings.Base.Tasks.QuestionLabel = "blocked"
	if got := app.Settings.Config("acme/app").Tasks.QuestionLabel; got != "blocked" {
		t.Fatalf("after the server's label changed: %q, want blocked", got)
	}
	app.Settings.Base.Tasks.QuestionLabel = "needs-answer"

	// Renamed: nothing saved, "Looser:" with "Use it".
	f.Set("question_label", "on-hold")
	resp, body := sendForm(t, c, site.URL, f)
	looser := `Looser: the question label was &#34;needs-answer&#34;, now &#34;on-hold&#34;; issues with the &#34;needs-answer&#34; label would be handed out to agents.`
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, looser) || !strings.Contains(body, ">Use it</button>") || !strings.Contains(body, ">Cancel</a>") {
		t.Fatalf("rename: %d, want the Looser line:\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `<option value="on-hold" selected>on-hold (not on the repository yet)</option>`) {
		t.Fatal("the form lost the typed label")
	}
	if got := app.Settings.Config("acme/app").Tasks.QuestionLabel; got != "needs-answer" {
		t.Fatalf("saved before confirming: %q", got)
	}
	// Confirming other lines (the label changed meanwhile) asks again.
	f.Set("confirm", "Looser: something else")
	if resp, _ := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusOK || app.Settings.Config("acme/app").Tasks.QuestionLabel != "needs-answer" {
		t.Fatalf("stale confirmation saved: %d", resp.StatusCode)
	}
	// "Use it": saved.
	f.Set("confirm", "Looser: the question label was \"needs-answer\", now \"on-hold\"; issues with the \"needs-answer\" label would be handed out to agents.")
	if resp, _ := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed: %d", resp.StatusCode)
	}
	if got := app.Settings.Config("acme/app").Tasks.QuestionLabel; got != "on-hold" {
		t.Fatalf("question label %q, want on-hold", got)
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<option value="on-hold" selected>on-hold (not on the repository yet)</option>`) {
		t.Fatal("saved question label not shown")
	}

	// Cleared: back to the server's, which is looser too.
	f.Del("confirm")
	f.Set("question_label", "")
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusOK || !strings.Contains(body, "was &#34;on-hold&#34;, now &#34;needs-answer&#34;") {
		t.Fatalf("clear: %d\n%s", resp.StatusCode, body)
	}

	// "Use the defaults" with its own label: looser, then reset on "Use it".
	reset := url.Values{"repo": {"acme/app"}, "action": {"reset"}}
	if resp, body := sendForm(t, c, site.URL, reset); resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="action" value="reset" hx-post="/r/acme/app/settings" hx-include="#rules-form" hx-target="#rules-body" hx-swap="outerHTML" hx-sync="this:drop" class="primary" formnovalidate>Use it`) {
		t.Fatalf("reset: %d\n%s", resp.StatusCode, body)
	}
	if got := app.Settings.Config("acme/app").Tasks.QuestionLabel; got != "on-hold" {
		t.Fatalf("reset before confirming: %q", got)
	}
	reset.Set("confirm", "Looser: the question label was \"on-hold\", now \"needs-answer\"; issues with the \"on-hold\" label would be handed out to agents.")
	if resp, _ := sendForm(t, c, site.URL, reset); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed reset: %d", resp.StatusCode)
	}
	if got := app.Settings.Config("acme/app").Tasks.QuestionLabel; got != "needs-answer" {
		t.Fatalf("after reset: %q", got)
	}

	// Checks: named like another label is refused, with nothing to confirm.
	f = goodForm()
	f.Set("question_label", "Ready") // goodForm's task label
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "question label must differ") || strings.Contains(body, "Looser:") {
		t.Fatalf("same as the task label: %d\n%s", resp.StatusCode, body)
	}

	// A new label holding a character the save refuses (an invisible
	// filler, a line separator) is refused at once, with nothing to
	// confirm first (#1992): on this form and on the Merging page's Save.
	for name, label := range map[string]string{"filler": "on\u3164hold", "line separator": "on\u2028hold"} {
		f = goodForm()
		f.Set("question_label", label)
		if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "The question label has an invisible") || strings.Contains(body, "Looser:") {
			t.Fatalf("%s: %d, want refused without a Looser line:\n%s", name, resp.StatusCode, body)
		}
		all := openRules(t, c, site.URL)
		all.Set("question_label", label)
		if resp, body := sendForm(t, c, site.URL, all); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "The question label has an invisible") || strings.Contains(body, "Looser:") {
			t.Fatalf("%s on the Merging page: %d, want refused without a Looser line:\n%s", name, resp.StatusCode, body)
		}
		if got := app.Settings.Config("acme/app").Tasks.QuestionLabel; got != "needs-answer" {
			t.Fatalf("%s: saved %q", name, got)
		}
	}
}

// The Rules page reads the repository's labels once, not on every view.
func TestSettingsLabelsCached(t *testing.T) {
	t.Parallel()

	host := fakeHost(t)
	t.Cleanup(host.Close)
	var reads atomic.Int64
	counting := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/labels" {
			reads.Add(1)
		}
		githubtest.Proxy(host).ServeHTTP(w, r)
	}))
	t.Cleanup(counting.Close)
	site, app := settingsSite(t)
	app.GitHub = &github.Client{BaseURL: counting.URL, HTTP: githubtest.HTTP(counting)}
	c := noFollow()
	for i := 0; i < 3; i++ {
		if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `<option value="security">`) {
			t.Fatalf("view %d: labels not listed:\n%s", i+1, body)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("labels read %d times for 3 views, want 1", n)
	}
}

// countingLabels proxies the fake git host and counts the reads of the
// repository's labels. empty makes the repository have no labels.
func countingLabels(t *testing.T, empty bool) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	host := fakeHost(t)
	t.Cleanup(host.Close)
	var reads atomic.Int64
	front := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/labels" {
			reads.Add(1)
			if empty {
				io.WriteString(w, `[]`)
				return
			}
		}
		githubtest.Proxy(host).ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return front, &reads
}

// A repository with no labels is read as loaded: the page shows no
// "couldn't read" note, and the read is cached like any other.
func TestSettingsRepoWithNoLabels(t *testing.T) {
	t.Parallel()

	front, reads := countingLabels(t, true)
	site, app := settingsSite(t)
	app.GitHub = &github.Client{BaseURL: front.URL, HTTP: githubtest.HTTP(front)}
	c := noFollow()
	for i := 0; i < 2; i++ {
		if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); strings.Contains(body, "couldn't read this repository's labels") {
			t.Fatalf("view %d: a repository with no labels shows the read error:\n%s", i+1, body)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("labels read %d times for 2 views, want 1", n)
	}
}

// Two Servers don't share a label cache: each one reads the labels once.
func TestSettingsServersKeepSeparateLabelCaches(t *testing.T) {
	t.Parallel()

	frontA, readsA := countingLabels(t, false)
	frontB, readsB := countingLabels(t, false)
	siteA, appA := settingsSite(t)
	siteB, appB := settingsSite(t)
	appA.GitHub = &github.Client{BaseURL: frontA.URL, HTTP: githubtest.HTTP(frontA)}
	appB.GitHub = &github.Client{BaseURL: frontB.URL, HTTP: githubtest.HTTP(frontB)}
	c := noFollow()
	if _, body := get(t, c, siteA.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `<option value="security">`) {
		t.Fatalf("server A: labels not listed:\n%s", body)
	}
	if _, body := get(t, c, siteB.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `<option value="security">`) {
		t.Fatalf("server B: labels not listed:\n%s", body)
	}
	if a, b := readsA.Load(), readsB.Load(); a != 1 || b != 1 {
		t.Fatalf("labels read %d times on server A and %d on server B, want 1 each", a, b)
	}
}
