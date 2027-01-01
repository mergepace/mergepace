package clickup

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	_ "github.com/mergepace/mergepace/internal/route/sources/githubissues"
	_ "github.com/mergepace/mergepace/internal/route/sources/gitlab"
	_ "github.com/mergepace/mergepace/internal/route/sources/jira"
	_ "github.com/mergepace/mergepace/internal/route/sources/linear"
	"github.com/mergepace/mergepace/internal/route/sources/sourcetest"
)

const list = "901300012345"

type fakeTask struct {
	id, name, desc, priority, list, status string
	tags                                   []string
	blockedBy                              []string
}

// fakeClickUp plays one page of tasks at a time, one task, the list and the
// change of status.
type fakeClickUp struct {
	mu       sync.Mutex
	tasks    []*fakeTask
	statuses []status
	asked    []string // the task list's queries
	moved    []string // "id status"
	perPage  int      // tasks in a page: ClickUp's 100
	noLast   bool     // never says which page is the last
	refuse   int
	hidden   bool // the token may not see the list
}

func (f *fakeClickUp) statusOf(name string) status {
	for _, s := range f.statuses {
		if s.Name == name {
			return s
		}
	}
	return status{Name: name, Type: "custom"}
}

func (f *fakeClickUp) json(i int, t *fakeTask) map[string]any {
	tags := []map[string]any{}
	for _, g := range t.tags {
		tags = append(tags, map[string]any{"name": g})
	}
	out := map[string]any{"id": t.id, "name": t.name, "description": t.desc, "tags": tags, "status": f.statusOf(t.status),
		"list": map[string]any{"id": t.list}, "priority": nil,
		"date_created": strconv.FormatInt(time.Date(2026, 11, 1, 0, 0, i, 0, time.UTC).UnixMilli(), 10)}
	deps := []map[string]any{}
	for _, b := range t.blockedBy {
		deps = append(deps, map[string]any{"task_id": t.id, "depends_on": strings.TrimPrefix(b, "CU-"), "type": 0})
	}
	out["dependencies"] = deps
	if t.priority != "" {
		out["priority"] = map[string]any{"priority": t.priority}
	}
	return out
}

func (f *fakeClickUp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "pk_1" {
		f.refuse++
		http.Error(w, `{"err":"secret-detail","ECODE":"OAUTH_025"}`, http.StatusUnauthorized)
		return
	}
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	switch path := r.URL.Path; {
	case path == "/list/"+list+"/task":
		f.asked = append(f.asked, r.URL.RawQuery)
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		lo := min(page*f.perPage, len(f.tasks))
		hi := min(lo+f.perPage, len(f.tasks))
		got := []map[string]any{}
		for i := lo; i < hi; i++ {
			got = append(got, f.json(i, f.tasks[i]))
		}
		reply(map[string]any{"tasks": got, "last_page": hi == len(f.tasks) && !f.noLast})
	case f.hidden:
		http.NotFound(w, r)
	case path == "/list/"+list:
		reply(map[string]any{"id": list, "name": "Sprint", "statuses": f.statuses})
	case strings.HasPrefix(path, "/task/"):
		for i, t := range f.tasks {
			if t.id != strings.TrimPrefix(path, "/task/") {
				continue
			}
			if r.Method == http.MethodPut {
				var body struct{ Status string }
				json.NewDecoder(r.Body).Decode(&body)
				t.status = body.Status
				f.moved = append(f.moved, t.id+" "+t.status)
			}
			reply(f.json(i, t))
			return
		}
		http.NotFound(w, r)
	default:
		http.Error(w, "unknown", http.StatusBadRequest)
	}
}

func newFake(t *testing.T) (*Tracker, *fakeClickUp) {
	t.Helper()
	f := &fakeClickUp{perPage: 100, statuses: []status{{"to do", "open"}, {"in review", "custom"}, {"cancelled", "done"}, {"shipped", "done"}, {"complete", "closed"}}}
	client, site := sourcetest.Serve(t, f)
	tr, err := New(map[string]string{OptList: list}, map[string]string{SecToken: "pk_1"}, client)
	if err != nil {
		t.Fatal(err)
	}
	tr.endpoint = site
	return tr, f
}

