package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// Closing an issue records its reason; a reason Mergepace doesn't know is
// not guessed, and task_closed (docs tasks) is left alone.
func TestWebhookRecordsIssueClosed(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	for i, reason := range []string{"completed", "not_planned", "duplicate", "", "later"} {
		deliverOK(t, srv.URL, "issues", issueHook("closed", reason, "", "", "", now.Add(time.Duration(i)*time.Second)))
	}
	// A redelivery of the first one adds nothing.
	deliverOK(t, srv.URL, "issues", issueHook("closed", "completed", "", "", "", now))
	if got, want := eventDetails(statsEvents(app, events.IssueClosed)), []string{"#12/0 completed", "#12/0 not_planned", "#12/0 duplicate"}; !slices.Equal(got, want) {
		t.Errorf("issue_closed = %q, want %q", got, want)
	}
	if got := statsEvents(app, events.TaskClosed); len(got) != 0 {
		t.Errorf("task_closed events: %+v", got)
	}
}

// The question label set or removed on a task (an issue with the task
// label) is recorded; other labels and other issues are not.
func TestWebhookRecordsTaskQuestion(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	ready, question, other := `{"name":"agent-ready"}`, `{"name":"needs-answer"}`, `{"name":"bug"}`
	lab := func(name string) string { return `"label":{"name":"` + name + `"},` }
	deliverOK(t, srv.URL, "issues", issueHook("labeled", "", ready+","+question, "", lab("needs-answer"), now))
	deliverOK(t, srv.URL, "issues", issueHook("unlabeled", "", ready, "", lab("Needs-Answer"), now.Add(time.Second)))
	deliverOK(t, srv.URL, "issues", issueHook("labeled", "", ready+","+other, "", lab("bug"), now.Add(2*time.Second)))
	deliverOK(t, srv.URL, "issues", issueHook("labeled", "", question, "", lab("needs-answer"), now.Add(3*time.Second))) // not a task
	if got, want := eventDetails(statsEvents(app, events.TaskQuestion)), []string{"#12/0 set", "#12/0 removed"}; !slices.Equal(got, want) {
		t.Errorf("task_question = %q, want %q", got, want)
	}
}

// "Reverts owner/repo#N" is recorded at open as the number, for the same
// repository only.
func TestWebhookRecordsPRReverts(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	pr := func(num int, action, body string) string {
		return `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"pull_request":{"number":` + strconv.Itoa(num) + `,"state":"open","user":{"login":"octo"},"body":` + jsonString(body) +
			`,"head":{"ref":"revert-41","sha":"ffffffffffffffff"}}}`
	}
	deliverOK(t, srv.URL, "pull_request", pr(50, "opened", "Reverts acme/app#41\n\nbecause"))
	deliverOK(t, srv.URL, "pull_request", pr(51, "opened", "Reverts other/repo#7"))
	deliverOK(t, srv.URL, "pull_request", pr(52, "opened", "Reverts other/repo#7\nReverts ACME/app#43"))
	deliverOK(t, srv.URL, "pull_request", pr(53, "opened", "no line, but Reverts acme/app#9 in the middle"))
	deliverOK(t, srv.URL, "pull_request", pr(54, "synchronize", "Reverts acme/app#44"))
	deliverOK(t, srv.URL, "pull_request", pr(50, "opened", "Reverts acme/app#41")) // redelivery
	if got, want := eventDetails(statsEvents(app, events.PRReverts)), []string{"/50 41", "/52 43"}; !slices.Equal(got, want) {
		t.Errorf("pr_reverts = %q, want %q", got, want)
	}
}

// "Caused by" numbers are recorded when an issue opens or an edit adds one;
// an edit that leaves them as they were records nothing, and the text is
// never kept.
func TestWebhookRecordsTaskCausedBy(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	from := func(s string) string { return `"changes":{"body":{"from":` + jsonString(s) + `}},` }
	at := func(i int) time.Time { return now.Add(time.Duration(i) * time.Second) }
	deliverOK(t, srv.URL, "issues", issueHook("opened", "", "", "Bug.\nCaused by: #41", "", at(0)))
	deliverOK(t, srv.URL, "issues", issueHook("opened", "", "", "Bug.\ncaused by #7 and #8", "", at(1)))
	// Edits: a new number, the same text, a title edit (no body change),
	// and a number removed.
	deliverOK(t, srv.URL, "issues", issueHook("edited", "", "", "Caused by: #41, #42", from("Caused by: #41"), at(2)))
	deliverOK(t, srv.URL, "issues", issueHook("edited", "", "", "Caused by: #41, #42\nmore", from("Caused by: #41, #42"), at(3)))
	deliverOK(t, srv.URL, "issues", issueHook("edited", "", "", "Caused by: #41, #42", "", at(4)))
	deliverOK(t, srv.URL, "issues", issueHook("edited", "", "", "Caused by: #41", from("Caused by: #41, #42"), at(5)))
	deliverOK(t, srv.URL, "issues", issueHook("opened", "", "", "Caused by: #41", "", at(0))) // redelivery
	want := []string{"#12/0 41", "#12/0 7", "#12/0 8", "#12/0 42"}
	got := statsEvents(app, events.TaskCausedBy)
	if d := eventDetails(got); !slices.Equal(d, want) {
		t.Errorf("task_caused_by = %q, want %q", d, want)
	}
	for _, e := range got {
		if strings.Contains(e.Detail, "Caused") || strings.Contains(e.Detail, "Bug") {
			t.Errorf("text kept: %+v", e)
		}
	}
}

