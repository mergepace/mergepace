package web

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Issue #152: the "Stuck now" card sits right under the tiles, one line
// per item, most urgent (longest stuck) first, each with what to do.
func TestRepoLiveStuckCard(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	waitingReview(app, 80*time.Minute)
	app.Router.Leases.Grant("acme/app", "octo/builder-a", "#9", []string{"x.go"}, 2*time.Hour, time.Now().Add(-45*time.Minute))
	code, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	review := "Tests passed on PR #2 1 h 20 min ago, and it still needs a reviewer agent's approval (0 so far)."
	quiet := "#9 is held by octo/builder-a, which is quiet for 45 min."
	for _, w := range []string{"Needs you", review, "Start the reviewer, or check it's running.", quiet} {
		if !strings.Contains(body, html.EscapeString(w)) {
			t.Errorf("page doesn't say %q:\n%s", w, body)
		}
	}
	for _, w := range []string{`href="https://github.com/acme/app/pull/2"`, `href="https://github.com/acme/app/issues/9"`, "Waiting since <time datetime="} {
		if !strings.Contains(body, w) {
			t.Errorf("page has no %s:\n%s", w, body)
		}
	}
	working, card, first, second := strings.Index(body, "Working now"), strings.Index(body, "Needs you"),
		strings.Index(body, html.EscapeString(review)), strings.Index(body, html.EscapeString(quiet))
	if !(working < card && card < first && first < second) { // Right now, then Needs you
		t.Errorf("order: card %d, review %d, quiet claim %d, working now %d", card, first, second, working)
	}
	if strings.Contains(body, "Nothing is stuck.") {
		t.Error("page says nothing is stuck")
	}
}

// #1778: a pull request whose rule needs 2 reviewer agents, approved by a
// reviewer Mergepace started, says on the board that Mergepace's own
// starts count as one, with the three fixes and a link to the Rules page
// (not its raw address).
func TestRepoLiveStuckNeedsTwoLinksRules(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "passing",
		Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}, Needs: "Waiting for a review of this commit."}})
	app.Events.Add(events.Event{At: now.Add(-80 * time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 2, Detail: "test"})
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: dispatch.StartApprovedWhy(2, false), Since: now.Add(-time.Hour), Code: dispatch.HeldStartApproved, PR: 2}}
	}
	code, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	inOrder(t, body, "Needs you", `href="/r/acme/app/rules">Open the Rules page</a>`,
		html.EscapeString("PR #2 needs 2 reviewer agents, but Mergepace's own starts count as one"), html.EscapeString(stuck.StartsCountAsOneFix))
	if strings.Contains(body, "Rules: /r/") {
		t.Errorf("page shows the raw Rules address:\n%s", body)
	}
}

func TestRepoLiveNothingStuck(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	waitingReview(app, 20*time.Minute) // not yet an hour
	code, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if code != http.StatusOK || !strings.Contains(body, "Needs you") || !strings.Contains(body, "What needs you next shows up here.") {
		t.Fatalf("%d\n%s", code, body)
	}
}

