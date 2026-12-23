package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// trackerSource is a task source with fixed open tasks that notes its Done
// calls; err fails its reads.
type trackerSource struct {
	mu    sync.Mutex
	tasks []string
	err   error
	done  []string
}

func (*trackerSource) Name() string { return "tracker" }

func (*trackerSource) Owns(ref string) bool {
	return ref != "" && !strings.HasPrefix(ref, "#") && !strings.Contains(ref, ":")
}

func (s *trackerSource) Tasks(context.Context, string) ([]route.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	var out []route.Task
	for _, ref := range s.tasks {
		if !slices.Contains(s.done, ref) {
			out = append(out, route.Task{Ref: ref, Title: ref, SourceName: "tracker"})
		}
	}
	return out, nil
}

func (s *trackerSource) Done(_ context.Context, _, ref string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = append(s.done, ref)
	return nil
}

func (s *trackerSource) doneRefs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.done)
}

// A merge into the default branch ends the tasks its description names
// that exist (tasks design, "Ending tasks"): claims on them are released
// and the source that has each is told it is done, once. A ref no source
// has and no claim is on does nothing; "#" refs stay with GitHub's issues
// closed event. Forks, other base branches and closes without a merge end
// nothing.
func TestMergedPullRequestEndsTasks(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	src := &trackerSource{tasks: []string{"LIN-482", "LIN-500"}}
	app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}, src}
	now := time.Now()
	for i, task := range []string{"#7", "LIN-482", "loose-task", "LIN-9", "claude/fix"} {
		app.Router.Leases.Grant("acme/app", fmt.Sprintf("a%d", i), task, []string{fmt.Sprintf("p%d/**", i)}, time.Hour, now)
	}
	held := func() map[string]bool {
		out := map[string]bool{}
		for _, l := range app.Router.Leases.AllActive(now) {
			out[l.Task] = true
		}
		return out
	}
	send := func(number int, body, base, head, from string, merged bool) int {
		t.Helper()
		b, _ := json.Marshal(body)
		pr := fmt.Sprintf(`{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":%d,"title":"x","closed_at":"%s","body":%s,"merged":%t,"base":{"ref":%q},"head":{"ref":%q,"repo":{"full_name":%q}}}}`,
			number, stamp(now), b, merged, base, head, from)
		return deliver(t, srv.URL, "pull_request", pr, sign("s3cret", pr))
	}
	body := "Done LIN-482, fixes: LIN-9 and resolves #7.\nCloses loose-task. Fixes the login bug. Fixes NOPE-1"

	// Not into the default branch, from a fork, or closed without a merge:
	// nothing ends.
	for _, c := range []struct {
		base, from string
		merged     bool
	}{{"release", "acme/app", true}, {"main", "evil/app", true}, {"main", "acme/app", false}} {
		if code := send(20, body, c.base, "other", c.from, c.merged); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
	}
	if h := held(); len(h) != 5 || len(src.doneRefs()) != 0 {
		t.Fatalf("ended without a merge into main from the repository: held %v, done %v", h, src.doneRefs())
	}

	if code := send(12, body, "main", "claude/fix", "acme/app", true); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	if h := held(); !h["#7"] || h["LIN-482"] || h["LIN-9"] || h["loose-task"] || h["claude/fix"] {
		t.Fatalf("after the merge: %v, want only #7 held", h)
	}
	if got := src.doneRefs(); !slices.Equal(got, []string{"LIN-482"}) {
		t.Fatalf("Done on %v, want LIN-482 once (LIN-9 is only a claim, LIN-500 isn't named)", got)
	}

	// A source that can't be read: the delivery should come again, and no
	// claim of the body's tasks is released on half a read. The branch's
	// claim needs only GitHub: it is released all the same.
	app.Router.Leases.Grant("acme/app", "b", "LIN-500", []string{"q/**"}, time.Hour, now)
	app.Router.Leases.Grant("acme/app", "c", "claude/next", []string{"r/**"}, time.Hour, now)
	src.mu.Lock()
	src.err = errors.New("down")
	src.mu.Unlock()
	if code := send(13, "Fixes LIN-500", "main", "claude/next", "acme/app", true); code != http.StatusServiceUnavailable {
		t.Fatalf("delivery with the source down: %d, want 503", code)
	}
	if !held()["LIN-500"] {
		t.Fatal("LIN-500's claim was released while its source couldn't be read")
	}
	if held()["claude/next"] {
		t.Fatal("the branch's claim was held back by a task source that couldn't be read")
	}
}