func (f *fakeClickUp) seed(items []sourcetest.Item) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tasks = nil
	var refs []string
	for i, it := range items {
		t := &fakeTask{id: "86abc" + strconv.Itoa(i+1), name: it.Title, desc: it.Description(), list: list, status: "to do", tags: []string{DefaultTag}, blockedBy: it.BlockedBy}
		if it.Urgent {
			t.priority = "urgent"
		}
		f.tasks = append(f.tasks, t)
		refs = append(refs, "CU-"+t.id)
	}
	return refs
}

func (f *fakeClickUp) closed(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tasks {
		if "CU-"+t.id == ref {
			return t.status == "complete"
		}
	}
	return false
}

func TestPassesTheSourceKit(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, Spec(), func(t *testing.T) sourcetest.Fixture {
		tr, f := newFake(t)
		return sourcetest.Fixture{Source: tr, Repo: "acme/app", DoneCloses: true, ReadsAfter: true, ReadsLinks: true, Blockers: []string{"CU-86zz1", "CU-86zz2"}, ReadsText: true, Seed: f.seed, Closed: f.closed,
			Foreign: []string{"#12", "mp-1a2b3c", "acme/app#12", "cu-86abc1", "CU-86ABC1", "CU-", "CU-1", "86abc1"}, Gone: "CU-9zzzzz",
			Calls: func(t *testing.T, k *integrationtest.Fake) integrationtest.Call {
				tr, err := New(map[string]string{OptList: list}, map[string]string{SecToken: k.Secret}, k.Client)
				if err != nil {
					t.Fatal(err)
				}
				tr.endpoint = strings.TrimRight(k.URL, "/")
				k.Answer = func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprintf(w, `{"tasks":[{"id":"86abc1","name":"One","tags":[{"name":"agent-ready"}],"list":{"id":%q}}],"last_page":true}`, list)
				}
				return sourcetest.ReadTitles(tr)
			}}
	})
}

func TestTasksChecksWhatClickUpAnswers(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	ready := []string{"agent-ready", "api"}
	f.tasks = []*fakeTask{
		{id: "86a1", name: "Add export", desc: "Intro.\n\nPaths: api/**, docs/export.md\n\nDone when: the export works", priority: "high", list: list, status: "in review", tags: ready},
		{id: "86a2", name: "Another list's", list: "7", status: "to do", tags: ready},
		{id: "86a3", name: "Shipped", list: list, status: "shipped", tags: ready},
		{id: "86a4", name: "Not tagged", list: list, status: "to do"},
	}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, err %v; want only the first", tasks, err)
	}
	want := route.Task{Ref: "CU-86a1", Title: "Add export", URL: "https://app.clickup.com/t/86a1", DoneWhen: "- the export works", CheckText: f.tasks[0].desc, Paths: []string{"api/**", "docs/export.md"},
		Order: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Priority: 2, SourceName: "clickup"}
	if fmt.Sprint(tasks[0]) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", tasks[0], want)
	}
	if want := "order_by=created&page=0&reverse=true&subtasks=true&tags%5B%5D=agent-ready"; f.asked[0] != want {
		t.Errorf("asked %s, want %s", f.asked[0], want)
	}
}

// The read ends at an empty page when ClickUp doesn't say which is the last.
func TestTasksEndsWithoutLastPage(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.seed([]sourcetest.Item{{Title: "a"}, {Title: "b"}, {Title: "c"}})
	f.perPage, f.noLast = 2, true
	tasks, err := tr.Tasks(context.Background(), "")
	if err != nil || len(tasks) != 3 || len(f.asked) != 3 {
		t.Fatalf("%d tasks in %d pages, %v; want 3 in 3", len(tasks), len(f.asked), err)
	}
}

