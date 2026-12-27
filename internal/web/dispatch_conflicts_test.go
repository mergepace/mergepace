package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// An agent's pull request whose head has a merge conflict is one for a
// builder to fix (#536), with its base, its task and whether that task is
// held; a draft, a person's pull request and a conflict on an older head
// aren't. Nothing more is read for it than its task, once per head.
func TestRepoFactsConflicts(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{
			agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour), agentPull(4, "h4", -time.Hour),
			`{"number":6,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"feature/x","sha":"h6","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`,
		}
		h.bodies[1], h.bodies[4] = "Closes #11", "Closes #14"
	})
	conflicted := func(pr int, head string, draft bool) mergeAnswer {
		a := answer(pr, head, github.ChecksNone, mergerule.ReviewerAgent, false)
		a.conflict, a.base, a.conflictAt, a.Draft = true, "main", dispatchNow.Add(-time.Hour), draft
		return a
	}
	h.app.keepAnswer(conflicted(1, "h1", false))
	h.app.keepAnswer(conflicted(2, "old", false)) // an older head
	h.app.keepAnswer(conflicted(3, "h3", true))   // a draft
	h.app.keepAnswer(conflicted(4, "h4", false))
	h.app.keepAnswer(conflicted(6, "h6", false)) // a person's
	if _, err := h.leases.Grant("acme/app", "builder-1", "#14", []string{"a.go"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	f := h.facts(t)
	if len(f.Conflicts) != 2 {
		t.Fatalf("conflicts: %+v", f.Conflicts)
	}
	if c := f.Conflicts[0]; c.PR != 1 || c.Head != "h1" || c.Base != "main" || c.Task != "#11" || c.TaskHeld {
		t.Fatalf("#1: %+v", c)
	}
	if c := f.Conflicts[1]; c.PR != 4 || c.Task != "#14" || !c.TaskHeld {
		t.Fatalf("#4 (task held): %+v", c)
	}
	if len(f.CIFailing) != 0 || len(f.WaitingReview) != 0 || len(f.ReadyToMerge) != 0 {
		t.Fatalf("a conflict is only a conflict: %+v", f)
	}
	// The task is read once per head, not on every run (with only #1, whose
	// decision is kept for its head, nothing else reads the pull request).
	h = newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.bodies[1] = "Closes #11"
	})
	h.app.keepAnswer(conflicted(1, "h1", false))
	h.facts(t)
	h.facts(t)
	if got := h.read("pull"); got != 1 {
		t.Fatalf("task read %d times in two runs, want once", got)
	}
}

// A conflict whose task's claim was given back a moment ago (its pull
// request just opened) starts no builder yet: claim_task refuses the task
// for that long, and a builder refused then isn't started again for the
// same head. Once the moment has passed, it starts.
func TestRepoFactsConflictJustHandedIn(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		released time.Duration // before dispatchNow
		held     bool
	}{
		{"just given back", time.Minute, true},
		{"given back a while ago", 3 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newDispatchHost(t)
			h.set(func() {
				h.pulls = []string{agentPull(1, "h1", -time.Hour)}
				h.bodies[1] = "Closes #11"
			})
			a := answer(1, "h1", github.ChecksNone, mergerule.ReviewerAgent, false)
			a.conflict, a.base, a.conflictAt = true, "main", dispatchNow.Add(-time.Hour)
			h.app.keepAnswer(a)
			at := dispatchNow.Add(-tc.released)
			h.leases.Now = func() time.Time { return at }
			l, err := h.leases.Grant("acme/app", "builder-1", "#11", []string{"a.go"}, time.Hour, at)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.leases.Release(l.ID); err != nil {
				t.Fatal(err)
			}
			h.leases.Now = h.clock
			f := h.facts(t)
			if len(f.Conflicts) != 1 || f.Conflicts[0].TaskHeld != tc.held {
				t.Fatalf("conflicts: %+v, want task held %v", f.Conflicts, tc.held)
			}
		})
	}
}

