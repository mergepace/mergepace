package web

import (
	"context"
	"html"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

func (p *pullSource) DefaultBranch(context.Context, string, string) (string, error) {
	return "main", nil
}

func (p *pullSource) OpenIssues(context.Context, string, string, string) ([]github.Issue, error) {
	return nil, nil
}

func (p *pullSource) OpenPulls(context.Context, string, string) ([]github.PullRequest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]github.PullRequest(nil), p.pulls...), p.err
}

func (f *pullSource) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}

func (p *pullSource) PullFiles(context.Context, string, string, int) ([]string, error) {
	return nil, nil
}

func (p *pullSource) PullsActiveSince(context.Context, string, string, time.Time) ([]github.PullRequest, error) {
	return nil, nil
}

func (f *pullSource) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.PullsActiveSince(ctx, owner, name, since))
}

func (p *pullSource) CIRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	return nil, nil
}

func (p *pullSource) QueuedRuns(context.Context, string, string) (int, error) { return 0, nil }

// testClock is a clock a test moves while the server reads it.
type testClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *testClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

type setupLatest struct{ rows []setupcheck.Row }

func (s setupLatest) Latest(string) ([]setupcheck.Row, time.Time, bool) {
	return s.rows, time.Now(), s.rows != nil
}

func TestSetForYou(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	text := func(rows []setRow, name string) setRow {
		t.Helper()
		for _, r := range rows {
			if r.Name == name {
				return r
			}
		}
		t.Fatalf("no %s row in %+v", name, rows)
		return setRow{}
	}
	p := policyOf(t, app, "acme/app")

	// The server's settings: marked as such.
	form := &mergeForm{}
	rows := app.setForYou(context.Background(), "acme/app", p, form)
	// The limits are one line with a link to Agents (#3135).
	if c := form.Set.Limits; c == nil || !strings.HasSuffix(c.Text, " agent starts a day") || !strings.Contains(c.Text, " at once · ") ||
		!strings.Contains(c.Text, " reviewers · ") || c.Href != "/r/acme/app/agents?open=atonce" {
		t.Errorf("limits card: %+v", c)
	}
	if r := text(rows, "Risky files"); !strings.Contains(r.Text, strconv.Itoa(len(mergerule.Sensitive))+" patterns in the risky-files list") {
		t.Errorf("risky: %+v", r)
	}
	for _, gone := range []string{"Budget", "Pace", "Fewest agents at once", "Reviewers at once"} {
		for _, r := range rows {
			if r.Name == gone {
				t.Errorf("Set for you still has the %s row: the limits live on Agents (#3135)", gone)
			}
		}
	}
	if r := text(rows, "Mergepace merges"); r.From != "set by whoever runs Mergepace" {
		t.Errorf("merges: %+v", r)
	}
	if r := text(rows, "Labels"); !strings.Contains(r.Text, "“"+app.Config.Tasks.Label+"” for tasks") || r.Href != "https://github.com/acme/app/labels" {
		t.Errorf("labels: %+v", r)
	}
	if r := text(rows, "Instructions for agents"); !strings.Contains(r.Text, "AGENTS.md") {
		t.Errorf("instructions: %+v", r)
	}
	if r := text(rows, "Tests"); !strings.HasPrefix(r.Text, "Not checked yet") || r.Href != "/settings?repo=acme/app&open=setup" {
		t.Errorf("tests unknown: %+v", r)
	}
	for _, r := range rows {
		if r.Name == "Require Mergepace's check" {
			t.Errorf("enforcement shown without Mergepace's check: %+v", r)
		}
	}

	// The repository's own: budget and merging saved.
	off := false
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Label, st.QuestionLabel, st.MaxAgents, st.TargetMergeHours, st.ClaimMinutes = "todo", "ask", 3, 2, 60
		st.DailyStarts, st.MergepaceMerges = 48, &off
	}); err != nil {
		t.Fatal(err)
	}
	form2 := &mergeForm{}
	rows = app.setForYou(context.Background(), "acme/app", p, form2)
	if c := form2.Set.Limits; c == nil || c.Text != "3 at once · "+plural(settings.Settings{}.Reviewers(), "reviewer", "reviewers")+" · 48 agent starts a day" {
		t.Errorf("own limits: %+v", c)
	}
	if r := text(rows, "Mergepace merges"); r.From != "" || !strings.HasPrefix(r.Text, "Off") {
		t.Errorf("merging off: %+v", r)
	}
	if r := text(rows, "Labels"); !strings.Contains(r.Text, "“todo” for tasks, “ask” for questions") {
		t.Errorf("own labels: %+v", r)
	}

	// Tests, from Setup.
	for _, c := range []struct {
		row  setupcheck.Row
		want string
		link bool
	}{
		{setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Done, Detail: "Test results arrived on the last 10 pull requests."}, "Found: Test results arrived on the last 10 pull requests.", false},
		{setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Problem, Problem: "no_tests"}, "No tests found yet: nothing merges until tests run.", true},
		{setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Problem, Problem: "ci_not_started", Title: "CI stopped starting"}, "CI stopped starting.", true},
		{setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Unknown}, "Not checked yet", true},
	} {
		app.Setup = setupLatest{rows: []setupcheck.Row{c.row}}
		r := app.testsRow("acme/app")
		if !strings.HasPrefix(r.Text, c.want) || (r.Href != "") != c.link {
			t.Errorf("tests %s/%s: %+v", c.row.State, c.row.Problem, r)
		}
	}

	// Require Mergepace's check, by the check's state.
	for _, c := range []struct {
		f    mergeForm
		want string
		link bool
	}{
		{mergeForm{CheckOn: true, Require: "yes"}, "On:", false},
		{mergeForm{CheckOn: true, Require: "no", CanRequire: true}, "Off: GitHub would still allow", true},
		{mergeForm{CheckOn: true, Require: "no"}, "Off: GitHub would still allow", false},
		{mergeForm{CheckOn: true, Require: "plan"}, "Off: GitHub offers it here only with a paid plan", false},
		{mergeForm{CheckOn: true, CheckRefused: true}, "Off: GitHub refused", false},
		{mergeForm{CheckOn: true, CanRequire: true}, "Can't check right now", false}, // GitHub couldn't say
		{mergeForm{CheckOn: true, Require: "other_app", CanRequire: true}, "Off: GitHub requires a check of this name from another app", true},
		{mergeForm{CheckOn: true, Require: "unpinned", CanRequire: true}, "Off: required, but not tied to the Mergepace app", true},
		{mergeForm{CheckOn: true, Require: "unpinned"}, "Off: required, but not tied to the Mergepace app", false},
	} {
		r, ok := enforceRow(&c.f)
		if !ok || r.Name != "Require Mergepace's check" || !strings.HasPrefix(r.Text, c.want) || (r.Href == "#enforce") != c.link || (c.link && r.Link != "Require Mergepace's check") {
			t.Errorf("enforce %+v: %+v", c.f, r)
		}
	}
}