// A re-run that passes after a failure on the same commit records one flaky
// event per job, with the failing tests' names, for a pull request's
// commit and for main's alike; a redelivery or a first attempt records
// nothing more (flaky tests, step 1).
func TestWebhookWorkflowRerunRecordsFlaky(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/aaaa11110000/check-runs") || strings.HasSuffix(r.URL.Path, "/commits/bbbb22220000/check-runs"):
			if r.URL.Query().Get("filter") != "all" {
				http.Error(w, "need every attempt", http.StatusBadRequest)
				return
			}
			io.WriteString(w, `{"check_runs":[
				{"id":1,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-16T10:00:00Z"},
				{"id":2,"name":"test","status":"completed","conclusion":"success","started_at":"2026-11-16T10:20:00Z"},
				{"id":3,"name":"lint","status":"completed","conclusion":"success","started_at":"2026-11-16T10:00:00Z"}]}`)
		case r.URL.Path == "/repos/acme/app/check-runs/1/annotations":
			io.WriteString(w, `[{"annotation_level":"failure","title":"","message":"--- FAIL: TestRace (0.1s)"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	leases, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)

	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`
	send := func(body string) {
		t.Helper()
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
		app.mainFollowing().Wait()
	}
	flaky := func() (list []events.Event) {
		for _, e := range app.Events.Recent("acme/app", 50) {
			if e.Kind == events.Flaky {
				list = append(list, e)
			}
		}
		return list
	}
	prRun := `{"action":"completed",` + repo + `,"workflow_run":{"id":9,"name":"ci","head_branch":"fix","event":"pull_request","head_sha":"aaaa11110000","conclusion":"success","run_attempt":2,"pull_requests":[{"number":12}]}}`
	send(prRun)
	got := flaky()
	if len(got) != 1 || got[0].PR != 12 || got[0].Detail != "aaaa11110000 test :: TestRace" {
		t.Fatalf("pull request run: %+v", got)
	}
	send(prRun) // redelivered
	if len(flaky()) != 1 {
		t.Fatalf("a redelivery recorded again: %+v", flaky())
	}
	send(`{"action":"completed",` + repo + `,"workflow_run":{"id":10,"name":"ci","head_branch":"main","event":"push","head_sha":"bbbb22220000","conclusion":"success","run_attempt":3}}`)
	if got = flaky(); len(got) != 2 || got[0].PR != 0 && got[1].PR != 0 {
		t.Fatalf("main run: %+v", got)
	}
	// A first attempt, or one that failed, records nothing and reads nothing.
	send(`{"action":"completed",` + repo + `,"workflow_run":{"id":11,"name":"ci","head_branch":"main","event":"push","head_sha":"cccc33330000","conclusion":"success","run_attempt":1}}`)
	send(`{"action":"completed",` + repo + `,"workflow_run":{"id":12,"name":"ci","head_branch":"main","event":"push","head_sha":"dddd44440000","conclusion":"failure","run_attempt":2}}`)
	if len(flaky()) != 2 {
		t.Fatalf("recorded without a fail then pass: %+v", flaky())
	}
}

// Flaky events kept longer still show in Stuck now when the newest events
// no longer hold them, and are not listed twice when they do.
func TestWithFlaky(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	flaky := events.Event{At: at, Repo: "acme/app", Kind: events.Flaky, Detail: "abc test"}
	other := events.Event{At: at, Repo: "acme/app", Kind: events.PRMerged, PR: 1}
	if got := withFlaky([]events.Event{other}, []events.Event{flaky, other}); len(got) != 2 || got[1] != flaky {
		t.Fatalf("kept flaky event missing: %+v", got)
	}
	if got := withFlaky([]events.Event{other, flaky}, []events.Event{flaky, other}); len(got) != 2 {
		t.Fatalf("listed twice: %+v", got)
	}
}

// withFlaky never writes into the caller's recent events, and adding many
// kept ones costs one copy, not one per event. Not parallel: AllocsPerRun.
func TestWithFlakyCopiesOnce(t *testing.T) {
	recent := make([]events.Event, 3, 10) // spare room a careless append would write into
	for i := range recent {
		recent[i] = events.Event{Kind: events.PRMerged, PR: i + 1}
	}
	spare := recent[:4]
	spare[3] = events.Event{Kind: events.PRMerged, PR: 99}
	kept := make([]events.Event, 2000)
	for i := range kept {
		kept[i] = events.Event{Kind: events.Flaky, PR: i + 1}
	}
	got := withFlaky(recent, kept)
	if len(got) != 3+len(kept) {
		t.Fatalf("got %d events, want %d", len(got), 3+len(kept))
	}
	if spare[3].PR != 99 {
		t.Fatalf("withFlaky wrote into the caller's array")
	}
	if allocs := testing.AllocsPerRun(1, func() { _ = withFlaky(recent, kept) }); allocs > 10 {
		t.Fatalf("withFlaky made %.0f allocations for %d kept events, want a handful", allocs, len(kept))
	}
}

// issuesApp is a webhook-enabled server over fakeHost, where issue #6 is
// the one free task (#5 clashes with an open pull request). The host keeps
// listing #6 whatever webhooks say, as GitHub's list lags its own events.
func issuesApp(t *testing.T) (*Server, string, func()) {
	t.Helper()
	gh := fakeHost(t)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	return app, srv.URL, func() { srv.Close(); gh.Close() }
}

// issueEvent is a signed issues delivery about #6.
func issueEvent(t *testing.T, url, action, label string, isPull bool) {
	t.Helper()
	body := `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},"issue":{"number":6,"updated_at":"` + stamp(time.Now()) + `"`
	if isPull {
		body += `,"pull_request":{}`
	}
	body += `}`
	if label != "" {
		body += `,"label":{"name":"` + label + `"}`
	}
	body += `}`
	if code := deliver(t, url, "issues", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("%s delivery: status %d", action, code)
	}
}

// nextRef asks for a task as a new agent and returns its ref ("" for none).
func nextRef(t *testing.T, app *Server, agent string) string {
	t.Helper()
	res, err := app.Router.Next(context.Background(), "acme/app", agent)
	if err != nil {
		t.Fatal(err)
	}
	if res.Task == nil || res.Status != route.Assigned {
		return ""
	}
	return res.Task.Ref
}

func TestWebhookDropsAndRestoresTasks(t *testing.T) {
	t.Parallel()

	label := config.Default().Tasks.Label
	type event struct {
		action, label string
		isPull        bool
		unknown       bool // the settings can't be read (the repository's ID unknown) during this event
	}
	cases := []struct {
		name   string
		events []event
		want   string
	}{
		{"unlabeled, label in other case", []event{{"unlabeled", strings.ToUpper(label), false, false}}, ""},
		{"unlabeled, another label", []event{{"unlabeled", "bug", false, false}}, "#6"},
		{"closed", []event{{"closed", "", false, false}}, ""},
		{"deleted", []event{{"deleted", "", false, false}}, ""},
		{"closed then reopened", []event{{"closed", "", false, false}, {"reopened", "", false, false}}, "#6"},
		{"unlabeled then labeled", []event{{"unlabeled", label, false, false}, {"labeled", label, false, false}}, "#6"},
		{"unlabeled then another label added", []event{{"unlabeled", label, false, false}, {"labeled", "bug", false, false}}, ""},
		{"a pull request", []event{{"unlabeled", label, true, false}, {"closed", "", true, false}}, "#6"},
		// While the settings can't be read (#1153): any label taken off
		// drops the task, and no label added puts it back.
		{"settings unknown: unlabeled, another label", []event{{"unlabeled", "bug", false, true}}, ""},
		{"settings unknown: unlabeled, the task label", []event{{"unlabeled", label, false, true}}, ""},
		{"settings unknown: unlabeled, no label named", []event{{"unlabeled", "", false, true}}, "#6"},
		{"settings unknown: a pull request unlabeled", []event{{"unlabeled", "bug", true, true}}, "#6"},
		{"settings unknown: another label added after unlabeled", []event{{"unlabeled", label, false, false}, {"labeled", "bug", false, true}}, ""},
		{"settings unknown: task label added after unlabeled", []event{{"unlabeled", label, false, false}, {"labeled", label, false, true}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			app, url, done := issuesApp(t)
			defer done()
			nextRef(t, app, "warm-up-agent") // a cached list, as in real use
			app.Router.Leases.ReleaseTaskAs("acme/app", "#6", "released")
			own := app.Router.ConfigFor
			for _, e := range c.events {
				app.Router.ConfigFor = own
				if e.unknown {
					app.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("ID unknown") }
				}
				issueEvent(t, url, e.action, e.label, e.isPull)
			}
			app.Router.ConfigFor = own
			if got := nextRef(t, app, "builder-1"); got != c.want {
				t.Fatalf("next task %q, want %q", got, c.want)
			}
		})
	}
}

