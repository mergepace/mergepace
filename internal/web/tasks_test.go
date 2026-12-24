package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/taskform"
)

// tasksAPI is a server whose repository has two ready tasks (#5 and #6)
// and no stored estimates, so each gets the fixed guess.
func tasksAPI(t *testing.T) (*Server, string) {
	t.Helper()
	app, srv := tokenServer(t)
	app.APIToken = sharedToken
	app.Router.Estimates = func(context.Context, string) ([]stats.EstimateRow, error) { return nil, nil }
	return app, srv.URL + "/api/v1/tasks"
}

func TestAPITasksListsReadyTasksWithEstimates(t *testing.T) {
	t.Parallel()

	app, u := tasksAPI(t)
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	code, body := call(t, http.MethodGet, u+"?repo=acme/app", tok, "")
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	var got []struct {
		Ref      string          `json:"ref"`
		Estimate *route.Estimate `json:"estimate"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 tasks: %s", body)
	}
	for _, g := range got {
		if g.Estimate == nil || g.Estimate.Median <= 0 || !strings.HasPrefix(g.Estimate.Sentence, "about ") || !strings.Contains(g.Estimate.Sentence, "tokens") {
			t.Errorf("%s has no estimate: %s", g.Ref, body)
		}
	}
}

func TestAPITasksTooBigIsEmptyWhileTheSettingIsOff(t *testing.T) {
	t.Parallel()

	_, u := tasksAPI(t)
	for _, q := range []string{"?repo=acme/app&too_big=1"} {
		code, body := call(t, http.MethodGet, u+q, sharedToken, "")
		if code != http.StatusOK || strings.TrimSpace(body) != "[]" {
			t.Errorf("%s: %d %s, want an empty list", q, code, body)
		}
	}
	if code, _ := call(t, http.MethodGet, u+"?repo=acme/app&too_big=yes", sharedToken, ""); code != http.StatusUnprocessableEntity {
		t.Errorf("too_big=yes: %d, want 422", code)
	}
}

func TestAPITasksNeedsReadAccess(t *testing.T) {
	t.Parallel()

	app, u := tasksAPI(t)
	if code, _ := call(t, http.MethodGet, u+"?repo=acme/app", "", ""); code != http.StatusUnauthorized {
		t.Errorf("no key: %d, want 401", code)
	}
	if code, _ := call(t, http.MethodGet, u+"?repo=acme/app", "wrong", ""); code != http.StatusUnauthorized {
		t.Errorf("wrong key: %d, want 401", code)
	}
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/web", "octo", time.Now()))
	if code, _ := call(t, http.MethodGet, u+"?repo=acme/app", tok, ""); code != http.StatusForbidden {
		t.Errorf("another repository's key: %d, want 403", code)
	}
	// POST, PATCH and DELETE write tasks (#250); another method is 405.
	if code, _ := call(t, http.MethodPut, u+"?repo=acme/app", sharedToken, ""); code != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d, want 405", code)
	}
}

// A pill with a Title says why on hover (#5802).
func TestPillTitle(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "pill", &uiPill{Text: "Big task", Title: "Over the size limit"})
	if got := rec.Body.String(); !strings.Contains(got, `title="Over the size limit"`) {
		t.Fatalf("pill lacks its title:\n%s", got)
	}
}

// Up next shows "about 120k tokens" under a task whose estimate is that.
func TestUpNextShowsTheEstimate(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	rec := httptest.NewRecorder()
	d := liveData{Repo: "acme/app", Label: "agent-ready",
		Queue:     []route.Queued{{Task: route.Task{Ref: "#5", Title: "API", URL: "https://x/5", Tier: "light"}}},
		Estimates: []*route.Estimate{{Median: 120000, Sentence: "about 120k tokens (a guess: no history yet)"}}}
	app.render(rec, "repo", "live", d)
	body := rec.Body.String()
	// The estimate sits behind Details, and no size line shows while the
	// setting is off.
	if !strings.Contains(body, "<summary>Details</summary>") || !strings.Contains(body, "Light task · about 120k tokens") {
		t.Fatalf("Up next lacks the estimate under Details:\n%s", body)
	}
	if strings.Contains(body, "Big task") || strings.Contains(body, "Sizes show only") {
		t.Fatalf("Up next with the setting off:\n%s", body)
	}
	// Under the limit: still no size line; over it: the one line and link.
	for limit, over := range map[int64]bool{200000: false, 100000: true} {
		rec = httptest.NewRecorder()
		d.BiggestTask = limit
		app.render(rec, "repo", "live", d)
		got := rec.Body.String()
		if has := strings.Contains(got, "Big task: about 120k tokens"); has != over {
			t.Errorf("limit %d: over line shown = %v, want %v:\n%s", limit, has, over, got)
		}
		if over && !strings.Contains(got, `>Split it</a>`) {
			t.Errorf("limit %d: no link to the issue:\n%s", limit, got)
		}
	}
	d.BiggestTask = 0
	// Without estimates there is no Details.
	rec = httptest.NewRecorder()
	d.Estimates = nil
	app.render(rec, "repo", "live", d)
	if body := rec.Body.String(); strings.Contains(body, "tokens") || !strings.Contains(body, "#5") {
		t.Fatalf("Up next without estimates:\n%s", body)
	}
}

// fakeOwnTasks is Mergepace's own task list in memory
// (route.OwnTaskStore), with the store's rules: a done task is ignored, a
// made ref already kept is taken, MaxOpen and changes per minute.
type fakeOwnTasks struct {
	mu      sync.Mutex
	tasks   map[string]store.OwnTask // by repo + "\x00" + ref
	changes int
	err     error // every call fails with it when set
}

func newFakeOwnTasks() *fakeOwnTasks { return &fakeOwnTasks{tasks: map[string]store.OwnTask{}} }

func ownKey(repo, ref string) string { return strings.ToLower(repo) + "\x00" + ref }

func (f *fakeOwnTasks) PutOwnTask(_ context.Context, t store.OwnTask, opts store.OwnTaskPut, now time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	k := ownKey(t.Repo, t.Ref)
	cur, ok := f.tasks[k]
	if ok && opts.New {
		return "", store.ErrOwnTaskTaken
	}
	if opts.Edit != nil {
		switch {
		case !ok:
			return "", store.ErrOwnTaskNotFound
		case cur.State == store.OwnTaskDone:
			return store.OwnTaskIgnored, nil
		}
		next, err := opts.Edit(cur)
		if err != nil {
			return "", err
		}
		cur.Title, cur.URL, cur.Paths, cur.DoneWhen, cur.Priority = next.Title, next.URL, next.Paths, next.DoneWhen, next.Priority
		cur.OwnTaskFields = next.OwnTaskFields
		cur.By, cur.Changed = t.By, now
		f.tasks[k] = cur
		return store.OwnTaskUpdated, nil
	}
	if ok && cur.State == store.OwnTaskDone {
		return store.OwnTaskIgnored, nil
	}
	if f.changes >= store.OwnTaskChangesPerMinute {
		return "", store.ErrOwnTaskRate
	}
	if !ok {
		open := 0
		for _, o := range f.tasks {
			if strings.EqualFold(o.Repo, t.Repo) && o.State == store.OwnTaskOpen {
				open++
			}
		}
		max := opts.MaxOpen
		if max <= 0 {
			max = store.OwnTasksOpenMax
		}
		if open >= max {
			return "", store.ErrOwnTasksFull
		}
	}
	f.changes++
	t.State, t.Changed = store.OwnTaskOpen, now
	if ok && opts.KeepOrder {
		t.Order = cur.Order
	}
	f.tasks[k] = t
	if ok {
		return store.OwnTaskUpdated, nil
	}
	return store.OwnTaskAdded, nil
}

func (f *fakeOwnTasks) RemoveOwnTask(_ context.Context, repo, ref string, now time.Time) (store.OwnTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return store.OwnTask{}, f.err
	}
	t, ok := f.tasks[ownKey(repo, ref)]
	switch {
	case !ok:
		return store.OwnTask{}, store.ErrOwnTaskNotFound
	case t.State == store.OwnTaskDone:
		return store.OwnTask{}, store.ErrOwnTaskIsDone
	}
	f.changes++
	delete(f.tasks, ownKey(repo, ref))
	return t, nil
}

func (f *fakeOwnTasks) DoneOwnTask(_ context.Context, repo, ref, by string, now time.Time) (store.OwnTask, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[ownKey(repo, ref)]
	if !ok || t.State == store.OwnTaskDone {
		return t, false, nil
	}
	t.State, t.DoneAt = store.OwnTaskDone, now
	f.tasks[ownKey(repo, ref)] = t
	return t, true, nil
}

func (f *fakeOwnTasks) OpenOwnTasks(_ context.Context, repo string, limit int) ([]store.OwnTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []store.OwnTask
	for _, t := range f.tasks {
		if strings.EqualFold(t.Repo, repo) && t.State == store.OwnTaskOpen {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out, nil
}

// DoneOwnTasks lists repo's tasks done since, newest done first.
func (f *fakeOwnTasks) DoneOwnTasks(_ context.Context, repo string, since time.Time, limit int) ([]store.OwnTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []store.OwnTask
	for _, t := range f.tasks {
		if strings.EqualFold(t.Repo, repo) && t.State == store.OwnTaskDone && !t.DoneAt.Before(since) {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DoneAt.After(out[j].DoneAt) })
	return out[:min(len(out), limit)], nil
}

// ownTasksAPI is a server with Mergepace's own list over a fake store, and
// an access key for acme/app made by octo.
func ownTasksAPI(t *testing.T) (*Server, *fakeOwnTasks, string, string) {
	t.Helper()
	app, srv := tokenServer(t)
	app.APIToken = sharedToken
	f := newFakeOwnTasks()
	gh := route.GitHubIssues{}
	app.Router.TaskSources = []route.TaskSource{gh, &route.Builtin{Store: f, Invalidate: app.Router.Invalidate, Events: app.Events, Others: []route.TaskSource{gh, jiraSource{}}}}
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	return app, f, srv.URL + "/api/v1/tasks", tok
}

// jiraSource is another task source, owning refs that start with "JIRA-".
type jiraSource struct{}

func (jiraSource) Name() string                                        { return "jira" }
func (jiraSource) Tasks(context.Context, string) ([]route.Task, error) { return nil, nil }
func (jiraSource) Owns(ref string) bool                                { return strings.HasPrefix(ref, "JIRA-") }
func (jiraSource) Done(context.Context, string, string) error          { return nil }

// taskEvents are the task changes recorded so far, oldest first.
func taskEvents(app *Server) []events.Event {
	all, _ := app.Events.Pending()
	var out []events.Event
	for _, e := range all {
		if strings.HasPrefix(e.Kind, "task_") && e.Kind != "task_asked" {
			out = append(out, e)
		}
	}
	return out
}

func taskAnswer(t *testing.T, body string) apiOwnTask {
	t.Helper()
	var got apiOwnTask
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return got
}

func TestAPITaskAddUpdateRemove(t *testing.T) {
	t.Parallel()

	app, f, u, tok := ownTasksAPI(t)
	code, body := call(t, http.MethodPost, u, tok, `{"repo":"acme/app","agent":"planner-1","ref":"LIN-482","title":" Fix the login page ","url":"https://linear.app/x/LIN-482","paths":["web/**","web/**"],"done_when":"Login works","priority":2}`)
	if code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	got := taskAnswer(t, body)
	if got.Status != "added" || got.Ref != "LIN-482" || got.Title != "Fix the login page" || got.URL != "https://linear.app/x/LIN-482" ||
		len(got.Paths) != 1 || got.Paths[0] != "web/**" || got.DoneWhen != "Login works" || got.Priority != 2 || got.Source != "builtin" {
		t.Fatalf("add answered %+v", got)
	}
	// The list is off for the repository by default: the answer says so.
	if !strings.Contains(got.Note, "Turn it on in Rules") {
		t.Errorf("no note that the list is off: %q", got.Note)
	}
	// The change is recorded with who made it: the key's maker in front.
	if ev := taskEvents(app); len(ev) != 1 || ev[0].Kind != "task_added" || ev[0].Agent != "octo/planner-1" || ev[0].Task != "LIN-482" || ev[0].Repo != "acme/app" {
		t.Fatalf("events: %+v", ev)
	}

	// Sent again: updated, 200 (the task as sent replaces the one kept).
	code, body = call(t, http.MethodPost, u, tok, `{"repo":"acme/app","ref":"LIN-482","title":"Fix the login page now","url":"https://linear.app/x/LIN-482","paths":["web/**"],"done_when":"Login works"}`)
	if code != http.StatusOK || taskAnswer(t, body).Status != "updated" || taskAnswer(t, body).Title != "Fix the login page now" {
		t.Fatalf("update: %d %s", code, body)
	}
	if ev := taskEvents(app); len(ev) != 2 || ev[1].Kind != "task_changed" || ev[1].Agent != "octo" {
		t.Fatalf("update event: %+v", ev)
	}

	// No ref: Mergepace makes one; repo left out: the key's own.
	code, body = call(t, http.MethodPost, u, tok, `{"title":"Write the docs"}`)
	if code != http.StatusCreated || !strings.HasPrefix(taskAnswer(t, body).Ref, "mp-") {
		t.Fatalf("made ref: %d %s", code, body)
	}

	// PATCH changes only the fields sent.
	code, body = call(t, http.MethodPatch, u, tok, `{"repo":"acme/app","ref":"LIN-482","priority":3,"url":""}`)
	got = taskAnswer(t, body)
	if code != http.StatusOK || got.Status != "updated" || got.Priority != 3 || got.URL != "" || got.Title != "Fix the login page now" || got.DoneWhen != "Login works" || len(got.Paths) != 1 {
		t.Fatalf("edit: %d %s", code, body)
	}

	// DELETE removes it, and a second time it's gone.
	code, body = call(t, http.MethodDelete, u, tok, `{"repo":"acme/app","ref":"LIN-482"}`)
	if code != http.StatusOK || taskAnswer(t, body).Status != "removed" {
		t.Fatalf("remove: %d %s", code, body)
	}
	if ev := taskEvents(app); ev[len(ev)-1].Kind != "task_removed" || ev[len(ev)-1].Task != "LIN-482" {
		t.Fatalf("remove event: %+v", ev)
	}
	if code, body := call(t, http.MethodDelete, u, tok, `{"repo":"acme/app","ref":"LIN-482"}`); code != http.StatusNotFound {
		t.Fatalf("remove again: %d %s", code, body)
	}
	if code, body := call(t, http.MethodPatch, u, tok, `{"repo":"acme/app","ref":"LIN-482","title":"x"}`); code != http.StatusNotFound {
		t.Fatalf("edit a removed task: %d %s", code, body)
	}
	if len(f.tasks) != 1 {
		t.Fatalf("want only the made task left: %+v", f.tasks)
	}
}

func TestAPITaskTurnedOnHasNoNote(t *testing.T) {
	t.Parallel()

	app, _, u, tok := ownTasksAPI(t)
	app.Router.Config.Tasks.Sources = []string{"github", "builtin"}
	code, body := call(t, http.MethodPost, u, tok, `{"title":"Write the docs"}`)
	if code != http.StatusCreated || taskAnswer(t, body).Note != "" {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAPITaskDoneRefIsIgnored(t *testing.T) {
	t.Parallel()

	_, f, u, tok := ownTasksAPI(t)
	f.tasks[ownKey("acme/app", "ENG-1")] = store.OwnTask{Repo: "acme/app", Ref: "ENG-1", Title: "old", State: store.OwnTaskDone}
	code, body := call(t, http.MethodPost, u, tok, `{"ref":"ENG-1","title":"again"}`)
	got := taskAnswer(t, body)
	if code != http.StatusOK || got.Status != "ignored" || !strings.Contains(got.Note, "never opened again") {
		t.Fatalf("%d %s", code, body)
	}
	if f.tasks[ownKey("acme/app", "ENG-1")].State != store.OwnTaskDone || f.tasks[ownKey("acme/app", "ENG-1")].Title != "old" {
		t.Fatal("a done task was changed")
	}
	// A done task can't be changed or removed either.
	if code, body := call(t, http.MethodPatch, u, tok, `{"ref":"ENG-1","title":"x"}`); code != http.StatusNotFound {
		t.Errorf("edit a done task: %d %s", code, body)
	}
	if code, body := call(t, http.MethodDelete, u, tok, `{"ref":"ENG-1"}`); code != http.StatusBadRequest || !strings.Contains(body, "That task is done") {
		t.Errorf("remove a done task: %d %s", code, body)
	}
}

// An edit never adds a task: one for a ref that was removed is 404 and
// the list stays as it is.
func TestAPITaskEditOfARemovedTask(t *testing.T) {
	t.Parallel()

	_, f, u, tok := ownTasksAPI(t)
	if code, body := call(t, http.MethodPost, u, tok, `{"ref":"ENG-2","title":"t"}`); code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, http.MethodDelete, u, tok, `{"ref":"ENG-2"}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, http.MethodPatch, u, tok, `{"ref":"ENG-2","title":"x"}`); code != http.StatusNotFound || !strings.Contains(body, "no open task") {
		t.Fatalf("%d %s", code, body)
	}
	if len(f.tasks) != 0 {
		t.Fatalf("the edit added a task: %+v", f.tasks)
	}
}