// What the event log and the kept decisions say about pull requests.
func TestStuckPRs(t *testing.T) {
	t.Parallel()

	now := time.Now()
	st := route.Status{InFlight: []route.InFlight{{Source: "PR #2", PR: 2}, {Source: "PR #3", PR: 3}, {Source: "PR #4", PR: 4}, {Source: "claim", PR: 0}}}
	for name, c := range map[string]struct {
		ans    mergeAnswer
		events []events.Event
		change *time.Time // the dispatcher's read: changes asked on the head
		want   string     // the kind for PR #2, "" for none
	}{
		"approved, not merged": {
			ans:    mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.AgentMerges}, Allowed: true}},
			events: []events.Event{{At: now.Add(-40 * time.Minute), Kind: events.MergeCheck, PR: 2, Detail: "success"}},
			want:   stuck.ApprovedNotMerged},
		"allowed, but since when is unknown": {
			ans:  mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.AgentMerges}, Allowed: true}},
			want: ""},
		"changes asked on the head": {
			ans:    mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}},
			change: new(now.Add(-3 * time.Hour)),
			want:   stuck.ChangesNotFixed},
		"people, 1 of 2": {
			ans: mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 2},
				Needs: "2 people approve on GitHub (1 so far). An agent must not merge it."}},
			events: []events.Event{{At: now.Add(-2 * time.Hour), Kind: events.CIPassed, PR: 2}},
			want:   stuck.ReviewWaiting},
		"opened by a person": {
			ans: mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 1}}},
			events: []events.Event{{At: now.Add(-2 * time.Hour), Kind: events.CIPassed, PR: 2},
				{At: now.Add(-3 * time.Hour), Kind: events.PROpened, PR: 2, Detail: "person feature"}},
			want: ""},
		"reviewer agent, none started or handed: review_not_started (#664)": {
			ans: mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
				Needs: "A reviewer agent approves (0 so far)."}},
			events: []events.Event{{At: now.Add(-2 * time.Hour), Kind: events.CIPassed, PR: 2}},
			want:   stuck.ReviewNotStarted},
		"reviewer agent, handed out on an older head: review_not_started": {
			ans: mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
				Needs: "A reviewer agent approves (0 so far)."}},
			events: []events.Event{
				dispatch.HandoutEvent("", dispatch.Handout{PR: 2, Head: "old999", Agent: "octo/rev", At: now.Add(-90 * time.Minute)}),
				{At: now.Add(-2 * time.Hour), Kind: events.CIPassed, PR: 2},
			},
			want: stuck.ReviewNotStarted},
		"reviewer agent, handed out on the head: review_waiting": {
			ans: mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
				Needs: "A reviewer agent approves (0 so far)."}},
			events: []events.Event{
				dispatch.HandoutEvent("", dispatch.Handout{PR: 2, Head: "abc123", Agent: "octo/rev", At: now.Add(-90 * time.Minute)}),
				{At: now.Add(-2 * time.Hour), Kind: events.CIPassed, PR: 2},
			},
			want: stuck.ReviewWaiting},
		"reviewer agent approved, waits only for agent checks: nothing (#154)": {
			ans: mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, ChecksOnly: true,
				Needs: "Agents report their checks on the head, all passed."}},
			events: []events.Event{{At: now.Add(-2 * time.Hour), Kind: events.CIPassed, PR: 2}},
			want:   ""},
		"people approved, wait only for agent checks: nothing (#154)": {
			ans: mergeAnswer{CI: "passing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 1}, ChecksOnly: true,
				Needs: "Agents report their checks on the head, all passed."}},
			events: []events.Event{{At: now.Add(-2 * time.Hour), Kind: events.CIPassed, PR: 2}},
			want:   ""},
		"CI stopped on the head, sitting: ci_stopped (#947)": {
			ans:    mergeAnswer{CI: github.ChecksStopped, Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}},
			events: []events.Event{{At: now.Add(-40 * time.Minute), Kind: events.MergeCheck, PR: 2, Detail: "in_progress"}},
			want:   stuck.CIStopped},
		"CI stopped on the head, just now: nothing yet": {
			ans:    mergeAnswer{CI: github.ChecksStopped, Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}},
			events: []events.Event{{At: now.Add(-10 * time.Minute), Kind: events.MergeCheck, PR: 2, Detail: "in_progress"}},
			want:   ""},
		"tests failing, since when not known": {
			ans:    mergeAnswer{CI: "failing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}},
			events: []events.Event{{At: now.Add(-2 * time.Hour), Kind: events.CIPassed, PR: 2}},
			want:   ""},
		"tests failing, nobody on it: failing_not_fixed (#965)": {
			ans:    mergeAnswer{CI: "failing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}},
			events: []events.Event{{At: now.Add(-160 * time.Minute), Kind: events.CIFailed, PR: 2}, {At: now.Add(-3 * time.Hour), Kind: events.CIPassed, PR: 2}},
			want:   stuck.FailingNotFixed},
		"tests failing, just now": {
			ans:    mergeAnswer{CI: "failing", Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}},
			events: []events.Event{{At: now.Add(-10 * time.Minute), Kind: events.CIFailed, PR: 2}},
			want:   ""},
		"tests failing on a draft": {
			ans:    mergeAnswer{CI: "failing", Draft: true, Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}},
			events: []events.Event{{At: now.Add(-2 * time.Hour), Kind: events.CIFailed, PR: 2}},
			want:   ""},
	} {
		app, _ := boardServer(t)
		c.ans.Repo, c.ans.PR, c.ans.Head, c.ans.Checked = "acme/app", 2, "abc123", now
		app.keepAnswer(c.ans)
		if c.change != nil {
			q := app.queue()
			q.mu.Lock()
			q.dispatch.seen.put(checkKey("acme/app", 2), reviewSeen{head: "abc123", change: &dispatch.ChangeRequest{PR: 2, ReviewAt: *c.change}})
			q.mu.Unlock()
		}
		for i := len(c.events) - 1; i >= 0; i-- { // oldest first
			e := c.events[i]
			e.Repo = "acme/app"
			app.Events.Add(e)
		}
		var got []string
		for _, it := range app.stuckNow(context.Background(), "acme/app", st, nil) {
			got = append(got, it.Kind+" "+it.Ref+": "+it.Why)
		}
		switch {
		case c.want == "" && len(got) > 0:
			t.Errorf("%s: got %q, want nothing", name, got)
		case c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], c.want+" PR #2: ")):
			t.Errorf("%s: got %q, want %s on PR #2", name, got, c.want)
		}
		if name == "people, 1 of 2" && len(got) == 1 && !strings.Contains(got[0], "it still needs 2 people's approvals (1 so far)") {
			t.Errorf("%s: %q", name, got[0])
		}
	}
}

