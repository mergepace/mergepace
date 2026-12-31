package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
)

// An issues delivery about a task has the task list read again a few
// seconds later, once for a burst; one about any other issue doesn't (#677).
func TestIssueDeliveriesReadTasksAgain(t *testing.T) {
	t.Parallel()

	const ready, other = `{"name":"agent-ready"}`, `{"name":"billing"}`
	for _, c := range []struct {
		name, action, label, labels string
		want                        int
	}{
		{"opened with the task label", "opened", "", ready, 1},
		{"task label set", "labeled", ready, ready, 1},
		{"task label removed", "unlabeled", ready, other, 1},
		{"another label on a task", "labeled", other, ready + "," + other, 1},
		{"a task edited", "edited", "", ready, 1},
		{"any issue closed: a task may wait for it", "closed", "", other, 1},
		{"any issue opened again", "reopened", "", "", 1},
		{"not a task opened", "opened", "", other, 0},
		{"not a task labelled", "labeled", other, other, 0},
	} {
		d := newDueHookServer(t, duework.Requests)
		for range 3 {
			deliverIssue(t, d.Server, c.action, c.label, c.labels)
		}
		n := 0
		for _, row := range d.work.list() {
			if row.Kind != "tasks" {
				continue
			}
			n++
			if !row.Due.Equal(tickNow.Add(taskListLag)) {
				t.Errorf("%s: due %v, want %v after the delivery", c.name, row.Due, taskListLag)
			}
		}
		if n != c.want {
			t.Errorf("%s: %d reads of the tasks to come, want %d", c.name, n, c.want)
		}
	}
}

// The follow-up drops a list read before the git host caught up, and the
// cards open pages show get the new task (#677).
func TestTasksFactsShowTheNewTask(t *testing.T) {
	t.Parallel()

	gh := fakeHost(t)
	var added atomic.Bool
	base := gh.Config.Handler
	none := githubtest.Routes{"/repos/acme/app/issues": `[]`}
	gh.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !added.Load() && strings.HasSuffix(r.URL.Path, "/issues") {
			none.ServeHTTP(w, r)
			return
		}
		base.ServeHTTP(w, r)
	})
	t.Cleanup(gh.Close)
	app, _ := boardServerOn(t, gh)
	app.livePeek("acme/app")
	app.WaitLiveReads()
	if q := cardsOf(app, "acme/app").Queue; len(q) != 0 {
		t.Fatalf("up next before: %+v", q)
	}
	seedCards(app, cardsOf(app, "acme/app"))
	app.live.Mu.Lock()
	app.live.SlotLocked("acme/app").Started = app.Now().Add(-liveCoalesce) // the last read isn't just now
	app.live.Mu.Unlock()

	added.Store(true)
	(&tasksFacts{}).run(context.Background(), app, "acme/app")
	app.WaitLiveReads()
	if q := cardsOf(app, "acme/app").Queue; !hasTask(q, "#5") {
		t.Fatalf("up next after: %+v, want #5", q)
	}
}

// deliverIssue sends s a signed issues delivery about issue 7 with action,
// label (the label the delivery is about, as JSON, or "") and labels (the
// issue's, as JSON).
func deliverIssue(t *testing.T, s *Server, action, label, labels string) {
	t.Helper()
	if label != "" {
		label = `"label":` + label + `,`
	}
	body := fmt.Sprintf(`{"action":%q,%s"repository":{"full_name":"acme/app","default_branch":"main"},"issue":{"number":7,"state":"open","updated_at":%q,"labels":[%s]}}`, action, label, tickNow.Format(time.RFC3339), labels)
	r := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", "issues")
	r.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-%d", deliveryIDs.Add(1)))
	r.Header.Set("X-Hub-Signature-256", sign("s3cret", body))
	w := httptest.NewRecorder()
	s.webhook(w, r)
	if w.Code >= 300 {
		t.Fatalf("%s: answered %d: %s", action, w.Code, w.Body)
	}
}

