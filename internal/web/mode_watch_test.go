package web

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// Watch only: Mergepace merges nothing, its check is neutral and says what
// it would do, and "Would have merged" is recorded once.
func TestWatchOnlyMergesNothing(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	app.forgetPosted("acme/app", 42)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("Watch only merged %v", got)
	}
	p := posted(h)
	if len(p) == 0 || !strings.HasSuffix(p[len(p)-1], "completed neutral Watching only: it would merge") {
		t.Fatalf("check posted %v", p)
	}
	evs := kindEvents(app, events.WouldHave)
	if len(evs) != 1 || evs[0].PR != 42 || !strings.HasPrefix(evs[0].Detail, "merged #42 (rule: ") {
		t.Fatalf("would-have events %+v", evs)
	}
	if got := eventText(evs[0]); !strings.HasPrefix(got, "Would have merged #42") {
		t.Fatalf("activity text %q", got)
	}

	// What the rules hold is "would hold", still neutral.
	h.mu.Lock()
	h.comments = `[]`
	h.mu.Unlock()
	app.forgetMerge("acme/app")
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if p := posted(h); !strings.HasSuffix(p[len(p)-1], "completed neutral Watching only: it would wait") {
		t.Fatalf("held check posted %v", p)
	}
}

// A mode that can't be read never makes the check neutral: that would let
// people merge what the rules hold.
func TestUnreadableModeKeepsTheCheck(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	app.SettingsReady = func() bool { return false }
	app.runCheck(context.Background(), "acme/app", 42, 0)
	for _, p := range posted(h) {
		if strings.Contains(p, "neutral") {
			t.Fatalf("neutral check while the mode can't be read: %v", p)
		}
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while settings load: %v", got)
	}
}

// Hand out work: the check works as in Full, but Mergepace doesn't merge and
// can_merge says people merge; nothing "would have" is recorded.
func TestHandOutWorkPeopleMerge(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("Hand out work merged %v", got)
	}
	if p := posted(h); len(p) == 0 || !strings.Contains(p[len(p)-1], "completed success") {
		t.Fatalf("check posted %v", p)
	}
	if evs := kindEvents(app, events.WouldHave); len(evs) != 0 {
		t.Fatalf("would-have in Hand out work: %+v", evs)
	}
	a := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc", Decision: mergerule.Decision{Allowed: true, Why: "ok"}, MergeWith: "merge abc"}
	app.pauseMerge(&a)
	if a.Allowed || a.MergeWith != "" || !strings.HasPrefix(a.Why, "People merge in this mode") {
		t.Fatalf("can_merge in Hand out work: %+v", a)
	}
	if res, ok := app.pausedResult("acme/app"); ok {
		t.Fatalf("Hand out work held a hand-out: %+v", res)
	}
	if app.StartsPaused("acme/app") {
		t.Fatal("Hand out work held starts")
	}
	if text := mustStartText(t, app); !strings.Contains(text, "Never merge: people do.") {
		t.Fatalf("builder text in Hand out work:\n%s", text)
	}

	// Full merges again.
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	a = mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc", Decision: mergerule.Decision{Allowed: true, Why: "ok"}, MergeWith: "merge abc"}
	app.pauseMerge(&a)
	if !a.Allowed {
		t.Fatalf("Full held a merge: %+v", a)
	}
	if strings.Contains(mustStartText(t, app), "Never merge: people do.") {
		t.Fatal("builder text in Full says never to merge")
	}
}

// Watch only hands out nothing (wait, watch_only), starts nothing and
// gives no yes to can_merge.
func TestWatchOnlyHandsOutNothing(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	if _, ok := app.pausedResult("acme/app"); ok {
		t.Fatal("Full held a hand-out")
	}
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	res, ok := app.pausedResult("acme/app")
	if !ok || res.Status != route.Wait || res.Why != WhyWatchOnly || !strings.HasPrefix(res.Reason, "Watching only: no task yet in acme/app. The connection works") {
		t.Fatalf("next_task in Watch only: %+v", res)
	}
	if why := app.StartsPausedWhy("acme/app"); !strings.Contains(why, "only watching") {
		t.Fatalf("starts in Watch only: %q", why)
	}
	a := mergeAnswer{Repo: "acme/app", PR: 3, Head: "abc", Decision: mergerule.Decision{Allowed: true, Why: "ok"}}
	app.pauseMerge(&a)
	if a.Allowed || !strings.Contains(a.Why, "only watching") {
		t.Fatalf("can_merge in Watch only: %+v", a)
	}
	if !app.watching("acme/app") {
		t.Fatal("watching says no")
	}
}