// Only an access key for the repository writes tasks: the server-wide
// access key is refused with what to use instead, a key for another
// repository as on every call, and a reviewer's start key. Nothing is
// changed by a refused call.
func TestAPITaskWritesNeedTheRepositorysKey(t *testing.T) {
	t.Parallel()

	app, f, u, _ := ownTasksAPI(t)
	other, _, _ := listed(t, app)(app.Tokens.Make("acme/web", "octo", time.Now()))
	_, wc, err := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "octo", 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(wc, time.Now()); err != nil {
		t.Fatal(err)
	}
	reviewer, _, _ := listed(t, app)(app.Tokens.MakeStart(wc, "acme/app", "s-00000000a1", time.Now()))
	for _, m := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
		body := `{"repo":"acme/app","ref":"ENG-3","title":"t"}`
		if m == http.MethodDelete {
			body = `{"repo":"acme/app","ref":"ENG-3"}`
		}
		code, got := call(t, m, u, sharedToken, body)
		if code != http.StatusForbidden || !strings.Contains(got, "MERGEPACE_API_TOKEN") || !strings.Contains(got, "Team tab") {
			t.Errorf("%s with the server-wide key: %d %s", m, code, got)
		}
		if code, got := call(t, m, u, other, body); code != http.StatusForbidden || !strings.Contains(got, "works only on acme/web") {
			t.Errorf("%s with another repository's key: %d %s", m, code, got)
		}
		if code, got := call(t, m, u, reviewer, body); code != http.StatusForbidden || !strings.Contains(got, "reviewer's start key") {
			t.Errorf("%s with a reviewer's start key: %d %s", m, code, got)
		}
		if code, _ := call(t, m, u, "", body); code != http.StatusUnauthorized {
			t.Errorf("%s with no key: %d", m, code)
		}
	}
	if len(f.tasks) != 0 || f.changes != 0 {
		t.Fatalf("a refused call changed the list: %+v", f.tasks)
	}
	if ev := taskEvents(app); len(ev) != 0 {
		t.Fatalf("a refused call was recorded: %+v", ev)
	}
}

