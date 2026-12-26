package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/settings"
)

// A pull request that moves a submodule pointer counts as changing
// .gitmodules (risky) wherever the submodule is; GitHub marks one only in
// its patch, so a file without a patch is looked up in the head commit's
// tree, and counts when that can't tell (#1699). A removed one is looked
// up in the base commit's tree (#1848).
func TestCanMergeSubmoduleIsRisky(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	set := func(f func()) { h.mu.Lock(); f(); h.mu.Unlock(); app.forgetMerge("acme/app") }
	ask := func() map[string]any { _, out := canMerge(t, srv.URL, 42); return out }
	const (
		was = "1111111111111111111111111111111111111111"
		now = "2222222222222222222222222222222222222222"
	)
	for _, c := range []struct {
		name, files, tree, rule string
		treeReads               int
		baseTree                string
		// baseReads: the base tree is read at most once, only when a
		// path without a patch is missing at head (#2115).
		baseReads int
		// modules: which commits have a .gitmodules (prHost.modules).
		// Without one at head or base nothing is a submodule, so the
		// trees aren't read: a picture with no patch read the whole
		// head tree before, for a normal file.
		modules string
	}{
		{"a docs change", `[{"filename":"docs/a.md","patch":"@@ -1 +1 @@\n-Subproject commit is a phrase\n+text"}]`, "", "Docs", 0, "", 0, ""},
		{"a moved pointer", `[{"filename":"docs/lib","patch":"@@ -1 +1 @@\n-Subproject commit ` + was + `\n+Subproject commit ` + now + `"}]`, "", "Risky files", 0, "", 0, ""},
		{"an added submodule", `[{"filename":"docs/lib","status":"added","patch":"@@ -0,0 +1 @@\n+Subproject commit ` + now + `"}]`, "", "Risky files", 0, "", 0, ""},
		{"a picture, no .gitmodules", `[{"filename":"docs/a.png"}]`, "", "Docs", 0, "", 0, ""},
		{"a renamed picture, no .gitmodules", `[{"filename":"docs/b.png","previous_filename":"docs/a.png","status":"renamed"}]`, "", "Docs", 0, "", 0, ""},
		{"two pictures, no .gitmodules", `[{"filename":"docs/a.png"},{"filename":"docs/b.png"}]`, "", "Docs", 0, "", 0, ""},
		{"a picture", `[{"filename":"docs/a.png"}]`, "", "Docs", 1, "", 0, "both"},
		{"a picture, .gitmodules unreadable", `[{"filename":"docs/a.png"}]`, "", "Docs", 1, "", 0, "500"},
		{"a renamed picture", `[{"filename":"docs/b.png","previous_filename":"docs/a.png","status":"renamed"}]`, "", "Docs", 1, "", 0, "head"},
		{"no patch, a submodule at head", `[{"filename":"docs/lib"}]`, `{"tree":[{"path":"docs","type":"tree"},{"path":"docs/lib","type":"commit"}]}`, "Risky files", 1, "", 0, "head"},
		{"no patch, removed", `[{"filename":"docs/lib","status":"removed"}]`, `{"tree":[]}`, "Risky files", 1, "", 1, "both"},
		{"no patch, tree cut short", `[{"filename":"docs/lib"}]`, `{"tree":[],"truncated":true}`, "Risky files", 1, "", 0, "head"},
		{"no patch, tree unreadable", `[{"filename":"docs/a.png"}]`, "404", "Risky files", 1, "", 0, "head"},
		{"two pictures, one tree read", `[{"filename":"docs/a.png"},{"filename":"docs/b.png"}]`, "", "Docs", 1, "", 0, "head"},
		{"a removed picture", `[{"filename":"docs/a.png","status":"removed"}]`, `{"tree":[]}`, "Docs", 1, `{"tree":[{"path":"docs/a.png","type":"blob"}]}`, 1, "base"},
		{"a removed submodule", `[{"filename":"docs/lib","status":"removed"}]`, `{"tree":[]}`, "Risky files", 1, `{"tree":[{"path":"docs/lib","type":"commit"}]}`, 1, "base"},
		{"a removed picture, base unreadable", `[{"filename":"docs/a.png","status":"removed"}]`, `{"tree":[]}`, "Risky files", 1, "404", 1, "base"},
		{"a removed picture, base cut short", `[{"filename":"docs/a.png","status":"removed"}]`, `{"tree":[]}`, "Risky files", 1, `{"tree":[{"path":"docs/a.png","type":"blob"}],"truncated":true}`, 1, "base"},
	} {
		set(func() {
			h.files, h.tree, h.baseTree, h.treeReads, h.baseTreeReads = c.files, c.tree, c.baseTree, 0, 0
			h.modules, h.moduleReads = c.modules, 0
		})
		out := ask()
		h.mu.Lock()
		reads, baseReads, moduleReads := h.treeReads, h.baseTreeReads, h.moduleReads
		h.mu.Unlock()
		if baseReads != c.baseReads {
			t.Errorf("%s: %d base tree reads, want %d", c.name, baseReads, c.baseReads)
		}
		if out["rule_name"] != c.rule || (c.rule == "Docs") != (out["allowed"] == true) {
			t.Errorf("%s: %v", c.name, out)
		}
		if reads != c.treeReads {
			t.Errorf("%s: %d tree reads, want %d", c.name, reads, c.treeReads)
		}
		// At most one small .gitmodules read per commit, none when every
		// file has a patch; a read that fails counts each of its attempts.
		wantMax := map[bool]int{true: 0, false: 2}[c.treeReads == 0 && !strings.Contains(c.name, "no .gitmodules")]
		if c.modules == "500" {
			wantMax *= githubtest.Attempts
		}
		if moduleReads > wantMax {
			t.Errorf("%s: %d .gitmodules reads, want at most %d", c.name, moduleReads, wantMax)
		}
	}
}