// The mode is kept by saves of other settings and by "Use the defaults";
// Set never adds one.
func TestModeKeptBySettings(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	st := app.Settings.For("acme/app")
	st.Mode = settings.ModeFull
	st.MaxAgents = 5
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if got := app.Settings.For("acme/app"); got.ModeNow() != settings.ModeWatch || got.MaxAgents != 5 {
		t.Fatalf("Set changed the mode: %+v", got)
	}
	if err := app.Settings.Reset("acme/app", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := app.Settings.For("acme/app").ModeNow(); got != settings.ModeWatch {
		t.Fatalf("clearing settings changed the mode to %s", got)
	}
	other := settings.From("acme/other", app.Settings.Base)
	other.Mode = settings.ModeWatch
	if err := app.Settings.Set(other); err != nil {
		t.Fatal(err)
	}
	if got := app.Settings.For("acme/other").Mode; got != "" {
		t.Fatalf("Set added a mode: %q", got)
	}
}

// On Merging (its panel posts to /mode): an admin picks a mode; stricter saves at once, looser
// shows "Looser:" first and saves only with the yes button; others can't; keys
// can't; Watch only is refused while GitHub requires the check.
func TestModePage(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	setPerm := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	post := func(v url.Values, bearer string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/mode", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(b)
	}
	mode := func() string { return app.Settings.For("acme/app").ModeNow() }

	if _, _, b := panelHX(t, c, srv.URL, http.MethodGet, "/r/acme/app/panel/who", nil); !strings.Contains(b, `value="watch_only"`) {
		t.Fatalf("Merging's panel doesn't offer the mode:\n%s", b)
	}
	setPerm("write")
	if code, _ := post(url.Values{"mode": {"watch_only"}}, ""); code != http.StatusForbidden || mode() != settings.ModeFull {
		t.Fatalf("write access changed the mode: %d", code)
	}
	setPerm("admin")
	if code, _ := post(url.Values{"mode": {"watch_only"}}, "tok"); code != http.StatusForbidden {
		t.Fatalf("a key changed the mode: %d", code)
	}
	if code, _ := post(url.Values{"mode": {"turbo"}}, ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("an unknown mode: %d", code)
	}
	// Stricter: saved at once.
	if code, b := post(url.Values{"mode": {"watch_only"}}, ""); code != http.StatusSeeOther || mode() != settings.ModeWatch {
		t.Fatalf("Watch only: %d %s", code, b)
	}
	app.forgetRequire("acme/app")
	if _, _, b := panelHX(t, c, srv.URL, http.MethodGet, "/r/acme/app/panel/enforce", nil); !strings.Contains(html.UnescapeString(b), "Mergepace is only watching: this check holds no merge until you let it work.") {
		t.Fatalf("the Enforce panel doesn't say the check won't hold merges:\n%s", b)
	}
	// Looser: nothing saved until the yes button.
	code, b := post(url.Values{"mode": {"full"}}, "")
	if code != http.StatusOK || mode() != settings.ModeWatch || !strings.Contains(b, `class="ui-looser"`) || !strings.Contains(b, `data-panel="who"`) ||
		!strings.Contains(b, "Looser: Mergepace gives agents tasks and starts them.") || !strings.Contains(b, "Looser: Mergepace merges the pull requests your rules allow") {
		t.Fatalf("looser without confirming: %d %s", code, mode())
	}
	lines := settings.ModeLooser(settings.ModeWatch, settings.ModeFull)
	if code, _ := post(url.Values{"mode": {"full"}, "confirm": {looserKey(lines[:1])}}, ""); code != http.StatusOK || mode() != settings.ModeWatch {
		t.Fatalf("confirmed other lines: %d %s", code, mode())
	}
	if code, _ := post(url.Values{"mode": {"full"}, "confirm": {looserKey(lines)}}, ""); code != http.StatusSeeOther || mode() != settings.ModeFull {
		t.Fatalf("the yes button: %d %s", code, mode())
	}
	evs := kindEvents(app, events.ModeChanged)
	if len(evs) != 2 || evs[0].Detail != "full watch_only" || evs[1].Detail != "watch_only full" || evs[1].Agent != "octo" {
		t.Fatalf("events %+v", evs)
	}
	if got := eventText(evs[0]); got != "octo changed what Mergepace does from Full to Watch only" {
		t.Fatalf("activity text %q", got)
	}

	// Watch only is refused while GitHub requires Mergepace's check.
	h.mu.Lock()
	h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":99}]}}]`
	h.mu.Unlock()
	if code, b := post(url.Values{"mode": {"watch_only"}}, ""); code != http.StatusConflict || mode() != settings.ModeFull ||
		!strings.Contains(b, "Turn off the required check first, or people can&#39;t merge") {
		t.Fatalf("Watch only while required: %d %s", code, mode())
	}
	// Hand out work is stricter than Full: saved at once.
	if code, _ := post(url.Values{"mode": {"hand_out_work"}}, ""); code != http.StatusSeeOther || mode() != settings.ModeHandOut {
		t.Fatalf("Hand out work: %d %s", code, mode())
	}
}

// "Turn on" goes back to the mode Watch only took over from; without one it
// is Hand out work, the stricter of the two.
func TestTurnOnMode(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	changes := func(details ...string) (evs []events.Event) { // oldest first
		for i, d := range details {
			evs = append(evs, events.Event{Kind: events.ModeChanged, Detail: d, At: at.Add(time.Duration(i) * time.Minute)})
		}
		return append(evs, events.Event{Kind: events.PRMerged, Detail: "full", At: at.Add(time.Hour)})
	}
	stricter := config.Config{Mode: config.ModeHandOutWork, Lock: config.Lock{Modes: map[string]string{"mode": config.LockStricter}}}
	for name, c := range map[string]struct {
		cfg  config.Config
		evs  []events.Event
		want string
	}{
		"a new repository":            {want: settings.ModeHandOut},
		"after full":                  {evs: changes("full watch_only"), want: settings.ModeFull},
		"after hand out work":         {evs: changes("full hand_out_work", "hand_out_work watch_only"), want: settings.ModeHandOut},
		"the newest change counts":    {evs: changes("full watch_only", "watch_only hand_out_work", "hand_out_work watch_only"), want: settings.ModeHandOut},
		"a mode it can't read":        {evs: changes("turbo watch_only"), want: settings.ModeHandOut},
		"the server allows no looser": {cfg: stricter, evs: changes("full watch_only"), want: settings.ModeHandOut},
	} {
		if got := turnOnMode(c.cfg, c.evs); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// Turn on, on Today, asks there and changes nothing until the yes button; the
// answer says what Mergepace does now, with Undo, and the item is gone.
func TestTurnOnFromToday(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	press := func(v url.Values) string {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app/mode", v)
		if code != http.StatusOK || !strings.HasPrefix(body, `<div id="said" hx-swap-oob="innerHTML">`) {
			t.Fatalf("answer %d isn't Today's cards with what the press did:\n%s", code, body)
		}
		return body
	}
	mode := func() string { return app.Settings.For("acme/app").ModeNow() }
	if people := press(url.Values{"mode": {settings.ModeHandOut}}); !strings.Contains(people, `People merge: neither Mergepace nor agents do. <a href="/r/acme/app/merging?open=who">Let it merge too</a>`) {
		t.Fatalf("Hand out work doesn't say how to let it merge:\n%s", people)
	}
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	press(url.Values{"mode": {settings.ModeWatch}})
	if mode() != settings.ModeWatch {
		t.Fatalf("mode %s", mode())
	}

	ask := press(url.Values{"mode": {settings.ModeFull}})
	inOrder(t, ask, `data-focus`, "Mergepace will merge what your rules allow, without asking you.", "Looser: Mergepace gives agents tasks and starts them.", "Looser: Mergepace merges the pull requests your rules allow",
		`hx-post="/r/acme/app/mode" hx-target="#live"`, `name="mode" value="full"`, "Let Mergepace merge", "data-said-close>Keep it as it is</a>", "Watching only", "Turn on")
	if mode() != settings.ModeWatch {
		t.Fatal("changed before the yes button")
	}
	lines := settings.ModeLooser(settings.ModeWatch, settings.ModeFull)
	done := press(url.Values{"mode": {settings.ModeFull}, "confirm": {looserKey(lines)}})
	inOrder(t, done, "Saved. Mergepace hands out tasks, starts agents and merges what the merge rules allow.",
		`hx-post="/r/acme/app/mode" hx-target="#live"`, `name="mode" value="watch_only"`, "Undo</button>")
	if mode() != settings.ModeFull || strings.Contains(done, "Watching only") || strings.Contains(done, "Watch only") {
		t.Fatalf("the yes button: mode %s, and the cards still say Watch only:\n%s", mode(), done)
	}

	// Why nothing changed is said there too.
	h.mu.Lock()
	h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":99}]}}]`
	h.mu.Unlock()
	if refused := press(url.Values{"mode": {settings.ModeWatch}}); !strings.Contains(refused, "Turn off the required check first") || mode() != settings.ModeFull {
		t.Fatalf("refused: mode %s\n%s", mode(), refused)
	}
}

// In Hand out work an agent's account merging an agent pull request is
// flagged; a person merging it, or any merge in Full, isn't.
func TestAgentMergeFlaggedInHandOut(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	app.noteAgentMerge("acme/app", 7, "bot-a", "bot-a", nil)
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	app.noteAgentMerge("acme/app", 8, "bot-a", "octo", []string{"bot-b"})
	app.noteAgentMerge("acme/app", 9, "bot-a", "BOT-A", nil)
	app.noteAgentMerge("acme/app", 10, "octo", "bot-b", []string{"bot-b"})
	evs := kindEvents(app, events.AgentMergedInHandOut)
	if len(evs) != 2 || evs[0].PR != 9 || evs[1].PR != 10 || evs[1].Agent != "bot-b" {
		t.Fatalf("flags %+v", evs)
	}
	if got := eventText(evs[0]); !strings.Contains(got, "an agent's account, merged #9 while people merge") {
		t.Fatalf("activity text %q", got)
	}
}

// Watch only decides the starts as the dispatcher would, with a launcher
// of every role, and records each once.
func TestWouldStart(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	f := dispatch.RepoFacts{Repo: "acme/app", PaceTarget: 2,
		WaitingReview: []dispatch.PRHead{{PR: 14, Head: "abc"}}}
	d := dispatch.Decide(dispatch.Facts{Now: time.Now(), RepoFacts: f, StartFacts: watchStartFacts(f)})
	var review *dispatch.StartRequest
	for i, s := range d.Starts {
		if s.Role == dispatch.RoleReviewer && s.PR == 14 {
			review = &d.Starts[i]
		}
	}
	if review == nil {
		t.Fatalf("no reviewer would start: %+v", d)
	}
	app.wouldStart(context.Background(), "acme/app", *review)
	app.wouldStart(context.Background(), "acme/app", *review)
	app.wouldStart(context.Background(), "acme/app", dispatch.StartRequest{Role: dispatch.RoleBuilder, Rule: dispatch.RuleFixMain})
	evs := kindEvents(app, events.WouldHave)
	if len(evs) != 2 || evs[0].Detail != "started a reviewer for #14 (to review it)" || evs[0].PR != 14 || evs[1].Detail != "started a builder to fix main" {
		t.Fatalf("would-have events %+v", evs)
	}
}

// The webhook reads who merged a pull request: an agent pull request merged
// by the account that opened it, in Hand out work, is flagged.
func TestWebhookFlagsAgentMergeInHandOut(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Settings = &settings.Store{Base: app.Config}
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	body := `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},` +
		`"pull_request":{"number":12,"merged":true,"closed_at":"` + time.Now().UTC().Format(time.RFC3339) + `","user":{"login":"bot-a"},"merged_by":{"login":"bot-a"},` +
		`"base":{"ref":"main","repo":{"full_name":"acme/app"}},"head":{"ref":"claude/x","sha":"0123456789abcdef","repo":{"full_name":"acme/app"}}}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 1 || got[0].PR != 12 || got[0].Agent != "bot-a" {
		t.Fatalf("flags %+v", got)
	}
	if got := kindEvents(app, events.PRMerged); len(got) != 1 || got[0].Detail != "agent claude/x merged_by:agent" {
		t.Fatalf("the merge records who merged: %+v", got)
	}
	// GitHub delivering the same merge again records nothing more.
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusOK {
		t.Fatalf("second delivery: %d", code)
	}
	if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 1 {
		t.Fatalf("flagged twice: %+v", got)
	}
}

// A merge another server copy (or this one before a restart) already
// flagged from a read isn't flagged again by a late webhook: the webhook
// path reads the kept events too, not only this copy's AddOnce keys.
func TestWebhookSkipsMergeFlaggedElsewhere(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	app.Events.RestoreLonger([]events.Event{{Repo: "acme/app", Kind: events.AgentMergedInHandOut, PR: 12, Agent: "bot-a", At: time.Now().Add(-time.Minute)}})
	app.noteAgentMerge("acme/app", 12, "bot-a", "bot-a", nil)
	if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 0 {
		t.Fatalf("flagged again: %+v", got)
	}
}

// Watch only's "given #N to a builder" names the first task next_task
// would hand out: not one that waits for another (After:), not the fix for
// main. With nothing free, nothing is recorded.
func TestWouldStartNewWork(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	newWork := dispatch.StartRequest{Role: dispatch.RoleBuilder, Rule: dispatch.RuleNewWork}

	h.set(func() {
		h.issues = []string{`{"number":30,"title":"Later","body":"After: #29\nPaths: a/**","html_url":"https://x/30"}`}
	})
	app.wouldStart(context.Background(), "acme/app", newWork)
	if evs := kindEvents(app, events.WouldHave); len(evs) != 0 {
		t.Fatalf("recorded with nothing free: %+v", evs)
	}

	h.set(func() {
		h.issues = []string{
			`{"number":30,"title":"Later","body":"After: #29\nPaths: a/**","html_url":"https://x/30"}`,
			`{"number":31,"title":"Add a thing","body":"Paths: b/**","html_url":"https://x/31"}`,
		}
	})
	app.wouldStart(context.Background(), "acme/app", newWork)
	app.wouldStart(context.Background(), "acme/app", newWork)
	evs := kindEvents(app, events.WouldHave)
	if len(evs) != 1 || evs[0].Detail != "given #31 to a builder" || evs[0].Task != "#31" {
		t.Fatalf("would-have events %+v", evs)
	}
}

// A long list of repositories in Watch only is looked at watchSweepRepos
// at a time, starting further on each sweep, so every one is reached.
func TestWatchedReposRotate(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	if got := app.watchedRepos(0); len(got) != 0 {
		t.Fatalf("none in Watch only, got %v", got)
	}
	n := watchSweepRepos + watchSweepRepos/2
	for i := 0; i < n; i++ {
		setModeForTest(t, app, fmt.Sprintf("acme/r%03d", i), settings.ModeWatch)
	}
	setModeForTest(t, app, "acme/full", settings.ModeFull)
	seen := map[string]int{}
	for turn := 0; turn < 2; turn++ {
		got := app.watchedRepos(turn)
		if len(got) != watchSweepRepos {
			t.Fatalf("turn %d: %d repositories, want %d", turn, len(got), watchSweepRepos)
		}
		for _, r := range got {
			if r == "acme/full" {
				t.Fatal("a repository in Full was swept")
			}
			seen[r]++
		}
	}
	if len(seen) != n {
		t.Fatalf("two sweeps reached %d of %d repositories", len(seen), n)
	}
	if a, b := app.watchedRepos(0)[0], app.watchedRepos(1)[0]; a == b {
		t.Fatalf("both sweeps start at %s", a)
	}
}

// The sweep records what would have started in a repository in Watch
// only, and skips one that is paused, out of Watch only or whose mode
// can't be read.
func TestWatchSweepSkips(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	app := h.app
	app.Settings = &settings.Store{Base: app.Config}
	h.set(func() {
		h.issues = []string{`{"number":31,"title":"Add a thing","body":"Paths: b/**","html_url":"https://x/31"}`}
	})
	given := func() int {
		n := 0
		for _, e := range kindEvents(app, events.WouldHave) {
			if e.Detail == "given #31 to a builder" {
				n++
			}
		}
		return n
	}
	setModeForTest(t, app, "acme/app", settings.ModeWatch)

	// Paused: nothing would have started.
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	app.watchSweep(context.Background(), 0)
	if n := given(); n != 0 {
		t.Fatalf("paused, recorded %d", n)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Paused = nil }); err != nil {
		t.Fatal(err)
	}

	// The mode can't be read: skipped.
	app.SettingsReady = func() bool { return false }
	app.watchSweep(context.Background(), 0)
	if n := given(); n != 0 {
		t.Fatalf("mode unreadable, recorded %d", n)
	}
	app.SettingsReady = nil

	// The mode changed after the list was read: skipped.
	if !app.stillWatched("acme/app") {
		t.Fatal("Watch only, not paused, isn't swept")
	}
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	if app.stillWatched("acme/app") {
		t.Fatal("Hand out work is swept")
	}
	setModeForTest(t, app, "acme/app", settings.ModeWatch)

	app.watchSweep(context.Background(), 0)
	if n := given(); n != 1 {
		t.Fatalf("Watch only, recorded %d, want 1", n)
	}
}