func TestDone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tr, f := newFake(t)
	f.tasks = []*fakeTask{{id: "86a1", list: list, status: "to do"}, {id: "86a2", list: list, status: "shipped"}, {id: "86a3", list: "7", status: "to do"}}
	for _, ref := range []string{"CU-86a1", "CU-86a1", "CU-86a2", "CU-86a3", "CU-gone", "ENG-1", "#1", ""} {
		if err := tr.Done(ctx, "acme/app", ref); err != nil {
			t.Errorf("Done(%q): %v", ref, err)
		}
	}
	if !slices.Equal(f.moved, []string{"86a1 complete"}) {
		t.Errorf("moved %q, want only 86a1, once, to complete", f.moved)
	}
	for _, c := range []struct {
		statuses []status
		want     string // "" for an error
	}{
		{[]status{{"to do", "open"}, {"shipped", "done"}, {"Cancelled", "closed"}}, "86a1 shipped"},
		{[]status{{"to do", "open"}, {"Won’t do", "closed"}}, ""},
	} {
		tr, f := newFake(t)
		f.tasks, f.statuses = []*fakeTask{{id: "86a1", list: list, status: "to do"}}, c.statuses
		err := tr.Done(ctx, "", "CU-86a1")
		if got := strings.Join(f.moved, ","); got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%v: moved %q, %v; want %q", c.statuses, got, err, c.want)
		}
	}
}

func TestErrorsDontShowTheTokenOrClickUpsText(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	wrong := "wrong-one"
	tr.token = wrong
	_, err := tr.Tasks(context.Background(), "")
	if err == nil || strings.Contains(err.Error(), wrong) || strings.Contains(err.Error(), "secret-detail") || f.refuse == 0 {
		t.Fatalf("error %v, %d refused: want a refusal in plain words", err, f.refuse)
	}
}

func TestNewChecksWhatPeopleGive(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ list, tag, token, want, err string }{
		{list: list, want: list},
		{list: "https://app.clickup.com/9013000001/v/li/" + list, want: list},
		{list: "https://app.clickup.com/9013000001/v/l/li/" + list + "?pr=1", want: list},
		{list: " https://app.clickup.com/9013000001/v/l/6-" + list + "-1 ", want: list},
		{list: "", err: "Copy link"},
		{list: "https://app.clickup.com/9013000001/home", err: "Copy link"},
		{list: "https://evil.example/v/li/" + list, err: "Copy link"},
		{list: list + "/../../task/1", err: "Copy link"},
		{list: list, tag: "a\u202eb", err: "tag"},
		{list: list, token: "pk 1", err: "API token"},
	} {
		token := c.token
		if token == "" {
			token = "pk_1"
		}
		tr, err := New(map[string]string{OptList: c.list, OptTag: c.tag}, map[string]string{SecToken: token}, &integration.Client{})
		switch {
		case c.err == "" && (err != nil || tr.list != c.want || tr.tag != DefaultTag):
			t.Errorf("%+v: %+v, %v", c, tr, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%+v: error %v, want one saying %q", c, err, c.err)
		}
	}
	if _, err := New(map[string]string{OptList: list}, nil, &integration.Client{}); err == nil {
		t.Error("made without a token")
	}
}

func TestRegisteredBesideTheOthers(t *testing.T) {
	t.Parallel()
	if err := sources.Default.CheckEnabled([]string{"clickup", "jira", "linear", "gitlab", "github"}); err != nil {
		t.Error(err)
	}
	// A pull request names it the way ClickUp does.
	if got := route.ClosingRefs("Fixes CU-86abc12"); !slices.Equal(got, []string{"CU-86abc12"}) {
		t.Errorf("read %v", got)
	}
}

// Cancelled, complete, deleted and a list the token can't see are told
// apart: only a deleted task is missing.
func TestRefStateSaysHowATaskEnded(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.tasks = []*fakeTask{{id: "aa1", list: list, status: "in review"}, {id: "aa2", list: list, status: "complete"}, {id: "aa3", list: list, status: "cancelled"}}
	sourcetest.RefStates(t, tr, sourcetest.RefStateCase{Ref: "CU-aa1", Want: route.RefOpen}, sourcetest.RefStateCase{Ref: "CU-aa2", Want: route.RefClosed},
		sourcetest.RefStateCase{Ref: "CU-aa3", Want: route.RefCanceled}, sourcetest.RefStateCase{Ref: "CU-aa9", Missing: true})
	f.hidden = true
	sourcetest.RefStates(t, tr, sourcetest.RefStateCase{Ref: "CU-aa1", Unread: true})
}

func TestPlace(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	sourcetest.Places(t, tr, "Sprint", func() { f.hidden = true }, "this token can't see the ClickUp list. Give its account access to the list in ClickUp, or paste another list's link")
}
