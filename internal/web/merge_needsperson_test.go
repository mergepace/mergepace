package web

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// simIssues: #54 changes plain code only, so it is handed out without an
// allow.
const simIssues = `[{"number":54,"title":"Sim","body":"Paths: internal/sim/sim.go","author_association":"MEMBER"}]`

// needsPersonSite is a signed-in site (as octo, with write access) whose
// repository has simIssues as tasks, the ideas setting ideas and rules
// that let every pull request merge with no one's approval, so only the
// needs-a-person guard can hold one. Pull request 42 is an agent's, for
// #54, and changes files.
func needsPersonSite(t *testing.T, ideas, files string) (*Server, *prHost, *allowBook, func(string) (int, string), func() string) {
	t.Helper()
	h := &prHost{files: files, ci: "success", reviews: `[]`, comments: `[]`, perm: "write", body: "Fixes #54",
		headBy: "octo", headRepo: `{"full_name":"acme/app"}`, baseRepo: `{"full_name":"acme/app"}`,
		statuses: `{"state":"pending","total_count":0}`}
	srv, app, c, book := taskSiteOn(t, h, "write", simIssues, ideas)
	app.Settings.Base.Agents.Authors = []string{"octo"}
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	press := func(form string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/tasks/allow", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, html.UnescapeString(string(b))
	}
	page := func() string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return html.UnescapeString(body)
	}
	return app, h, book, press, page
}

