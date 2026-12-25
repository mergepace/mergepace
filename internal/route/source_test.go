package route

import (
	"context"
	"errors"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// listSource is a fake task source with fixed tasks.
type listSource struct {
	name  string
	tasks []Task
	err   error
	owns  func(string) bool
}

func (s listSource) Name() string { return s.name }
func (s listSource) Tasks(context.Context, string) ([]Task, error) {
	if s.err != nil {
		return nil, s.err
	}
	out := make([]Task, len(s.tasks))
	for i, t := range s.tasks {
		t.SourceName = s.name
		out[i] = t
	}
	return out, nil
}
func (s listSource) Owns(ref string) bool                       { return s.owns(ref) }
func (s listSource) Done(context.Context, string, string) error { return nil }

func refsOf(tasks []Task) []string {
	var out []string
	for _, t := range tasks {
		out = append(out, t.Ref)
	}
	return out
}

func TestMergeTaskSources(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	gh := listSource{name: "github", tasks: []Task{
		{Ref: "#10", Number: 10, Order: t0},
		{Ref: "#9", Number: 9, Order: t0},                // same age as #10: by number, #9 first
		{Ref: "#3", Number: 3, Order: t0.Add(time.Hour)}, // younger
		{Ref: "#40", Number: 40, Order: t0.Add(-time.Hour), Priority: 3},
	}}
	other := listSource{name: "builtin", tasks: []Task{
		{Ref: "mp-bbbbbb", Order: t0.Add(30 * time.Minute)},
		{Ref: "LIN-2", Order: t0.Add(30 * time.Minute)}, // same age, same source: source order kept
		{Ref: "LIN-1", Order: t0.Add(-2 * time.Hour)},   // oldest
		{Ref: "LIN-9", Order: t0.Add(5 * time.Hour), Priority: 1},
		{Ref: "A-1", Order: t0}, // same age as #9 and #10, another source: by text
	}}
	got, err := readSources(context.Background(), []TaskSource{gh, other}, "acme/app", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"#40", "LIN-9", "LIN-1", "#9", "#10", "A-1", "mp-bbbbbb", "LIN-2", "#3"}
	if !reflect.DeepEqual(refsOf(got), want) {
		t.Fatalf("order = %v, want %v", refsOf(got), want)
	}

	// Through the router: Up next lists them in the same order.
	f := baseFake()
	f.open = nil
	r := newRouter(t, f)
	r.TaskSources = []TaskSource{gh, other}
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	var queued []string
	for _, t := range q.Tasks {
		queued = append(queued, t.Ref)
	}
	if !reflect.DeepEqual(queued, want) {
		t.Fatalf("queue = %v, want %v", queued, want)
	}
}

func TestGitHubIssuesSource(t *testing.T) {
	created := time.Date(2026, 10, 30, 8, 0, 0, 0, time.UTC)
	f := &fake{issues: []github.Issue{
		{Number: 12, Title: "Docs", Body: "Paths: docs/**\nAfter: #9", HTMLURL: "https://example.test/12", CreatedAt: created},
	}}
	g := GitHubIssues{Src: f, Label: func(string) string { return "agent-ready" }}
	if g.Name() != "github" {
		t.Errorf("name = %q", g.Name())
	}
	tasks, err := g.Tasks(context.Background(), "acme/app")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	tk := tasks[0]
	if tk.Ref != "#12" || tk.Number != 12 || tk.Title != "Docs" || tk.URL != "https://example.test/12" ||
		!tk.Order.Equal(created) || tk.SourceName != "github" || tk.Priority != 0 ||
		!reflect.DeepEqual(tk.Paths, []string{"docs/**"}) || !reflect.DeepEqual(tk.after, []string{"#9"}) {
		t.Fatalf("task = %+v", tk)
	}
	for ref, want := range map[string]bool{"#12": true, "#1": true, "LIN-482": false, "12": false, "#": false, "#12a": false, "mp-7f3c1a": false} {
		if g.Owns(ref) != want {
			t.Errorf("Owns(%q) = %v, want %v", ref, !want, want)
		}
	}
	if err := g.Done(context.Background(), "acme/app", "#12"); err != nil {
		t.Errorf("Done = %v", err)
	}
}

func TestTaskSourceErrorIsHostError(t *testing.T) {
	f := baseFake()
	r := newRouter(t, f)
	r.TaskSources = []TaskSource{listSource{name: "builtin", err: errors.New("list down")}}
	_, err := r.Next(context.Background(), "acme/app", "builder-1")
	var he *HostError
	if !errors.As(err, &he) || !strings.Contains(err.Error(), "list down") {
		t.Fatalf("Next error = %v, want a HostError", err)
	}
	if _, err := r.Queue(context.Background(), "acme/app"); !errors.As(err, &he) {
		t.Fatalf("Queue error = %v, want a HostError", err)
	}
}

// A task from another source has no issue number: it is handed out without
// the GitHub-only checks, and its files still route it.
func TestNextFromAnotherSource(t *testing.T) {
	f := baseFake()
	r := newRouter(t, f)
	r.TaskSources = []TaskSource{listSource{name: "builtin", tasks: []Task{
		{Ref: "LIN-1", Title: "Clashes with PR #7", Paths: []string{"api/openapi.yaml"}},
		{Ref: "LIN-2", Title: "Free", Paths: []string{"web/**"}},
	}}}
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Task.Ref != "LIN-2" || res.Task.SourceName != "builtin" || res.Lease.Task != "LIN-2" {
		t.Fatalf("got %s %+v", res.Status, res.Task)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "LIN-1" || res.Skipped[0].With != "PR #7" {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
}

func TestMergeTasksFocusOrder(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	mk := func(ref string, age int, prio int, src string, labels ...string) Task {
		return Task{Ref: ref, Number: issueNumber(ref), Order: t0.Add(time.Duration(age) * time.Hour), Priority: prio, SourceName: src, labels: labels}
	}
	tasks := []Task{
		mk("#1", 0, 0, "github"),                     // no focus, oldest
		mk("#2", 1, 0, "github", "docs"),             // second focus
		mk("#3", 2, 0, "github", "Security"),         // first focus (case ignored)
		mk("#4", 3, 3, "github"),                     // urgent
		mk("#5", 4, 2, "github"),                     // priority 2, no focus
		mk("#6", 5, 0, "github", "docs", "security"), // both: first wins
		mk("fix-main", 9, 3, "mergepace"),            // Mergepace-made, newest
		mk("#7", 6, 3, "github", "docs"),             // urgent beats focus
	}
	got := refsOf(mergeTasks(tasks, []string{"security", "docs"}, nil))
	want := []string{"fix-main", "#4", "#7", "#3", "#6", "#2", "#5", "#1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	// No focus keeps the old order.
	got = refsOf(mergeTasks(tasks, nil, nil))
	want = []string{"fix-main", "#4", "#7", "#5", "#1", "#2", "#3", "#6"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("no focus: order = %v, want %v", got, want)
	}
}

// The GitHub client tells GitHubIssues who opened and labelled an issue.
var _ IssueTrust = (*github.Client)(nil)

// trustHost is a fake GitHub (#1640): issues with the task label opened and
// labelled by different people, alex and mia with write access, everyone
// else without. permReads counts the access reads by login.
func trustHost(t *testing.T, permReads map[string]int, mu *sync.Mutex) *github.Client {
	t.Helper()
	issues := `[
	 {"number":1,"title":"Member's","body":"Paths: a/**","author_association":"MEMBER","user":{"login":"mia"}},
	 {"number":2,"title":"Template's","body":"Paths: b/**","author_association":"NONE","user":{"login":"tess"}},
	 {"number":3,"title":"Outsider's","body":"Paths: c/**","author_association":"CONTRIBUTOR","user":{"login":"otto"}},
	 {"number":4,"title":"Labelled by a maintainer","body":"Paths: d/**","author_association":"NONE","user":{"login":"cora"}},
	 {"number":5,"title":"Events unreadable","body":"Paths: e/**","author_association":"NONE","user":{"login":"eve"}},
	 {"number":6,"title":"No association","body":"Paths: f/**","user":{"login":"alex"}},
	 {"number":7,"title":"Owner's","body":"Paths: g/**","author_association":"OWNER","user":{"login":"acme"}}]`
	events := map[string]string{
		// #1 was opened with the label by a member: its events are never
		// read. #2's label was added by an issue template, as its author.
		"1": `[]`,
		"2": `[{"event":"labeled","actor":{"login":"tess"},"label":{"name":"agent-ready"}}]`,
		"3": `[{"event":"labeled","actor":{"login":"otto"},"label":{"name":"agent-ready"}}]`,
		"4": `[{"event":"labeled","actor":{"login":"cora"},"label":{"name":"urgent"}},` +
			`{"event":"labeled","actor":{"login":"Alex"},"label":{"name":"Agent-Ready"}}]`,
	}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/repos/acme/app")
		switch {
		case p == "/issues" && r.URL.Query().Get("labels") == "agent-ready":
			io.WriteString(w, issues)
		case p == "/issues" && r.URL.Query().Get("labels") == "urgent":
			io.WriteString(w, `[{"number":1},{"number":4},{"number":7}]`)
		case strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/events"):
			ev, ok := events[strings.TrimSuffix(strings.TrimPrefix(p, "/issues/"), "/events")]
			if !ok {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			io.WriteString(w, ev)
		case strings.HasPrefix(p, "/collaborators/") && strings.HasSuffix(p, "/permission"):
			login := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(p, "/collaborators/"), "/permission"))
			mu.Lock()
			permReads[login]++
			mu.Unlock()
			perm := "read"
			switch login {
			case "alex":
				perm = "write"
			case "mia":
				perm = "admin"
			}
			io.WriteString(w, `{"permission":"`+perm+`","user":{"id":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

// Only issues opened, or given the task label, by someone with write
// access are tasks: an issue template's label or an outsider's doesn't
// make one, and neither does an issue whose events can't be read (#1640).
func TestGitHubIssuesNeedWriteAccess(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	reads := map[string]int{}
	g := GitHubIssues{Src: trustHost(t, reads, &mu),
		Label:  func(string) string { return "agent-ready" },
		Urgent: func(string) string { return "urgent" }}
	tasks, err := g.Tasks(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := refsOf(tasks), []string{"#1", "#4", "#6", "#7"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks = %v, want %v (member's, labelled by a maintainer, author with write access, owner's)", got, want)
	}
	urgent := map[string]bool{}
	for _, tk := range tasks {
		urgent[tk.Ref] = tk.Urgent()
	}
	// #4's urgent label was added by its author, who has no write access.
	if want := map[string]bool{"#1": true, "#4": false, "#6": false, "#7": true}; !reflect.DeepEqual(urgent, want) {
		t.Errorf("urgent = %v, want %v", urgent, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads["alex"] != 1 || reads["mia"] != 0 {
		t.Errorf("access reads = %v, want alex once (asked once per read) and mia never (a member)", reads)
	}
}

// The server's GitHub source in TaskSources (a GitHubIssues with no Label)
// reads the router's Src with the labels in force; one with its own Label
// keeps it. The built-in list is read only once Sources turns it on.
func TestSourcesWithConfig(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	own := GitHubIssues{Src: &fake{}, Label: func(string) string { return "mine" }}
	b := &Builtin{}
	cfg := r.Config
	cfg.Tasks.Label, cfg.Tasks.UrgentLabel = "ready", "hot"
	r.TaskSources = []TaskSource{GitHubIssues{}, b}
	got := r.sources("acme/app", cfg)
	g, ok := got[0].(GitHubIssues)
	if len(got) != 1 || !ok || g.Src != r.Src.(IssueList) || g.Label("acme/app") != "ready" || g.urgentLabel("acme/app") != "hot" {
		t.Fatalf("Sources unset: %+v", got)
	}
	cfg.Tasks.Sources = []string{config.SourceBuiltin, config.SourceGitHub}
	if got := r.sources("acme/app", cfg); len(got) != 2 || got[1] != TaskSource(b) {
		t.Fatalf("both on: %+v", got)
	}
	cfg.Tasks.Sources = []string{}
	if got := r.sources("acme/app", cfg); len(got) != 0 {
		t.Fatalf("none on: %+v", got)
	}
	r.TaskSources = []TaskSource{own}
	cfg.Tasks.Sources = nil
	if g := r.sources("acme/app", cfg)[0].(GitHubIssues); g.Label("acme/app") != "mine" || g.Src == r.Src.(IssueList) {
		t.Fatal("a GitHubIssues with its own Label was changed")
	}
}
