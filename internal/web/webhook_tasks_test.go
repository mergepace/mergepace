package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/duework"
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
		label := ""
		if c.label != "" {
			label = `"label":` + c.label + `,`
		}
		for range 3 {
			body := fmt.Sprintf(`{"action":%q,%s"repository":{"full_name":"acme/app","default_branch":"main"},"issue":{"number":7,"state":"open","updated_at":%q,"labels":[%s]}}`, c.action, label, tickNow.Format(time.RFC3339), c.labels)
			r := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
			r.Header.Set("X-GitHub-Event", "issues")
			r.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-%d", deliveryIDs.Add(1)))
			r.Header.Set("X-Hub-Signature-256", sign("s3cret", body))
			w := httptest.NewRecorder()
			d.webhook(w, r)
			if w.Code >= 300 {
				t.Fatalf("%s: answered %d: %s", c.name, w.Code, w.Body)
			}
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

func hasTask(q []route.Queued, ref string) bool {
	for _, t := range q {
		if t.Ref == ref {
			return true
		}
	}
	return false
}
