package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/plannertask"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// needsPersonFacts asks the router where handing the task out would hold
// it (#964): with planner tasks kept, a pull request that changes agent
// rules or CI needs a person when the tasks can't be read, whatever the
// ideas setting says. A person's pull request never does, and without a
// router only ideas at decide holds one (fail closed: no allow can be
// read).
func TestNeedsPersonFactsPlannerUnread(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	t.Cleanup(gh.Close)
	leases, _ := lease.Open("")
	ask := config.Default()
	ask.Ideas = config.IdeasAsk
	s := &Server{Router: &route.Router{Src: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, Leases: leases,
		Config: ask, Now: time.Now, PlannerTasks: plannertask.NewMemStore()}}
	agent := mergerule.Facts{ByAgent: true, Task: "#54", Files: []string{"internal/sim/sim.go", "AGENTS.md"}}
	needs, files, noTask := s.needsPersonFacts(ctx, "acme/app", ask, agent)
	if !needs || noTask || !slices.Equal(files, []string{"AGENTS.md"}) {
		t.Errorf("ideas ask, tasks unread: %v %v %v, want a person for AGENTS.md", needs, files, noTask)
	}
	person := agent
	person.ByAgent = false
	if needs, _, _ := s.needsPersonFacts(ctx, "acme/app", ask, person); needs {
		t.Error("a person's pull request needs a person")
	}
	// No planner tasks kept: at ask nothing can count as a planner's.
	s.Router.PlannerTasks = nil
	if needs, _, _ := s.needsPersonFacts(ctx, "acme/app", ask, agent); needs {
		t.Error("ideas ask, no planner tasks: needs a person")
	}

	decide := config.Default()
	decide.Ideas = config.IdeasDecide
	bare := &Server{}
	if needs, _, noTask := bare.needsPersonFacts(ctx, "acme/app", decide, mergerule.Facts{ByAgent: true, Files: []string{".mergepace.yml"}}); !needs || !noTask {
		t.Errorf("no router, decide, no task: %v %v, want a person", needs, noTask)
	}
	if needs, _, _ := bare.needsPersonFacts(ctx, "acme/app", ask, agent); needs {
		t.Error("no router, ideas ask: needs a person")
	}
}

// passOwnTasks is the own list that can pass a task, as the database does.
type passOwnTasks struct{ *fakeOwnTasks }

func (p passOwnTasks) PassOwnTask(_ context.Context, repo, ref, from, by string, now time.Time) (store.OwnTask, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.tasks[ownKey(repo, ref)]
	if !ok || t.State != store.OwnTaskOpen || t.By != from {
		return t, false, nil
	}
	t.By, t.Changed = by, now
	p.tasks[ownKey(repo, ref)] = t
	return t, true, nil
}

// errorAgainSite is taskSite with the own list holding err-abc, an error's
// task open again after its second fix.
func errorAgainSite(t *testing.T, perm string) (srvURL string, app *Server, c *http.Client, list passOwnTasks) {
	t.Helper()
	srv, app, c, _ := taskSite(t, perm, `[]`, config.Default().Ideas)
	list = passOwnTasks{newFakeOwnTasks()}
	app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}, &route.Builtin{Store: list, Invalidate: app.Router.Invalidate, Events: app.Events}}
	list.tasks[ownKey("acme/app", "err-abc")] = store.OwnTask{Repo: "acme/app", Ref: "err-abc", Title: "Fix the crash",
		Paths: []string{"pay.go"}, State: store.OwnTaskOpen, By: route.ErrorAgainBy, Order: time.Now().Add(-time.Hour)}
	return srv.URL, app, c, list
}