// An unsaved preview shows the check's real state in "Set for you", not
// "Off".
func TestSetForYouRequireOnPreview(t *testing.T) {
	t.Parallel()

	srv, _, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":99}]}}]`
	h.mu.Unlock()
	_, body := sendMerge(t, c, srv.URL, url.Values{"action": {"preview"}, "n": {"0"}, "default_then": {mergerule.ReviewerAgent}})
	if set := section(t, body, "set-for-you"); !strings.Contains(set, "On: GitHub refuses any merge") || strings.Contains(set, "Off:") {
		t.Errorf("preview with the check required:\n%s", set)
	}
}

func TestHours(t *testing.T) {
	t.Parallel()

	for h, want := range map[float64]string{1: "an hour", 2: "2 hours", 1.5: "1.5 hours"} {
		if got := hours(h); got != want {
			t.Errorf("hours(%v) = %q", h, got)
		}
	}
}

// onEnterprise points the server's code host at a GitHub Enterprise address,
// so links to it can't be told from github.com's by luck.
func onEnterprise(t *testing.T, app *Server) string {
	t.Helper()
	key := testAppKey(t)
	app.App = ghapp.New(99, key, "https://ghe.example.com/api/v3")
	return app.webBase()
}

// Today and the Rules page word one pull request's state the same way
// (#5633): running and failing tests differ, an approved, green pull request
// that is held back says what it waits for, and one in conflict says so.
func TestTodayAndRulesShareState(t *testing.T) {
	t.Parallel()

	src := &pullSource{}
	for n := 1; n <= 5; n++ {
		src.pulls = append(src.pulls, openPull(n, "h"+strconv.Itoa(n), n))
	}
	app, _, now, _, page, _ := rulesSite(t, src)
	running := mergerule.Facts{Files: []string{"web/a.ts"}, Lines: 10, CI: mergerule.NotPassing, CIState: "pending"}
	failed := running
	failed.CIState = "failing"
	green := running
	green.CI, green.CIState = mergerule.Passing, "passing"
	keepFacts(app, 1, "h1", running, now.Now())
	keepFacts(app, 2, "h2", failed, now.Now())
	keepFacts(app, 3, "h3", green, now.Now())
	keepFacts(app, 4, "h4", running, now.Now())
	keepFacts(app, 5, "h5", green, now.Now())
	held := "Mergepace couldn't reach GitHub to merge it."
	for _, n := range []int{1, 2, 3, 4, 5} {
		ans, _, _ := app.keptDecision("acme/app", n)
		ans.Decision = mergerule.Decision{Allowed: n == 3 || n == 5}
		ans.conflict, ans.base = n >= 4, "main"
		app.keepAnswer(ans)
		if n == 3 {
			// As production does: the reason is set on the kept decision
			// only, never on decideMerge's cached answer below.
			app.setMergeHeld(ans, held)
		}
		// Today reads the same saved decision (decideMerge's cache).
		done := make(chan struct{})
		close(done)
		app.mu.Lock()
		if app.merges == nil {
			app.merges = map[string]*mergeEntry{}
		}
		app.merges["acme/app#"+strconv.Itoa(n)] = &mergeEntry{at: app.Now(), ans: ans, done: done}
		app.mu.Unlock()
	}

	list := page("/r/acme/app/rules")
	o := app.overviewOf(context.Background(), "acme/app", neutral(src.pulls), false, nil)
	want := map[int]string{1: "Tests running", 2: "Tests failing", 3: "Waits for: " + held, 4: "Conflicts with main", 5: "Conflicts with main"}
	for _, p := range o.Pulls {
		if p.State != want[p.Number] {
			t.Errorf("Today #%d = %q, want %q", p.Number, p.State, want[p.Number])
		}
		if r := prRow(t, list, p.Number); !strings.Contains(r, html.EscapeString(p.State)) {
			t.Errorf("Rules #%d doesn't say %q: %s", p.Number, p.State, r)
		}
	}
}

// oneRule is a policy with one rule, name: when → then, and def otherwise.
func oneRule(name string, when mergerule.Cond, then string, def mergerule.Outcome) mergerule.Policy {
	return mergerule.Policy{Rules: []mergerule.Rule{{Name: name, When: when, Then: mergerule.Outcome{Kind: then}}}, Default: def}
}