// The merge decision carries GitHub's mergeable from the pull request it
// reads anyway: false is a conflict with the base branch, since the first
// decision that saw it on the head; null (not worked out yet) and true
// aren't.
func TestDecisionKeepsTheConflict(t *testing.T) {
	t.Parallel()

	ph := &prHost{files: `[{"filename":"web/app.ts"}]`, lines: 40, ci: "success", reviews: `[]`, comments: `[]`, perm: "write",
		headBy: "octo", statuses: `{"state":"pending","total_count":0}`,
		headRepo: `{"full_name":"acme/app"}`, baseRepo: `{"full_name":"acme/app"}`}
	var mu sync.Mutex
	mergeable := "null"
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/pulls/42" {
			ph.serve(w, r)
			return
		}
		rec := httptest.NewRecorder()
		ph.serve(rec, r)
		mu.Lock()
		m := mergeable
		mu.Unlock()
		io.WriteString(w, strings.Replace(rec.Body.String(), `{"number":42,`, `{"number":42,"mergeable":`+m+`,`, 1))
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	clock := dispatchNow
	app.Now = func() time.Time { return clock }
	decide := func(m string) mergeAnswer {
		t.Helper()
		mu.Lock()
		mergeable = m
		mu.Unlock()
		app.forgetMerge("acme/app")
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		app.keepAnswer(ans)
		return ans
	}
	if ans := decide("null"); ans.conflict {
		t.Fatalf("null: %+v", ans)
	}
	if ans := decide("true"); ans.conflict {
		t.Fatalf("true: %+v", ans)
	}
	ans := decide("false")
	if !ans.conflict || ans.base != "main" || !ans.conflictAt.Equal(dispatchNow) {
		t.Fatalf("false: conflict %v with %q since %v", ans.conflict, ans.base, ans.conflictAt)
	}
	clock = clock.Add(time.Hour)
	if ans := decide("false"); !ans.conflict || !ans.conflictAt.Equal(dispatchNow) {
		t.Fatalf("an hour later: conflict %v since %v, want since the first time it was seen", ans.conflict, ans.conflictAt)
	}
	if b, _ := json.Marshal(ans); strings.Contains(string(b), "conflict") || strings.Contains(string(b), "mergeable") {
		t.Fatalf("the answer sends the conflict: %s", b)
	}
	if ans := decide("true"); ans.conflict {
		t.Fatalf("fixed: %+v", ans)
	}
	clock = clock.Add(time.Hour)
	if ans := decide("false"); !ans.conflictAt.Equal(clock) {
		t.Fatalf("a new conflict dates from %v, want %v", ans.conflictAt, clock)
	}
	// Events drop the kept decision just before the next one (a review
	// or comment webhook, a status, changed rules): the time stays.
	first := clock
	clock = clock.Add(time.Hour)
	app.dropHeadAnswers("acme/app", ans.Head)
	app.dropAnswers("acme/app")
	if _, _, ok := app.keptDecision("acme/app", 42); ok {
		t.Fatal("the kept decision should be dropped")
	}
	if ans := decide("false"); !ans.conflict || !ans.conflictAt.Equal(first) {
		t.Fatalf("after a webhook: conflict %v since %v, want the first time it was seen (%v)", ans.conflict, ans.conflictAt, first)
	}
}

// can_merge says what to do about a conflict while the head waits for
// tests: neither waiting nor other rules get it merged. Tests that failed and
// a draft keep their own words.
func TestCanMergeNamesTheConflict(t *testing.T) {
	t.Parallel()

	const conflict = "It conflicts with main: merge main into its branch, fix the conflict and push. Tests may not start on it until then."
	for _, tc := range []struct {
		name      string
		mergeable string
		ci        string
		noRuns    bool
		running   int // commit statuses that still run
		draft     bool
		want      bool
	}{
		{name: "no tests start", mergeable: "false", noRuns: true, want: true},
		{name: "tests of another trigger still run", mergeable: "false", noRuns: true, running: 1, want: true},
		{name: "no conflict", mergeable: "true", noRuns: true},
		{name: "not worked out yet", mergeable: "null", noRuns: true},
		{name: "tests failed", mergeable: "false", ci: "failure"},
		{name: "a draft", mergeable: "false", noRuns: true, draft: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ph := &prHost{files: `[{"filename":"web/app.ts"}]`, lines: 40, ci: tc.ci, noRuns: tc.noRuns, draft: tc.draft, reviews: `[]`, comments: `[]`, perm: "write",
				headBy: "octo", statuses: `{"state":"pending","total_count":` + strconv.Itoa(tc.running) + `}`,
				headRepo: `{"full_name":"acme/app"}`, baseRepo: `{"full_name":"acme/app"}`}
			gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/acme/app/pulls/42" {
					ph.serve(w, r)
					return
				}
				rec := httptest.NewRecorder()
				ph.serve(rec, r)
				io.WriteString(w, strings.Replace(rec.Body.String(), `{"number":42,`, `{"number":42,"mergeable":`+tc.mergeable+`,`, 1))
			}))
			t.Cleanup(gh.Close)
			app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			app.Now = func() time.Time { return dispatchNow }
			ans, err := app.decideMerge(context.Background(), "acme/app", 42)
			if err != nil {
				t.Fatal(err)
			}
			if ans.Allowed || ans.Draft != tc.draft || ans.Needs == "" {
				t.Fatalf("%+v", ans)
			}
			if got := ans.Needs == conflict; got != tc.want {
				t.Errorf("needs %q", ans.Needs)
			}
			// The check on the pull request says it too.
			check := app.checkDraftOf(ans, false)
			if got := strings.HasSuffix(check.Message.Title(), "it conflicts with main"); got != tc.want {
				t.Errorf("the check is titled %q", check.Message.Title())
			}
		})
	}
}