// A task labelled, with nothing else happening, runs the dispatcher once
// the task list was read again, taskListLag later: not at the delivery
// (the list may not show it yet) and not only at the backstop. A burst
// makes one run, and an issue that is no task makes none (#1685). In
// requests mode the run is saved work the next tick does.
func TestIssueDeliveriesRunTheDispatcherLater(t *testing.T) {
	t.Parallel()

	const ready, other = `{"name":"agent-ready"}`, `{"name":"billing"}`
	for _, c := range []struct {
		name, label, labels string
		want                int32
	}{
		{"task label set", ready, ready, 1},
		{"not a task labelled", other, other, 0},
	} {
		d := newDueHookServer(t, duework.Requests)
		for range 3 {
			deliverIssue(t, d.Server, "labeled", c.label, c.labels)
		}
		if n := d.kicks.Load(); n != 0 {
			t.Fatalf("%s: %d dispatcher runs at the delivery, want none before the list is read again", c.name, n)
		}
		d.now.Add(int64(taskListLag - time.Second))
		d.tick(t)
		if n := d.kicks.Load(); n != 0 {
			t.Fatalf("%s: %d dispatcher runs before the list was read again", c.name, n)
		}
		d.now.Add(int64(time.Second))
		d.tick(t)
		if n := d.kicks.Load(); n != c.want {
			t.Errorf("%s: %d dispatcher runs after the list was read again, want %d", c.name, n, c.want)
		}
	}
}

// In timers mode the follow-up runs the dispatcher taskListLag after the
// delivery too (#1685).
func TestIssueDeliveryRunsTheDispatcherOnTimers(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		d := newDueHookServer(t, duework.Always)
		deliverIssue(t, d.Server, "labeled", `{"name":"agent-ready"}`, `{"name":"agent-ready"}`)
		time.Sleep(taskListLag - time.Millisecond)
		synctest.Wait()
		if n := d.kicks.Load(); n != 0 {
			t.Fatalf("%d dispatcher runs before the list was read again, want none", n)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if n := d.kicks.Load(); n != 1 {
			t.Fatalf("%d dispatcher runs after the list was read again, want 1", n)
		}
	})
}

// The dispatcher run after the task list is read again sees the new task
// and starts its agent; when another event's run already started it, the
// run after the list starts no second agent (#1685).
func TestTasksFactsRunTheDispatcher(t *testing.T) {
	t.Parallel()

	gh := fakeHost(t)
	var added atomic.Bool
	base := gh.Config.Handler
	none := githubtest.Routes{"/repos/acme/app/issues": `[]`}
	gh.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !added.Load() && strings.HasSuffix(r.URL.Path, "/issues") {
			none.ServeHTTP(w, r)
			return
		}
		base.ServeHTTP(w, r)
	})
	app, _, db := launcherServerOn(t, gh)
	db.saved["l-a"] = sealedLauncher(t, app, "l-a", "acme/app")
	fake := &launcher.Fake{KindName: "pasted", Pasted: true}
	kinds := new(launcher.Registry)
	kinds.Register(fake)
	runner := &dispatch.Runner{
		RepoFacts: func(ctx context.Context, repo string) (dispatch.RepoFacts, error) {
			q, err := app.Router.Queue(ctx, repo)
			return dispatch.RepoFacts{Repo: repo, FreeTask: q.Ready > 0, PaceTarget: 1, LastMerge: time.Now().Add(-time.Minute)}, err
		},
		Store: pausedRunStore{db}, Kinds: kinds, Sealer: app.Launch.Sealer, Hold: app.StartsHold,
	}
	run := func(repo string) {
		if err := runner.Run(context.Background(), repo); err != nil {
			t.Error(err)
		}
	}
	run("acme/app") // the list before the task was labelled: nothing to start
	if n := len(fake.Calls()); n != 0 {
		t.Fatalf("%d starts with no task", n)
	}
	app.Launch.KickIfLaunchers = run

	added.Store(true)
	(&tasksFacts{}).run(context.Background(), app, "acme/app")
	if n := len(fake.Calls()); n != 1 {
		t.Fatalf("%d starts after the list was read again, want 1 for the new task", n)
	}
	// Another delivery's follow-up: the task's agent is already starting.
	(&tasksFacts{}).run(context.Background(), app, "acme/app")
	if n := len(fake.Calls()); n != 1 {
		t.Fatalf("%d starts after a second follow-up, want still 1", n)
	}
}

func hasTask(q []route.Queued, ref string) bool {
	for _, t := range q {
		if t.Ref == ref {
			return true
		}
	}
	return false
}
