package jira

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
	_ "github.com/mergepace/mergepace/internal/route/sources/linear"
	"github.com/mergepace/mergepace/internal/route/sources/sourcetest"
)

type fakeIssue struct {
	key, title, priority, status string
	lines                        []string // the description's paragraphs
}

// step is a transition the fake's workflow offers: its ID, the status it
// leads to and that status's category.
type step struct{ id, to, category string }

// fakeJira plays the search, one issue, its transitions and the move.
type fakeJira struct {
	mu     sync.Mutex
	issues []*fakeIssue
	steps  []step
	jql    string
	moved  []string // "key id"
	pages  int
	loops  bool // every page has a next token, and it is the first page again
	refuse int
}

func (f *fakeJira) find(key string) *fakeIssue {
	for _, is := range f.issues {
		if is.key == key {
			return is
		}
	}
	return nil
}

func statusOf(name string) map[string]any {
	cat := "new"
	if name == "Done" || name == "Won't do" {
		cat = "done"
	}
	return map[string]any{"name": name, "statusCategory": map[string]any{"key": cat}}
}

func (f *fakeJira) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, p, ok := r.BasicAuth(); !ok || u != "me@example.com" || p != "tok" {
		f.refuse++
		http.Error(w, "secret-detail", http.StatusUnauthorized)
		return
	}
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	if r.URL.Path == "/rest/api/3/search/jql" {
		f.pages++
		f.jql = r.URL.Query().Get("jql")
		var open []*fakeIssue
		for _, is := range f.issues {
			if is.status != "Done" {
				open = append(open, is)
			}
		}
		lo, _ := strconv.Atoi(r.URL.Query().Get("nextPageToken"))
		size, _ := strconv.Atoi(r.URL.Query().Get("maxResults"))
		if f.loops {
			lo = 0
		}
		hi := min(lo+size, len(open))
		list := []map[string]any{}
		for i, is := range open[lo:hi] {
			var paras []map[string]any
			for _, l := range is.lines {
				paras = append(paras, map[string]any{"type": "paragraph", "content": []map[string]any{{"type": "text", "text": l}}})
			}
			fields := map[string]any{"summary": is.title, "created": time.Date(2026, 11, 1, 0, 0, lo+i, 0, time.UTC).Format("2006-01-02T15:04:05.000-0700"),
				"description": map[string]any{"type": "doc", "version": 1, "content": paras}}
			if is.priority != "" {
				fields["priority"] = map[string]any{"name": is.priority}
			}
			list = append(list, map[string]any{"key": is.key, "fields": fields})
		}
		out := map[string]any{"issues": list}
		if hi < len(open) || f.loops {
			out["nextPageToken"] = strconv.Itoa(hi)
		}
		reply(out)
		return
	}
	key, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/rest/api/3/issue/"), "/")
	is := f.find(key)
	switch {
	case is == nil:
		http.NotFound(w, r)
	case rest == "" && r.Method == http.MethodGet:
		reply(map[string]any{"key": is.key, "fields": map[string]any{"status": statusOf(is.status)}})
	case rest == "transitions" && r.Method == http.MethodGet:
		var list []map[string]any
		for _, s := range f.steps {
			list = append(list, map[string]any{"id": s.id, "to": map[string]any{"name": s.to, "statusCategory": map[string]any{"key": s.category}}})
		}
		reply(map[string]any{"transitions": list})
	case rest == "transitions" && r.Method == http.MethodPost:
		var body struct{ Transition struct{ ID string } }
		json.NewDecoder(r.Body).Decode(&body)
		f.moved = append(f.moved, key+" "+body.Transition.ID)
		for _, s := range f.steps {
			if s.id == body.Transition.ID {
				is.status = s.to
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unknown", http.StatusBadRequest)
	}
}

func opts(site string) map[string]string {
	return map[string]string{OptSite: site, OptEmail: "me@example.com", OptProject: "MOB"}
}

func newFake(t *testing.T) (*Tracker, *fakeJira) {
	t.Helper()
	f := &fakeJira{steps: []step{{"11", "In progress", "indeterminate"}, {"21", "Won't do", "done"}, {"31", "Done", "done"}}}
	client, site := sourcetest.Serve(t, f)
	tr, err := New(opts(site), map[string]string{SecToken: "tok"}, client)
	if err != nil {
		t.Fatal(err)
	}
	return tr, f
}

func (f *fakeJira) seed(items []sourcetest.Item) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues = nil
	var refs []string
	for i, it := range items {
		is := &fakeIssue{key: "MOB-" + strconv.Itoa(i+1), title: it.Title, status: "To do", lines: []string{"Some description."}}
		if len(it.Paths) > 0 {
			is.lines = append(is.lines, "Paths: "+strings.Join(it.Paths, ", "))
		}
		if it.Urgent {
			is.priority = "Highest"
		}
		f.issues = append(f.issues, is)
		refs = append(refs, is.key)
	}
	return refs
}