func TestCanMergeFollowsTheRules(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	// The git host's answer about which checks are required is kept for a
	// minute (#1755): each change below moves the client's clock past
	// that, as if the next question came later.
	var later atomic.Int64
	app.GitHub.Now = func() time.Time { return time.Now().Add(time.Duration(later.Load())) }
	set := func(f func()) {
		h.mu.Lock()
		f()
		h.mu.Unlock()
		later.Add(int64(2 * time.Minute))
		app.forgetMerge("acme/app")
	}
	ask := func() map[string]any { _, out := canMerge(t, srv.URL, 42); return out }
	kind := func(out map[string]any) any { return out["outcome"].(map[string]any)["kind"] }

	// Default rules (low risk): a small change waits for a reviewer agent.
	code, out := canMerge(t, srv.URL, 42)
	if code != http.StatusOK || out["allowed"] != false || kind(out) != mergerule.ReviewerAgent || out["head"] != "abc123" || out["merge_with"] != nil {
		t.Fatalf("small change: %d %v", code, out)
	}
	// Approvals that don't count: the author's, the head commit's author's,
	// a bot's, someone without write access, an edited comment, a line in a
	// code block, another commit.
	for name, c := range map[string]string{
		"author":       `[{"body":"Review on abc123: Approve","user":{"login":"octo"}}]`,
		"bot":          `[{"body":"Review on abc123: Approve","user":{"login":"helper[bot]"}}]`,
		"no access":    `[{"body":"Review on abc123: Approve","user":{"login":"rando"}}]`,
		"edited":       `[{"body":"Review on abc123: Approve","user":{"login":"rev"},"created_at":"2026-10-31T10:00:00Z","updated_at":"2026-10-31T10:05:00Z"}]`,
		"in code":      "[{\"body\":\"```\\nReview on abc123: Approve\\n```\",\"user\":{\"login\":\"rev\"}}]",
		"in a comment": `[{"body":"<!--\nReview on abc123: Approve\n-->","user":{"login":"rev"}}]`,
		// GitHub always says when a comment last changed; without it nobody
		// knows whether the text is still its author's.
		"no edit time": `[{"body":"Review on abc123: Approve","user":{"login":"rev"},"created_at":"2026-11-01T11:00:00Z"}]`,
		"old commit":   `[{"body":"Review on old999: Approve","user":{"login":"rev"}}]`,
	} {
		set(func() { h.comments = c })
		if out := ask(); out["allowed"] != false {
			t.Errorf("%s approval counted: %v", name, out)
		}
	}
	set(func() { h.headBy, h.comments = "rev", `[{"body":"Review on abc123: Approve","user":{"login":"rev"}}]` })
	if out := ask(); out["allowed"] != false {
		t.Fatalf("the head commit's author approved it: %v", out)
	}
	set(func() {
		h.headBy = "octo"
		h.comments = `[{"body":"Looks good.\n**Review on abc123: Approve**","user":{"login":"rev"}}]`
	})
	out = ask()
	if out["allowed"] != true || !strings.Contains(str(out["merge_with"]), "--match-head-commit abc123") {
		t.Fatalf("reviewer approval: %v", out)
	}
	set(func() { h.perm = "read" })
	if out := ask(); out["allowed"] != false {
		t.Fatalf("read-only reviewer counted: %v", out)
	}
	// A writer's approval on GitHub counts; a bot's or an outsider's doesn't.
	set(func() {
		h.comments = `[]`
		h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"rando"}},{"state":"APPROVED","commit_id":"abc123","user":{"login":"x[bot]"}}]`
	})
	if out := ask(); out["allowed"] != false {
		t.Fatalf("outsider approval counted: %v", out)
	}
	set(func() {
		h.perm, h.reviews = "write", `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"lead"}}]`
	})
	if out := ask(); out["allowed"] != true {
		t.Fatalf("person's approval: %v", out)
	}
	// CI: red checks, a failing status, or none at all: don't merge.
	set(func() { h.ci = "failure" })
	if out := ask(); out["allowed"] != false || kind(out) != mergerule.Never {
		t.Fatalf("red CI: %v", out)
	}
	// CI that was stopped (cancelled, stale, waiting for a person) isn't
	// green either, and the answer says to run it again.
	for _, c := range []string{"cancelled", "stale", "action_required"} {
		set(func() { h.ci = c })
		out := ask()
		if out["allowed"] != false || out["ci"] != "stopped" || kind(out) != mergerule.Never ||
			!strings.Contains(str(out["why"]), ciStopped+". ") || !strings.Contains(str(out["why"]), "nothing to fix") {
			t.Fatalf("stopped CI (%s): %v", c, out)
		}
	}
	set(func() { h.ci, h.statuses = "success", `{"state":"failure","total_count":45}` })
	if out := ask(); kind(out) != mergerule.Never {
		t.Fatalf("failing status context: %v", out)
	}
	// #1632: a failing status overwritten by the pull request's author's
	// "success" stays failing; a required check not on the head yet keeps
	// CI pending.
	set(func() {
		h.statuses = `{"state":"success","total_count":2}`
		h.statusList = `[{"context":"other-ci","state":"success","created_at":"2026-11-13T10:00:00Z","creator":{"login":"octo"}},
			{"context":"other-ci","state":"failure","created_at":"2026-11-13T09:00:00Z","creator":{"login":"other-ci[bot]"}}]`
	})
	if out := ask(); out["allowed"] != false || out["ci"] != github.ChecksFailing {
		t.Fatalf("failure overwritten by the author: %v", out)
	}
	set(func() {
		h.statuses, h.statusList = `{"state":"pending","total_count":0}`, ""
		h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"e2e"}]}}]`
	})
	if out := ask(); out["allowed"] != false || out["ci"] != github.ChecksPending {
		t.Fatalf("required check not made yet: %v", out)
	}
	if out := ask(); strings.Contains(str(out["why"]), requiredUnreadWhy) {
		t.Fatalf("required checks were read, yet the answer says they weren't: %v", out)
	}
	// #1755: required checks that can't be read keep CI pending, and the
	// answer says why and what to check.
	set(func() { h.rules = `{"not":"a list"}` })
	if out := ask(); out["allowed"] != false || out["ci"] != github.ChecksPending || !strings.Contains(str(out["why"]), requiredUnreadWhy) {
		t.Fatalf("required checks unreadable: %v", out)
	}
	set(func() { h.rules = "" })
	if out := ask(); out["allowed"] != true {
		t.Fatalf("CI green again: %v", out)
	}
	// Alerts that can't be read count as open (fail closed).
	set(func() { h.alerts, h.reviews = "403", `[]` })
	app.GitHub.ForgetSecurityAlerts(context.Background(), "acme", "app") // an alert webhook
	// (The default only_docs line names since #137: "Security alert open",
	// "Risky files" and "Docs", for low_risk's "Security alerts open",
	// "Sensitive files" and "Small docs or tests".)
	if out := ask(); out["allowed"] != false || out["rule_name"] != "Security alert open" {
		t.Fatalf("unreadable alerts: %v", out)
	}
	set(func() { h.alerts = `[{"number":1}]` })
	app.GitHub.ForgetSecurityAlerts(context.Background(), "acme", "app") // an alert webhook
	if out := ask(); out["rule_name"] != "Security alert open" {
		t.Fatalf("open alert: %v", out)
	}
	set(func() { h.alerts = "" })
	app.GitHub.ForgetSecurityAlerts(context.Background(), "acme", "app") // an alert webhook
	// Risky files, also when renamed away or not all listed. (1 person under
	// the default only_docs rules since #137; low_risk asked for 2.)
	set(func() { h.files = `[{"filename":"db/Migrations/0003.SQL"}]` })
	if out := ask(); out["allowed"] != false || !strings.Contains(str(out["needs"]), "1 person") {
		t.Fatalf("migration: %v", out)
	}
	set(func() {
		h.files = `[{"filename":"docs/sec.yml","previous_filename":".github/workflows/security.yml"}]`
		h.lines = 0
	})
	if out := ask(); out["rule_name"] != "Risky files" {
		t.Fatalf("rename out of .github: %v", out)
	}
	set(func() {
		// Two renames list four paths, but GitHub reports three files changed:
		// one wasn't listed, so the list is incomplete.
		h.files = `[{"filename":"docs/b.md","previous_filename":"docs/a.md"},{"filename":"docs/d.md","previous_filename":"docs/c.md"}]`
		h.changed = 3
	})
	if out := ask(); out["rule_name"] != "Risky files" {
		t.Fatalf("renames hiding an unlisted file: %v", out)
	}
	set(func() { h.files, h.changed = `[{"filename":"docs/a.md"}]`, 3001 })
	if out := ask(); out["rule_name"] != "Risky files" {
		t.Fatalf("partial file list: %v", out)
	}
	set(func() { h.changed = 0 })
	if out := ask(); out["allowed"] != true || out["rule_name"] != "Docs" {
		t.Fatalf("docs: %v", out)
	}
	// A "yes" is read fresh every time (an approval can be withdrawn).
	h.mu.Lock()
	h.files = `[{"filename":"web/app.ts"}]`
	h.mu.Unlock()
	if out := ask(); out["allowed"] != false {
		t.Fatalf("a cached yes was reused: %v", out)
	}
	set(func() { h.files = `[{"filename":"docs/a.md"}]` })
	set(func() { h.files = `[{"filename":"AGENTS.md"}]` })
	if out := ask(); out["rule_name"] != "Risky files" {
		t.Fatalf("agent instructions: %v", out)
	}
	if code, out := canMerge(t, srv.URL, 43); code != http.StatusConflict || !strings.Contains(out["error"].(string), "already merged") {
		t.Fatalf("closed PR: %d %v", code, out)
	}
	if code, _ := canMerge(t, srv.URL, 99); code != http.StatusNotFound {
		t.Fatalf("missing PR: %d", code)
	}
	if code, _ := post(t, srv.URL+"/api/v1/can-merge", "", `{"repo":"acme/app","pr":42}`); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
}