// Where no connection starts reviewers, a head that waits for one is said so
// (one item, with what to do), not that Mergepace starts reviewers. A
// connection with the role, a reviewer session waiting for work, or
// connections that can't be read keep the item of the head itself.
func TestStuckNowSaysNothingStartsReviewers(t *testing.T) {
	t.Parallel()
	builder := launcher.Launcher{ID: "l-1", Repo: "acme/app", Role: launcher.RoleBuilder}
	both := launcher.Launcher{ID: "l-2", Repo: "acme/app", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}}
	for name, c := range map[string]struct {
		store   *launchStore
		session bool // a reviewer session waits for work
		want    string
	}{
		"no connection at all":        {store: &launchStore{}, want: stuck.StartBlocked},
		"only a builder's":            {store: &launchStore{ls: []launcher.Launcher{builder}}, want: stuck.StartBlocked},
		"one that reviews too":        {store: &launchStore{ls: []launcher.Launcher{builder, both}}, want: stuck.ReviewNotStarted},
		"a reviewer session waits":    {store: &launchStore{}, session: true, want: stuck.ReviewNotStarted},
		"levels that can't be read":   {store: &launchStore{unknown: true}, want: stuck.ReviewNotStarted},
		"a server without a database": {want: stuck.ReviewNotStarted},
	} {
		app, _ := boardServer(t)
		now := time.Now()
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "passing",
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Needs: "A reviewer agent approves (0 so far)."}})
		app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.CIPassed, PR: 2})
		if c.store != nil {
			app.Launch.Store = c.store
		}
		if c.session {
			app.hub.mu.Lock()
			app.hub.init()
			app.hub.add(&waiter{key: agenttoken.Claims{Nonce: "k1", Role: "reviewer"}, tiers: map[string]bool{"standard": true},
				repos: map[string]bool{"acme/app": true}, slots: 1, got: make(chan *offer, 1)})
			app.hub.mu.Unlock()
		}
		items := app.stuckNow(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #2", PR: 2}}}, nil)
		if len(items) != 1 || items[0].Kind != c.want {
			t.Errorf("%s: %+v, want one %s", name, items, c.want)
			continue
		}
		if c.want == stuck.StartBlocked && (items[0].Fix != stuck.NoReviewerFix || !slices.Equal(items[0].Refs, []string{"PR #2"})) {
			t.Errorf("%s: %+v", name, items[0])
		}
	}
}