// #1196: a task whose error came back after its second fix waits for a
// person and is under Needs you, with Hand it out again and Close it; a
// press of someone with write access hands it out, and the row is gone.
func TestErrorAgainNeedsYou(t *testing.T) {
	t.Parallel()
	srv, app, c, list := errorAgainSite(t, "write")
	if w := waitsFor(t, app, "err-abc"); w != route.ErrorAgainWaits {
		t.Fatalf("before: waits for %q", w)
	}
	_, body := get(t, c, srv+"/r/acme/app/live")
	body = html.UnescapeString(body)
	for _, want := range []string{"err-abc “Fix the crash”", "Its error came back after a second fix", heldWhyErrorAgain, errorAgainNext,
		handOutForm + "err-abc", ">Hand it out again</button>", `href="/r/acme/app/tasks?remove=err-abc"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("Needs you lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, allowForm+"err-abc") || strings.Contains(body, "for you to allow") {
		t.Fatalf("shown as a task to allow:\n%s", body)
	}
	if res, err := app.Router.Next(context.Background(), "acme/app", "octo/b1"); err != nil || res.Task != nil {
		t.Fatalf("next_task before the press: %+v %v, want nothing", res, err)
	}
	if code, _, msg := postAgentsForm(t, c, srv, "/r/acme/app/tasks/hand-out-again", "", url.Values{"task": {"err-abc"}}); code != http.StatusSeeOther {
		t.Fatalf("hand it out again: %d %q", code, msg)
	}
	if by := list.tasks[ownKey("acme/app", "err-abc")].By; by != apperrors.FixBy {
		t.Fatalf("by %q after the press, want an agent's", by)
	}
	if code, _, msg := postAgentsForm(t, c, srv, "/r/acme/app/tasks/hand-out-again", "", url.Values{"task": {"err-abc"}}); code != http.StatusConflict || !strings.Contains(msg, "isn't set aside") {
		t.Fatalf("pressed again: %d %q", code, msg)
	}
	res, err := app.Router.Next(context.Background(), "acme/app", "octo/b2")
	if err != nil || res.Task == nil || res.Task.Ref != "err-abc" {
		t.Fatalf("next_task after the press: %+v %v, want err-abc", res, err)
	}
}

// Without write access the row shows without the button, and a press is
// refused: the task still waits for a person (nothing gets looser).
func TestErrorAgainWithoutWriteAccess(t *testing.T) {
	t.Parallel()
	srv, app, c, list := errorAgainSite(t, "read")
	_, body := get(t, c, srv+"/r/acme/app/live")
	body = html.UnescapeString(body)
	if !strings.Contains(body, heldWhyErrorAgain) || strings.Contains(body, handOutForm+"err-abc") || strings.Contains(body, "tasks?remove=err-abc") {
		t.Fatalf("read access: the row without buttons expected:\n%s", body)
	}
	if code, _, _ := postAgentsForm(t, c, srv, "/r/acme/app/tasks/hand-out-again", "", url.Values{"task": {"err-abc"}}); code != http.StatusForbidden {
		t.Fatalf("read access handed it out: %d", code)
	}
	if by := list.tasks[ownKey("acme/app", "err-abc")].By; by != route.ErrorAgainBy || waitsFor(t, app, "err-abc") != route.ErrorAgainWaits {
		t.Fatalf("a refused press changed it: by %q", by)
	}
}

// repo_status's held line for such a task says what waits and what to do,
// and it is never one to allow.
func TestHeldTaskLinesErrorAgain(t *testing.T) {
	t.Parallel()
	rows := heldRowsWith(changeLinks{Web: "https://github.com"}, "acme/app", []route.Queued{{Task: route.Task{Ref: "err-abc"}, WaitsFor: route.ErrorAgainWaits}}, nil)
	got := heldTaskLines(rows)
	if len(got) != 1 || !strings.Contains(got[0], "err-abc waits for a person: its error was seen again after a second fix") ||
		strings.Contains(got[0], "allow") || !strings.Contains(got[0], "Hand it out again") {
		t.Fatalf("held lines: %q", got)
	}
	if len(heldAllowable(rows)) != 0 || len(heldForAllow(rows)) != 0 || rows[0].Link != "/r/acme/app/task/err-abc" {
		t.Fatalf("rows: %+v", rows)
	}
}

// stoppedSite is taskSite with #55 set aside because its runs stopped
// interrupted.Most times in a row with nothing new pushed (#1467), and no
// claim of it given back.
func stoppedSite(t *testing.T) (*httptest.Server, *Server, *http.Client) {
	t.Helper()
	srv, app, c, _ := taskSite(t, "write", givenBackIssues, config.Default().Ideas)
	stops := &stoppedRuns{triedHandoffs: &triedHandoffs{}}
	at := app.Now().Add(-time.Hour)
	for i := range interrupted.Most {
		s := interrupted.Stop{Task: "#55", Head: "abc123", Paths: []string{"web/a.go"}, At: at.Add(time.Duration(i) * time.Minute)}
		if _, err := stops.SaveInterrupted(context.Background(), "acme/app", s, 24*time.Hour, 10); err != nil {
			t.Fatal(err)
		}
	}
	app.Router.Handoffs = stops
	app.Router.GiveBacks = &giveBackBook{saved: map[string][]route.GiveBack{}}
	return srv, app, c
}

// A task set aside for its runs that stopped says so on Today, not that
// builders gave it back, and keeps Hand it out again (#1467).
func TestStoppedTaskNeedsYouSaysItsRunsStopped(t *testing.T) {
	t.Parallel()
	srv, app, c := stoppedSite(t)
	if w := waitsFor(t, app, "#55"); w != route.GivenBackWaits {
		t.Fatalf("#55: waits for %q, want set aside", w)
	}
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	for _, want := range []string{"#55 “Flaky test”", "Its runs stopped 3 times in a row with nothing new pushed.", handOutForm + "#55", ">Hand it out again</button>"} {
		if !strings.Contains(body, want) {
			t.Fatalf("Needs you lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, heldWhyGivenBack) {
		t.Fatalf("a stopped task says builders gave it back:\n%s", body)
	}
}
