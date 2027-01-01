package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/runend"
)

// lastCallSite is startInfoApp with connection l-t in acme/app and its start
// s-00000000f0 for rule, and start_info as tool for octo.
func lastCallSite(t *testing.T, rule, broken string) (*Server, *startsDB, func(args string) (any, error)) {
	t.Helper()
	_, app, db, _ := startInfoApp(t)
	db.mu.Lock()
	db.saved["l-t"] = launcher.Launcher{ID: "l-t", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer, RunsAs: "octo", RunsAsID: 1, Broken: broken}
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000f0", Repo: "acme/app", LauncherID: "l-t", Role: launcher.RoleReviewer, Rule: rule, PR: 7, At: time.Now().Add(-time.Minute), Result: launcher.ResultSent})
	db.mu.Unlock()
	var tool mcp.Tool
	for _, tl := range app.mcpTools(nil) {
		if tl.Name == "start_info" {
			tool = tl
		}
	}
	octo := context.WithValue(t.Context(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	return app, db, func(args string) (any, error) { return tool.Call(octo, json.RawMessage(args)) }
}

func (f *startsDB) brokenWhy(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.saved[id].Broken
}

// A run's last call ends its start at once, in any role; only the run that
// took the start can make it, with an end Mergepace knows.
func TestRunSaysItIsDone(t *testing.T) {
	t.Parallel()
	_, db, call := lastCallSite(t, "review", "")
	if _, err := call(`{"start_id":"s-00000000f0","end":"done"}`); !strings.Contains(userErr(err), runend.NotYours) {
		t.Fatalf("before the run took its start: %v, want refused", err)
	}
	if _, err := call(`{"start_id":"s-00000000f0"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(`{"start_id":"s-00000000f0","end":"tired"}`); !strings.Contains(userErr(err), `"end" must be`) {
		t.Fatalf("an unknown end: %v", err)
	}
	if st := db.start("acme/app", "s-00000000f0"); !st.Ended.IsZero() {
		t.Fatal("ended before it said so")
	}
	got, err := call(`{"start_id":"s-00000000f0","end":"done"}`)
	if err != nil || got != runend.Said("s-00000000f0", runend.Done) {
		t.Fatalf("done: %+v %v", got, err)
	}
	if st := db.start("acme/app", "s-00000000f0"); st.Ended.IsZero() || st.Refused != "" {
		t.Errorf("its start: %+v, want it ended", st)
	}
	if why := db.brokenWhy("l-t"); why != "" {
		t.Errorf("its connection stopped: %q", why)
	}
}

// A run that can't open the code stops its connection at once; the row and
// Needs you say what to fix.
func TestRunThatCantOpenTheCodeStopsItsConnection(t *testing.T) {
	t.Parallel()
	app, db, call := lastCallSite(t, "review", "")
	if _, err := call(`{"start_id":"s-00000000f0"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(`{"start_id":"s-00000000f0","end":"no_code"}`); err != nil {
		t.Fatal(err)
	}
	if why := db.brokenWhy("l-t"); why != launcher.NoCodeReason {
		t.Fatalf("its connection: %q, want it stopped for the code", why)
	}
	if st := db.start("acme/app", "s-00000000f0"); st.Ended.IsZero() {
		t.Error("its run still counts as running")
	}
	rows := app.launcherStatuses(t.Context(), "acme/app", time.Now())
	said := false
	for _, r := range rows {
		said = said || r.Launcher == "l-t" && r.Status == statusStopped && strings.Contains(r.Detail, "can't open the repository's code")
	}
	if !said {
		t.Errorf("rows %+v, want l-t stopped with what to fix", rows)
	}
	need := stoppedConns(t.Context(), app, "acme/app")
	if len(need) != 1 || need[0].ID != "l-t" || !strings.Contains(need[0].Why, "Fix: give the agent this repository") {
		t.Fatalf("Needs you: %+v, want the connection with its fix", need)
	}
	row := liveData{Repo: "acme/app"}.silentRows(tokenNeed{Stopped: need})
	if len(row) != 1 || !strings.Contains(row[0].Title, "stopped") || row[0].Action == nil || (tokenNeed{Stopped: need}).Items() != 1 {
		t.Errorf("its item: %+v", row)
	}
}

// A stopped connection starts again only when a test's run opened the code:
// calling in isn't enough, nor a test that couldn't.
func TestConnectionStartsAgainOnceItsTestOpensTheCode(t *testing.T) {
	t.Parallel()
	for end, want := range map[string]string{"done": "", "no_code": launcher.NoCodeReason} {
		app, db, call := lastCallSite(t, testRule, launcher.NoCodeReason)
		ch := handledCallIns(app)
		if _, err := call(`{"start_id":"s-00000000f0"}`); err != nil {
			t.Fatal(err)
		}
		waitCallIn(t, ch, "acme/app s-00000000f0")
		if why := db.brokenWhy("l-t"); why != launcher.NoCodeReason {
			t.Fatalf("after the test's call-in: %q, want it still stopped", why)
		}
		if _, err := call(`{"start_id":"s-00000000f0","end":"` + end + `"}`); err != nil {
			t.Fatal(err)
		}
		if why := db.brokenWhy("l-t"); why != want {
			t.Errorf("the test ended %s: %q, want %q", end, why, want)
		}
	}
}

// The API takes the same call, with the same rules.
func TestEndStartThroughTheAPI(t *testing.T) {
	t.Parallel()
	site, app, _, _ := startInfoApp(t)
	key, kc, _ := app.Tokens.Make("acme/app", "octo", time.Now())
	app.Issued.Add(kc, time.Now())
	if code, body := call(t, "POST", site.URL+"/api/v1/starts/s-00000000b1/end", key, `{"end":"done"}`); code != http.StatusForbidden || !strings.Contains(body, "Only the run Mergepace started") {
		t.Errorf("a key that isn't the run's: %d %s", code, body)
	}
	if code, body := call(t, "POST", site.URL+"/api/v1/starts/builder/end", key, `{"end":"done"}`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "must look like") {
		t.Errorf("no start ID: %d %s", code, body)
	}
	if code, body := call(t, "POST", site.URL+"/api/v1/starts/s-00000000b1/end", key, `[]`); code != http.StatusUnprocessableEntity || !strings.Contains(body, "no_code") {
		t.Errorf("no end: %d %s", code, body)
	}
}

// doneSource is a code host where pull request 40, merged an hour ago, did
// task #7, which pull request 42 still says it closes.
type doneSource struct {
	route.Source
	merged bool
}

func (d doneSource) OpenChanges(context.Context, string, string) ([]codehost.Change, error) {
	return []codehost.Change{{Number: 42, Head: "claude/x", HeadSHA: "abc123", Base: "main", Closes: []int{7}}}, nil
}

func (d doneSource) ChangesActiveSince(context.Context, string, string, time.Time) ([]codehost.Change, error) {
	if !d.merged {
		return nil, nil
	}
	return []codehost.Change{{Number: 40, Head: "claude/w", Base: "main", Closes: []int{7}, Merged: time.Now().Add(-time.Hour)}}, nil
}

// A pull request whose task another merged pull request did isn't merged,
// whatever the rules allow, and can_merge says it isn't needed, and why.
func TestNoMergeOfWorkAnotherPullRequestDid(t *testing.T) {
	t.Parallel()
	for _, done := range []bool{false, true} {
		app, _, _ := askingSite(t, false)
		app.Router.Src = doneSource{Source: app.Router.Src, merged: done}
		app.Router.Invalidate("acme/app")
		ans, err := app.decideMerge(t.Context(), "acme/app", 42)
		if err != nil || !ans.Allowed {
			t.Fatalf("the rules: %+v %v, want allowed", ans, err)
		}
		// Mergepace's own merge asks the same.
		if held := app.questionHeld(t.Context(), ans); held != done {
			t.Errorf("done elsewhere %v: its own merge held %v", done, held)
		}
		held := app.questionHold(&ans, false)
		if held != done || ans.Allowed == done || (done && (ans.Why != "Not needed: #40 already did its task #7." || !strings.Contains(ans.Needs, "Close #42"))) {
			t.Errorf("done elsewhere %v: held %v, %q, needs %q", done, held, ans.Why, ans.Needs)
		}
	}
}

// mergedToo is a code host that also lists done among the pull requests
// active lately.
type mergedToo struct {
	route.Source
	done codehost.Change
}

func (m mergedToo) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	cs, err := m.Source.ChangesActiveSince(ctx, owner, name, since)
	return append(cs, m.done), err
}

// No agent is started on a pull request whose task another one did: the same
// one waits for a reviewer while its task isn't done.
func TestNoStartOnWorkAnotherPullRequestDid(t *testing.T) {
	t.Parallel()
	for task, want := range map[int]int{7: 0, 8: 1} {
		h := newDispatchHost(t)
		h.set(func() {
			h.pulls = []string{strings.Replace(agentPull(1, "h1", -time.Hour), `{"number":`, `{"body":"Closes #7","number":`, 1)}
		})
		h.app.Router.Src = mergedToo{Source: h.app.Router.Src, done: codehost.Change{Number: 40, Head: "claude/w", Base: "main", Closes: []int{task}, Merged: dispatchNow.Add(-time.Hour)}}
		h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
		if f := h.facts(t); len(f.WaitingReview) != want {
			t.Errorf("#40 did #%d: waiting for a reviewer %+v, want %d", task, f.WaitingReview, want)
		}
	}
}