// After quiet days the first new task isn't called stuck: what stands still
// counts from when it was written.
func TestStuckNowCountsFromTheNewTask(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	now := time.Now()
	app.Events.Add(events.Event{At: now.Add(-50 * time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 1})
	app.Events.Add(events.Event{At: now.Add(-50 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder", Task: "#1"})
	kinds := func(written time.Time) (out []string) {
		for _, it := range app.stuckNow(context.Background(), "acme/app", route.Status{}, &route.Queue{Ready: 1, ReadySince: written}) {
			out = append(out, it.Kind)
		}
		return out
	}
	if got := kinds(now.Add(-time.Minute)); len(got) != 0 {
		t.Errorf("a task written a minute ago: %v, want nothing stuck", got)
	}
	if got := kinds(now.Add(-7 * time.Hour)); !slices.Contains(got, stuck.NoAgent) || !slices.Contains(got, stuck.NoMerges) {
		t.Errorf("a task written 7 hours ago: %v, want no_agent and no_merges", got)
	}
}

// #401: a "Request changes" verdict on the head, read by the merge check
// with no dispatcher record, shows as changes_not_fixed (since the verdict),
// never as "could be merged", even when the rules let it merge. A newer
// push clears it.
func TestStuckChangesAskedFromTheMergeCheck(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	st := settings.From("acme/app", app.Settings.Base)
	st.Merge, st.UpdatedAt = &p, time.Now()
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	asked := now.Add(-3 * time.Hour).UTC().Truncate(time.Second)
	at := asked.Format(time.RFC3339)
	h.mu.Lock()
	h.comments = `[{"body":"Review on abc123: Request changes","user":{"login":"rev"},"created_at":"` + at + `","updated_at":"` + at + `"}]`
	h.mu.Unlock()
	app.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.MergeCheck, PR: 42, Detail: "success"})
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil || !ans.Allowed {
		t.Fatalf("decision: %+v %v, want allowed", ans, err)
	}
	app.keepAnswer(ans)
	inFlight := route.Status{InFlight: []route.InFlight{{Source: "PR #42", PR: 42}}}
	items := app.stuckNow(context.Background(), "acme/app", inFlight, nil)
	if len(items) != 1 || items[0].Kind != stuck.ChangesNotFixed || items[0].Ref != "PR #42" || !items[0].Since.Equal(asked) {
		t.Fatalf("changes asked on the head: %+v, want changes_not_fixed since %v", items, asked)
	}

	// The dispatcher read an older head: the merge check's reading of the
	// current head still counts.
	q := app.queue()
	q.mu.Lock()
	q.dispatch.seen.put(checkKey("acme/app", 42), reviewSeen{head: "old999"})
	q.mu.Unlock()
	if items := app.stuckNow(context.Background(), "acme/app", inFlight, nil); len(items) != 1 || items[0].Kind != stuck.ChangesNotFixed {
		t.Fatalf("dispatcher on an older head: %+v", items)
	}

	// A newer push: its decision has nothing asked on the new head.
	next := ans
	next.Head, next.changesAsked, next.changesAskedAt = "def456", false, time.Time{}
	app.keepAnswer(next)
	if items := app.stuckNow(context.Background(), "acme/app", inFlight, nil); len(items) != 1 || items[0].Kind != stuck.ApprovedNotMerged {
		t.Fatalf("after a newer push: %+v, want approved_not_merged", items)
	}
}

// Only a task missing the task label shows what it waits for: a labelled
// task that is taken or whose files are busy isn't ready either, and
// "Add the task label back" would be wrong for it (PR #159's reviews).
func TestStuckTaskAfterOnlyWithoutLabel(t *testing.T) {
	t.Parallel()

	done := []stuck.Dep{{Ref: "#4", Done: true, DoneAt: time.Now().Add(-time.Hour)}}
	f := stuck.Facts{Now: time.Now(), Tasks: []stuck.Task{stuckTask("#7", true, false, done)}}
	if items := stuck.Find(f); len(items) != 0 {
		t.Fatalf("labelled task: %+v", items)
	}
	f.Tasks = []stuck.Task{stuckTask("#7", false, false, done)}
	if items := stuck.Find(f); len(items) != 1 || items[0].Kind != stuck.WaitingDone || items[0].Ref != "#7" {
		t.Fatalf("task without the label: %+v", items)
	}
}

// Tests failing on main count from when this server first saw them fail.
func TestMainRedSince(t *testing.T) {
	t.Parallel()

	r := newRedTracker(maxRedRepos)
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	if got := r.since("acme/app", false, t0); !got.IsZero() {
		t.Fatalf("green: %v", got)
	}
	if got := r.since("acme/app", true, t0); !got.Equal(t0) {
		t.Fatalf("first red: %v", got)
	}
	if got := r.since("Acme/App", true, t0.Add(time.Hour)); !got.Equal(t0) {
		t.Fatalf("still red: %v, want %v", got, t0)
	}
	r.since("acme/app", false, t0.Add(2*time.Hour))
	if got := r.since("acme/app", true, t0.Add(3*time.Hour)); !got.Equal(t0.Add(3 * time.Hour)) {
		t.Fatalf("red again: %v", got)
	}
}

// repo_status lists what is stuck, and "stuck": [] when nothing is.
func TestConnectorStatusStuck(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "read")
	botIsAnAgent(app)
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	var status *mcp.Tool
	tools := app.mcpTools(httptest.NewRequest("POST", "/mcp", nil))
	for i := range tools {
		if tools[i].Name == "repo_status" {
			status = &tools[i]
		}
	}
	if status == nil {
		t.Fatal("no repo_status tool")
	}
	read := func() []map[string]any {
		out, err := status.Call(ctx, json.RawMessage(`{"repo":"acme/app"}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(out)
		var got struct {
			Stuck []map[string]any `json:"stuck"`
		}
		if err := json.Unmarshal(b, &got); err != nil || got.Stuck == nil {
			t.Fatalf("no stuck list: %s", b)
		}
		return got.Stuck
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("nothing stuck yet: %v", got)
	}
	waitingReview(app, 2*time.Hour)
	got := read()
	if len(got) != 1 || got[0]["kind"] != stuck.ReviewWaiting || got[0]["ref"] != "PR #2" || got[0]["since"] == "" ||
		got[0]["fix"] != "Start the reviewer, or check it's running." || !strings.HasPrefix(got[0]["why"].(string), "Tests passed on PR #2 2 h ago") {
		t.Fatalf("repo_status stuck: %v", got)
	}
}

// GET /api/v1/status answers what repo_status does.
func TestAPIStatusStuck(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.APIToken = "t0ken"
	waitingReview(app, 2*time.Hour)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/status?repo=acme/app", nil)
	req.Header.Set("Authorization", "Bearer t0ken")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Repo  string       `json:"repo"`
		Stuck []stuck.Item `json:"stuck"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %v", resp.StatusCode, err)
	}
	if got.Repo != "acme/app" || len(got.Stuck) != 1 || got.Stuck[0].Kind != stuck.ReviewWaiting {
		t.Fatalf("got %+v", got)
	}
	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/api/v1/status", nil)
	req.Header.Set("Authorization", "Bearer t0ken")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("without repo: %d", resp2.StatusCode)
	}
}

// The dispatcher read the head and found nothing asked; the merge check
// read it later and found a "Request changes": the later reading wins. An
// older merge check doesn't override the dispatcher's, unless the
// dispatcher read a full comment list (reviewSeen.full): it couldn't tell,
// so the check's request stands.
func TestChangesAskedPrefersTheNewerReading(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := time.Now()
	asked := now.Add(-2 * time.Hour)
	ans := mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now.Add(-time.Hour), changesAsked: true, changesAskedAt: asked}
	seen := func(read time.Time) {
		q := app.queue()
		q.mu.Lock()
		q.dispatch.seen.put(checkKey("acme/app", 2), reviewSeen{head: "abc123", read: read})
		q.mu.Unlock()
	}
	seen(now.Add(-3 * time.Hour)) // dispatcher read first, saw nothing
	if got := app.changesAskedOn(ans); !got.Equal(asked) {
		t.Fatalf("older dispatcher reading: %v, want the merge check's %v", got, asked)
	}
	seen(now) // dispatcher read after the check, saw nothing
	if got := app.changesAskedOn(ans); !got.IsZero() {
		t.Fatalf("newer dispatcher reading: %v, want nothing asked", got)
	}
	// Read after the check, but from a full comment list: not known, so
	// the check's request stands.
	q := app.queue()
	q.mu.Lock()
	q.dispatch.seen.put(checkKey("acme/app", 2), reviewSeen{head: "abc123", read: now, full: true})
	q.mu.Unlock()
	if got := app.changesAskedOn(ans); !got.Equal(asked) {
		t.Fatalf("reading from a full list: %v, want the merge check's %v", got, asked)
	}
}

// A reason the dispatcher has held agents back for 10 minutes or more is a
// "Stuck now" item with its fix, on repo_status and on the page; a newer
// one isn't.
func TestStuckHeldReason(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{
			{Why: "Today's 24 starts are used up.", Since: now.Add(-3 * time.Hour), Code: dispatch.HoldBudget},
			{Why: "no launcher is working: each is paused", Since: now.Add(-5 * time.Minute)},
		}
	}
	items := app.stuckNow(context.Background(), "acme/app", route.Status{}, nil)
	if len(items) != 1 || items[0].Kind != stuck.Held || items[0].Ref != "acme/app" ||
		items[0].Why != "Today's 24 starts are used up." ||
		items[0].Fix != "Raise “Agent starts a day” on Team › How much agents may do, or wait until the oldest start is a day old." {
		t.Fatalf("stuck: %+v", items)
	}
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	for _, w := range []string{"Today's 24 starts are used up.", "Raise “Agent starts a day” on Team › How much agents may do"} {
		if !strings.Contains(body, html.EscapeString(w)) {
			t.Errorf("page doesn't say %q", w)
		}
	}
	if strings.Contains(body, "Fix or resume the launcher") {
		t.Error("page shows a reason held for only 5 minutes")
	}
}

// A code host hold's reset reaches its fix (#1419).
func TestStuckHeldCodeHostReset(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	until := now.Add(time.Minute)
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: "The code host's API budget is low.", Since: now.Add(-time.Hour), Code: dispatch.HoldCodeHostLimit, Resets: until}}
	}
	items := app.stuckNow(context.Background(), "acme/app", route.Status{}, nil)
	if len(items) != 1 || items[0].Fix != "Wait for the reset at 09:01 UTC: Mergepace starts agents again by itself then." {
		t.Fatalf("stuck: %+v", items)
	}
}