// Conflict fixes are on unless the repository turns them off (conflicts):
// off, no fixer is made for a conflicted pull request.
func TestRepoFactsConflictsOff(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, value string
		want        int
	}{{"default", "on", 1}, {"not set", "", 1}, {"off", "off", 0}, {"unreadable", "maybe", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newDispatchHost(t)
			h.set(func() {
				h.pulls = []string{agentPull(1, "h1", -time.Hour)}
				h.bodies[1] = "Closes #11"
			})
			a := answer(1, "h1", github.ChecksNone, mergerule.ReviewerAgent, false)
			a.conflict, a.base, a.conflictAt = true, "main", dispatchNow.Add(-time.Hour)
			h.app.keepAnswer(a)
			h.app.Router.Config.Conflicts = tc.value
			if f := h.facts(t); len(f.Conflicts) != tc.want {
				t.Fatalf("conflicts %q: %+v, want %d", tc.value, f.Conflicts, tc.want)
			}
		})
	}
}

// An agent's pull request held only because main moved under it (#3757)
// is handed to a builder like a conflict (#3806), once per head, and only
// while conflict fixes are on. A person's pull request, a draft, a hold
// for another pull request or for a read that failed, and a hold on an
// older head aren't.
func TestRepoFactsMovedBase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		person   bool
		draft    bool
		moved    bool
		unread   bool // no review of the head yet (its approvals are not in)
		holdHead string
		setting  string
		freshOff bool // the repository turned fresh base off after the hold was saved (#4923)
		want     int
	}{
		{name: "moved", moved: true, holdHead: "h1", setting: "on", want: 1},
		{name: "fresh base off, old hold", moved: true, holdHead: "h1", freshOff: true, want: 0},
		{name: "default setting", moved: true, holdHead: "h1", want: 1},
		{name: "conflicts off", moved: true, holdHead: "h1", setting: "off", want: 0},
		{name: "review not in yet", moved: true, unread: true, holdHead: "h1", want: 0},
		{name: "waits for another pull request", moved: false, holdHead: "h1", want: 0},
		{name: "older head", moved: true, holdHead: "old", want: 0},
		{name: "draft", draft: true, moved: true, holdHead: "h1", want: 0},
		{name: "a person's pull request", person: true, moved: true, holdHead: "h1", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newDispatchHost(t)
			h.set(func() {
				if tc.person {
					h.pulls = []string{`{"number":1,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"feature/x","sha":"h1","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`}
				} else {
					h.pulls = []string{agentPull(1, "h1", -time.Hour)}
				}
				h.bodies[1] = "Closes #11"
			})
			a := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, !tc.unread)
			a.base, a.Draft = "main", tc.draft
			h.app.keepAnswer(a)
			h.app.noteFreshHeld(&mergeAnswer{Repo: "acme/app", PR: 1, Head: tc.holdHead}, "Waiting: main moved under this pull request", "why", "needs", tc.moved)
			if tc.setting != "" {
				h.app.Router.Config.Conflicts = tc.setting
			}
			if tc.freshOff {
				h.app.Config.Merge.FreshBase = mergerule.FreshBaseOff()
			}
			f := h.facts(t)
			if len(f.Conflicts) != tc.want {
				t.Fatalf("conflicts: %+v, want %d", f.Conflicts, tc.want)
			}
			if tc.want == 1 {
				if c := f.Conflicts[0]; !c.Moved || c.PR != 1 || c.Head != "h1" || c.Base != "main" || c.Task != "#11" {
					t.Fatalf("conflict: %+v", c)
				}
			}
		})
	}
}

