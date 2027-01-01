package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
)

func TestActivityIsRecorded(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Router.Leases.OnEvent = app.ClaimEvent
	c := noFollow()

	// A claim is taken, then a pull request opens, CI passes, and it merges.
	if _, err := app.Router.Next(context.Background(), "acme/app", "octo/b1"); err != nil {
		t.Fatal(err)
	}
	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`
	at := `"` + time.Now().UTC().Format(time.RFC3339) + `"`
	for _, ev := range []struct{ name, body string }{
		{"pull_request", `{"action":"opened",` + repo + `,"pull_request":{"number":9,"state":"open","body":"Fixes #6","user":{"login":"octo"},"head":{"ref":"claude/settings","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}}`},
		{"workflow_run", `{"action":"completed",` + repo + `,"workflow_run":{"name":"ci","conclusion":"failure","pull_requests":[{"number":9}]}}`},
		{"workflow_run", `{"action":"completed",` + repo + `,"workflow_run":{"name":"ci","conclusion":"success","pull_requests":[{"number":9}]}}`},
		{"workflow_run", `{"action":"completed",` + repo + `,"workflow_run":{"name":"ci","conclusion":"cancelled","pull_requests":[{"number":9}]}}`},
		{"pull_request", `{"action":"closed",` + repo + `,"pull_request":{"number":9,"state":"closed","merged":true,"closed_at":` + at + `,"body":"Fixes #6","user":{"login":"octo"},"head":{"ref":"claude/settings","repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}}`},
		// The merge closes #6: its own issues event releases the claim.
		{"issues", `{"action":"closed",` + repo + `,"issue":{"number":6,"state_reason":"completed","updated_at":` + at + `}}`},
	} {
		if code := deliver(t, srv.URL, ev.name, ev.body, sign("s3cret", ev.body)); code != http.StatusNoContent {
			t.Fatalf("%s: %d", ev.name, code)
		}
	}
	var kinds []string
	for _, e := range pendingOf(app) {
		kinds = append(kinds, e.Kind)
	}
	// The cancelled run is no CI result: it is recorded as a stopped test
	// run (tests_cancelled), not as failing.
	want := []string{events.ClaimGranted, events.PROpened, events.TestRun, events.CIFailed, events.TestRun, events.CIPassed, events.TestRun, events.TestsCancelled, events.PRMerged, events.MergeRecorded, events.RiskyMerged, events.IssueClosed, events.ClaimDone}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("events %v, want %v", kinds, want)
	}
	opened := pendingOf(app)[1]
	if opened.Task != "#6" || opened.Detail != "agent claude/settings" || opened.Agent != "octo" {
		t.Fatalf("opened: %+v", opened)
	}
	// An expired claim is noted.
	app.Router.Leases.Grant("acme/app", "octo/b2", "#7", nil, time.Millisecond, time.Now())
	app.Router.Leases.Expire(time.Now().Add(time.Second))
	if r := app.Events.Recent("acme/app", 1); len(r) != 1 || r[0].Kind != events.ClaimExpired || r[0].Agent != "octo/b2" {
		t.Fatalf("expired: %+v", r)
	}
	// The repository page lists it in words.
	_, body := get(t, c, srv.URL+"/r/acme/app/today")
	for _, s := range []string{"What happened", "b1 took #", "Tests failed on #9 (ci)", "#9 merged (who merged it", "#7 was given back at", "(no news from b2)"} {
		if !strings.Contains(body, s) {
			t.Errorf("activity lacks %q", s)
		}
	}
}

// A task of a connected tracker isn't named "#12", so its pull request is
// recorded with the task an agent claimed: its branch is named after it, or
// the description says it finishes it. Otherwise a finished task reads as
// given back without a pull request, and its page never says it merged.
func TestTrackerTaskNamesItsPullRequest(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Router.Leases.OnEvent = app.ClaimEvent
	claims := map[string]string{}
	for _, task := range []string{"MER-2", "KAN-4"} {
		l, err := app.Router.Leases.Grant("acme/app", "octo/"+task, task, []string{task + ".md"}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		claims[task] = l.ID
	}
	pull := func(number int, action, branch, body string, merged bool) {
		t.Helper()
		b := fmt.Sprintf(`{"action":%q,"repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":%d,"state":"open","merged":%t,"closed_at":%q,"body":%q,"user":{"login":"octo"},"head":{"ref":%q,"repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}}`,
			action, number, merged, time.Now().UTC().Format(time.RFC3339), body, branch)
		if code := deliver(t, srv.URL, "pull_request", b, sign("s3cret", b)); code != http.StatusNoContent {
			t.Fatalf("%s #%d: %d", action, number, code)
		}
	}
	want := map[int]string{1: "MER-2", 2: "KAN-4", 3: "", 4: "#7"}
	bodies := map[int][2]string{ // branch, description
		1: {"MER-2", "Adds a line."},
		2: {"claude/readme", "Fixes KAN-4"},
		3: {"claude/login", "Fixes the login bug"}, // no task is called "the"
		4: {"claude/seven", "Fixes #7, done KAN-4"},
	}
	for n := 1; n <= len(want); n++ {
		pull(n, "opened", bodies[n][0], bodies[n][1], false)
		if id := claims[want[n]]; id != "" { // as agents do once it is open
			if err := app.Router.Leases.Release(id); err != nil {
				t.Fatal(err)
			}
		}
		pull(n, "closed", bodies[n][0], bodies[n][1], true)
	}
	var evs []stats.Event
	for _, e := range pendingOf(app) {
		if (e.Kind == events.PROpened || e.Kind == events.PRMerged) && e.Task != want[e.PR] {
			t.Errorf("%s of #%d is for task %q, want %q", e.Kind, e.PR, e.Task, want[e.PR])
		}
		evs = append(evs, stats.Event{Event: e})
	}
	for _, r := range stats.Tasks(evs, time.Now().Add(time.Second)) {
		if claims[r.Task] != "" && (r.Outcome != stats.TaskPR || want[r.PR] != r.Task) {
			t.Errorf("%s ended as %q with pull request %d, want its own", r.Task, r.Outcome, r.PR)
		}
	}
	// Its page says so too, and names the pull request.
	app.Why = fakeWhy{evs: pendingOf(app)}
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/task/MER-2")
	for _, s := range []string{"Pull request #1", "Merged: it is on main."} {
		if !strings.Contains(body, s) {
			t.Errorf("the task's page lacks %q", s)
		}
	}
}

func pendingOf(app *Server) []events.Event { p, _ := app.Events.Pending(); return p }

func TestEventsAreNotFlooded(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	for i := 0; i < 5; i++ {
		canMerge(t, srv.URL, 42)
		app.forgetPR("acme/app", 42)
	}
	n := 0
	for _, e := range pendingOf(app) {
		if e.Kind == events.CanMerge {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d can_merge events for the same answer, want 1", n)
	}
	// Agent names and tasks with control characters are refused.
	if code, _ := post(t, srv.URL+"/api/v1/next", "tok", `{"repo":"acme/app","agent":"b\u0000ad"}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("NUL in an agent name: %d", code)
	}
	if code, _ := post(t, srv.URL+"/api/v1/claim", "tok", `{"repo":"acme/app","agent":"b1","task":"x\u0000","paths":["a"]}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("NUL in a task: %d", code)
	}
}

// A takeover reads as one in the activity log: the new claim was taken
// over (with how long the old one had been quiet), and the old one wasn't
// given back.
func TestActivityShowsTakeOver(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Router.Leases.OnEvent = app.ClaimEvent
	now := time.Now()
	old, _ := app.Router.Leases.Grant("acme/app", "octo/b1", "#7", []string{"a.go"}, 2*time.Hour, now.Add(-80*time.Minute))
	if _, err := app.Router.Leases.TakeOver([]string{old.ID}, "acme/app", "octo/b2", "#7", []string{"a.go"}, 2*time.Hour, 75*time.Minute, now); err != nil {
		t.Fatal(err)
	}
	recent := app.Events.Recent("acme/app", 2)
	if len(recent) != 2 {
		t.Fatalf("events: %+v", recent)
	}
	var texts []string
	for _, e := range recent {
		texts = append(texts, eventText(e))
	}
	got := strings.Join(texts, " | ")
	for _, want := range []string{"b2 took #7, taken over from b1", "b1's work on #7 was taken over"} {
		if !strings.Contains(got, want) {
			t.Errorf("activity lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "gave back") {
		t.Errorf("a takeover reads as given back: %s", got)
	}
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/today")
	var details []string
	for _, e := range recent {
		details = append(details, e.Kind+":"+e.Detail)
	}
	if g := strings.Join(details, " | "); !strings.Contains(g, "claim_granted:from octo/b1") || !strings.Contains(g, "claim_released:takeover") {
		t.Errorf("event details: %s", g)
	}
	if !strings.Contains(body, "taken over from b1") {
		t.Error("the repository page doesn't show the takeover")
	}
	// A plain release still reads as given back.
	l, _ := app.Router.Leases.Grant("acme/app", "octo/b3", "#8", nil, time.Hour, now)
	app.Router.Leases.Release(l.ID)
	if r := app.Events.Recent("acme/app", 1); len(r) != 1 || eventText(r[0]) != "b3 gave back #8" {
		t.Fatalf("plain release: %+v", r)
	}
}

// #2766: the list says who by role and never shows a start ID, a launcher
// ID or a branch name in its text: they are in the hover.
func TestActivityPlainSentences(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := app.Now()
	run := "octo-owner/builder-a-s-7bce8b85c3"
	app.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: run, Task: "mergepace:fix-main", Detail: "branch claude/fix-main-l-1"})
	app.Events.Add(events.Event{At: now.Add(-50 * time.Minute), Repo: "acme/app", Kind: events.LauncherFixed, Agent: "A launcher", Launcher: "l-6b5eb149c649", Detail: "l-6b5eb149c649 (claude_code_task reviewer, api.anthropic.com)"})
	app.Events.Add(events.Event{At: now.Add(-40 * time.Minute), Repo: "acme/app", Kind: events.CanMerge, Agent: "octo-owner/reviewer-s-d00f23d723", PR: 2753, Detail: "not_yet"})
	app.Events.Add(events.Event{At: now.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.ClaimReleased, Agent: "octo-owner/builder-b-s-1234abcd56", Task: "builder-a-s-a6e9ba6c97/307-usage-limit-settings"})
	rows := app.activityRows("acme/app", "", now)
	if len(rows) != 4 {
		t.Fatalf("%d rows, want 4: %+v", len(rows), rows)
	}
	if rows[0].Text != "Builder gave back the branch for #307" || !strings.Contains(rows[0].Title, "builder-a-s-a6e9ba6c97/307-usage-limit-settings") {
		t.Errorf("branch task line %q, hover %q", rows[0].Text, rows[0].Title)
	}
	rows = rows[1:]
	for _, r := range rows {
		for _, bad := range []string{"-s-", "7bce8b85c3", "d00f23d723", "l-6b5eb149c649", "claude/fix-main", "api.anthropic.com", "octo-owner/"} {
			if strings.Contains(r.Text, bad) {
				t.Errorf("%q shows %q in its text", r.Text, bad)
			}
		}
	}
	if got := rows[0].Text; got != "Reviewer asked to merge #2753: not yet" {
		t.Errorf("reviewer line: %q", got)
	}
	if got := rows[1].Text; got != "The reviewer launcher works again" {
		t.Errorf("launcher line: %q", got)
	}
	if got := rows[2].Text; got != "Builder took mergepace:fix-main" {
		t.Errorf("builder line: %q", got)
	}
	for i, want := range []string{"d00f23d723", "api.anthropic.com", "claude/fix-main-l-1"} {
		if !strings.Contains(rows[i].Title, want) {
			t.Errorf("row %d hover %q lacks %q", i, rows[i].Title, want)
		}
	}
}

// #2766: one run's events a few minutes apart are one line; a later event of
// the same agent, or another run's, starts another.
func TestActivityGroupsARun(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := app.Now()
	run := "octo/builder-a-s-1111aaaa"
	app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: run, Task: "#307"})
	app.Events.Add(events.Event{At: now.Add(-118 * time.Minute), Repo: "acme/app", Kind: events.PROpened, Agent: run, PR: 2754})
	app.Events.Add(events.Event{At: now.Add(-117 * time.Minute), Repo: "acme/app", Kind: events.PROpened, Agent: run, PR: 2754})
	app.Events.Add(events.Event{At: now.Add(-116 * time.Minute), Repo: "acme/app", Kind: events.ClaimReleased, Agent: run, Task: "#307"})
	app.Events.Add(events.Event{At: now.Add(-60 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: run, Task: "#308"}) // an hour later
	app.Events.Add(events.Event{At: now.Add(-59 * time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a-s-2222bbbb", Task: "#309"})
	rows := app.activityRows("acme/app", "", now)
	if len(rows) != 3 {
		t.Fatalf("%d rows, want 3: %+v", len(rows), rows)
	}
	want := "Builder took #307; Builder opened pull request #2754 (2 times); Builder gave back #307"
	if rows[2].Text != want {
		t.Errorf("grouped line %q, want %q", rows[2].Text, want)
	}
	if rows[2].URL != "" {
		t.Errorf("a line about #307 and #2754 links %q", rows[2].URL)
	}
	if !strings.Contains(rows[2].Title, run) {
		t.Errorf("hover %q lacks the run", rows[2].Title)
	}
	// The Report's list reads the same way.
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/report/activity?days=7")
	if !strings.Contains(body, want) {
		t.Errorf("the Report doesn't show the grouped line %q", want)
	}
}

// #3245: a pull request an agent opened with its person's account reads as
// the agent's, from the claim on its task; one with no claim keeps the account.
func TestActivityNamesTheAgentThatOpenedAPull(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := app.Now()
	app.Events.Add(events.Event{At: now.Add(-3 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/reviewer-s-1111aaaa", Task: "#400"})
	app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a-s-2222bbbb", Task: "#307"})
	app.Events.Add(events.Event{At: now.Add(-100 * time.Minute), Repo: "acme/app", Kind: events.PROpened, Agent: "octo-owner", Task: "#307", PR: 3085})
	app.Events.Add(events.Event{At: now.Add(-50 * time.Minute), Repo: "acme/app", Kind: events.PROpened, Agent: "octo-owner", Task: "#999", PR: 3086})
	rows := app.activityRows("acme/app", "", now)
	var got []string
	for _, r := range rows {
		got = append(got, r.Text)
	}
	joined := strings.Join(got, "|")
	if !strings.Contains(joined, "Builder opened pull request #3085") {
		t.Errorf("rows %q lack the agent that opened #3085", got)
	}
	if !strings.Contains(joined, "octo-owner opened pull request #3086") {
		t.Errorf("rows %q lack the account for #3086, which no claim names", got)
	}
}

// #4391: a merge with an audit sentence is one row, in the Merged filter
// and in the full list; one without keeps "Pull request #N merged".
func TestActivityOneRowPerMerge(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := app.Now()
	app.Events.Add(events.Event{At: now.Add(-3 * time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 11, Agent: "octo"})
	app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 12, Agent: "alice"})
	app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.MergeRecorded, PR: 12, Agent: "alice", Detail: "a1b2c3d person none unknown"})
	for _, show := range []string{"merged", ""} {
		rows := app.activityRows("acme/app", show, now)
		if len(rows) != 2 {
			t.Fatalf("filter %q: %d rows, want 2: %+v", show, len(rows), rows)
		}
		if strings.Contains(rows[0].Text, "#12 merged") == strings.Contains(rows[0].Text, "Pull request #12 merged") {
			t.Errorf("filter %q: #12 row %q should be the audit sentence only", show, rows[0].Text)
		}
	}
}