func TestCanMergeIsCached(t *testing.T) {
	t.Parallel()

	srv, _, h := mergeSite(t)
	var reads int
	var mu sync.Mutex
	inner := h.serve
	_ = inner
	h.mu.Lock()
	h.onRead = func() { mu.Lock(); reads++; mu.Unlock() }
	h.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); canMerge(t, srv.URL, 42) }()
	}
	wg.Wait()
	canMerge(t, srv.URL, 42)
	mu.Lock()
	defer mu.Unlock()
	if reads != 1 {
		t.Fatalf("read the pull request %d times, want 1", reads)
	}
}

func TestMergeTryBoxStartsEmpty(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	c := noFollow()

	// A pull request that can be judged: the box is empty, the verdict names it.
	code, body := get(t, c, srv.URL+"/r/acme/app/rules?pr=42")
	if box := tryBox(t, body); code != http.StatusOK || strings.Contains(box, "value=") {
		t.Fatalf("box after a check: %d %s", code, box)
	}
	if !strings.Contains(body, "Pull request #42: can't be merged yet") {
		t.Fatalf("verdict doesn't name #42:\n%s", body)
	}

	// An unknown number: the box is empty, and the error still names the number.
	code, body = get(t, c, srv.URL+"/r/acme/app/rules?pr=19")
	if box := tryBox(t, body); code != http.StatusOK || strings.Contains(box, "value=") || strings.Contains(box, "19") {
		t.Fatalf("box after a failed check: %d %s", code, box)
	}
	if !strings.Contains(body, "Pull request #19: No pull request with that number") {
		t.Fatalf("error doesn't name #19:\n%s", body)
	}
}

// A pull request from a fork never counts as opened by an agent, whatever
// its branch: anyone can name a branch claude/x in their own fork (#162).
func TestCanMergeForkIsNeverAnAgent(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	p := mergerule.Policy{
		Rules:   []mergerule.Rule{{Name: "Agents", When: mergerule.Cond{OpenedBy: mergerule.ByAgent}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}},
		Default: mergerule.Outcome{Kind: mergerule.People, People: 1},
	}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, head, base string
		agent            bool
	}{
		{"same repository", `{"full_name":"acme/app"}`, `{"full_name":"acme/app"}`, true},
		{"same repository, other letter case", `{"full_name":"Acme/App"}`, `{"full_name":"acme/app"}`, true},
		{"repositories not given: counts as a fork", "", "", false},
		{"a fork", `{"full_name":"mallory/app"}`, `{"full_name":"acme/app"}`, false},
		{"a deleted fork", "null", `{"full_name":"acme/app"}`, false},
	} {
		h.mu.Lock()
		h.headRepo, h.baseRepo = c.head, c.base
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		app.forgetPR("acme/app", 42)
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil || f.ByAgent != c.agent {
			t.Errorf("%s: by agent %v, want %v (%v)", c.name, f.ByAgent, c.agent, err)
		}
		_, out := canMerge(t, srv.URL, 42)
		if out["allowed"] != c.agent {
			t.Errorf("%s: allowed %v, want %v: %v", c.name, out["allowed"], c.agent, out)
		}
	}
}