// decide42 decides pull request 42 again, nothing kept.
func decide42(t *testing.T, app *Server) mergeAnswer {
	t.Helper()
	app.forgetMerge("acme/app")
	app.forgetPR("acme/app", 42)
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

const simRules = `[{"filename":"internal/sim/AGENTS.md","status":"added"},{"filename":"internal/sim/sim.go"}]`

// A pull request from a task no person allowed that creates
// internal/sim/AGENTS.md can't merge, even under rules that let anything
// merge, until a person allows the task (#4630); one from an allowed task,
// or one changing no such file, is decided by the rules as before.
func TestNeedsPersonPullRequest(t *testing.T) {
	t.Parallel()

	app, h, book, _, _ := needsPersonSite(t, config.IdeasDecide, simRules)
	ans := decide42(t, app)
	if ans.Allowed || ans.Name != mergerule.NeedsPersonLine || ans.Outcome != (mergerule.Outcome{Kind: mergerule.People, People: 1}) {
		t.Fatalf("un-allowed task: %+v", ans.Decision)
	}
	if !strings.Contains(ans.Why, "internal/sim/AGENTS.md") || ans.Needs != mergerule.NeedsPersonNeeds {
		t.Errorf("reason: %q / %q", ans.Why, ans.Needs)
	}
	// Allowed for its Paths line as Mergepace reads it: the rules decide.
	book.keys["#54"], book.by["#54"] = route.PathsKey([]string{"internal/sim/sim.go"}), "lead"
	if ans := decide42(t, app); !ans.Allowed || ans.facts.NeedsPerson {
		t.Fatalf("allowed task: %+v", ans.Decision)
	}
	// Allowed for another Paths line: held again.
	book.keys["#54"] = route.PathsKey([]string{"internal/**"})
	if ans := decide42(t, app); ans.Allowed || ans.Name != mergerule.NeedsPersonLine {
		t.Fatalf("allowed for an older Paths line: %+v", ans.Decision)
	}
	delete(book.keys, "#54")

	// No such file changed: as before.
	h.mu.Lock()
	h.files = `[{"filename":"internal/sim/sim.go"}]`
	h.mu.Unlock()
	if ans := decide42(t, app); !ans.Allowed || ans.facts.NeedsPerson {
		t.Fatalf("plain code: %+v", ans.Decision)
	}
	// ... unless not every file could be listed (fail closed).
	h.mu.Lock()
	h.changed = 4000
	h.mu.Unlock()
	if ans := decide42(t, app); ans.Allowed || !ans.facts.NeedsPerson {
		t.Fatalf("a cut list: %+v", ans.Decision)
	}
	if ans := decide42(t, app); ans.noTask {
		t.Errorf("a cut list of a task Mergepace finds counts as no task")
	}
}

// An agent's pull request that names no task Mergepace can find (no task
// at all, or only "Part of #N", whose task is its branch) and changes
// agent rules, .mergepace.yml or CI needs a person: there is no allow to
// count (#4823, fail closed). A person's pull request, and an agent's that
// changes none of those files, are decided by the rules as before.
func TestNeedsPersonNoTask(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, body, files string }{
		{"no task", "", `[{"filename":"AGENTS.md"}]`},
		{"part of", "Part of #54", `[{"filename":".mergepace.yml"}]`},
		{"a task Mergepace can't find", "Fixes #99", `[{"filename":".github/workflows/ci.yml"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, h, _, _, _ := needsPersonSite(t, config.IdeasDecide, tc.files)
			h.mu.Lock()
			h.body = tc.body
			h.mu.Unlock()
			ans := decide42(t, app)
			if ans.Allowed || ans.Name != mergerule.NeedsPersonLine || ans.Outcome != (mergerule.Outcome{Kind: mergerule.People, People: 1}) || !ans.noTask {
				t.Fatalf("%+v (noTask %v)", ans.Decision, ans.noTask)
			}
			// Nothing is cut and no such file changes: the rules decide.
			h.mu.Lock()
			h.files = `[{"filename":"internal/sim/sim.go"}]`
			h.mu.Unlock()
			if ans := decide42(t, app); !ans.Allowed || ans.facts.NeedsPerson || ans.noTask {
				t.Fatalf("plain code: %+v", ans.Decision)
			}
			// ... but a cut list counts as touching one.
			h.mu.Lock()
			h.changed = 4000
			h.mu.Unlock()
			if ans := decide42(t, app); ans.Allowed || !ans.facts.NeedsPerson {
				t.Fatalf("a cut list: %+v", ans.Decision)
			}
		})
	}

	// A person's pull request with no task is left to the rules.
	app, h, _, _, _ := needsPersonSite(t, config.IdeasDecide, `[{"filename":"AGENTS.md"}]`)
	h.mu.Lock()
	h.body, h.author, h.ref, h.headBy = "", "lead", "lead/rules", "lead"
	h.mu.Unlock()
	if ans := decide42(t, app); !ans.Allowed || ans.facts.NeedsPerson || ans.facts.ByAgent {
		t.Fatalf("a person's: %+v (by agent %v)", ans.Decision, ans.facts.ByAgent)
	}
}

// connectedTracker is a trackerSource the repository has connected.
type connectedTracker struct{ trackerSource }

func (*connectedTracker) Connected(context.Context, string) (bool, error) { return true, nil }

// A pull request is an agent's by its claim too, whatever its branch is
// called and whoever's account opened it (the branch Mergepace suggests has
// no agent's prefix): from a task no person allowed, it needs a person all
// the same, and an allow lets the rules decide. The task may be any
// source's.
func TestNeedsPersonByClaim(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, task, branch string
		paths              []string // the task's Paths line
	}{
		{"an issue", "#54", "fix/54-sim", []string{"internal/sim/sim.go"}},
		{"a tracker's task", "LIN-482", "LIN-482", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, h, book, _, _ := needsPersonSite(t, config.IdeasDecide, simRules)
			app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}, &connectedTracker{trackerSource{tasks: []string{"LIN-482"}}}}
			h.mu.Lock()
			h.ref, h.body = tc.branch, "Fixes "+tc.task
			h.author, h.headBy = "lead", "lead" // on no agent list
			h.mu.Unlock()
			if ans := decide42(t, app); !ans.Allowed || ans.facts.NeedsPerson {
				t.Fatalf("nobody claimed it: %+v", ans.Decision)
			}
			app.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: tc.task, Paths: events.ClaimPaths([]string{"internal/sim/sim.go"})})
			ans := decide42(t, app)
			if ans.Allowed || ans.Name != mergerule.NeedsPersonLine || ans.noTask || !strings.Contains(ans.Why, "no person allowed "+tc.task) {
				t.Fatalf("an agent's by its claim: %+v (no task %v)", ans.Decision, ans.noTask)
			}
			book.keys[tc.task], book.by[tc.task] = route.PathsKey(tc.paths), "lead"
			if ans := decide42(t, app); !ans.Allowed || ans.facts.NeedsPerson {
				t.Fatalf("allowed task: %+v", ans.Decision)
			}
		})
	}
}

// Today lists an agent's pull request with no task that needs a person
// under Needs you with no Allow (there is nothing to allow), saying to
// approve it on GitHub or close it (#4823).
func TestNeedsPersonNoTaskOnToday(t *testing.T) {
	t.Parallel()

	_, h, _, _, page := needsPersonSite(t, config.IdeasDecide, `[{"filename":"AGENTS.md"}]`)
	h.mu.Lock()
	h.body = ""
	h.mu.Unlock()
	body := page()
	waiting, _, _ := strings.Cut(body[strings.Index(body, `id="waiting"`):], "</section>")
	for _, want := range []string{"#42", needsPersonNoTaskFact, "Approve it on GitHub, or close it there.", "Approve on GitHub ↗"} {
		if !strings.Contains(waiting, want) {
			t.Errorf("Needs you lacks %q:\n%s", want, waiting)
		}
	}
	for _, not := range []string{allowForm, `name="pr"`, needsPersonFact, "the agent merges it on its next run"} {
		if strings.Contains(waiting, not) {
			t.Errorf("Needs you has %q:\n%s", not, waiting)
		}
	}
}

// With ideas at ask agents don't write tasks themselves, so nothing
// changes.
func TestNeedsPersonOnlyOnDecide(t *testing.T) {
	t.Parallel()

	app, _, _, _, _ := needsPersonSite(t, config.IdeasAsk, simRules)
	if ans := decide42(t, app); !ans.Allowed || ans.facts.NeedsPerson {
		t.Fatalf("ideas at ask: %+v", ans.Decision)
	}
}

// An allow that can't be read counts as none.
func TestNeedsPersonAllowUnread(t *testing.T) {
	t.Parallel()

	app, _, book, _, _ := needsPersonSite(t, config.IdeasDecide, simRules)
	book.keys["#54"], book.by["#54"] = route.PathsKey([]string{"internal/sim/sim.go"}), "lead"
	book.readErr = errors.New("database down")
	if ans := decide42(t, app); ans.Allowed || ans.Name != mergerule.NeedsPersonLine {
		t.Fatalf("unread allow: %+v", ans.Decision)
	}
}

// Today lists such a pull request under Needs you with Allow; pressing it
// saves the allow for the task's Paths line Mergepace reads (never paths
// from the form), and the pull request is decided by the rules again.
// An Allow for a task that isn't the pull request's, or for one that no
// longer waits, is refused and saves nothing.
func TestNeedsPersonAllowOnToday(t *testing.T) {
	t.Parallel()

	app, _, book, press, page := needsPersonSite(t, config.IdeasDecide, simRules)
	body := page()
	waiting, _, _ := strings.Cut(body[strings.Index(body, `id="waiting"`):], "</section>")
	for _, want := range []string{needsPersonFact, " Files: internal/sim/AGENTS.md.", allowForm + `#54"><input type="hidden" name="pr" value="42">`, "Open on GitHub ↗"} {
		if !strings.Contains(waiting, want) {
			t.Errorf("Needs you lacks %q:\n%s", want, waiting)
		}
	}

	if strings.Contains(waiting, "Close on GitHub") {
		t.Errorf("a link that only opens the pull request says Close:\n%s", waiting)
	}
	for _, form := range []url.Values{
		{"task": {"#53"}, "pr": {"42"}}, // not its task
		{"task": {"#54"}, "pr": {"x"}},
		{"task": {""}, "pr": {"42"}},
	} {
		if code, msg := press(form.Encode()); code < 400 {
			t.Errorf("%v: %d %q, want refused", form, code, msg)
		}
	}
	if got := book.saved(); len(got) != 0 {
		t.Fatalf("refused allows saved: %v", got)
	}

	code, msg := press(url.Values{"task": {"#54"}, "pr": {"42"}, "paths": {"docs/**"}}.Encode())
	if code != http.StatusSeeOther {
		t.Fatalf("allow: %d %q", code, msg)
	}
	want := route.PathsKey([]string{"internal/sim/sim.go"}) + " by octo"
	if got := book.saved(); len(got) != 1 || got["#54"] != want {
		t.Fatalf("saved %v, want #54: %s", got, want)
	}
	ans, err := app.decideMerge(context.Background(), "acme/app", 42) // the kept decision was dropped
	if err != nil || !ans.Allowed || ans.facts.NeedsPerson {
		t.Fatalf("after Allow: %+v %v", ans.Decision, err)
	}
	// It no longer waits, so another press is refused.
	if code, _ := press(url.Values{"task": {"#54"}, "pr": {"42"}}.Encode()); code != http.StatusConflict {
		t.Errorf("second press: %d, want 409", code)
	}
}
