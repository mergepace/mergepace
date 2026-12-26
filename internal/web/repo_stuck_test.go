package web

import (
	"context"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// #560: a CI check on the head that no runner has taken, read with the
// checks the merge check reads anyway, reaches Stuck now as one
// ci_not_started item for the repository, and is gone once the run
// starts.
func TestStuckCINotStartedFromTheMergeCheck(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	now := time.Now()
	queued := now.Add(-45 * time.Minute).UTC().Truncate(time.Second)
	var mu sync.Mutex
	status := "queued"
	// The checks on the head: one queued since queued, until it starts.
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/commits/abc123/check-runs" && r.URL.Query().Get("check_name") == "" {
			mu.Lock()
			defer mu.Unlock()
			io.WriteString(w, `{"total_count":1,"check_runs":[{"name":"ci","status":"`+status+`","started_at":"`+queued.Format(time.RFC3339)+`","app":{"id":15368}}]}`)
			return
		}
		h.serve(w, r)
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
	inFlight := route.Status{InFlight: []route.InFlight{{Source: "PR #42", PR: 42}}}

	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	app.keepAnswer(ans)
	items := app.stuckNow(context.Background(), "acme/app", inFlight, nil)
	if len(items) != 1 || items[0].Kind != stuck.CINotStarted || items[0].Ref != "" || !items[0].Since.Equal(queued) ||
		items[0].Why != "CI hasn't started for 1 pull request for 45 min (oldest: PR #42)." {
		t.Fatalf("queued for 45 min: %+v, want one ci_not_started since %v", items, queued)
	}

	mu.Lock()
	status = "in_progress"
	mu.Unlock()
	app.forgetMerge("acme/app")
	if ans, err = app.decideMerge(context.Background(), "acme/app", 42); err != nil {
		t.Fatal(err)
	}
	app.keepAnswer(ans)
	if items := app.stuckNow(context.Background(), "acme/app", inFlight, nil); len(items) != 0 {
		t.Fatalf("after the run started: %+v, want nothing", items)
	}
}

// headStartsLaunchers is fakeLaunchers that also finds starts by head, as
// *store.DB does.
type headStartsLaunchers struct{ *fakeLaunchers }

func (f headStartsLaunchers) HeadStarts(_ context.Context, repo string, heads []string) ([]launcher.Start, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []launcher.Start
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && slices.Contains(heads, st.Head) {
			out = append(out, st)
		}
	}
	return out, nil
}

// conflictStuck is pull request 1's stuck facts in h's server, with the
// event log evs.
func conflictStuck(t *testing.T, app *Server, evs []events.Event) (stuck.PR, bool) {
	t.Helper()
	st := route.Status{InFlight: []route.InFlight{{Source: "PR #1", PR: 1, Branch: "agent/x"}}}
	for _, p := range app.stuckPRs(context.Background(), "acme/app", st, evs) {
		if p.Number == 1 {
			return p, true
		}
	}
	return stuck.PR{}, false
}

func conflictedAnswer() mergeAnswer {
	a := answer(1, "h1", github.ChecksNone, mergerule.ReviewerAgent, false)
	a.conflict, a.base, a.conflictAt = true, "main", dispatchNow.Add(-time.Hour)
	return a
}

// #2904: for a pull request a person's account opened, Stuck now leaves out
// "approve it yourself" and leads with a reviewer key on the Agents tab,
// linked. A bot's account, or one whose type isn't known, keeps today's
// words.
func TestRepoLiveStuckStartApprovedPersonAuthor(t *testing.T) {
	t.Parallel()

	for typ, person := range map[string]bool{"User": true, "Bot": false, "": false} {
		gh := fakeHost(t)
		t.Cleanup(gh.Close)
		front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/acme/app/pulls" && r.URL.Query().Get("state") == "open" {
				io.WriteString(w, `[{"number":2,"head":{"ref":"claude/x"},"user":{"login":"alex","type":"`+typ+`"}}]`)
				return
			}
			githubtest.Proxy(gh).ServeHTTP(w, r)
		}))
		t.Cleanup(front.Close)
		cfg := config.Default()
		app, err := New(&github.Client{BaseURL: front.URL, HTTP: githubtest.HTTP(front)}, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		app.Router = &route.Router{Src: app.GitHub, Leases: func() *lease.Store { s, _ := lease.Open(""); return s }(), Config: cfg, Now: time.Now}
		srv := serveApp(t, app)

		now := time.Now()
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "passing",
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}, Needs: "Waiting for a review of this commit."}})
		app.Events.Add(events.Event{At: now.Add(-80 * time.Minute), Repo: "acme/app", Kind: events.CIPassed, PR: 2, Detail: "test"})
		app.Launch.Held = func(string) []dispatch.HeldReason {
			return []dispatch.HeldReason{{Why: dispatch.StartApprovedWhy(2, person), Since: now.Add(-time.Hour), Code: dispatch.HeldStartApproved, PR: 2}}
		}
		code, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
		if code != http.StatusOK {
			t.Fatalf("type %q: %d\n%s", typ, code, body)
		}
		if person {
			inOrder(t, body, "Needs you", `href="/r/acme/app/agents?open=connections">Open Agents</a>`, html.EscapeString(stuck.StartsCountAsOneFixPerson))
			if !strings.Contains(body, `href="/r/acme/app/rules">Open the Rules page</a>`) {
				t.Errorf("no quiet link to the Rules page:\n%s", body)
			}
			if strings.Contains(body, "approve it yourself") || strings.Contains(body, "Approve #2 yourself") || strings.Contains(body, "Team: /r/") {
				t.Errorf("a person's pull request still says to approve it yourself, or shows a raw address:\n%s", body)
			}
		} else if !strings.Contains(body, html.EscapeString(stuck.StartsCountAsOneFix)) {
			t.Errorf("type %q keeps today's words:\n%s", typ, body)
		}
	}
}

// askedSource is a task source that only lists the questions waiting.
type askedSource struct {
	route.TaskSource
	list []route.Question
}

func (askedSource) Name() string { return "github" }

// Tasks lists none: stuckNow also reads the task list for Paths lines that
// can't be read (#3562).
func (a askedSource) Tasks(context.Context, string) ([]route.Task, error) { return nil, nil }

func (a askedSource) AskedSince(context.Context, string, string) ([]route.Question, error) {
	return a.list, nil
}

// notTaskAskedSrc lists one answered question on an issue with no task label.
type notTaskAskedSrc struct{ askedSrc }

func (notTaskAskedSrc) AskedSince(context.Context, string, string) ([]route.Question, error) {
	return []route.Question{{Ref: "#7", At: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC), Settled: true, NotTask: true}}, nil
}