// assigneeHost is fakeHost where issue #6 is assigned to someone, or carries
// the jules label, while held says so, in its list and when read alone.
func assigneeHost(t *testing.T, held *atomic.Int32) *httptest.Server {
	return githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		extra := ""
		switch held.Load() {
		case 1:
			extra = `,"assignees":[{"login":"copilot"}]`
		case 2:
			extra = `,"labels":[{"name":"agent-ready"},{"name":"jules"}]`
		}
		switch p := r.URL.Path; {
		case p == "/repos/acme/app":
			io.WriteString(w, `{"default_branch":"main"}`)
		case p == "/repos/acme/app/issues":
			io.WriteString(w, `[{"number":5,"title":"API","body":"Paths: api/openapi.yaml","author_association":"MEMBER"},{"number":6,"title":"Web","body":"Paths: web/**","author_association":"MEMBER"`+extra+`}]`)
		case p == "/repos/acme/app/issues/5":
			io.WriteString(w, `{"number":5,"state":"open","labels":[{"name":"agent-ready"}]}`)
		case p == "/repos/acme/app/issues/6":
			labels := `,"labels":[{"name":"agent-ready"}]`
			if held.Load() == 2 {
				labels = ""
			}
			io.WriteString(w, `{"number":6,"state":"open"`+labels+extra+`}`)
		case p == "/repos/acme/app/pulls" && r.URL.Query().Get("state") == "open":
			io.WriteString(w, `[{"number":2,"head":{"ref":"claude/x"},"user":{"login":"bot"}}]`)
		case p == "/repos/acme/app/pulls":
			io.WriteString(w, `[]`)
		case strings.HasSuffix(p, "/files"):
			io.WriteString(w, `[{"filename":"api/openapi.yaml"}]`)
		case p == "/repos/acme/app/actions/runs":
			io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

// An issue assigned (or labelled for another agent) after the task list
// was read is taken out of it by the check before hand-out; the webhook
// saying the assignee or the agents' label was removed from the open task
// frees it again at once (#261). Anything else leaves it out.
func TestWebhookFreesUnassignedTask(t *testing.T) {
	t.Parallel()

	const (
		open   = `"state":"open","labels":[{"name":"agent-ready"}]`
		closed = `"state":"closed","labels":[{"name":"agent-ready"}]`
	)
	for _, c := range []struct {
		name          string
		held          int32 // 1 assigned, 2 the jules label
		action, label string
		issue         string
		want          string
	}{
		{"unassigned", 1, "unassigned", "", open, "#6"},
		{"jules label removed", 2, "unlabeled", "Jules", open, "#6"},
		{"another label removed", 2, "unlabeled", "bug", open, ""},
		{"unassigned, closed", 1, "unassigned", "", closed, ""},
		{"unassigned, task label gone", 1, "unassigned", "", `"state":"open","labels":[]`, ""},
		{"assigned", 1, "assigned", "", open, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var held atomic.Int32
			gh := assigneeHost(t, &held)
			defer gh.Close()
			client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
			store, _ := lease.Open("")
			cfg := config.Default()
			cfg.Agents.Labels = []string{"jules"}
			app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
			app.WebhookSecret = "s3cret"
			srv := serveApp(t, app)

			if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil { // #6 free in the cached list
				t.Fatal(err)
			}
			held.Store(c.held) // and then held, with no webhook yet
			if got := nextRef(t, app, "builder-1"); got != "" {
				t.Fatalf("held: next task %q, want none", got)
			}
			held.Store(0)
			body := `{"action":"` + c.action + `","repository":{"full_name":"acme/app","default_branch":"main"},"issue":{"number":6,` + c.issue + `,"updated_at":"` + stamp(time.Now()) + `"}`
			if c.label != "" {
				body += `,"label":{"name":"` + c.label + `"}`
			}
			body += `}`
			if code := deliver(t, srv.URL, "issues", body, sign("s3cret", body)); code != http.StatusNoContent {
				t.Fatalf("delivery: status %d", code)
			}
			if got := nextRef(t, app, "builder-2"); got != c.want {
				t.Fatalf("next task %q, want %q", got, c.want)
			}
		})
	}
}