func TestAPITaskRefusals(t *testing.T) {
	t.Parallel()

	_, f, u, tok := ownTasksAPI(t)
	for name, tc := range map[string]struct {
		method, body string
		code         int
		want         string
	}{
		"github ref":      {http.MethodPost, `{"ref":"#12","title":"t"}`, http.StatusBadRequest, "GitHub issues"},
		"owned elsewhere": {http.MethodPost, `{"ref":"JIRA-12","title":"t"}`, http.StatusConflict, "jira task source"},
		"no title":        {http.MethodPost, `{"ref":"ENG-4"}`, http.StatusBadRequest, "Add a title"},
		"long title":      {http.MethodPost, `{"title":"` + strings.Repeat("a", 201) + `"}`, http.StatusBadRequest, "longer than 200"},
		"long ref":        {http.MethodPost, `{"ref":"` + strings.Repeat("a", 51) + `","title":"t"}`, http.StatusBadRequest, "longer than 50"},
		"bad url":         {http.MethodPost, `{"title":"t","url":"ftp://x"}`, http.StatusBadRequest, "http:// or https://"},
		"bad path":        {http.MethodPost, `{"title":"t","paths":["../x"]}`, http.StatusBadRequest, "Path 1"},
		"priority":        {http.MethodPost, `{"title":"t","priority":4}`, http.StatusBadRequest, "Priority must be 0 to 3"},
		"unknown field":   {http.MethodPost, `{"title":"t","doneWhen":"x"}`, http.StatusBadRequest, `doneWhen`},
		"not json":        {http.MethodPost, `title=t`, http.StatusBadRequest, "one JSON object"},
		"big body":        {http.MethodPost, `{"title":"t","done_when":"` + strings.Repeat("a", 17<<10) + `"}`, http.StatusRequestEntityTooLarge, "16 KB"},
		"bad repo":        {http.MethodPost, `{"repo":"acme","title":"t"}`, http.StatusBadRequest, "owner/name"},
		"other login":     {http.MethodPost, `{"agent":"rival/b1","title":"t"}`, http.StatusUnprocessableEntity, "octo/"},
		"edit no ref":     {http.MethodPatch, `{"title":"t"}`, http.StatusBadRequest, `Send \"ref\"`},
		"edit unknown":    {http.MethodPatch, `{"ref":"ENG-9","title":"t"}`, http.StatusNotFound, "no open task"},
		"edit order":      {http.MethodPatch, `{"ref":"ENG-9","created_at":"2026-01-01T00:00:00Z"}`, http.StatusBadRequest, "keeps its place"},
		"remove no ref":   {http.MethodDelete, `{}`, http.StatusBadRequest, `Send \"ref\"`},
		"remove fields":   {http.MethodDelete, `{"ref":"ENG-9","title":"t"}`, http.StatusBadRequest, `only \"repo\" and \"ref\"`},
		"remove unknown":  {http.MethodDelete, `{"ref":"ENG-9"}`, http.StatusNotFound, "no task with that ref"},
	} {
		code, body := call(t, tc.method, u, tok, tc.body)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s, want %d with %q", name, code, body, tc.code, tc.want)
		}
	}
	if len(f.tasks) != 0 || f.changes != 0 {
		t.Fatalf("a refused call changed the list: %+v", f.tasks)
	}
}