// Changes asked never changes the rules' decision (the merge check's):
// approved, not approved and with the lookup cap reached, the same pull
// request with reviews and comments asking for changes gives the same
// approvals, reviewers, error and decision. Only can_merge's answer says
// so (TestCanMergeSaysChangesAsked). Without the trusted reviewer account, only a person's review and
// comment ask, so the stats-only permission lookups run under their short
// deadline next to the decision.
func TestCanMergeIgnoresChangesAsked(t *testing.T) {
	t.Parallel()

	for _, trusted := range []bool{true, false} {
		t.Run(fmt.Sprintf("trusted account %v", trusted), func(t *testing.T) { testCanMergeIgnoresChangesAsked(t, trusted) })
	}
}

// can_merge and the merge check both record the phase; the second of them
// with the same phase adds nothing.
func TestPhaseFromCanMergeAndCheck(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	srv := serveApp(t, app)
	if code, _ := canMerge(t, srv.URL, 42); code != http.StatusOK {
		t.Fatalf("can merge: %d", code)
	}
	// The default rules (only_docs since #137; low_risk's line 5 before)
	// make #42 wait for a reviewer agent, from "Everything else".
	want := []string{"review_agent abc123 0 default"}
	if got := phaseEvents(app); !reflect.DeepEqual(got, want) {
		t.Fatalf("after can_merge: %v, want %v", got, want)
	}
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("not posted (wait %v)", wait)
	}
	if got := phaseEvents(app); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the check: %v, want %v", got, want)
	}

	// The other way round: the check first, then can_merge.
	app2, _ := checkSite(t, "", "")
	srv2 := serveApp(t, app2)
	if wait := app2.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("not posted (wait %v)", wait)
	}
	if got := phaseEvents(app2); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the check: %v, want %v", got, want)
	}
	app2.forgetPR("acme/app", 42)
	canMerge(t, srv2.URL, 42)
	if got := phaseEvents(app2); !reflect.DeepEqual(got, want) {
		t.Fatalf("after can_merge: %v, want %v", got, want)
	}
}

// can_merge on the API records the agent name as sent, or none (#227).
func TestCanMergeRecordsTheAgent(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	ask := func(body string) int {
		app.forgetPR("acme/app", 42)
		code, _ := post(t, srv.URL+"/api/v1/can-merge", "tok", body)
		return code
	}
	if code := ask(`{"repo":"acme/app","pr":42}`); code != http.StatusOK {
		t.Fatalf("without agent: %d", code)
	}
	if code := ask(`{"repo":"acme/app","pr":42,"agent":" reviewer-1 "}`); code != http.StatusOK {
		t.Fatalf("with agent: %d", code)
	}
	// The same answer again for the same agent adds nothing.
	ask(`{"repo":"acme/app","pr":42,"agent":"reviewer-1"}`)
	want := []string{"|not_yet", "reviewer-1|not_yet"}
	if got := canMergeEvents(app); !reflect.DeepEqual(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	// Names refused like next's.
	for name, body := range map[string]string{
		"too long":      `{"repo":"acme/app","pr":42,"agent":"` + strings.Repeat("a", maxAgentName+1) + `"}`,
		"control":       `{"repo":"acme/app","pr":42,"agent":"b\u0000ad"}`,
		"another owner": `{"repo":"acme/app","pr":42,"agent":"rival/b1"}`,
	} {
		if code := ask(body); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, want 422", name, code)
		}
	}
	if got := canMergeEvents(app); len(got) != 2 {
		t.Fatalf("a refused name was recorded: %v", got)
	}
}