// Claims the git host's events end say why (#2752), so their agents stop
// at their next call: an issue closed is task_closed, a merged branch
// pr_merged; a same-repository pull request closed without merging ends
// no claim but marks the one on its own branch pr_closed. A fork's branch
// of the same name is left alone.
func TestWebhookEndsSayWhy(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	ids := map[string]string{}
	for i, task := range []string{"#7", "feat/merged", "feat/closed", "feat/fork"} {
		l, err := app.Router.Leases.Grant("acme/app", fmt.Sprintf("a%d", i), task, []string{fmt.Sprintf("p%d/**", i)}, time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		ids[task] = l.ID
	}
	send := func(event, body string) {
		t.Helper()
		if code := deliver(t, srv.URL, event, body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("%s delivery: %d", event, code)
		}
	}
	pr := func(number int, head, from string, merged bool) string {
		return fmt.Sprintf(`{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":%d,"title":"x","closed_at":"%s","body":"","merged":%t,"base":{"ref":"main"},"head":{"ref":%q,"repo":{"full_name":%q}}}}`,
			number, stamp(now), merged, head, from)
	}
	send("issues", `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"state_reason":"completed","updated_at":"`+stamp(now)+`"}}`)
	send("pull_request", pr(20, "feat/merged", "acme/app", true))
	send("pull_request", pr(21, "feat/closed", "acme/app", false))
	send("pull_request", pr(22, "feat/fork", "evil/app", false))
	for task, want := range map[string]string{"#7": lease.EndTaskClosed, "feat/merged": lease.EndPRMerged, "feat/closed": lease.EndPRClosed} {
		if e, ok, err := app.Router.Leases.Ended(ids[task], time.Now()); err != nil || !ok || e.Reason != want {
			t.Errorf("%s: end record %+v %v %v, want %s", task, e, ok, err, want)
		}
	}
	for _, task := range []string{"feat/closed", "feat/fork"} {
		if _, ok := app.Router.Leases.Get(ids[task], time.Now()); !ok {
			t.Errorf("%s: a pull request closed without merging ended its claim", task)
		}
	}
	if _, ok, _ := app.Router.Leases.Ended(ids["feat/fork"], time.Now()); ok {
		t.Error("a fork's pull request left an end record")
	}
}

// A pull request closed and then reopened takes back its branch's
// pr_closed marks (#3657): renewing that claim renews it again instead of
// answering stop. A claim on another closed branch, and one whose pull
// request was closed and not reopened, are still told to stop; so is the
// reopened branch's claim once it is closed again, and a fork's reopened
// branch of the same name takes back nothing.
func TestWebhookReopenedTakesBackStop(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.WebhookSecret = "s3cret"
	leases := app.Router.Leases
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	app.Now, leases.Now = clock, clock
	ids := map[string]string{}
	for i, task := range []string{"feat/reopened", "feat/closed", "feat/forked"} {
		l, err := leases.GrantBy("acme/app", fmt.Sprintf("b%d", i), "shared", task, []string{task + "/**"}, time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		ids[task] = l.ID
	}
	send := func(action string, number int, head, from string) {
		t.Helper()
		state := `"state":"open"`
		if action == "closed" {
			state = `"state":"closed","closed_at":"` + stamp(clock()) + `"`
		}
		body := fmt.Sprintf(`{"action":%q,"repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":%d,"title":"x",%s,"updated_at":"%s","body":"","merged":false,"base":{"ref":"main"},"head":{"ref":%q,"repo":{"full_name":%q}}}}`,
			action, number, state, stamp(clock()), head, from)
		if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code/100 != 2 {
			t.Fatalf("%s %s delivery: %d", action, head, code)
		}
	}
	renew := func(task string) map[string]any {
		t.Helper()
		code, out := post(t, srv.URL+"/api/v1/renew", "tok", `{"lease_id":"`+ids[task]+`"}`)
		if code != http.StatusOK {
			t.Fatalf("renew %s: %d %v", task, code, out)
		}
		return out
	}
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	send("closed", 30, "feat/reopened", "acme/app")
	send("closed", 31, "feat/closed", "acme/app")
	send("closed", 32, "feat/forked", "acme/app")
	advance(5 * time.Minute)
	send("reopened", 30, "feat/reopened", "acme/app")
	send("reopened", 33, "feat/forked", "evil/app")
	advance(5 * time.Minute)

	if out := renew("feat/reopened"); out["renewed"] != true || out["stop"] != nil {
		t.Errorf("reopened: %v, want renewed", out)
	}
	for _, task := range []string{"feat/closed", "feat/forked"} {
		if out := renew(task); out["renewed"] != false || out["why"] != "stop" || out["stop"] != lease.EndPRClosed {
			t.Errorf("%s: %v, want stop %s", task, out, lease.EndPRClosed)
		}
	}
	// Closed again, its agent is told to stop again.
	send("closed", 30, "feat/reopened", "acme/app")
	advance(time.Minute)
	if out := renew("feat/reopened"); out["renewed"] != false || out["stop"] != lease.EndPRClosed {
		t.Errorf("closed again: %v, want stop %s", out, lease.EndPRClosed)
	}
}

// A pull request merged or closed by anyone ends its merge check from the
// closed delivery alone (#366): "Merged" or "Closed without merging", one
// write each, nothing read for it; a redelivery posts nothing more.
func TestWebhookClosedEndsTheCheck(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.App = ghapp.New(99, testAppKey(t), "http://unused.invalid")
	app.WebhookSecret = "s3cret"
	h := &reporterHost{}
	app.RevertHost = h
	decidedHere(app, "acme/app", 42, "abc123", "in_progress", app.Now())
	decidedHere(app, "acme/app", 43, "def456", "success", app.Now())
	send := func(id string, number int, head string, merged bool) {
		t.Helper()
		body := fmt.Sprintf(`{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":%d,"state":"closed","closed_at":"%s","merged":%v,"base":{"ref":"main"},"head":{"ref":"feat/x","sha":%q,"repo":{"full_name":"acme/app"}}}}`,
			number, stamp(app.Now()), merged, head)
		if code := deliverAs(t, srv.URL, id, "pull_request", body, sign("s3cret", body)); code/100 != 2 {
			t.Fatalf("closed delivery: %d", code)
		}
		settleBackground(t, app)
	}
	send("d-366-1", 42, "abc123", false)
	send("d-366-2", 43, "def456", true)
	send("d-366-3", 43, "def456", true) // the same event again
	got := h.checks()
	if len(got) != 2 {
		t.Fatalf("posted %+v, want 2 checks", got)
	}
	if got[0].Title != checkClosedTitle || got[0].State != codehost.CheckFail || h.headSHA[0] != "abc123" {
		t.Errorf("closed: %+v on %s", got[0], h.headSHA[0])
	}
	if got[1].Title != checkMergedTitle || got[1].State != codehost.CheckPass || h.headSHA[1] != "def456" {
		t.Errorf("merged: %+v on %s", got[1], h.headSHA[1])
	}
}