// An agent's pull request held only because main moved is updated by
// Mergepace itself (#3856): no builder is asked for. With several such
// pull requests only the one holding the "next to merge" slot is updated
// (#5116): one call, not three, so its tests aren't wasted when the first
// to go green merges. When it merges the next one is updated. One try per
// head; a refusal (a conflict, or a head that moved) leaves it to a builder.
func TestRepoFactsMovedBaseUpdatedByMergepace(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Config.BranchUpdates, h.app.Router.Config.BranchUpdates = "on", "on"
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour)}
		h.files = map[int]string{}
		h.files[1] = `[{"filename":"internal/web/a.go","status":"modified"}]`
		h.files[2] = `[{"filename":"internal/web/a.go","status":"modified"}]`
		h.files[3] = `[{"filename":"internal/web/a.go","status":"modified"}]`
		h.bodies[1], h.bodies[2], h.bodies[3] = "Closes #11", "Closes #12", "Closes #13"
		h.updateStatus = map[int]int{1: http.StatusAccepted, 2: http.StatusAccepted, 3: http.StatusUnprocessableEntity}
		h.counts = map[int]int{3: 1} // #3's head is still h3 when it is read again after the refusal (#3908)
	})
	for i, head := range []string{"h1", "h2", "h3"} {
		a := answer(i+1, head, github.ChecksPassing, mergerule.ReviewerAgent, true)
		a.base = "main"
		h.app.keepAnswer(a)
		h.app.noteFreshHeld(&mergeAnswer{Repo: "acme/app", PR: i + 1, Head: head}, "Waiting: main moved under this pull request", "why", "needs", true)
	}
	calls := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return strings.Join(h.updates, ",")
	}
	f := h.facts(t)
	if got := calls(); got != "1@h1" {
		t.Fatalf("update-branch calls: %q, want only the pull request holding the slot", got)
	}
	if len(f.Conflicts) != 0 {
		t.Fatalf("a waiting pull request gets no builder: %+v", f.Conflicts)
	}
	// Asked again, nothing is tried twice and nobody else is updated.
	h.facts(t)
	if got := calls(); got != "1@h1" {
		t.Fatalf("update-branch calls after a second run: %q", got)
	}
	// #1 merges: the slot passes to #2, then #3 (its update is refused: a
	// builder).
	merge := func(pr int, keep ...string) {
		h.set(func() { h.pulls = keep })
		h.app.Events.Add(events.Event{At: h.app.Now().Add(time.Second), Repo: "acme/app", Kind: events.PRMerged, PR: pr})
	}
	merge(1, agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour))
	h.facts(t)
	if got := calls(); got != "1@h1,2@h2" {
		t.Fatalf("update-branch calls after #1 merged: %q", got)
	}
	merge(2, agentPull(3, "h3", -time.Hour))
	f = h.facts(t)
	if got := calls(); got != "1@h1,2@h2,3@h3" {
		t.Fatalf("update-branch calls after #2 merged: %q", got)
	}
	if len(f.Conflicts) != 1 || f.Conflicts[0].PR != 3 || !f.Conflicts[0].Moved {
		t.Fatalf("conflicts: %+v", f.Conflicts)
	}
}

// A real merge conflict isn't held by the "next to merge" slot: its builder
// is started at once, while another pull request holds the slot (#5116).
func TestRepoFactsConflictNotHeldBySlot(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Config.BranchUpdates, h.app.Router.Config.BranchUpdates = "on", "on"
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		h.files = map[int]string{1: `[{"filename":"internal/web/a.go","status":"modified"}]`, 2: `[{"filename":"internal/web/b.go","status":"modified"}]`}
		h.bodies[1], h.bodies[2] = "Closes #11", "Closes #12"
		h.updateStatus = map[int]int{1: http.StatusAccepted}
	})
	a := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, true)
	a.base = "main"
	h.app.keepAnswer(a)
	h.app.noteFreshHeld(&mergeAnswer{Repo: "acme/app", PR: 1, Head: "h1"}, "Waiting: main moved under this pull request", "why", "needs", true)
	c := answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, true)
	c.base, c.conflict = "main", true
	h.app.keepAnswer(c)
	f := h.facts(t)
	if len(f.Conflicts) != 1 || f.Conflicts[0].PR != 2 || f.Conflicts[0].Moved {
		t.Fatalf("conflicts: %+v, want a builder for #2's conflict", f.Conflicts)
	}
	h.mu.Lock()
	got := strings.Join(h.updates, ",")
	h.mu.Unlock()
	if got != "1@h1" {
		t.Fatalf("update-branch calls: %q", got)
	}
}

// A head whose tests passed and whose review isn't in yet is handed to a
// reviewer even though main moved since, and nothing catches it up first:
// the update would restart its CI and delay the review (#5056).
func TestRepoFactsMovedBaseBeforeReviewGoesToReviewer(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Config.BranchUpdates, h.app.Router.Config.BranchUpdates = "on", "on"
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.bodies[1] = "Closes #11"
	})
	a := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	a.base = "main"
	h.app.keepAnswer(a)
	h.app.noteFreshHeld(&mergeAnswer{Repo: "acme/app", PR: 1, Head: "h1"}, "Waiting: main moved under this pull request", "why", "needs", true)
	f := h.facts(t)
	h.mu.Lock()
	updates := len(h.updates)
	h.mu.Unlock()
	if updates != 0 || len(f.Conflicts) != 0 {
		t.Fatalf("catch-up before the review: updates %d, conflicts %+v", updates, f.Conflicts)
	}
	if len(f.WaitingReview) != 1 || f.WaitingReview[0].PR != 1 {
		t.Fatalf("waiting for a reviewer: %+v", f.WaitingReview)
	}
}