// An API name and a connector login that read the same are two askers
// (#825): each one's first answer is recorded.
func TestNoteCanMergeKeysBySource(t *testing.T) {
	t.Parallel()

	app := &Server{Events: &events.Log{}, Now: time.Now}
	ans := mergeAnswer{Repo: "acme/app", PR: 42}
	app.noteCanMerge(ans, "octo", "")     // the API, named octo
	app.noteCanMerge(ans, "octo", "octo") // the connector, octo without a name
	app.noteCanMerge(ans, "octo", "")     // the API again: the same answer
	want := []string{"octo|not_yet", "octo|not_yet octo"}
	if got := canMergeEvents(app); !reflect.DeepEqual(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

// The activity list reads the answer from the first word of Detail.
func TestCanMergeActivityReadsTheFirstWord(t *testing.T) {
	t.Parallel()

	for detail, want := range map[string]string{
		"yes":          "r1 asked to merge #42: yes",
		"yes octo":     "r1 asked to merge #42: yes",
		"not_yet octo": "r1 asked to merge #42: not yet",
		"not_yet":      "r1 asked to merge #42: not yet",
	} {
		got := eventText(events.Event{Repo: "acme/app", Kind: events.CanMerge, PR: 42, Agent: "octo/r1", Detail: detail})
		if !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", detail, got, want)
		}
	}
}

// Mergepace merges only pull requests from agents the repository names
// (replay.IsListedAgent): an account another repository adds changes
// nothing, the repository's own makes the pull request a listed agent's,
// and a fork's never is.
func TestMergeListedReadsRepositoryAccounts(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	h.mu.Lock()
	h.ref, h.author = "feature", "helper[bot]"
	h.mu.Unlock()
	listed := func() bool { t.Helper(); return listedPull42(t, app) }
	if listed() {
		t.Fatal("helper[bot] counts as a listed agent with the server's lists")
	}
	addAgents(t, app.Settings, "acme/other", nil, []string{"helper[bot]"})
	if listed() {
		t.Fatal("another repository's account made it a listed agent's")
	}
	addAgents(t, app.Settings, "acme/app", nil, []string{"Helper[bot]"})
	if !listed() {
		t.Fatal("the repository's own account didn't make it a listed agent's")
	}
	h.mu.Lock()
	h.headRepo = `{"full_name":"mallory/app"}`
	h.mu.Unlock()
	if listed() {
		t.Fatal("a fork's pull request counts as a listed agent's")
	}
}

// can_merge says when the newest verdict on the head asks for changes, on
// the API and the connector, and then never allows merging, even when the
// rules would (#881): from the merge check's own reading of the verdicts,
// and from the dispatcher's reading of the same head. The rules' decision
// itself doesn't change.
func TestCanMergeSaysChangesAsked(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	app.perms = permsFrom(map[string]permEntry{permKey("octo", 1, "acme/app", false): {perm: "write", at: app.Now()}})
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	var tool mcp.Tool
	for _, tl := range app.mcpTools(httptest.NewRequest(http.MethodPost, "/mcp", nil)) {
		if tl.Name == "can_merge" {
			tool = tl
		}
	}
	reset := func() { app.forgetMerge("acme/app"); app.forgetPR("acme/app", 42) }
	viaAPI := func() map[string]any {
		reset()
		_, out := canMerge(t, srv.URL, 42)
		return out
	}
	viaConnector := func() map[string]any {
		reset()
		res, err := tool.Call(octo, json.RawMessage(`{"repo":"acme/app","pr":42,"agent":"reviewer-1"}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(res)
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	set := func(reviews, comments string) {
		h.mu.Lock()
		h.reviews, h.comments = reviews, comments
		h.mu.Unlock()
	}
	const (
		fixFirst    = `A new commit that fixes what was asked, or "Review on abc123: Approve" from lead.`
		said        = "lead asked for changes on abc123: the builder pushes a fix first."
		approve     = `{"body":"Review on abc123: Approve","user":{"login":"rev"},"created_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-01T10:00:00Z"}`
		asksComment = `{"body":"Review on abc123: Request changes","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}`
		leadAsks    = `{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T11:00:00Z"}`
		oldAsks     = `{"body":"Review on old999: Request changes","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}`
		secondAsks  = `{"body":"**Second review on abc123: Request changes**","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}`
		// The default rules are only_docs since #137 (low_risk's line 5
		// decided before): "Everything else" asks for a reviewer agent.
		ruleNotYetIs = "No rule matches, so the default applies"
	)
	for name, ask := range map[string]func() map[string]any{"api": viaAPI, "connector": viaConnector} {
		// Not approved, and a verdict line asks: "not yet" says why first,
		// then what the rule still needs.
		set(`[]`, "["+asksComment+"]")
		out := ask()
		why, _ := out["why"].(string)
		if out["allowed"] != false || !strings.HasPrefix(why, said+" ") || !strings.Contains(why, ruleNotYetIs) ||
			!strings.HasPrefix(fmt.Sprint(out["needs"]), fixFirst+" Then: Waiting for a review") {
			t.Errorf("%s, not approved, changes asked: %v", name, out)
		}
		// Approved by a reviewer, and a person with write access asks for
		// changes on the head: the rules allow it, can_merge doesn't.
		set("["+leadAsks+"]", "["+approve+"]")
		reset()
		if ans, err := app.decideMerge(context.Background(), "acme/app", 42); err != nil || !ans.Allowed {
			t.Fatalf("%s: the rules should allow it (they don't read changes asked): %v %+v", name, err, ans)
		}
		out = ask()
		if out["allowed"] != false || out["merge_with"] != nil || out["why"] != said || out["needs"] != fixFirst || out["waits_for_ci"] != nil {
			t.Errorf("%s, approved, changes asked: %v", name, out)
		}
		// Approved, then a second reviewer asks for changes on the head
		// with a word before "review" (#2703): held the same way.
		set("[]", "["+approve+","+secondAsks+"]")
		out = ask()
		if out["allowed"] != false || out["merge_with"] != nil || !strings.HasPrefix(fmt.Sprint(out["why"]), said) {
			t.Errorf("%s, approved, second review asks for changes: %v", name, out)
		}
		// "Second review on <head>: Approve" approves nothing.
		set("[]", "["+strings.Replace(secondAsks, "Request changes", "Approve", 1)+"]")
		if out := ask(); out["allowed"] != false || out["merge_with"] != nil {
			t.Errorf("%s, only a second review's Approve line: %v", name, out)
		}
		// Changes asked on an older commit, or none: the answer is the rule's.
		set(`[]`, "["+approve+","+oldAsks+"]")
		if out := ask(); out["allowed"] != true || out["merge_with"] == nil || strings.Contains(fmt.Sprint(out["why"]), "asked for changes") {
			t.Errorf("%s, changes asked on an older commit only: %v", name, out)
		}
	}

	// The dispatcher's reading of the head counts too, when the newest
	// verdict is from an account with write access; another head's, or a
	// verdict from an account without it, doesn't. A merge check reading
	// made after the dispatcher's that finds nothing asked (the request was
	// withdrawn on the head) lifts it (#1110).
	set(`[]`, "["+approve+"]")
	key := checkKey("acme/app", 42)
	q := app.queue()
	seen := func(head string, writer bool, read time.Time) {
		q.mu.Lock()
		q.dispatch.seen.put(key, reviewSeen{head: head, read: read, change: &dispatch.ChangeRequest{PR: 42, ReviewID: reviewID("lead", app.Now()), ReviewAt: app.Now(), Writer: writer}})
		q.mu.Unlock()
	}
	for _, c := range []struct {
		name   string
		head   string
		writer bool
		since  time.Duration // when the dispatcher read it, from now
		held   bool
	}{
		{"writer on the head", "abc123", true, time.Hour, true},
		{"writer on the head, withdrawn since", "abc123", true, -time.Hour, false},
		{"no write access", "abc123", false, time.Hour, false},
		{"another head", "old999", true, time.Hour, false},
	} {
		seen(c.head, c.writer, app.Now().Add(c.since))
		for name, ask := range map[string]func() map[string]any{"api": viaAPI, "connector": viaConnector} {
			out := ask()
			if held := out["allowed"] == false && out["why"] == said; held != c.held || (!c.held && out["allowed"] != true) {
				t.Errorf("dispatcher's reading, %s, %s: %v", c.name, name, out)
			}
		}
	}
}

// While changes are asked on the head, can_merge hands it to no reviewer,
// on the API and the connector, whether the rules would allow merging (held
// to "not allowed", which would otherwise look like a head waiting for a
// reviewer agent) or say "not yet". With nothing asked, the same caller is
// handed the head.
func TestCanMergeHandsOutNoReviewWhileChangesAsked(t *testing.T) {
	t.Parallel()

	const (
		approve     = `{"body":"Review on abc123: Approve","user":{"login":"rev"},"created_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-01T10:00:00Z"}`
		asksComment = `{"body":"Review on abc123: Request changes","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}`
		leadAsks    = `{"state":"CHANGES_REQUESTED","commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T11:00:00Z"}`
		said        = "lead asked for changes on abc123: the builder pushes a fix first."
	)
	for _, c := range []struct {
		name  string
		agent string
		api   bool
		// handed: the head is handed to it once nothing is asked; a
		// connector session without a start ID only reads (#3439).
		handed bool
	}{
		{"api, reviewer start", "reviewer-s-00000000a1", true, true},
		{"connector, reviewer start", "reviewer-s-00000000a1", false, true},
		{"connector, named session", "reviewer-1", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, app, h, connector := reviewerSite(t)
			key := reviewerKey(t, app)
			ask := func() map[string]any {
				t.Helper()
				app.forgetMerge("acme/app")
				app.forgetPR("acme/app", 42)
				if c.api {
					_, out := post(t, srv.URL+"/api/v1/can-merge", key, `{"repo":"acme/app","pr":42,"agent":`+strconv.Quote(c.agent)+`}`)
					return out
				}
				return connector(c.agent)
			}
			set := func(reviews, comments string) {
				h.mu.Lock()
				h.reviews, h.comments = reviews, comments
				h.mu.Unlock()
			}
			// "Not yet" (no approval), and changes asked: no hand-out.
			set(`[]`, "["+asksComment+"]")
			if out := ask(); out["allowed"] != false || !strings.HasPrefix(str(out["why"]), said) || out["review"] != nil {
				t.Errorf("not yet, changes asked: %v", out)
			}
			// The rules allow it, and a writer asks for changes: held, and
			// still no hand-out.
			set("["+leadAsks+"]", "["+approve+"]")
			if out := ask(); out["allowed"] != false || out["why"] != said || out["review"] != nil {
				t.Errorf("allowed by the rules, changes asked: %v", out)
			}
			if n := countKind(app, dispatch.EventReviewHandedOut); n != 0 {
				t.Fatalf("%d hand-out events while changes are asked, want none", n)
			}
			// Nothing asked, not approved: the head is handed to a
			// reviewer start, and to nobody else.
			set(`[]`, `[]`)
			out := ask()
			rev, _ := out["review"].(map[string]any)
			if c.handed && (out["allowed"] != false || rev == nil || rev["status"] != handoutYours) {
				t.Fatalf("nothing asked: %v", out)
			}
			if !c.handed && (out["allowed"] != false || out["review"] != nil || countKind(app, dispatch.EventReviewHandedOut) != 0) {
				t.Fatalf("nothing asked, a session without a start ID: %v", out)
			}
		})
	}
}

// A caller that gives up doesn't make its merge decision read the
// repository's ID as unknown (#1166): the ID is read without the caller's
// cancel, so the decision is made under the repository's own rules.
func TestDecideMergeReadsTheIDForACallerThatGaveUp(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	h := &repoIDHost{}
	withRepoIDs(app, h)
	h.set("acme/app", "42")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := app.decideMerge(ctx, "acme/app", 42); errors.Is(err, settings.ErrRepoIDUnknown) {
		t.Fatalf("a cancelled caller read the ID as unknown: %v", err)
	}
}

// A decision whose repository ID can't be read just now doesn't take the
// place of the one being made for the real ID, and a decision that ends
// after a newer one took its place doesn't remove that one (#1166).
func TestDecideMergeKeepsTheNewerEntry(t *testing.T) {
	t.Parallel()

	_, app, gh := mergeSite(t)
	h := &repoIDHost{}
	withRepoIDs(app, h)
	h.set("acme/app", "42")
	const key = "acme/app#42"
	entry := func() *mergeEntry {
		app.mu.Lock()
		defer app.mu.Unlock()
		return app.merges[key]
	}
	gate := make(chan struct{})
	var open sync.Once
	release := func() { open.Do(func() { close(gate) }) }
	t.Cleanup(release) // a failure below must not leave the read held
	gh.mu.Lock()
	gh.gate = gate
	gh.mu.Unlock()
	first := make(chan error, 1)
	go func() {
		_, err := app.decideMerge(context.Background(), "acme/app", 42)
		first <- err
	}()
	waitUntil(t, "the first decision to start", func() bool { return entry() != nil })
	inFlight := entry()
	// The ID can't be read now: that decision fails, and leaves the one in
	// flight in place.
	h.set("acme/app", "")
	if _, err := app.decideMerge(context.Background(), "acme/app", 42); !errors.Is(err, settings.ErrRepoIDUnknown) {
		t.Fatalf("ID unknown: %v", err)
	}
	if got := entry(); got != inFlight {
		t.Fatalf("entry %+v, want the decision in flight kept", got)
	}
	// A newer decision takes the place (another ID); the first one then
	// fails, and must not remove it.
	newer := &mergeEntry{done: make(chan struct{}), repoID: "github.com/43", at: time.Now()}
	close(newer.done)
	app.mu.Lock()
	app.merges[key] = newer
	app.mu.Unlock()
	gh.mu.Lock()
	gh.fail = githubtest.Attempts // every attempt of the read
	gh.mu.Unlock()
	release()
	if err := <-first; err == nil {
		t.Fatal("the first decision should fail (502)")
	}
	if got := entry(); got != newer {
		t.Fatalf("entry %+v, want the newer decision kept", got)
	}
}

// Past 1,000 reviews the newest can't be read, so nothing is decided from
// the oldest alone: a person's old approval of the head doesn't count while
// their newer "changes requested" is past the cap (#1675).
func TestCanMergeTooManyReviews(t *testing.T) {
	t.Parallel()

	srv, app, h := mergeSite(t)
	review := func(state string, minute int) string {
		return fmt.Sprintf(`{"state":%q,"commit_id":"abc123","user":{"login":"lead"},"submitted_at":"2026-11-01T%02d:%02d:00Z"}`, state, minute/60, minute%60)
	}
	pages := func(full int, last string) []string {
		var out []string
		for p := range full {
			var page []string
			for i := range 100 {
				state := "COMMENTED"
				if p == 0 && i == 0 {
					state = "APPROVED" // the old approval of the head
				}
				page = append(page, review(state, p*100+i))
			}
			out = append(out, "["+strings.Join(page, ",")+"]")
		}
		return append(out, "["+last+"]")
	}
	set := func(p []string) {
		h.mu.Lock()
		h.perm, h.comments, h.revPages = "write", `[]`, p
		h.mu.Unlock()
		app.forgetMerge("acme/app")
	}

	// The old approval alone counts.
	set(pages(1, ""))
	if code, out := canMerge(t, srv.URL, 42); code != http.StatusOK || out["allowed"] != true {
		t.Fatalf("the approval alone: %d %v", code, out)
	}
	// Under the cap: the newest review is read, and it holds the merge.
	set(pages(9, review("CHANGES_REQUESTED", 1000)))
	if code, out := canMerge(t, srv.URL, 42); code != http.StatusOK || out["allowed"] != false {
		t.Fatalf("changes requested in the tenth page: %d %v", code, out)
	}
	// Past the cap: not decided, and the answer says why and what to do:
	// 409 (asking again gets the same answer), not GitHub failing, so
	// nothing is logged as a warning (#2009).
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	set(pages(10, review("CHANGES_REQUESTED", 1100)))
	code, out := canMerge(t, srv.URL, 42)
	const want = "Not decided: this pull request has more than 1,000 reviews, so Mergepace can't read the newest ones. Open a new pull request, or have someone who can bypass the branch's rules merge it by hand."
	if code != http.StatusConflict || out["allowed"] == true || str(out["error"]) != want {
		t.Fatalf("past 1,000 reviews: %d %v", code, out)
	}
	if strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("logged a warning: %s", logs.String())
	}
}

// With review.other_person on, a builder's own GitHub review or verdict
// doesn't count even under a new login (#1989): it is left out by account
// ID, read with the write-access lookup, as a trusted reviewer account's
// approval or a connector session's through Mergepace. Another person's
// still counts, and a claim whose maker has no account ID is matched by
// login, as before.
func TestCanMergeOtherPersonByAccountID(t *testing.T) {
	t.Parallel()

	const (
		revApproves  = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"rev"}}]`
		leadApproves = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"lead"}}]`
		revVerdict   = `[{"body":"**Review on abc123: Approve**","user":{"login":"rev"}}]`
	)
	for _, c := range []struct {
		name              string
		maker             string
		makerID           int64
		reviews, comments string
		allowed           bool
		reviewer          bool  // a reviewer agent's approval needed (verdicts count for it), not a person's
		trusted           bool  // rev is a trusted reviewer account (policy Reviewers)
		session           int64 // the account ID on an approval through Mergepace by connector session rev/x; 0 for none
	}{
		// rev's account (ID 5, in the fake) claimed under its old login.
		{"renamed builder's review", "oldrev", 5, revApproves, `[]`, false, false, false, 0},
		{"renamed builder's verdict", "oldrev", 5, `[]`, revVerdict, false, true, false, 0},
		{"another person's review", "oldrev", 5, leadApproves, `[]`, true, false, false, 0},
		{"another account's claim", "someone", 7, revApproves, `[]`, true, false, false, 0},
		{"another account's claim, verdict", "someone", 7, `[]`, revVerdict, true, true, false, 0},
		// No account ID on the claim: the login still leaves rev out.
		{"builder by login only", "rev", 0, revApproves, `[]`, false, false, false, 0},
		// rev as a trusted reviewer account: left out by its account ID too.
		{"renamed builder as a trusted account", "oldrev", 5, revApproves, `[]`, false, true, true, 0},
		{"another account's claim, trusted account", "someone", 7, revApproves, `[]`, true, true, true, 0},
		// A connector session rev/x, approved by account 8, while the login
		// rev now belongs to the builder's account (5): the write-access
		// check of its login leaves it out. (An approval saved with the
		// builder's own ID, 5, is left out by that ID already.)
		{"connector session whose login is now the builder's", "oldrev", 5, `[]`, `[]`, false, true, false, 8},
		{"connector session, another account's claim", "someone", 7, `[]`, `[]`, true, true, false, 8},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h := mergeSite(t)
			p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}, Review: mergerule.Review{OtherPerson: true}}
			if c.reviewer {
				p.Default = mergerule.Outcome{Kind: mergerule.ReviewerAgent}
			}
			if c.trusted {
				p.Reviewers = []string{"rev"}
			}
			if c.session != 0 {
				app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
				app.Approvals.Add(approvals.Approval{Repo: "acme/app", PR: 42, SHA: "abc123", Agent: "rev/x", At: time.Now(), MakerID: c.session})
			}
			st := settings.From("acme/app", app.Settings.Base)
			st.Merge, st.UpdatedAt = &p, time.Now()
			if err := app.Settings.Set(st); err != nil {
				t.Fatal(err)
			}
			claim := events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: "#1", Maker: c.maker, MakerID: c.makerID, Paths: "web/app.ts"}
			app.Events.UseClaims(savedClaims{list: []events.Event{claim}})
			app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) { return nil, nil }
			h.mu.Lock()
			h.reviews, h.comments = c.reviews, c.comments
			h.mu.Unlock()
			if _, out := canMerge(t, srv.URL, 42); out["allowed"] != c.allowed {
				t.Fatalf("allowed %v, want %v: %v", out["allowed"], c.allowed, out)
			}
		})
	}
}