func (f *fakeJira) closed(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	is := f.find(ref)
	return is != nil && is.status == "Done"
}

func TestPassesTheSourceKit(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, Spec(), func(t *testing.T) sourcetest.Fixture {
		tr, f := newFake(t)
		return sourcetest.Fixture{Source: tr, Repo: "acme/app", DoneCloses: true, Seed: f.seed, Closed: f.closed,
			Foreign: []string{"#12", "mp-1a2b3c", "acme/app#12", "mob-12", "MOB-0", "M-1", "MOB 12"},
			Calls: func(t *testing.T, k *integrationtest.Fake) integrationtest.Call {
				tr, err := New(opts("https://example.com"), map[string]string{SecToken: k.Secret}, k.Client)
				if err != nil {
					t.Fatal(err)
				}
				tr.site = strings.TrimRight(k.URL, "/")
				k.Answer = func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprint(w, `{"issues":[{"key":"MOB-1","fields":{"summary":"One"}}]}`)
				}
				return sourcetest.ReadTitles(tr)
			}}
	})
}

func TestTasksReadsTheProjectAndMapsTheFields(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.issues = []*fakeIssue{
		{key: "MOB-7", title: "Add export", priority: "High", status: "To do", lines: []string{"Intro.", "Done when: the export works", "Paths: api/**, docs/export.md"}},
		{key: "OTH-1", title: "Another project's, whatever the search answered", status: "To do"},
	}
	tasks, err := tr.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks %v, err %v", tasks, err)
	}
	want := route.Task{Ref: "MOB-7", Title: "Add export", URL: tr.site + "/browse/MOB-7", DoneWhen: "the export works", Paths: []string{"api/**", "docs/export.md"},
		Order: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Priority: 2, SourceName: "jira"}
	if fmt.Sprint(tasks[0]) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", tasks[0], want)
	}
	if f.jql != `project = "MOB" AND labels = "agent-ready" AND statusCategory != Done ORDER BY created ASC, key ASC` {
		t.Errorf("searched for %s", f.jql)
	}
}

// Jira can hand out the same page for ever: the read ends and keeps what it
// has, each issue once.
func TestTasksEndsWhenAPageRepeats(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	f.seed([]sourcetest.Item{{Title: "a"}, {Title: "b"}})
	f.loops = true
	tasks, err := tr.Tasks(context.Background(), "")
	if err != nil || len(tasks) != 2 || f.pages != 2 {
		t.Fatalf("%d tasks in %d pages, %v; want 2 in 2", len(tasks), f.pages, err)
	}
}

func TestPriority(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]int{"Highest": route.UrgentPriority, "Blocker": route.UrgentPriority, "high": 2, "Major": 2, "Medium": 1, "Low": 0, "Lowest": 0, "": 0, "P0": 0} {
		if got := priority(name); got != want {
			t.Errorf("priority(%q) = %d, want %d", name, got, want)
		}
	}
}