func TestAPITaskListLimits(t *testing.T) {
	t.Parallel()

	app, f, u, tok := ownTasksAPI(t)
	app.ownList().MaxOpen = func(string) int { return 1 }
	if code, body := call(t, http.MethodPost, u, tok, `{"ref":"ENG-5","title":"t"}`); code != http.StatusCreated {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, http.MethodPost, u, tok, `{"ref":"ENG-6","title":"t"}`); code != http.StatusBadRequest || !strings.Contains(body, "1 open tasks, its most") {
		t.Fatalf("full: %d %s", code, body)
	}
	f.changes = store.OwnTaskChangesPerMinute
	req, _ := http.NewRequest(http.MethodPost, u, strings.NewReader(`{"ref":"ENG-5","title":"u"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "60" {
		t.Fatalf("too many changes: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

func TestAPITaskWithoutDatabase(t *testing.T) {
	t.Parallel()

	app, f, u, tok := ownTasksAPI(t)
	f.err = errors.New("database not available: secret detail")
	for _, m := range []string{http.MethodPost, http.MethodPatch, http.MethodDelete} {
		code, body := call(t, m, u, tok, `{"ref":"ENG-7"}`)
		if m == http.MethodPost {
			code, body = call(t, m, u, tok, `{"ref":"ENG-7","title":"t"}`)
		}
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute") || strings.Contains(body, "secret detail") {
			t.Errorf("%s, database not connected: %d %s", m, code, body)
		}
	}
	// No database at all: the list isn't there.
	app.Router.TaskSources = nil
	code, body := call(t, http.MethodPost, u, tok, `{"title":"t"}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "Set DATABASE_URL and restart Mergepace.") {
		t.Fatalf("no database: %d %s", code, body)
	}
}

// Another method on /api/v1/tasks answers 405 with every method it takes.
func TestAPITasksOtherMethod(t *testing.T) {
	t.Parallel()

	_, _, u, tok := ownTasksAPI(t)
	req, _ := http.NewRequest(http.MethodPut, u, strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, POST, PATCH, DELETE" {
		t.Fatalf("%d Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
}

// The Biggest task setting in force (any level) is what Up next and
// GET /api/v1/tasks?too_big=1 read: the tasks over it are listed, and
// turning it off lists none.
func TestAPITasksTooBigReadsTheSetting(t *testing.T) {
	t.Parallel()

	app, srv, _, fl, _, _ := runLimitApp(t)
	app.Router.Estimates = func(context.Context, string) ([]stats.EstimateRow, error) { return nil, nil }
	ctx := context.Background()
	if got := app.biggestTask(ctx, "acme/app"); got != 0 {
		t.Fatalf("setting off: %d, want 0", got)
	}
	fl.set(&fl.repo, levelsRepo, levels.BiggestTask, levels.Entry{Value: settings.BiggestTask{Amount: 1000}})
	app.LevelsChanged()
	if got := app.biggestTask(ctx, "acme/app"); got != 1000 {
		t.Fatalf("setting 1000: %d, want 1000", got)
	}
	code, body := call(t, http.MethodGet, srv.URL+"/api/v1/tasks?repo=acme/app&too_big=1", "tok", "")
	if code != http.StatusOK || strings.TrimSpace(body) == "[]" {
		t.Errorf("over a limit of 1000 tokens: %d %s, want the ready tasks", code, body)
	}
}

// #3588: remove_task can't be undone, so the connector never falls back to
// the repository the person used last: without repo it is refused, says
// what to send and removes nothing, and the tool's schema requires repo
// (as pause_everything's does).
func TestConnectorRemoveTaskNeedsRepo(t *testing.T) {
	t.Parallel()

	_, app, f, call := connectorTasks(t, "write")
	if _, why := call("add_task", map[string]any{"repo": "acme/app", "ref": "ENG-1", "title": "Keep me"}); why != "" {
		t.Fatalf("add_task: %s", why)
	}
	for _, args := range []map[string]any{{"ref": "ENG-1"}, {"repo": "  ", "ref": "ENG-1"}} {
		got, why := call("remove_task", args)
		if got != nil || !strings.Contains(why, `"repo" as owner/name`) || !strings.Contains(why, "never uses the repository you used last") {
			t.Errorf("%v: %v %q, want refused saying to send repo", args, got, why)
		}
	}
	f.mu.Lock()
	_, kept := f.tasks[ownKey("acme/app", "ENG-1")]
	f.mu.Unlock()
	if !kept {
		t.Fatal("a remove without repo removed the task")
	}
	for _, tl := range app.mcpTools(nil) {
		if tl.Name != "remove_task" {
			continue
		}
		req, _ := tl.InputSchema["required"].([]string)
		if !slices.Contains(req, "repo") || !slices.Contains(req, "ref") {
			t.Errorf("remove_task's schema requires %v, want repo and ref", req)
		}
	}
	if got, why := call("remove_task", map[string]any{"repo": "acme/app", "ref": "ENG-1"}); why != "" || got["status"] != "removed" {
		t.Fatalf("remove_task with repo: %v %s", got, why)
	}
}

// The fields of the one task format go in through POST, PATCH and the
// connector's add_task and edit_task, come back in the answer, and are
// refused as taskform's writer refuses them, with its words (#624).
func TestAPITaskEveryField(t *testing.T) {
	t.Parallel()

	_, f, u, tok := ownTasksAPI(t)
	code, body := call(t, http.MethodPost, u, tok, `{"ref":"ENG-5","title":"Export","done_when":"- CSV downloads","what":"Export the list as CSV.",`+
		`"after":["ENG-4","#12"],"how_to_check":"go test ./api","not_in_task":"The page that shows it.","design":"docs/design/tasks/README.md (One task format)"}`)
	if code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	want := store.OwnTaskFields{What: "Export the list as CSV.", After: []string{"ENG-4", "#12"}, HowToCheck: "go test ./api",
		NotInTask: "The page that shows it.", Design: "docs/design/tasks/README.md (One task format)"}
	got := taskAnswer(t, body)
	if gotF := (store.OwnTaskFields{What: got.What, After: got.After, HowToCheck: got.HowToCheck, NotInTask: got.NotInTask, Design: got.Design}); !reflect.DeepEqual(gotF, want) {
		t.Fatalf("answered %+v, want %+v", gotF, want)
	}
	if kept := f.tasks[ownKey("acme/app", "ENG-5")].OwnTaskFields; !reflect.DeepEqual(kept, want) {
		t.Fatalf("kept %+v", kept)
	}

	// PATCH changes only the field sent.
	code, body = call(t, http.MethodPatch, u, tok, `{"ref":"ENG-5","how_to_check":"go vet ./api"}`)
	if got := taskAnswer(t, body); code != http.StatusOK || got.HowToCheck != "go vet ./api" || got.What != want.What || len(got.After) != 2 {
		t.Fatalf("edit: %d %s", code, body)
	}

	// Left out, a task is as before: no fields in the answer.
	code, body = call(t, http.MethodPost, u, tok, `{"ref":"ENG-6","title":"Plain","done_when":"Works"}`)
	if got := taskAnswer(t, body); code != http.StatusCreated || got.What != "" || got.After != nil || strings.Contains(body, `"design"`) {
		t.Fatalf("plain task: %d %s", code, body)
	}

	// The writer's refusal, word for word, and nothing changes.
	_, werr := taskform.Write(taskform.Task{Title: "T", What: "Fix it.\nPaths: web/x.go", DoneWhen: []string{"D"}})
	var fe *taskform.Error
	if !errors.As(werr, &fe) {
		t.Fatalf("the writer takes it: %v", werr)
	}
	msg, _ := json.Marshal(fe.Error())
	code, body = call(t, http.MethodPost, u, tok, `{"ref":"ENG-7","title":"t","what":"Fix it.\nPaths: web/x.go"}`)
	if code != http.StatusBadRequest || !strings.Contains(body, strings.Trim(string(msg), `"`)) {
		t.Fatalf("refused: %d %s, want %s", code, body, msg)
	}
	if code, body := call(t, http.MethodPatch, u, tok, `{"ref":"ENG-5","after":["the login task"]}`); code != http.StatusBadRequest || !strings.Contains(body, "After:") {
		t.Fatalf("bad after: %d %s", code, body)
	}
	if code, body := call(t, http.MethodDelete, u, tok, `{"ref":"ENG-5","design":"x"}`); code != http.StatusBadRequest || !strings.Contains(body, `only \"repo\" and \"ref\"`) {
		t.Fatalf("remove with a field: %d %s", code, body)
	}
	if _, ok := f.tasks[ownKey("acme/app", "ENG-7")]; ok || f.tasks[ownKey("acme/app", "ENG-5")].HowToCheck != "go vet ./api" || len(f.tasks[ownKey("acme/app", "ENG-5")].After) != 2 {
		t.Fatalf("a refused call changed the list: %+v", f.tasks)
	}
}

// The connector's add_task and edit_task take the same fields, and their
// schemas list them (#624).
func TestConnectorTaskEveryField(t *testing.T) {
	t.Parallel()

	_, app, f, call := connectorTasks(t, "write")
	got, why := call("add_task", map[string]any{"repo": "acme/app", "ref": "ENG-1", "title": "Export", "what": "Export it.", "after": []string{"ENG-0"}, "design": "tasks design"})
	if why != "" || got["what"] != "Export it." || got["design"] != "tasks design" {
		t.Fatalf("add_task: %v %s", got, why)
	}
	if got, why := call("edit_task", map[string]any{"repo": "acme/app", "ref": "ENG-1", "not_in_task": "The page."}); why != "" || got["not_in_task"] != "The page." || got["what"] != "Export it." {
		t.Fatalf("edit_task: %v %s", got, why)
	}
	f.mu.Lock()
	kept := f.tasks[ownKey("acme/app", "ENG-1")].OwnTaskFields
	f.mu.Unlock()
	if !reflect.DeepEqual(kept, store.OwnTaskFields{What: "Export it.", After: []string{"ENG-0"}, NotInTask: "The page.", Design: "tasks design"}) {
		t.Fatalf("kept %+v", kept)
	}
	for _, tl := range app.mcpTools(nil) {
		if tl.Name != "add_task" && tl.Name != "edit_task" {
			continue
		}
		props, _ := tl.InputSchema["properties"].(map[string]any)
		for _, name := range []string{"what", "after", "how_to_check", "not_in_task", "design"} {
			if props[name] == nil {
				t.Errorf("%s's schema has no %s", tl.Name, name)
			}
		}
	}
}