// With review.other_person on, a review's or verdict's own author ID ties
// it to its account (#1991): the builder's account (9 here) is left out
// even when the login it wrote under now looks up as another account (rev
// is 5 in the fake), with no lookup needed; the lookup's ID still counts
// when the author's own ID isn't the builder's (nothing looser), and a
// builder's own change request isn't another person's in the stats.
func TestCanMergeOtherPersonByAuthorID(t *testing.T) {
	t.Parallel()

	review := func(state string, id int) string {
		return `[{"state":"` + state + `","commit_id":"abc123","user":{"login":"rev","id":` + itoa(id) + `}}]`
	}
	verdict := func(id int) string {
		return `[{"body":"Review on abc123: Approve","user":{"login":"rev","id":` + itoa(id) + `}}]`
	}
	for _, c := range []struct {
		name              string
		makerID           int64
		reviews, comments string
		reviewer          bool // a reviewer agent's approval needed (verdicts count for it)
		allowed, asked    bool
	}{
		{"the builder's review under a login now another's", 9, review("APPROVED", 9), `[]`, false, false, false},
		{"another account's review", 7, review("APPROVED", 11), `[]`, false, true, false},
		{"the login's account built it", 5, review("APPROVED", 11), `[]`, false, false, false},
		{"the builder's verdict under a login now another's", 9, `[]`, verdict(9), true, false, false},
		{"another account's verdict", 7, `[]`, verdict(11), true, true, false},
		{"the builder's own change request", 9, review("CHANGES_REQUESTED", 9), `[]`, false, false, false},
		{"another account's change request", 7, review("CHANGES_REQUESTED", 11), `[]`, false, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h := mergeSite(t)
			p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}, Review: mergerule.Review{OtherPerson: true}}
			if c.reviewer {
				p.Default = mergerule.Outcome{Kind: mergerule.ReviewerAgent}
			}
			st := settings.From("acme/app", app.Settings.Base)
			st.Merge, st.UpdatedAt = &p, time.Now()
			if err := app.Settings.Set(st); err != nil {
				t.Fatal(err)
			}
			claim := events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: "#1", Maker: "oldname", MakerID: c.makerID, Paths: "web/app.ts"}
			app.Events.UseClaims(savedClaims{list: []events.Event{claim}})
			app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) { return nil, nil }
			h.mu.Lock()
			h.reviews, h.comments = c.reviews, c.comments
			h.mu.Unlock()
			if _, out := canMerge(t, srv.URL, 42); out["allowed"] != c.allowed {
				t.Fatalf("allowed %v, want %v: %v", out["allowed"], c.allowed, out)
			}
			f, err := app.prFacts(context.Background(), "acme/app", 42)
			if err != nil {
				t.Fatal(err)
			}
			if f.ChangesAsked != c.asked {
				t.Errorf("changes asked %v, want %v", f.ChangesAsked, c.asked)
			}
		})
	}
}