func TestDone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tr, f := newFake(t)
	f.issues = []*fakeIssue{{key: "MOB-1", status: "To do"}, {key: "MOB-2", status: "Done"}, {key: "OTH-1", status: "To do"}}
	for _, ref := range []string{"MOB-1", "MOB-1", "MOB-2", "MOB-99", "OTH-1", "MOBX-1", "#1", ""} {
		if err := tr.Done(ctx, "acme/app", ref); err != nil {
			t.Errorf("Done(%q): %v", ref, err)
		}
	}
	if !slices.Equal(f.moved, []string{"MOB-1 31"}) {
		t.Errorf("moved %q, want only MOB-1, once, to Done and not to Won't do", f.moved)
	}
	// A workflow whose only done step says the work was dropped, or that
	// has none, is said in plain words and nothing is moved.
	for _, steps := range [][]step{nil, {{"21", "Won’t do", "done"}}, {{"11", "In review", "indeterminate"}}} {
		tr, f := newFake(t)
		f.issues, f.steps = []*fakeIssue{{key: "MOB-1", status: "To do"}}, steps
		if err := tr.Done(ctx, "", "MOB-1"); err == nil || !strings.Contains(err.Error(), `no step from "To do" to a done status for MOB-1`) || len(f.moved) != 0 {
			t.Errorf("steps %v: %v, moved %v", steps, err, f.moved)
		}
	}
	// Any other name of a done status will do.
	tr, f = newFake(t)
	f.issues, f.steps = []*fakeIssue{{key: "MOB-1", status: "To do"}}, []step{{"21", "Rejected", "done"}, {"41", "Released", "done"}}
	if err := tr.Done(ctx, "", "MOB-1"); err != nil || !slices.Equal(f.moved, []string{"MOB-1 41"}) {
		t.Errorf("%v, moved %v, want 41", err, f.moved)
	}
}

func TestErrorsDontShowTheTokenOrJirasText(t *testing.T) {
	t.Parallel()
	tr, f := newFake(t)
	bad, err := New(opts(tr.site), map[string]string{SecToken: "wrong-token-value"}, tr.client)
	if err != nil {
		t.Fatal(err)
	}
	_, err = bad.Tasks(context.Background(), "")
	if err == nil || strings.Contains(err.Error(), "wrong-token-value") || strings.Contains(err.Error(), "secret-detail") || f.refuse == 0 {
		t.Fatalf("error %v, %d refused: want a refusal in plain words", err, f.refuse)
	}
}

func TestNewChecksWhatPeopleGive(t *testing.T) {
	t.Parallel()
	with := func(k, v string) map[string]string { o := opts("https://acme.atlassian.net"); o[k] = v; return o }
	for _, c := range []struct {
		name  string
		opts  map[string]string
		token string
		err   string
	}{
		{"defaults", with("x", ""), "t", ""},
		{"lower case key", with(OptProject, " mob "), "t", ""},
		{"no site", with(OptSite, ""), "t", "https:// address"},
		{"a page's address", with(OptSite, "https://acme.atlassian.net/browse/MOB-1"), "t", "nothing after the name"},
		{"an issue for a project", with(OptProject, "MOB-1"), "t", "key in Jira"},
		{"no email", with(OptEmail, ""), "t", "email"},
		{"a label that would change the search", with(OptLabel, `x" OR project = "HR`), "t", "label"},
		{"no token", with("x", ""), "", "API token"},
	} {
		tr, err := New(c.opts, map[string]string{SecToken: c.token}, &integration.Client{})
		switch {
		case c.err == "" && (err != nil || tr.project != "MOB" || tr.label != DefaultLabel):
			t.Errorf("%s: %+v %v", c.name, tr, err)
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: error %v, want one saying %q", c.name, err, c.err)
		}
	}
}

// It shares its form of ref with the other trackers that start a ref with
// their project's key, and with no other source.
func TestRegistered(t *testing.T) {
	t.Parallel()
	if s, ok := sources.Default.Lookup(Name); !ok || !s.Keyed {
		t.Fatalf("registered %v, keyed %v", ok, s.Keyed)
	}
	if err := sources.Default.CheckEnabled([]string{"jira", "linear", "gitlab", "github"}); err != nil {
		t.Error(err)
	}
}