// With review.other_person on a server without a database, who built a
// pull request can't be read and waiting won't help: the answer says what
// to do instead (#1991).
func TestCanMergeOtherPersonNoDatabase(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}, Review: mergerule.Review{OtherPerson: true}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	app.TaskClaims = nil
	_, out := canMerge(t, srv.URL, 42)
	if msg := str(out["error"]) + str(out["reason"]); out["allowed"] == true || !strings.Contains(msg, "runs without a database") || strings.Contains(msg, "Try again") {
		t.Fatalf("no database: %v", out)
	}
}

// #154: an agent reports the checks it ran on the head of an open pull
// request; a report on another commit is refused and saves nothing, and
// can_merge shows the head's checks with who reported them.
func TestReportChecksShownInCanMerge(t *testing.T) {
	t.Parallel()
	srv, app, _ := mergeSite(t)
	mem := &agentChecksMem{}
	app.AgentChecks = mem
	useRules(t, app, mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}})

	code, out := reportChecksAPI(t, srv.URL, "def456", `[{"name":"tests","result":"passed"}]`)
	if code != http.StatusConflict || !strings.Contains(str(out["error"]), "isn't pull request #42's latest commit: its latest is abc123") {
		t.Fatalf("wrong commit: %d %v", code, out)
	}
	if got, _ := mem.AgentChecks(context.Background(), "acme/app", 42, "def456"); len(got) != 0 {
		t.Fatalf("a report on the wrong commit was saved: %v", got)
	}
	for _, bad := range []string{
		`[]`,
		`[{"name":"tests","result":"green"}]`,
		`[{"name":"[x](http://e)","result":"passed"}]`,
		`[{"name":"tests","result":"passed","summary":"line one\nline two"}]`,
		`[{"name":"tests","result":"passed"},{"name":"Tests","result":"failed"}]`,
		`[{"name":"tests","result":"passed","seconds":-1}]`,
	} {
		if code, out := reportChecksAPI(t, srv.URL, "abc123", bad); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v, want 422", bad, code, out)
		}
	}

	code, out = reportChecksAPI(t, srv.URL, "abc123", `[{"name":"gofmt","result":"passed","seconds":1.5},{"name":"tests","result":"passed","summary":"all 812 passed"}]`)
	if code != http.StatusOK || out["status"] != "reported" || out["head"] != "abc123" || out["checks"] != float64(2) {
		t.Fatalf("report: %d %v", code, out)
	}
	_, out = canMerge(t, srv.URL, 42)
	why := str(out["why"])
	if !strings.Contains(why, "Agent checks on abc123: `gofmt`, `tests` passed, reported by `builder-a`.") {
		t.Fatalf("can_merge why: %q", why)
	}
	list, _ := out["agent_checks"].([]any)
	if len(list) != 2 {
		t.Fatalf("agent_checks: %v", out["agent_checks"])
	}
	first, _ := list[0].(map[string]any)
	if first["name"] != "gofmt" || first["result"] != "passed" || first["seconds"] != 1.5 || first["reported_by"] != "builder-a" {
		t.Errorf("first check: %v", first)
	}
	// Shown, not required: the rules here don't ask for them.
	if out["allowed"] != true {
		t.Errorf("allowed: %v", out)
	}
}
